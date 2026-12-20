// diagnostics.js — R476 (2026-11-07): страница «Диагностика» в WebUI.
//
// ЗАЧЕМ. Чтобы разобрать живой дефект, оператору нужно было собрать данные из
// пяти мест (версии, окно, профили, флаги, бэкенды) и пересказать их в чат. Это
// занимало время, часть значений терялась, и разбор шёл по догадке. Здесь всё
// это на одной странице: блоки с кнопкой «копировать», значение — по клику,
// плюс кнопка скачивания архива (GET /api/v1/diag/bundle).
//
// МОДУЛЬ НЕ ИМЕЕТ СВОЕГО СОСТОЯНИЯ В ОБЩЕМ App: данные живут в замыкании,
// перерисовка идёт по кнопке «Обновить» и при входе на страницу.
//
// Экспортируется как window.Diagnostics (см. scripts/check_iife_exports.py).
const Diagnostics = (function () {
    'use strict';

    var lastSummary = null;
    var lastError = '';
    var loading = false;

    function t(key, fallback) {
        // I18N.t без ключа возвращает сам ключ — нам нужен осмысленный fallback.
        if (window.I18N && typeof window.I18N.t === 'function') {
            var value = window.I18N.t(key);
            if (value && value !== key) return value;
        }
        return fallback || key;
    }

    function esc(value) {
        if (value === null || value === undefined) return '';
        var s = String(value);
        if (window.Utils && typeof window.Utils.escapeHtml === 'function') {
            return window.Utils.escapeHtml(s);
        }
        return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    function setStatus(text, kind) {
        var el = document.getElementById('diagStatus');
        if (!el) return;
        el.textContent = text || '';
        el.className = 'diag-status' + (kind ? ' diag-status-' + kind : '');
    }

    function val(value) {
        if (value === null || value === undefined) return '';
        if (typeof value === 'object') {
            try { return JSON.stringify(value); } catch (e) { return String(value); }
        }
        return String(value);
    }

    // copyValue — копирование в буфер. navigator.clipboard требует secure
    // context; на http:// стенде он есть (localhost/флаг), но падать не должны —
    // поэтому fallback на старый execCommand и честный статус на экране.
    function copyValue(text, btn) {
        var done = function () {
            setStatus(t('diag.copied', 'скопировано'), 'ok');
            if (btn) {
                var prev = btn.getAttribute('title') || '';
                btn.setAttribute('title', t('diag.copied', 'скопировано'));
                setTimeout(function () { btn.setAttribute('title', prev); }, 1500);
            }
        };
        var fail = function (err) {
            setStatus(t('diag.copy_failed', 'не удалось скопировать') + ': ' + (err && err.message ? err.message : err), 'error');
        };
        if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
            navigator.clipboard.writeText(text).then(done).catch(fail);
            return;
        }
        try {
            var area = document.createElement('textarea');
            area.value = text;
            area.setAttribute('readonly', 'readonly');
            area.style.position = 'fixed';
            area.style.opacity = '0';
            document.body.appendChild(area);
            area.select();
            var ok = document.execCommand && document.execCommand('copy');
            area.remove();
            if (ok) { done(); } else { fail(new Error('execCommand copy')); }
        } catch (e) {
            fail(e);
        }
    }

    // windowCeiling — текст про формулу потолка одинаков для страницы и копии.
    function windowSourceText() {
        return t('diag.window_source',
            'Потолок считается той же формулой, что и в запросах: min(GGUF, contextLengthMax, LB_NCTX_RELOAD_MAX_N_CTX).');
    }

    // renderVersions — блок «Версии и сборка».
    function renderVersions(summary) {
        var version = (summary && summary.version) || {};
        var rows = [];
        function add(label, value) {
            if (value === undefined || value === null || value === '') return;
            rows.push([label, val(value)]);
        }
        add('build_version', version.build_version);
        add('build_commit', version.build_commit);
        add('build_date', version.build_date);
        add('version', version.version || summary.version_text);
        add(t('diag.loaded_at', 'Снято'), summary.generated_at);
        return table(rows);
    }

    // renderWindow — потолок + профили моделей с действующим окном.
    function renderWindow(summary) {
        var rows = [];
        var ceiling = summary && summary.nctx_ceiling;
        if (ceiling && typeof ceiling === 'object') {
            // Балансер отдаёт потолок структурой (число + чем ограничен):
            // показываем число с пометкой источника, причину — отдельной строкой,
            // иначе оператор видит «[object Object]» вместо числа.
            var ceilValue = ceiling.envCeiling || ceiling.ceiling || ceiling.effectiveCeiling;
            if (ceilValue !== undefined) {
                rows.push([t('diag.col_ceiling', 'потолок окна'),
                    val(ceilValue) + (ceiling.limitedBy ? ' (' + val(ceiling.limitedBy) + ')' : '')]);
            }
            if (ceiling.reason) rows.push([t('diag.col_ceiling_reason', 'чем ограничен'), val(ceiling.reason)]);
        } else if (ceiling) {
            rows.push([t('diag.col_ceiling', 'потолок окна'), val(ceiling)]);
        }
        var reload = (summary && summary.nctx_reload) || {};
        var keys = ['auto_reload_n_ctx', 'auto_reload_max_n_ctx', 'preflight_enabled',
            'preflight_async_reload', 'preflight_async_retry_after_sec'];
        for (var i = 0; i < keys.length; i++) {
            if (reload[keys[i]] !== undefined) rows.push([keys[i], val(reload[keys[i]])]);
        }
        var html = table(rows);

        var profiles = (summary && summary.model_profiles) || {};
        var names = Object.keys(profiles).sort();
        if (names.length === 0) {
            return html + '<div class="diag-empty">' + esc(t('diag.empty', 'нет данных')) + '</div>';
        }
        var head = '<tr><th>' + esc(t('diag.col_model', 'Модель')) + '</th><th>' +
            esc(t('diag.col_context', 'contextLength')) + '</th><th>' +
            esc(t('diag.col_context_max', 'contextLengthMax')) + '</th><th>' +
            esc(t('diag.col_parallel', 'parallel')) + '</th><th>' +
            esc(t('diag.col_effective', 'действующее окно')) + '</th></tr>';
        var body = '';
        for (var j = 0; j < names.length; j++) {
            var name = names[j];
            var entry = profiles[name] || {};
            var profile = entry.profile || {};
            var effective = entry.effective || {};
            body += '<tr>' +
                '<td><code>' + esc(name) + '</code></td>' +
                '<td>' + esc(val(profile.contextLength)) + '</td>' +
                '<td>' + esc(val(profile.contextLengthMax)) + '</td>' +
                '<td>' + esc(val(profile.parallel)) + '</td>' +
                '<td>' + esc(val(effective.contextSize || effective.perClient || effective)) + '</td>' +
                '</tr>';
        }
        return html + '<table class="diag-table"><thead>' + head + '</thead><tbody>' + body + '</tbody></table>' +
            '<div class="diag-note">' + esc(windowSourceText()) + '</div>';
    }

    // renderFlags — заданные и незаданные флаги. Разделение важнее самих
    // значений: «unset» значит «действует дефолт кода», а не «пустая строка».
    function renderFlags(summary) {
        var flags = (summary && summary.flags) || {};
        var set = flags.set || {};
        var unset = flags.unset || [];
        var setKeys = Object.keys(set).sort();
        var html = '<h4>' + esc(t('diag.flags_set', 'Заданы')) + '</h4>';
        if (setKeys.length === 0) {
            html += '<div class="diag-empty">' + esc(t('diag.empty', 'нет данных')) + '</div>';
        } else {
            var rows = [];
            for (var i = 0; i < setKeys.length; i++) rows.push([setKeys[i], set[setKeys[i]]]);
            html += table(rows);
        }
        html += '<h4>' + esc(t('diag.flags_unset', 'Не заданы (действует значение по умолчанию из кода)')) + '</h4>';
        if (unset.length === 0) {
            html += '<div class="diag-empty">' + esc(t('diag.empty', 'нет данных')) + '</div>';
        } else {
            html += '<div class="diag-chiplist">';
            for (var j = 0; j < unset.length; j++) {
                html += '<code class="diag-chip">' + esc(unset[j]) + '</code>';
            }
            html += '</div>';
        }
        html += '<div class="diag-note">' + esc(t('diag.flags_note',
            'unset — это не пустая переменная, а её отсутствие: значение придёт из дефолта кода.')) + '</div>';
        return html;
    }

    // renderBackends — бэкенды: статус, слоты, загруженные модели с окном.
    function renderBackends(summary) {
        var cluster = (summary && summary.cluster) || {};
        var backends = cluster.backends || [];
        if (!backends.length) {
            return '<div class="diag-empty">' + esc(t('diag.empty', 'нет данных')) + '</div>';
        }
        var head = '<tr><th>' + esc(t('diag.col_backend', 'Бэкенд')) + '</th><th>' +
            esc(t('diag.col_type', 'Тип')) + '</th><th>' +
            esc(t('diag.col_status', 'Статус')) + '</th><th>' +
            esc(t('diag.col_slots', 'Слоты (занято/всего)')) + '</th><th>' +
            esc(t('diag.col_models', 'Загруженные модели')) + '</th></tr>';
        var body = '';
        for (var i = 0; i < backends.length; i++) {
            var b = backends[i] || {};
            var models = b.models || b.loadedModels || [];
            var modelText = '';
            if (Array.isArray(models)) {
                modelText = models.map(function (m) {
                    if (typeof m === 'string') return m;
                    var name = m.name || m.model || '';
                    var ctx = (m.contextSize || m.context_size || m.nCtx || '');
                    return ctx ? (name + ' (' + ctx + ')') : name;
                }).filter(function (s) { return s; }).join(', ');
            } else {
                modelText = val(models);
            }
            var used = b.activeRequests;
            var total = b.maxConcurrentRequests;
            body += '<tr>' +
                '<td><code>' + esc(b.id || '') + '</code></td>' +
                '<td>' + esc(b.type || b.backendType || '') + '</td>' +
                '<td>' + esc(b.status || '') + '</td>' +
                '<td>' + esc(val(used)) + ' / ' + esc(val(total)) + '</td>' +
                '<td>' + esc(modelText) + '</td>' +
                '</tr>';
        }
        return '<table class="diag-table"><thead>' + head + '</thead><tbody>' + body + '</tbody></table>';
    }

    // renderLastLoadPlan — R982: последний план загрузки R900 (шарды, VRAM/RAM,
    // KV, доноры). Раньше эти числа были только в ротированном логе.
    function renderLastLoadPlan(summary) {
        var lp = summary && summary.last_load_plan;
        if (!lp || typeof lp !== 'object' || !lp.mode) {
            return '<div class="diag-empty">' + esc(t('diag.load_plan_none', 'План загрузки ещё не строился')) + '</div>';
        }
        var rows = [];
        function add(label, value) {
            if (value === undefined || value === null || value === '') return;
            rows.push([label, val(value)]);
        }
        add('at', lp.at);
        add('backend', lp.backend);
        add('model', lp.model);
        add('plan_id', lp.plan_id);
        add('mode', lp.mode);
        add('gpu_layers / n_layers', (lp.gpu_layers === undefined ? 0 : lp.gpu_layers) + ' / ' +
            (lp.n_layers === undefined ? 0 : lp.n_layers));
        add('weights_mb', lp.weights_mb);
        add('size_bytes', lp.size_bytes);
        add('split_parts / present', (lp.split_parts === undefined ? 0 : lp.split_parts) + ' / ' +
            (lp.split_parts_present === undefined ? 0 : lp.split_parts_present) +
            (lp.split_complete ? ' (complete)' : ' (incomplete)'));
        add('ctx / parallel', (lp.ctx === undefined ? 0 : lp.ctx) + ' / ' +
            (lp.parallel === undefined ? 0 : lp.parallel));
        add('kv_exact_mb', lp.kv_exact_mb);
        add('kv_margin_mb', lp.kv_margin_mb);
        add('ram_reserve_mb', lp.ram_reserve_mb);
        add('gpu_weights_mb', lp.gpu_weights_mb);
        add('cpu_weights_mb', lp.cpu_weights_mb);
        add('reclaim_vram_mb', lp.reclaim_vram_mb);
        add('free_vram_mb', lp.free_vram_mb);
        add('free_ram_mb', lp.free_ram_mb);
        add('local_ram_mb', lp.local_ram_mb);
        add('remote_ram_mb', lp.remote_ram_mb);
        add('rpc_ready / donors', (lp.rpc_ready ? 'true' : 'false') + ' / ' +
            (lp.donors === undefined ? 0 : lp.donors));
        add('capacity_source', lp.capacity_source);
        add('capacity_fresh', lp.capacity_fresh ? 'true' : 'false');
        add('reason', lp.reason);
        var html = table(rows);
        var history = summary && summary.load_plan_history;
        if (Array.isArray(history) && history.length > 1) {
            html += '<h5>' + esc(t('diag.load_plan_history', 'История планов загрузки')) + '</h5>';
            html += '<table class="diag-table"><thead><tr><th>at</th><th>backend</th><th>model</th>' +
                '<th>mode</th><th>gpu/n</th><th>kv_margin_mb</th><th>ram_reserve_mb</th><th>reason</th>' +
                '</tr></thead><tbody>';
            for (var hi = 0; hi < history.length; hi++) {
                var h = history[hi] || {};
                html += '<tr>' +
                    '<td>' + esc(val(h.at)) + '</td>' +
                    '<td>' + esc(val(h.backend)) + '</td>' +
                    '<td>' + esc(val(h.model)) + '</td>' +
                    '<td>' + esc(val(h.mode)) + '</td>' +
                    '<td>' + esc(val(h.gpu_layers)) + ' / ' + esc(val(h.n_layers)) + '</td>' +
                    '<td>' + esc(val(h.kv_margin_mb)) + '</td>' +
                    '<td>' + esc(val(h.ram_reserve_mb)) + '</td>' +
                    '<td>' + esc(val(h.reason)) + '</td>' +
                    '</tr>';
            }
            html += '</tbody></table>';
        }
        return html;
    }

    // renderBackendFlags — R786: флаги БЭКЕНДОВ (аналог «флагов стенда», но по
    // каждому воркеру). Данные приходят из /api/v1/diag/summary → backend_flags:
    // воркер отдаёт свой энвайронмент целиком (секреты вырезаны), действующий
    // конфиг и фактические параметры загруженных моделей. Именно по этой
    // секции проверяется «не перебивает ли один флаг другой».
    function renderBackendFlags(summary) {
        var all = (summary && summary.backend_flags) || {};
        var ids = Object.keys(all).sort();
        if (ids.length === 0) {
            return '<div class="diag-empty">' + esc(t('diag.empty', 'нет данных')) + '</div>';
        }
        var html = '';
        for (var i = 0; i < ids.length; i++) {
            var id = ids[i];
            var f = all[id] || {};
            var version = (f.version && (f.version.image_tag || f.version.version)) || '';
            html += '<h4><code>' + esc(id) + '</code>' +
                (version ? ' · <code>' + esc(version) + '</code>' : '') + '</h4>';
            if (f.error) {
                html += '<div class="diag-note">' + esc(t('diag.backend_flags_error',
                    'флаги не получены') + ': ' + f.error) + '</div>';
                continue;
            }
            var env = f.env || {};
            var envKeys = Object.keys(env).sort();
            html += '<div class="diag-note">' + esc(t('diag.backend_flags_hint',
                'Переменные окружения воркера (секреты вырезаны) и действующий конфиг.')) + '</div>';
            html += '<h5>' + esc(t('diag.backend_flags_env', 'Окружение')) + ' · ' + envKeys.length + '</h5>';
            var envRows = [];
            for (var j = 0; j < envKeys.length; j++) {
                envRows.push([envKeys[j], val(env[envKeys[j]])]);
            }
            html += table(envRows);
            var eff = f.effective || {};
            var effRows = flattenPairs(eff);
            if (effRows.length) {
                html += '<h5>' + esc(t('diag.backend_flags_effective', 'Действующий конфиг')) + '</h5>';
                html += table(effRows);
            }
            var models = f.models || [];
            if (Array.isArray(models) && models.length) {
                html += '<h5>' + esc(t('diag.backend_flags_models', 'Модели (фактические параметры)')) + '</h5>';
                html += '<table class="diag-table"><thead><tr><th>model</th><th>n_ctx</th><th>KV</th>' +
                    '<th>mmap</th><th>gpu_layers</th><th>parallel</th><th>reasoning</th></tr></thead><tbody>';
                for (var k = 0; k < models.length; k++) {
                    var m = models[k] || {};
                    html += '<tr><td><code>' + esc(val(m.name)) + '</code></td>' +
                        '<td>' + esc(val(m.context_size)) + '</td>' +
                        '<td>' + esc(val(m.kv_cache_type)) + '</td>' +
                        '<td>' + esc(val(m.use_mmap)) + '</td>' +
                        '<td>' + esc(val(m.gpu_layers)) + '</td>' +
                        '<td>' + esc(val(m.parallel)) + '</td>' +
                        '<td>' + esc(val(m.reasoning_enabled)) + '</td></tr>';
                }
                html += '</tbody></table>';
            }
        }
        return html;
    }

    // renderTruncations — R790: обрезанные ответы.
    //
    // ЗАЧЕМ НА СТРАНИЦЕ. Клиент получает обычный done-кадр и не отличает «модель
    // так ответила» от «генерация упёрлась в n_predict/окно контекста». В архиве
    // 2026-11-27 такие ходы были (done_reason=length), но по сводке их не видно,
    // а жалоба владельца звучала ровно так: «не хватило контекста на ответ, а
    // балансер не отписал». Теперь частота и последние случаи видны здесь.
    function renderTruncations(summary) {
        var tr = (summary && summary.truncations) || {};
        var total = Number(tr.total || 0);
        if (!total) {
            return '<div class="diag-empty">' + esc(t('diag.truncations_none', 'Обрезаний не зафиксировано')) + '</div>';
        }
        var html = '<div class="diag-note">' + esc(t('diag.truncations_hint',
            'Ответ завершился по length: генерация упёрлась в n_predict или окно контекста; клиенту ушёл обычный done-кадр.')) + '</div>';
        html += '<h5>' + esc(t('diag.truncations_total', 'Всего')) + ' · ' + total + '</h5>';
        var byModel = tr.by_model || {};
        var modelRows = [];
        Object.keys(byModel).sort().forEach(function (m) { modelRows.push([m, val(byModel[m])]); });
        html += table(modelRows);
        var events = tr.events || [];
        if (events.length) {
            var rows = '';
            for (var i = events.length - 1; i >= 0; i--) {
                var e = events[i] || {};
                rows += '<tr><td>' + esc(val(e.time)) + '</td>' +
                    '<td><code>' + esc(val(e.model)) + '</code></td>' +
                    '<td>' + esc(val(e.backend_id)) + '</td>' +
                    '<td>' + esc(val(e.done_reason)) + '</td>' +
                    '<td>' + esc(val(e.prompt_tokens)) + '</td>' +
                    '<td>' + esc(val(e.eval_tokens)) + '</td>' +
                    '<td>' + esc(val(e.hint)) + '</td></tr>';
            }
            html += '<h5>' + esc(t('diag.truncations_events', 'Последние события')) + '</h5>' +
                '<table class="diag-table"><thead><tr>' +
                '<th>' + esc(t('diag.col_time', 'Время')) + '</th>' +
                '<th>' + esc(t('diag.col_model', 'Модель')) + '</th>' +
                '<th>' + esc(t('diag.col_backend', 'Бэкенд')) + '</th>' +
                '<th>' + esc(t('diag.col_reason', 'Причина')) + '</th>' +
                '<th>' + esc(t('diag.col_prompt', 'prompt')) + '</th>' +
                '<th>' + esc(t('diag.col_eval', 'eval')) + '</th>' +
                '<th>' + esc(t('diag.col_hint', 'Что делать')) + '</th>' +
                '</tr></thead><tbody>' + rows + '</tbody></table>';
        }
        return html;
    }

    // renderRepeats — R792: повторы ходов, то есть «зацикливание» снаружи.
    //
    // ЗАЧЕМ НА СТРАНИЦЕ. Это второй по частоте вопрос владельца: «модель отвечает
    // тем же самым по кругу». Факт повтора R758 уже видит, но писал только в лог;
    // здесь видно, СКОЛЬКО раз повторялся ход и сколько лишних генераций это дало.
    // Пустая секция — тоже ответ: значит, похожие ответы были РАЗНЫМИ ходами.
    function renderRepeats(summary) {
        var rp = (summary && summary.repeats) || {};
        var repeated = Number(rp.repeated_turns || 0);
        var extra = Number(rp.extra_requests || 0);
        if (!repeated) {
            return '<div class="diag-empty">' + esc(t('diag.repeats_none', 'Повторов не зафиксировано')) + '</div>' +
                '<div class="diag-note">' + esc(rp.note || t('diag.repeats_hint',
                    'Повтор = тот же ход (сессия+модель+путь+тело) в окне наблюдения.')) + '</div>';
        }
        var html = '<div class="diag-note">' + esc(rp.note || t('diag.repeats_hint',
            'Повтор = тот же ход; extra_requests — лишние генерации из-за повторов.')) + '</div>';
        html += '<h5>' + esc(t('diag.repeats_total', 'Повторяющихся ходов')) + ' · ' + repeated +
            ' · ' + esc(t('diag.repeats_extra', 'лишних генераций')) + ' · ' + extra + '</h5>';
        var top = rp.top || [];
        if (top.length) {
            var rows = '';
            for (var i = 0; i < top.length; i++) {
                var e = top[i] || {};
                rows += '<tr><td><code>' + esc(val(e.count)) + '</code></td>' +
                    '<td><code>' + esc(val(e.model)) + '</code></td>' +
                    '<td><code>' + esc(val(e.path)) + '</code></td>' +
                    '<td>' + esc(val(e.backend_id)) + '</td>' +
                    '<td>' + esc(val(e.elapsed_sec)) + '</td></tr>';
            }
            html += '<table class="diag-table"><thead><tr>' +
                '<th>' + esc(t('diag.col_count', 'повторов')) + '</th>' +
                '<th>' + esc(t('diag.col_model', 'Модель')) + '</th>' +
                '<th>' + esc(t('diag.col_path', 'Путь')) + '</th>' +
                '<th>' + esc(t('diag.col_backend', 'Бэкенд')) + '</th>' +
                '<th>' + esc(t('diag.col_elapsed', 'интервал, с')) + '</th>' +
                '</tr></thead><tbody>' + rows + '</tbody></table>';
        }
        return html;
    }

    // flattenPairs — простые пары key/value из вложенного объекта (один уровень).
    function flattenPairs(obj) {
        var rows = [];
        if (!obj || typeof obj !== 'object') return rows;
        var keys = Object.keys(obj).sort();
        for (var i = 0; i < keys.length; i++) {
            var v = obj[keys[i]];
            if (v === null || v === undefined) v = '';
            else if (typeof v === 'object') v = JSON.stringify(v);
            rows.push([keys[i], String(v)]);
        }
        return rows;
    }

    // renderFailures — R477: последние сбои по стадиям.
    //
    // ЗАЧЕМ НА СТРАНИЦЕ. Раньше на вопрос «какой компонент дал сбой» отвечал
    // только лог: ответ 200 без тела, 503 из очереди и обрыв стрима выглядели
    // одинаково. Здесь видно стадию (select_backend / admission / preflight /
    // upstream / stream / client_write), id хода и бэкенд.
    function renderFailures(summary) {
        var list = (summary && summary.recent_failures) || [];
        if (!list.length) {
            return '<div class="diag-empty">' + esc(t('diag.failures_none', 'Сбоев не зафиксировано')) + '</div>';
        }
        var head = '<tr><th>' + esc(t('diag.col_time', 'Время')) + '</th><th>' +
            esc(t('diag.col_stage', 'Стадия')) + '</th><th>' +
            esc(t('diag.col_status', 'Статус')) + '</th><th>' +
            esc(t('diag.col_request_id', 'request_id')) + '</th><th>' +
            esc(t('diag.col_backend', 'Бэкенд')) + '</th><th>' +
            esc(t('diag.col_reason', 'Причина')) + '</th></tr>';
        var body = '';
        for (var i = list.length - 1; i >= 0 && i >= list.length - 30; i--) {
            var f = list[i] || {};
            body += '<tr>' +
                '<td><code class="diag-value" data-diag-value="' + esc(val(f.time)) + '">' + esc(val(f.time)) + '</code></td>' +
                '<td><code>' + esc(val(f.stage)) + '</code></td>' +
                '<td>' + esc(val(f.status)) + '</td>' +
                '<td><code class="diag-value" data-diag-value="' + esc(val(f.request_id)) + '">' + esc(val(f.request_id)) + '</code></td>' +
                '<td>' + esc(val(f.backend)) + '</td>' +
                '<td>' + esc(val(f.reason)) + '</td>' +
                '</tr>';
        }
        return '<table class="diag-table"><thead>' + head + '</thead><tbody>' + body + '</tbody></table>';
    }    // table — пары ключ/значение; значение кликабельно (копируется одно поле).
    function table(rows) {
        if (!rows || rows.length === 0) {
            return '<div class="diag-empty">' + esc(t('diag.empty', 'нет данных')) + '</div>';
        }
        var html = '<table class="diag-table diag-table-kv"><tbody>';
        for (var i = 0; i < rows.length; i++) {
            var key = rows[i][0];
            var value = rows[i][1];
            html += '<tr><th>' + esc(key) + '</th>' +
                '<td><code class="diag-value" data-diag-value="' + esc(value) + '" title="' +
                esc(t('diag.copy_section', 'Копировать блок')) + '">' + esc(value) + '</code></td></tr>';
        }
        return html + '</tbody></table>';
    }

    // sectionText — плоский текст блока для «копировать блок».
    function sectionText(name, summary) {
        if (!summary) return '';
        if (name === 'versions') {
            return t('diag.section_versions', 'Версии и сборка') + '\n' + JSON.stringify({
                version: summary.version, version_text: summary.version_text, generated_at: summary.generated_at
            }, null, 2);
        }
        if (name === 'window') {
            return t('diag.section_window', 'Окно контекста и профили моделей') + '\n' + JSON.stringify({
                nctx_ceiling: summary.nctx_ceiling, nctx_reload: summary.nctx_reload,
                model_profiles: summary.model_profiles
            }, null, 2);
        }
        if (name === 'flags') {
            return t('diag.section_flags', 'Флаги стенда') + '\n' + JSON.stringify(summary.flags, null, 2);
        }
        if (name === 'backends') {
            return t('diag.section_backends', 'Бэкенды') + '\n' + JSON.stringify({
                cluster: summary.cluster, queue_stats: summary.queue_stats
            }, null, 2);
        }
        if (name === 'load_plan') {
            return t('diag.section_load_plan', 'Последний план загрузки') + '\n' +
                JSON.stringify({
                    last_load_plan: summary.last_load_plan || {},
                    load_plan_history: summary.load_plan_history || []
                }, null, 2);
        }
        if (name === 'backend_flags') {
            return t('diag.section_backend_flags', 'Флаги бэкендов') + '\n' +
                JSON.stringify(summary.backend_flags || {}, null, 2);
        }
        if (name === 'truncations') {
            return t('diag.section_truncations', 'Обрезанные ответы') + '\n' +
                JSON.stringify(summary.truncations || {}, null, 2);
        }
        if (name === 'repeats') {
            return t('diag.section_repeats', 'Повторы ходов') + '\n' +
                JSON.stringify(summary.repeats || {}, null, 2);
        }
        if (name === 'failures') {
            return t('diag.section_failures', 'Последние сбои') + '\n' + JSON.stringify(summary.recent_failures || [], null, 2);
        }
        return JSON.stringify(summary, null, 2);
    }

    function render() {
        if (lastError) {
            setStatus(t('diag.error', 'Не удалось получить диагностику') + ': ' + lastError, 'error');
        }
        var versions = document.getElementById('diagVersions');
        if (versions) versions.innerHTML = renderVersions(lastSummary);
        var windowEl = document.getElementById('diagWindow');
        if (windowEl) windowEl.innerHTML = renderWindow(lastSummary);
        var flags = document.getElementById('diagFlags');
        if (flags) flags.innerHTML = renderFlags(lastSummary);
        var backends = document.getElementById('diagBackends');
        if (backends) backends.innerHTML = renderBackends(lastSummary);
        // R786/R790: без этих двух строк карточки «Флаги бэкендов» и «Обрезанные
        // ответы» остаются ПУСТЫМИ: рендереры объявлены, а render() их не зовёт.
        // Живой дефект этой же правки: функция была, а страница показывала ничего.
        var lastLoadPlan = document.getElementById('diagLastLoadPlan');
        if (lastLoadPlan) lastLoadPlan.innerHTML = renderLastLoadPlan(lastSummary);
        var backendFlags = document.getElementById('diagBackendFlags');
        if (backendFlags) backendFlags.innerHTML = renderBackendFlags(lastSummary);
        var truncations = document.getElementById('diagTruncations');
        if (truncations) truncations.innerHTML = renderTruncations(lastSummary);
        var repeats = document.getElementById('diagRepeats');
        if (repeats) repeats.innerHTML = renderRepeats(lastSummary);
        var failures = document.getElementById('diagFailures');
        if (failures) failures.innerHTML = renderFailures(lastSummary);
        var stamp = document.getElementById('diagLoadedAt');
        if (stamp) {
            stamp.textContent = lastSummary && lastSummary.generated_at
                ? t('diag.loaded_at', 'Снято') + ': ' + lastSummary.generated_at : '';
        }
        updateScrollFab();
    }

    async function load() {
        if (loading) return;
        loading = true;
        lastError = '';
        setStatus(t('diag.loading', 'Загружаю данные…'));
        try {
            if (!window.Api || typeof window.Api.diagSummary !== 'function') {
                throw new Error('Api.diagSummary недоступен');
            }
            lastSummary = await window.Api.diagSummary();
            render();
            setStatus('');
        } catch (e) {
            lastError = (e && e.message) ? e.message : String(e);
            render();
        } finally {
            loading = false;
        }
    }

    async function downloadBundle(btn) {
        if (!window.Api || typeof window.Api.downloadDiagBundle !== 'function') {
            setStatus('Api.downloadDiagBundle недоступен', 'error');
            return;
        }
        if (btn) btn.disabled = true;
        setStatus(t('diag.downloading', 'Собираю архив…'));
        try {
            var res = await window.Api.downloadDiagBundle();
            setStatus(t('diag.downloaded', 'архив скачан') + ': ' + val(res.filename) + ' (' + val(res.bytes) + ' B)', 'ok');
        } catch (e) {
            setStatus(t('diag.error', 'Не удалось получить диагностику') + ': ' + ((e && e.message) || e), 'error');
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    // R900: сворачиваемые блоки диагностики. Состояние — в localStorage, чтобы
    // оператор не заново схлопывал длинную страницу после каждого обновления.
    function collapseKey(id) { return 'diag.collapsed.' + id; }

    function readCollapsed(id) {
        var key = collapseKey(id);
        try {
            if (window.UIState && typeof window.UIState.getString === 'function') {
                var current = window.UIState.getString(key, null);
                if (current === '1' || current === '0') return current === '1';
            }
        } catch (e) { /* fallback на localStorage ниже */ }
        try {
            var legacy = window.localStorage && window.localStorage.getItem(key);
            if (legacy === '1' || legacy === '0') {
                try {
                    if (window.UIState && typeof window.UIState.setString === 'function') {
                        window.UIState.setString(key, legacy);
                    }
                    if (window.localStorage) window.localStorage.removeItem(key);
                } catch (e) { /* ignore */ }
                return legacy === '1';
            }
        } catch (e) { /* ignore */ }
        return false;
    }

    function writeCollapsed(id, collapsed) {
        var key = collapseKey(id);
        try {
            if (window.UIState && typeof window.UIState.setString === 'function') {
                window.UIState.setString(key, collapsed ? '1' : '0');
                try {
                    if (window.localStorage) window.localStorage.removeItem(key);
                } catch (e) { /* ignore */ }
                return;
            }
        } catch (e) { /* fallback на localStorage */ }
        try {
            if (window.localStorage) {
                window.localStorage.setItem(key, collapsed ? '1' : '0');
            }
        } catch (e) { /* приватный режим/запрет storage — просто не запоминаем */ }
    }

    function setDiagCollapsed(card, collapsed, persist) {
        if (!card) return;
        var body = card.querySelector('.diag-body[id]');
        var btn = card.querySelector('.diag-collapse-toggle');
        if (!body || !btn) return;
        body.hidden = !!collapsed;
        btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
        btn.setAttribute('title', collapsed
            ? t('diag.expand', 'Развернуть блок')
            : t('diag.collapse', 'Свернуть блок'));
        btn.setAttribute('aria-label', btn.getAttribute('title'));
        card.classList.toggle('diag-collapsed', !!collapsed);
        var icon = btn.querySelector('i');
        if (icon) icon.className = collapsed ? 'fas fa-chevron-right' : 'fas fa-chevron-down';
        if (persist) writeCollapsed(body.id, !!collapsed);
    }

    function setupCollapsible() {
        var page = document.getElementById('diagnostics-page');
        if (!page) return;
        var cards = page.querySelectorAll('.card');
        for (var i = 0; i < cards.length; i++) {
            var card = cards[i];
            if (card.classList.contains('diag-intro')) continue;
            var body = card.querySelector('.diag-body[id]');
            if (!body) continue;
            card.classList.add('diag-collapsible');
            if (card.dataset.diagCollapseBound) continue;
            card.dataset.diagCollapseBound = '1';
            var header = card.querySelector('.card-header');
            if (!header) continue;
            var btn = document.createElement('button');
            btn.type = 'button';
            btn.className = 'diag-collapse-toggle';
            btn.setAttribute('aria-controls', body.id);
            btn.setAttribute('aria-expanded', 'true');
            btn.title = t('diag.collapse', 'Свернуть блок');
            btn.setAttribute('aria-label', btn.title);
            btn.innerHTML = '<i class="fas fa-chevron-down"></i>';
            header.insertBefore(btn, header.firstChild);
            (function (cardRef) {
                btn.addEventListener('click', function () {
                    setDiagCollapsed(cardRef, !cardRef.classList.contains('diag-collapsed'), true);
                    updateScrollFab();
                });
            })(card);
            setDiagCollapsed(card, readCollapsed(body.id), false);
        }
    }

    var fabRaf = 0;
    var fabScrollBound = false;

    function ensureScrollFab() {
        var page = document.getElementById('diagnostics-page');
        if (!page) return null;
        var fab = document.getElementById('diagScrollFab');
        if (!fab) {
            fab = document.createElement('button');
            fab.id = 'diagScrollFab';
            fab.type = 'button';
            fab.className = 'diag-scroll-fab';
            fab.innerHTML = '<i class="fas fa-arrow-down"></i><span></span>';
            page.appendChild(fab);
            fab.addEventListener('click', function () {
                var top = (fab.getAttribute('data-direction') === 'up');
                var reduce = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
                window.scrollTo({ top: top ? 0 : document.documentElement.scrollHeight, behavior: reduce ? 'auto' : 'smooth' });
                if (top) fab.setAttribute('data-direction', 'down');
                updateScrollFab();
            });
        }
        if (!fabScrollBound) {
            fabScrollBound = true;
            // R903: в headless/node-окружении тесты подменяют window объектом без
            // addEventListener; в браузере ветка выполняется как раньше.
            if (typeof window.addEventListener === 'function') {
                window.addEventListener('scroll', function () {
                    if (fabRaf) return;
                    fabRaf = (window.requestAnimationFrame || function (fn) { return setTimeout(fn, 50); })(function () {
                        fabRaf = 0;
                        updateScrollFab();
                    });
                }, { passive: true });
                window.addEventListener('resize', updateScrollFab);
            }
            if (window.MutationObserver) {
                try {
                    new MutationObserver(function () { updateScrollFab(); }).observe(page, {
                        attributes: true, attributeFilter: ['class']
                    });
                } catch (e) { /* старый браузер — останутся scroll/resize */ }
            }
        }
        return fab;
    }

    function updateScrollFab() {
        var page = document.getElementById('diagnostics-page');
        var fab = document.getElementById('diagScrollFab');
        if (!page || !fab) return;
        if (!page.classList.contains('active')) {
            fab.classList.remove('is-visible');
            return;
        }
        var doc = document.documentElement;
        var scrollable = doc.scrollHeight > window.innerHeight + 40;
        var atBottom = doc.scrollHeight - (window.scrollY + window.innerHeight) <= 80;
        fab.classList.toggle('is-visible', scrollable);
        fab.setAttribute('data-direction', atBottom ? 'up' : 'down');
        var label = atBottom ? t('diag.scroll_up', 'Вверх') : t('diag.scroll_down', 'Вниз');
        var span = fab.querySelector('span');
        if (span) span.textContent = label;
        fab.setAttribute('aria-label', label);
        fab.setAttribute('title', label);
        var icon = fab.querySelector('i');
        if (icon) icon.className = atBottom ? 'fas fa-arrow-up' : 'fas fa-arrow-down';
    }

    // R900: обновление образа воркера из WebUI (opt-in updater).
    var workerUpdateTimer = null;

    function renderWorkerUpdateStatus(st) {
        var hint = document.getElementById('diagWorkerUpdateHint');
        var state = document.getElementById('diagWorkerUpdateState');
        var output = document.getElementById('workerUpdateOutput');
        var btn = document.getElementById('workerUpdateBtn');
        if (!st) return;
        if (hint) {
            if (!st.enabled) {
                hint.textContent = t('diag.worker_update_disabled',
                    'Обновление не включено. Смонтируйте docker.sock и проект по тому же пути.');
            } else if (!st.docker_available) {
                hint.textContent = 'Docker CLI недоступен в контейнере балансера.';
            } else {
                hint.textContent = 'Сервис: ' + (st.service || '') + ' · образ: ' +
                    (st.image_repo || '') + ':' + (st.image_prefix || '');
            }
        }
        var job = st.job;
        if (!job) {
            if (state) state.textContent = '';
            if (output) output.hidden = true;
            if (btn) btn.disabled = false;
            return;
        }
        if (output) {
            output.hidden = !job.output;
            output.textContent = job.output || '';
        }
        var label = job.status === 'done' ? t('diag.worker_update_done', 'Обновление завершено')
            : (job.status === 'failed' ? t('diag.worker_update_failed', 'Обновление не удалось')
                : t('diag.worker_update_running', 'Обновление выполняется…'));
        if (state) state.textContent = label + (job.error ? ': ' + job.error : '');
        if (btn) btn.disabled = job.status === 'running';
        if (job.status === 'running') {
            if (workerUpdateTimer) clearTimeout(workerUpdateTimer);
            workerUpdateTimer = setTimeout(refreshWorkerUpdateStatus, 2000);
        }
    }

    async function refreshWorkerUpdateStatus() {
        if (!window.Api || typeof window.Api.workerUpdateStatus !== 'function') return;
        try {
            var st = await window.Api.workerUpdateStatus();
            renderWorkerUpdateStatus(st);
        } catch (e) {
            var hint = document.getElementById('diagWorkerUpdateHint');
            if (hint) hint.textContent = (e && e.message) ? e.message : String(e);
        }
    }

    async function startWorkerUpdateFromUI() {
        var input = document.getElementById('workerUpdateTag');
        var btn = document.getElementById('workerUpdateBtn');
        var tag = input ? input.value.trim() : '';
        if (!tag) {
            var hint = document.getElementById('diagWorkerUpdateHint');
            if (hint) hint.textContent = t('diag.worker_update_tag', 'тег образа');
            if (input) input.focus();
            return;
        }
        if (btn) btn.disabled = true;
        try {
            await window.Api.startWorkerUpdate(tag);
            renderWorkerUpdateStatus({ enabled: true, docker_available: true, job: {
                status: 'running', tag: tag, output: t('diag.worker_update_started', 'Обновление запущено…')
            }});
        } catch (e) {
            if (btn) btn.disabled = false;
            var hint2 = document.getElementById('diagWorkerUpdateHint');
            if (hint2) hint2.textContent = (e && e.message) ? e.message : String(e);
        }
    }

    function setupWorkerUpdate() {
        var btn = document.getElementById('workerUpdateBtn');
        if (btn && !btn.dataset.bound) {
            btn.dataset.bound = '1';
            btn.addEventListener('click', startWorkerUpdateFromUI);
        }
        refreshWorkerUpdateStatus();
    }

    var mounted = false;

    function mount() {
        // R493 (2026-11-17): кнопки #diagRefresh в разметке больше нет — одна
        // кнопка обновления живёт в шапке приложения, а страница отдаёт своё
        // действие провайдеру. Раньше на этой странице было ДВЕ кнопки
        // «Обновить» (страничная и шапка), причём страничная тянула только
        // /api/v1/diag/summary, а шапка — ещё и кластер.
        //
        // mount вызывает refreshPage('diagnostics'), а его теперь дёргает КАЖДЫЙ
        // тик авто-обновления. Раньше mount звал load() и регистрировал
        // провайдера — без этого флага каждый тик добавлял ещё одного провайдера
        // и делал ещё один запрос /diag/summary (замер: 6 запросов за 12 с при
        // ожидаемых 2–3; счётчик — в verify-webui-refresh-r493.js).
        if (mounted) return;
        mounted = true;
        setupCollapsible();
        ensureScrollFab();
        updateScrollFab();
        setupWorkerUpdate();
        var copyAll = document.getElementById('diagCopyAll');
        if (copyAll && !copyAll.dataset.bound) {
            copyAll.dataset.bound = '1';
            copyAll.addEventListener('click', function () {
                copyValue(JSON.stringify(lastSummary || {}, null, 2), copyAll);
            });
        }
        var download = document.getElementById('diagDownloadBundle');
        if (download && !download.dataset.bound) {
            download.dataset.bound = '1';
            download.addEventListener('click', function () { downloadBundle(download); });
        }
        // Делегирование: копирование блока и одиночного значения.
        var page = document.getElementById('diagnostics-page');
        if (page && !page.dataset.bound) {
            page.dataset.bound = '1';
            page.addEventListener('click', function (ev) {
                var sectionBtn = ev.target.closest ? ev.target.closest('[data-diag-copy]') : null;
                if (sectionBtn) {
                    copyValue(sectionText(sectionBtn.getAttribute('data-diag-copy'), lastSummary), sectionBtn);
                    return;
                }
                var valueEl = ev.target.closest ? ev.target.closest('.diag-value') : null;
                if (valueEl) {
                    copyValue(valueEl.getAttribute('data-diag-value') || '', valueEl);
                }
            });
        }
        load();
    }


    // R493 (2026-11-17): регистрация провайдера — ОДИН раз на модуль, и ОБЯЗАТЕЛЬНО
    // внутри IIFE: снаружи `load` не виден, и провайдер падал с
    // `ReferenceError: load is not defined` при первом же вызове (страница
    // выглядела «без обновления», а статический тест искал только строку и молчал).
    registerProvider();

    return {
        mount: mount,
        load: load,
        downloadBundle: downloadBundle,
        // Для тестов/отладки: отрендерить конкретную сводку без сети.
        _renderWith: function (summary) { lastSummary = summary; lastError = ''; render(); },
        _sectionText: function (name) { return sectionText(name, lastSummary); },
        // Для тестов: зарегистрирован ли провайдер (ровно один на модуль).
        _providerRegistered: function () { return providerRegistered; }
    };

    var providerRegistered = false;
    var retryScheduled = false;

    /**
     * registerProvider — идемпотентная регистрация провайдера страницы.
     *
     * ЗАЧЕМ НЕ В mount(): mount вызывается на каждый показ страницы и на каждый
     * тик авто-обновления — регистрация внутри него плодила дубликаты провайдеров,
     * и каждый дубликат делал свой запрос /diag/summary (замер: 6 запросов за 12 с
     * при ожидаемых 2–3).
     */
    function registerProvider() {
        if (providerRegistered) return false;
        if (!window.DataRefresh || typeof window.DataRefresh.register !== 'function') {
            // Реестр появится позже (динамическая подгрузка модуля) — ждём один раз.
            if (!retryScheduled && typeof document !== 'undefined' && document.addEventListener) {
                retryScheduled = true;
                document.addEventListener('DOMContentLoaded', registerProvider);
            }
            return false;
        }
        providerRegistered = true;
        window.DataRefresh.register('diagnostics', function () { return load(); });
        return true;
    }
})();

if (typeof window !== 'undefined') {
    window.Diagnostics = Diagnostics;
}
