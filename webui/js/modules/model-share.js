// model-share.js — R89 (2026-10-08): «Поделиться моделью» — перенос модели с
// одного бэкенда на другие.
//
// ЗАЧЕМ. В кластере несколько машин, и модель обычно лежит только на одной.
// Раньше её можно было получить на второй машине лишь повторной загрузкой из
// HuggingFace (интернет, токен, время, риск другой ревизии). Балансер умеет
// стримить файл из источника в приёмник (POST /api/v1/models/share), а этот
// модуль — его UI: выбор целей, запуск, прогресс по каждой цели и отмена.
//
// Контракт балансера:
//   POST /api/v1/models/share {source, model, targets[], overwrite} → 202 {id, targets[]}
//   GET  /api/v1/models/share/{id}                                 → состояние и прогресс
//   POST /api/v1/models/share/{id}/cancel
(function () {
    'use strict';

    var POLL_MS = 1000;
    var MODAL_ID = 'modelShareModal';

    // ============================================================
    // pure-слой: всё, что можно проверить без DOM (см. model-share.test.js)
    // ============================================================

    /** kindOf — группа типа бэкенда: 'image' | 'text' | ''. */
    function kindOf(backend) {
        var ty = String((backend && (backend.type || backend.backendType || backend.backend_type)) || '').toLowerCase();
        if (ty === 'image_cpp' || ty === 'image') return 'image';
        if (ty === 'llama_cpp' || ty === 'ollama' || ty === 'llamacpp') return 'text';
        return '';
    }

    /**
     * targetBlock — почему бэкенд НЕ может быть приёмником ('' = может).
     *
     * R824 (2026-12-02). «Поделиться моделью» предлагала приёмником узел,
     * который считает себя донором: перенос начинался и падал
     * `HTTP 409 donor_cannot_host_models`. Донор держит только память мастера —
     * слои модели ему передаёт мастер через rpc-server, файл копии на нём не
     * нужен вовсе. Поэтому такой узел не выбирается целью, а причина называется
     * прямо в окне.
     *
     * Три источника запрета, и они называются по-разному, потому что советы
     * оператору разные:
     *   donor_role — роль donor объявлена в панели: снять роль, если узел
     *                должен держать модели сам;
     *   donor_fact — роль не объявлена, но на узле поднят свой узел раскладки
     *                (rpc-server): погасить узел в карточке бэкенда;
     *   cannot_host — узел не имеет права держать свои копии по другой причине
     *                (например, воркер логического бэкенда).
     */
    function targetBlock(backend) {
        if (!backend) return '';
        var role = String(backend.role || '').toLowerCase();
        if (backend.donor === true || role === 'donor') return 'donor_role';
        if (backend.donorSelfDeclared === true) return 'donor_fact';
        if (backend.canLoadOwnModels === false) return 'cannot_host';
        return '';
    }

    /**
     * splitTargets — разделить бэкенды кластера на пригодные цели и запрещённые.
     *
     * Запрещённые не прячутся: оператор обязан видеть, ПОЧЕМУ единственный
     * соседний узел не приёмник, иначе «переносить некуда» читается как поломка
     * интерфейса.
     */
    function splitTargets(all, sourceId, sourceKind) {
        var list = all || [];
        var kind = sourceKind || '';
        if (!kind) {
            for (var i = 0; i < list.length; i++) {
                if (list[i] && list[i].id === sourceId) { kind = kindOf(list[i]); break; }
            }
        }
        var candidates = [];
        var blocked = [];
        list.forEach(function (b) {
            if (!b || !b.id || b.id === sourceId) return;
            if (kind && kindOf(b) !== kind) return;
            var why = targetBlock(b);
            if (why) blocked.push({ id: b.id, reason: why });
            else candidates.push(b);
        });
        return { candidates: candidates, blocked: blocked };
    }

    /**
     * candidateBackends — куда можно перенести модель: тот же тип, что у
     * источника, это не сам источник и узел не донор.
     *
     * ПОЧЕМУ ПО ТИПУ: у image-воркера bundle-каталог, у текстового — файл .gguf;
     * перенос между разными типами невозможен технически, и предлагать такой
     * выбор значило бы обещать невыполнимое.
     */
    function candidateBackends(all, sourceId, sourceKind) {
        return splitTargets(all, sourceId, sourceKind).candidates;
    }

    /** buildShareRequest — тело POST /api/v1/models/share. */
    function buildShareRequest(sourceId, model, targetIds, overwrite) {
        return {
            source: String(sourceId || ''),
            model: String(model || ''),
            targets: (targetIds || []).slice(),
            overwrite: !!overwrite
        };
    }

    /** formatBytes — размер по-человечески (для строки прогресса). */
    function formatBytes(n) {
        n = Number(n || 0);
        if (!isFinite(n) || n <= 0) return '0 B';
        var units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
        var i = 0;
        while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
        return (i === 0 ? n.toFixed(0) : n.toFixed(n >= 100 ? 0 : 1)) + ' ' + units[i];
    }

    /** formatSpeed — скорость в МиБ/с. */
    function formatSpeed(bps) {
        var v = Number(bps || 0);
        if (!isFinite(v) || v <= 0) return '';
        return (v / (1024 * 1024)).toFixed(1) + ' MiB/s';
    }

    /**
     * targetView — что показывать в строке цели.
     *
     * ВАЖНО: 100% ставим ТОЛЬКО когда цель действительно завершена. Байты при
     * переносе могут слегка обгонять «полезную нагрузку» (tar-заголовки), и
     * прогресс-бар, показывающий 100% на ещё идущем переносе, читается как
     * «зависло».
     *
     * R759 (2026-11-25): для image-bundle в строке видно СОСТАВ — «файлов N/M».
     *
     * Живая жалоба: «не копируется полностью все файлы группы». Раньше строка
     * показывала только байты, и неполный перенос (меньше файлов при меньшем
     * объёме) выглядел как нормальное завершение. Теперь балансер отдаёт
     * totalFiles/filesCopied, а панель называет их прямо: оператор видит «5 из 7»
     * ещё до того, как пойдёт проверять каталог.
     */
    function targetView(target) {
        var state = String((target && target.state) || 'pending');
        var pct = Number((target && target.percent) || 0);
        if (state === 'done' || state === 'skipped') pct = 100;
        else if (pct > 99) pct = 99;
        if (!isFinite(pct) || pct < 0) pct = 0;
        var out = {
            percent: pct,
            state: state,
            label: stateLabel(state),
            detail: '',
            files: ''
        };
        if (state === 'running' || state === 'done') {
            var bytes = Number((target && target.bytes) || 0);
            var total = Number((target && target.total) || 0);
            out.detail = total > 0 ? (formatBytes(bytes) + ' / ' + formatBytes(total)) : formatBytes(bytes);
            var speed = formatSpeed(target && target.speedBps);
            if (speed && state === 'running') out.detail += ' · ' + speed;
        }
        out.files = filesLine(target);
        if (out.files) {
            out.detail = out.detail ? (out.detail + ' · ' + out.files) : out.files;
        }
        if (target && target.note) out.detail = target.note;
        if (target && target.error) out.detail = target.error;
        return out;
    }

    /**
     * filesLine — «файлов N/M» для image-bundle и split GGUF (R868).
     *
     * Числа приходят из probe источника (totalFiles) и сверки после импорта
     * (filesCopied). Показываем ТОЛЬКО когда известно ожидаемое число: «файлов
     * 3/0» было бы хуже, чем ничего. У одиночного .gguf totalFiles=0 — строки нет.
     */
    function filesLine(target) {
        var total = Number((target && target.totalFiles) || 0);
        if (!isFinite(total) || total <= 0) return '';
        var got = Number((target && target.filesCopied) || 0);
        if (!isFinite(got) || got < 0) got = 0;
        var state = String((target && target.state) || '');
        if (state !== 'done' && state !== 'failed') {
            // Ещё идёт: показываем только ожидание — «сколько уже доехало» до
            // сверки неизвестно, и врать частичным числом нельзя.
            return t('share.files_expected', 'файлов: {total}', { total: total });
        }
        return t('share.files_count', 'файлов: {got} из {total}', { got: got, total: total });
    }

    /** stateLabel — человеческое имя состояния цели. */
    function stateLabel(state) {
        switch (String(state || '')) {
            case 'pending': return t('share.pending', 'в очереди');
            case 'running': return t('share.running', 'копируется');
            case 'done': return t('share.done', 'готово');
            case 'skipped': return t('share.skipped', 'пропущено');
            case 'failed': return t('share.failed', 'ошибка');
            default: return String(state || '');
        }
    }

    /** jobFinished — задание перестало быть активным. */
    function jobFinished(job) {
        var s = String((job && job.state) || '');
        return s === 'done' || s === 'partial' || s === 'failed' || s === 'canceled';
    }

    // ============================================================
    // окружение
    // ============================================================

    function t(key, fallback, vars) {
        if (window.I18N && typeof window.I18N.t === 'function') {
            var v = vars ? window.I18N.t(key, vars) : window.I18N.t(key);
            if (v && v !== key) return v;
        }
        var s = fallback || key;
        if (vars) {
            Object.keys(vars).forEach(function (k) { s = String(s).replace('{' + k + '}', vars[k]); });
        }
        return s;
    }

    function esc(s) {
        if (window.Utils && typeof window.Utils.escapeHtml === 'function') return window.Utils.escapeHtml(String(s));
        return String(s).replace(/[&<>"']/g, function (c) {
            return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
        });
    }

    function apiBase() {
        var cfg = window.WEBUI_CONFIG || {};
        var base = cfg.API_BASE_URL || cfg.API_BASE || '';
        return String(base).replace(/\/+$/, '');
    }

    function apiToken() {
        var cfg = window.WEBUI_CONFIG || {};
        var key = cfg.API_TOKEN || '';
        if (!key) { try { key = localStorage.getItem('apiToken') || ''; } catch (e) { key = ''; } }
        return String(key);
    }

    function request(url, opts) {
        opts = opts || {};
        var init = { method: opts.method || 'GET', headers: { 'Content-Type': 'application/json' } };
        var tok = apiToken();
        if (tok) init.headers['X-API-Token'] = tok;
        if (opts.body !== undefined) init.body = JSON.stringify(opts.body);
        return fetch(url, init).then(function (resp) {
            return resp.text().then(function (text) {
                var parsed = null;
                if (text) { try { parsed = JSON.parse(text); } catch (e) { parsed = null; } }
                if (!resp.ok) {
                    var msg = (parsed && (parsed.error || parsed.message)) || ('HTTP ' + resp.status);
                    var err = new Error(String(msg));
                    err.status = resp.status;
                    err.body = parsed;
                    if (parsed && parsed.hint) err.hint = parsed.hint;
                    throw err;
                }
                return parsed;
            });
        });
    }

    // ============================================================
    // модальное окно
    // ============================================================

    var state = { job: null, timer: null, targets: [], blocked: [], opts: null };

    // R909 follow-up: выбранные цели и «перезаписать» — черновик UIState по
    // источнику (backendId|model). Модалка пересоздаётся, поэтому поля читаются
    // из её корня box, а не из глобального документа.
    var SHARE_DRAFT_PREFIX = 'modelShare.formDraft.';

    function shareDraftKey(opts) {
        opts = opts || {};
        return SHARE_DRAFT_PREFIX + encodeURIComponent(String(opts.backendId || '') + '|' + String(opts.model || ''));
    }

    function shareDraftUI() {
        return (typeof window !== 'undefined' && window.UIState) || null;
    }

    function collectShareDraft(box) {
        var targets = [];
        if (box && typeof box.querySelectorAll === 'function') {
            var nodes = box.querySelectorAll('.share-target-cb');
            for (var i = 0; i < nodes.length; i++) {
                if (nodes[i] && nodes[i].checked) targets.push(String(nodes[i].value));
            }
        }
        var overwrite = false;
        if (box && typeof box.querySelector === 'function') {
            var ow = box.querySelector('#shareOverwrite');
            overwrite = !!(ow && ow.checked);
        }
        return { targets: targets, overwrite: overwrite };
    }

    function saveShareDraft(box, opts) {
        var ui = shareDraftUI();
        if (!ui || typeof ui.setJSON !== 'function' || !opts) return;
        try { ui.setJSON(shareDraftKey(opts), collectShareDraft(box)); } catch (e) { /* UI-state не критичен */ }
    }

    function restoreShareDraft(box, opts) {
        var ui = shareDraftUI();
        if (!ui || typeof ui.getJSON !== 'function' || !box || !opts) return false;
        var draft = null;
        try { draft = ui.getJSON(shareDraftKey(opts), null); } catch (e) { return false; }
        if (!draft || typeof draft !== 'object' || Array.isArray(draft)) return false;
        if (box && typeof box.querySelectorAll === 'function' && Array.isArray(draft.targets)) {
            var nodes = box.querySelectorAll('.share-target-cb');
            for (var i = 0; i < nodes.length; i++) {
                nodes[i].checked = draft.targets.indexOf(String(nodes[i].value)) !== -1;
            }
        }
        if (box && typeof box.querySelector === 'function' && typeof draft.overwrite === 'boolean') {
            var ow = box.querySelector('#shareOverwrite');
            if (ow) ow.checked = draft.overwrite;
        }
        return true;
    }

    function clearShareDraft(opts) {
        var ui = shareDraftUI();
        if (!ui || typeof ui.remove !== 'function' || !opts) return;
        try { ui.remove(shareDraftKey(opts)); } catch (e) { /* ignore */ }
    }

    function byId(id) {
        return (typeof document !== 'undefined' && document.getElementById) ? document.getElementById(id) : null;
    }

    function close() {
        // Закрытие — отмена/завершение: несохранённый выбор целей не должен
        // всплывать при следующем открытии чужой или той же модели.
        clearShareDraft(state.opts);
        if (state.timer) { clearInterval(state.timer); state.timer = null; }
        var modal = byId(MODAL_ID);
        if (modal && modal.parentNode) modal.parentNode.removeChild(modal);
        state.job = null;
        state.opts = null;
    }

    function ensureModal() {
        var existing = byId(MODAL_ID);
        if (existing && existing.parentNode) existing.parentNode.removeChild(existing);
        var modal = document.createElement('div');
        modal.id = MODAL_ID;
        modal.className = 'modal active';
        modal.style.cssText = 'position:fixed;inset:0;z-index:9999;display:flex;align-items:center;justify-content:center;' +
            'background:rgba(0,0,0,0.45);padding:16px;';
        var box = document.createElement('div');
        box.className = 'modal-content';
        box.style.cssText = 'background:var(--bg-card,#fff);color:var(--text,#111);border-radius:10px;' +
            'max-width:640px;width:100%;max-height:85vh;overflow:auto;padding:18px;box-shadow:0 10px 40px rgba(0,0,0,0.35);';
        box.id = MODAL_ID + 'Body';
        modal.appendChild(box);
        modal.addEventListener('click', function (ev) { if (ev.target === modal) close(); });
        // R909 follow-up: bubbling change на корне модалки переживает
        // перерисовки #shareBody; state.opts на этот момент уже выставлен open().
        box.addEventListener('change', function () { saveShareDraft(box, state.opts); });
        document.body.appendChild(modal);
        return box;
    }

    function renderShell(box, opts) {
        box.innerHTML =
            '<div style="display:flex;justify-content:space-between;align-items:center;gap:12px;">' +
                '<h3 style="margin:0;font-size:var(--font-size-md);">' + esc(t('share.title', 'Поделиться моделью')) + '</h3>' +
                '<button class="btn btn-sm btn-secondary" id="shareClose">' + esc(t('common.close', 'Закрыть')) + '</button>' +
            '</div>' +
            '<div style="margin-top:10px;font-size:var(--font-size-sm);color:var(--text-muted,#666);">' +
                esc(t('share.source_hint', 'Источник')) + ': <strong>' + esc(opts.backendId) + '</strong> · ' +
                '<strong>' + esc(opts.model) + '</strong>' +
            '</div>' +
            '<div id="shareBody" style="margin-top:14px;"></div>';
        var closeBtn = byId('shareClose');
        if (closeBtn) closeBtn.addEventListener('click', close);
    }

    /**
     * blockedReasonText — человеческая причина, почему цель не приёмник.
     *
     * Разные причины — разные действия оператора: снять роль, погасить узел
     * раскладки или выбрать другой узел вообще.
     */
    function blockedReasonText(reason) {
        switch (String(reason || '')) {
            case 'donor_role':
                return t('share.blocked_donor_role',
                    'роль donor: донор мастера держит только его память и своих копий моделей не поднимает');
            case 'donor_fact':
                return t('share.blocked_donor_fact',
                    'на узле поднят узел раскладки (rpc-server): он донор по факту и своих копий не держит');
            case 'cannot_host':
                return t('share.blocked_cannot_host',
                    'узел не имеет права держать свои копии моделей');
            default:
                return '';
        }
    }

    function renderTargetPicker(box, candidates, blocked) {
        var body = byId('shareBody');
        if (!body) return;
        var blockedList = blocked || [];
        var blockedHtml = blockedList.map(function (b) {
            return '<div class="share-blocked" style="display:flex;gap:8px;align-items:flex-start;padding:4px 0;' +
                'font-size:var(--font-size-sm);color:var(--text-muted,#666);">' +
                '<span style="flex:0 0 auto;">⛔</span>' +
                '<span><strong>' + esc(b.id) + '</strong> — ' + esc(blockedReasonText(b.reason)) + '</span>' +
            '</div>';
        }).join('');
        if (!candidates.length) {
            // R824: пустой список целей обязан называть причину. Раньше здесь
            // стояло «других бэкендов того же типа нет», и когда соседний узел
            // БЫЛ, но донором, текст врал.
            var emptyText = blockedList.length
                ? t('share.no_available_targets', 'Подходящих приёмников нет — переносить некуда.')
                : t('share.no_targets', 'Других бэкендов того же типа в кластере нет — переносить некуда.');
            body.innerHTML =
                '<div style="font-size:var(--font-size-sm);">' + esc(emptyText) + '</div>' +
                (blockedHtml
                    ? '<div style="font-size:var(--font-size-sm);margin-top:8px;">' +
                        esc(t('share.blocked_hint', 'Приёмниками не могут быть:')) + '</div>' + blockedHtml
                    : '');
            return;
        }
        var rows = candidates.map(function (b) {
            var checked = candidates.length === 1 ? ' checked' : '';
            return '<label style="display:flex;gap:8px;align-items:center;padding:6px 0;font-size:var(--font-size-sm);">' +
                '<input type="checkbox" class="share-target-cb" value="' + esc(b.id) + '"' + checked + '>' +
                '<span><strong>' + esc(b.id) + '</strong>' +
                (b.host ? ' <span style="color:var(--text-muted,#666);">(' + esc(b.host) + ')</span>' : '') +
                '</span></label>';
        }).join('');
        body.innerHTML =
            '<div style="font-size:var(--font-size-sm);margin-bottom:6px;">' + esc(t('share.pick_targets', 'Куда перенести:')) + '</div>' +
            rows +
            (blockedHtml
                ? '<div style="margin-top:10px;font-size:var(--font-size-sm);">' +
                    esc(t('share.blocked_hint', 'Приёмниками не могут быть:')) + '</div>' + blockedHtml
                : '') +
            '<label style="display:flex;gap:8px;align-items:center;margin-top:10px;font-size:var(--font-size-sm);">' +
                '<input type="checkbox" id="shareOverwrite">' +
                '<span>' + esc(t('share.overwrite', 'Перезаписать, если модель уже есть на приёмнике')) + '</span>' +
            '</label>' +
            '<div id="shareError" style="color:var(--danger,#c33);font-size:var(--font-size-sm);margin-top:8px;"></div>' +
            '<div style="display:flex;gap:8px;margin-top:14px;">' +
                '<button class="btn btn-primary" id="shareStart">' + esc(t('share.start', 'Начать перенос')) + '</button>' +
            '</div>';
        // R909 follow-up: вернуть выбранные цели/overwrite до привязки кнопки,
        // чтобы F5 или повторное открытие не сбрасывали решение оператора.
        restoreShareDraft(box, state.opts);
        var start = byId('shareStart');
        if (start) start.addEventListener('click', function () { submit(box); });
    }

    function selectedTargets() {
        var out = [];
        var nodes = document.querySelectorAll ? document.querySelectorAll('.share-target-cb') : [];
        for (var i = 0; i < nodes.length; i++) {
            if (nodes[i].checked) out.push(nodes[i].value);
        }
        return out;
    }

    function renderError(msg) {
        var box = byId('shareError');
        if (box) box.textContent = String(msg || '');
    }

    function submit(box) {
        var opts = state.opts || {};
        var targets = selectedTargets();
        if (!targets.length) {
            renderError(t('share.need_target', 'Выберите хотя бы один бэкенд-приёмник'));
            return;
        }
        var overwrite = !!(byId('shareOverwrite') && byId('shareOverwrite').checked);
        renderError('');
        var body = byId('shareBody');
        if (body) body.innerHTML = '<div style="font-size:var(--font-size-sm);"><i class="fas fa-circle-notch fa-spin"></i> ' +
            esc(t('share.starting', 'Запускаю перенос…')) + '</div>';
        request(apiBase() + '/api/v1/models/share', {
            method: 'POST',
            body: buildShareRequest(opts.backendId, opts.model, targets, overwrite)
        }).then(function (job) {
            state.job = job;
            clearShareDraft(opts);
            renderJob(box, job);
            startPolling(box);
        }).catch(function (err) {
            renderTargetPicker(box, state.targets, state.blocked);
            renderError((err && err.message) || String(err));
        });
    }

    function renderJob(box, job) {
        var body = byId('shareBody');
        if (!body) return;
        var targets = (job && job.targets) || [];
        var rows = targets.map(function (tg) {
            var v = targetView(tg);
            return '<div style="padding:8px 0;border-top:1px solid var(--border,#eee);">' +
                '<div style="display:flex;justify-content:space-between;font-size:var(--font-size-sm);gap:8px;">' +
                    '<span><strong>' + esc(tg.backendId) + '</strong> — ' + esc(v.label) + '</span>' +
                    '<span style="color:var(--text-muted,#666);">' + esc(v.detail || '') + '</span>' +
                '</div>' +
                '<div style="height:6px;background:var(--bg-secondary,#eee);border-radius:3px;margin-top:6px;overflow:hidden;">' +
                    '<div style="height:100%;width:' + v.percent.toFixed(1) + '%;background:var(--accent,#3a7);"></div>' +
                '</div>' +
            '</div>';
        }).join('');
        var finished = jobFinished(job);
        var head = '<div style="font-size:var(--font-size-sm);">' +
            esc(t('share.job_state', 'Состояние задания')) + ': <strong>' + esc(stateLabel(job.state)) + '</strong>' +
            (job.error ? '<div style="color:var(--danger,#c33);margin-top:6px;">' + esc(job.error) + '</div>' : '') +
            '</div>';
        var footer = finished
            ? '<div style="margin-top:12px;font-size:var(--font-size-sm);color:var(--text-muted,#666);">' +
                esc(t('share.finished_hint', 'Готово. Обновите страницу бэкендов, чтобы увидеть модель на приёмнике.')) +
              '</div>'
            : '<div style="margin-top:12px;"><button class="btn btn-sm btn-secondary" id="shareCancel">' +
                esc(t('common.cancel', 'Отменить')) + '</button></div>';
        body.innerHTML = head + rows + footer;
        var cancel = byId('shareCancel');
        if (cancel) cancel.addEventListener('click', cancelJob);
    }

    function cancelJob() {
        var job = state.job;
        if (!job || !job.id) return;
        request(apiBase() + '/api/v1/models/share/' + encodeURIComponent(job.id) + '/cancel', { method: 'POST' })
            .then(function (updated) { state.job = updated; renderJob(byId(MODAL_ID + 'Body'), updated); })
            .catch(function () { /* отмена — best effort */ });
    }

    function startPolling(box) {
        if (state.timer) clearInterval(state.timer);
        state.timer = setInterval(function () {
            var job = state.job;
            if (!job || !job.id) return;
            request(apiBase() + '/api/v1/models/share/' + encodeURIComponent(job.id))
                .then(function (updated) {
                    state.job = updated;
                    renderJob(box, updated);
                    if (jobFinished(updated)) {
                        clearInterval(state.timer);
                        state.timer = null;
                        // Список бэкендов/моделей изменился на приёмнике —
                        // подтягиваем данные, если страница это умеет.
                        try { if (window.App && window.App.fetchClusterState) window.App.fetchClusterState(); } catch (e) {}
                    }
                })
                .catch(function () { /* сеть моргнула — следующий тик догонит */ });
        }, POLL_MS);
    }

    /**
     * open — открыть окно переноса для конкретной модели.
     * @param {{backendId:string, model:string, kind?:string}} opts
     */
    function open(opts) {
        opts = opts || {};
        if (!opts.backendId || !opts.model) return Promise.resolve(false);
        state.opts = opts;
        var box = ensureModal();
        renderShell(box, opts);
        var body = byId('shareBody');
        if (body) body.innerHTML = '<div style="font-size:var(--font-size-sm);"><i class="fas fa-circle-notch fa-spin"></i> ' +
            esc(t('share.loading_backends', 'Смотрю бэкенды кластера…')) + '</div>';
        return request(apiBase() + '/api/v1/backends')
            .then(function (data) {
                var all = (data && data.backends) || [];
                var source = null;
                for (var i = 0; i < all.length; i++) { if (all[i] && all[i].id === opts.backendId) { source = all[i]; break; } }
                var kind = opts.kind || kindOf(source);
                var split = splitTargets(all, opts.backendId, kind);
                state.targets = split.candidates;
                state.blocked = split.blocked;
                renderTargetPicker(box, state.targets, state.blocked);
                return true;
            })
            .catch(function (err) {
                var b = byId('shareBody');
                if (b) b.innerHTML = '<div style="font-size:var(--font-size-sm);color:var(--danger,#c33);">' +
                    esc((err && err.message) || String(err)) + '</div>';
                return false;
            });
    }

    window.ModelShare = {
        open: open,
        close: close,
        _draft: {
            keyFor: shareDraftKey,
            collect: collectShareDraft,
            save: saveShareDraft,
            restore: restoreShareDraft,
            clear: clearShareDraft
        },
        pure: {
            kindOf: kindOf,
            candidateBackends: candidateBackends,
            splitTargets: splitTargets,
            targetBlock: targetBlock,
            blockedReasonText: blockedReasonText,
            buildShareRequest: buildShareRequest,
            formatBytes: formatBytes,
            formatSpeed: formatSpeed,
            targetView: targetView,
            stateLabel: stateLabel,
            jobFinished: jobFinished
        }
    };
})();
