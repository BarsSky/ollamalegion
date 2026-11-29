/**
 * training-page.js — R802 (2026-11-29): страница «Обучение» (тренажёр).
 *
 * ЗАЧЕМ. Обучение запускалось только скриптом из PowerShell: у тренажёра давно
 * есть capabilities (движки, лимиты, датасеты, VRAM-гейт) и jobs с прогрессом,
 * но оператор их не видел — живая жалоба владельца «не видел в webui отображения
 * форм новых модулей».
 *
 * ЧТО ДЕЛАЕТ.
 *   - «Состояние»: версия воркера, движок, база, seq/steps по умолчанию, лимиты
 *     (maxSteps), VRAM-гейт (свободно/требуется, включён ли).
 *   - Форма: имя модели, датасет (из caps.datasets), шаги, seq, lr → POST
 *     /api/v1/train/jobs (202) и сразу опрос прогресса.
 *   - Список заданий: состояние, стадия, прогресс (полоса + %), параметры,
 *     отмена (DELETE), ссылки на артефакты готового прогона.
 *
 * ГЕЙТ. Пункт меню и страница видны только когда балансер отвечает на
 * /api/v1/train/capabilities (то есть TRAINER_URL задан и тренер жив). Проверка
 * повторяется каждые 15 с: контейнер тренера можно поднять/остановить, не
 * перезагружая WebUI.
 *
 * ПОЧЕМУ НЕ ПРЯМО В ТРЕНАЖЁР. У воркера обязательный X-API-Token, в браузере
 * токена нет и быть не должно (R222). Все вызовы идут через админ-поверхность
 * балансера (/api/v1/train/*), которая подставляет серверный токен.
 */
(function () {
    'use strict';

    var PAGE = 'training-page';
    var NAV = '.nav-item[data-page="training"]';
    var CAPS_EVERY_MS = 15000;
    var JOBS_EVERY_MS = 3000;

    var caps = null;
    var capsTimer = null;
    var jobsTimer = null;
    var busy = false;

    function byId(id) { return document.getElementById(id); }
    function nav() { return document.querySelector(NAV); }
    function page() { return byId(PAGE); }
    function onPage() { return (window.location.hash || '').replace(/^#\/?/, '') === 'training'; }

    function headers() {
        if (window.Api && typeof window.Api.getAuthHeaders === 'function') {
            return window.Api.getAuthHeaders();
        }
        return {};
    }

    function fetchJSON(url, opts) {
        var init = Object.assign({ credentials: 'same-origin', headers: headers() }, opts || {});
        return fetch(url, init).then(function (r) {
            return r.text().then(function (body) {
                var data = null;
                try { data = body ? JSON.parse(body) : null; } catch (e) { data = null; }
                if (!r.ok) {
                    var msg = (data && data.error && (data.error.message || data.error)) || ('HTTP ' + r.status);
                    var err = new Error(msg);
                    err.status = r.status;
                    err.code = data && data.error && data.error.code;
                    throw err;
                }
                return data;
            });
        });
    }

    function escapeHTML(s) {
        return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
            return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
        });
    }

    // statusBadgeClass — те же классы, что у страницы «Модели»/«Медиа», чтобы
    // состояния не жили своей палитрой.
    function statusBadgeClass(state) {
        var s = String(state || '').toLowerCase();
        if (s === 'completed' || s === 'ready' || s === 'healthy') return 'badge-success';
        if (s === 'running' || s === 'queued' || s === 'canceling' || s === 'loading') return 'badge-warning';
        if (s === 'failed' || s === 'canceled' || s === 'error') return 'badge-error';
        return 'badge-info';
    }

    function setVisible(visible) {
        var n = nav();
        if (n) n.style.display = visible ? '' : 'none';
        var p = page();
        if (p) p.style.display = visible ? '' : 'none';
        if (!visible) {
            stopJobsTimer();
            // Если оператор стоял на скрытой странице — вернуть его на дашборд,
            // иначе он видит пустоту и решает, что WebUI сломался.
            if (onPage()) window.location.hash = '#dashboard';
        }
    }

    function showError(msg) {
        var box = byId('trainingError');
        if (!box) return;
        if (!msg) { box.style.display = 'none'; box.textContent = ''; return; }
        box.style.display = '';
        box.textContent = msg;
    }

    // --------------------------------------------------------------- caps

    function renderCaps(c) {
        var box = byId('trainingCaps');
        if (!box) return;
        if (!c) { box.textContent = ''; return; }
        var engines = (c.engines || []).map(function (e) {
            return escapeHTML(e.name || '') + (e.status && e.status !== 'ready' ? ' (' + escapeHTML(e.status) + ')' : '');
        }).join(', ');
        var gate = c.vramGate || {};
        var parts = [
            'версия: ' + escapeHTML(c.version || '—'),
            'движок: ' + (engines || '—'),
            'база: <span style="font-family:monospace">' + escapeHTML(c.baseModel || '—') + '</span>',
            'seq по умолчанию: ' + escapeHTML(c.seqLen || '—'),
            'шагов по умолчанию: ' + escapeHTML(c.steps || '—'),
            'каталог датасетов: <span style="font-family:monospace">' + escapeHTML(c.datasetsDir || '—') + '</span>'
        ];
        box.innerHTML = parts.join(' · ');

        var maxSteps = (c.limits && c.limits.maxSteps) || '';
        var maxBox = byId('trainingMaxSteps');
        if (maxBox) maxBox.textContent = maxSteps ? String(maxSteps) : '—';

        var vram = byId('trainingVram');
        if (vram) {
            var free = gate.freeMb == null ? '—' : gate.freeMb + ' МБ';
            var req = gate.requiredMb == null ? '—' : gate.requiredMb + ' МБ';
            vram.innerHTML = 'VRAM-гейт: ' + (gate.enabled ? 'включён' : 'выключен') +
                ' · свободно ' + escapeHTML(free) + ' · требуется ' + escapeHTML(req) +
                ' · резерв ' + escapeHTML(gate.headroomMb == null ? '—' : gate.headroomMb + ' МБ') +
                (gate.strict ? ' · строгий' : '');
        }

        var sel = byId('trainingDataset');
        if (sel) {
            var datasets = c.datasets || [];
            var prev = sel.value;
            sel.innerHTML = datasets.map(function (d) {
                return '<option value="' + escapeHTML(d) + '">' + escapeHTML(d) + '</option>';
            }).join('');
            if (prev && datasets.indexOf(prev) >= 0) sel.value = prev;
            var hint = byId('trainingDatasetHint');
            if (hint) hint.textContent = datasets.length ? '' : 'Датасеты не найдены в каталоге воркера — положите *.jsonl и обновите страницу.';
        }

        var steps = byId('trainingSteps');
        if (steps && !steps.value) steps.value = String(c.steps || 50);
        var seq = byId('trainingSeq');
        if (seq && !seq.value) seq.value = String(c.seqLen || 512);

        var model = byId('trainingModel');
        if (model && !model.value) model.value = 'food-1.5b-v4';
    }

    function refreshCaps() {
        return fetchJSON('/api/v1/train/capabilities').then(function (c) {
            caps = c;
            setVisible(true);
            showError('');
            renderCaps(c);
            return c;
        }).catch(function (err) {
            // Тренажёра нет — страницы нет. Ошибку показываем только если
            // оператор уже на ней (иначе это шум на дашборде).
            caps = null;
            setVisible(false);
            if (onPage()) showError('Тренажёр недоступен: ' + err.message);
            throw err;
        });
    }

    // --------------------------------------------------------------- jobs

    function progressBar(pct) {
        var v = Math.max(0, Math.min(100, Number(pct) || 0));
        return '<div style="background:rgba(255,255,255,.10);border-radius:4px;height:6px;overflow:hidden;margin:2px 0 4px">' +
            '<div style="width:' + v + '%;height:6px;background:var(--success, #2ea043)"></div></div>';
    }

    function paramsLine(p) {
        if (!p) return '';
        var bits = [];
        if (p.dataset) bits.push('датасет ' + p.dataset);
        if (p.steps) bits.push('шагов ' + p.steps);
        if (p.seq) bits.push('seq ' + p.seq);
        if (p.lr) bits.push('lr ' + p.lr);
        if (p.method) bits.push('метод ' + p.method);
        return bits.join(' · ');
    }

    function artifactsHTML(job) {
        var list = job.artifacts || [];
        if (!list.length) return '';
        return ' · ' + list.map(function (a) {
            return '<a href="/api/v1/train/artifacts/' + encodeURIComponent(job.id) + '/' + encodeURIComponent(a.name) + '" target="_blank" rel="noopener">' + escapeHTML(a.name) + '</a>';
        }).join(' ');
    }

    function renderJobs(jobs, stats) {
        var box = byId('trainingJobs');
        if (!box) return;
        // R806: счётчики истории (total/completed/failed/canceled) приходят в том
        // же ответе — отдельного /metrics у воркера нет.
        if (stats) {
            var st = 'Всего: ' + (stats.total || 0) + ' · завершено ' + (stats.completed || 0) +
                ' · с ошибкой ' + (stats.failed || 0) + ' · отменено ' + (stats.canceled || 0) +
                ' · в работе ' + ((stats.queued || 0) + (stats.running || 0));
            var statsBox = byId('trainingStats');
            if (statsBox) statsBox.textContent = st;
        }
        if (!jobs || !jobs.length) {
            box.textContent = 'Заданий пока нет.';
            return;
        }
        box.innerHTML = jobs.map(function (j) {
            var canCancel = j.state === 'queued' || j.state === 'running';
            var cancel = canCancel
                ? ' <button type="button" class="btn btn-small" data-cancel="' + escapeHTML(j.id) + '">Отменить</button>'
                : '';
            var when = j.startedAt || j.createdAt || '';
            return '<div class="training-job" style="border-top:1px solid rgba(255,255,255,.08);padding:0.5rem 0">' +
                '<div><strong>' + escapeHTML(j.model || '') + '</strong> ' +
                '<span class="badge ' + statusBadgeClass(j.state) + '">' + escapeHTML(j.state || '') + '</span> ' +
                '<span class="form-hint">' + escapeHTML(j.id || '') + (j.stage ? ' · стадия: ' + escapeHTML(j.stage) : '') + '</span>' + cancel + '</div>' +
                progressBar(j.progress) +
                '<div class="form-hint">' + (j.progress || 0) + '% · ' + escapeHTML(paramsLine(j.params)) +
                (when ? ' · ' + escapeHTML(String(when).replace('T', ' ').slice(0, 19)) : '') +
                (j.error ? ' · <span style="color:#ffa198">' + escapeHTML(j.error) + '</span>' : '') +
                artifactsHTML(j) + '</div>' +
                '</div>';
        }).join('');

        Array.prototype.forEach.call(box.querySelectorAll('[data-cancel]'), function (btn) {
            btn.addEventListener('click', function () {
                cancelJob(btn.getAttribute('data-cancel'));
            });
        });
    }

    function refreshJobs() {
        return fetchJSON('/api/v1/train/jobs').then(function (data) {
            renderJobs((data && data.jobs) || [], (data && data.stats) || null);
            return data;
        }).catch(function (err) {
            if (onPage()) showError('Не удалось получить задания: ' + err.message);
            throw err;
        });
    }

    function cancelJob(id) {
        if (!id || !window.confirm('Отменить задание ' + id + '?')) return;
        fetchJSON('/api/v1/train/jobs/' + encodeURIComponent(id), { method: 'DELETE' })
            .then(function () { return refreshJobs(); })
            .catch(function (err) { showError('Отмена не удалась: ' + err.message); });
    }

    // -------------------------------------------------------------- timers

    function stopJobsTimer() {
        if (jobsTimer) { clearInterval(jobsTimer); jobsTimer = null; }
    }

    function startJobsTimer() {
        stopJobsTimer();
        refreshJobs().catch(function () { /* ошибку показал refreshJobs */ });
        jobsTimer = setInterval(function () {
            if (!onPage()) { stopJobsTimer(); return; }
            refreshJobs().catch(function () { });
        }, JOBS_EVERY_MS);
    }

    function onHashChange() {
        if (onPage()) {
            refreshCaps().then(startJobsTimer).catch(function () { });
        } else {
            stopJobsTimer();
        }
    }

    // ---------------------------------------------------------------- form

    function submitJob(ev) {
        if (ev) ev.preventDefault();
        if (busy) return;
        var model = (byId('trainingModel') || {}).value || '';
        var dataset = (byId('trainingDataset') || {}).value || '';
        var steps = Number((byId('trainingSteps') || {}).value || 0);
        var seq = Number((byId('trainingSeq') || {}).value || 0);
        var lr = Number((byId('trainingLr') || {}).value || 0);
        if (!model || !dataset) { showError('Нужны имя модели и датасет'); return; }

        var body = { model: model, dataset: dataset, method: 'sft', steps: steps, seq: seq, lr: lr, batch: 1 };
        if (caps && caps.baseModel) body.base = caps.baseModel;
        // R806: продолжение с чекпоинта. Проверку «есть ли адаптер и шаг» делает
        // воркер и отвечает 400 до старта — страница не знает про том прогонов.
        var resume = ((byId('trainingResume') || {}).value || '').trim();
        if (resume) body.resumeFrom = resume;

        busy = true;
        var btn = byId('trainingSubmit');
        var status = byId('trainingFormStatus');
        if (btn) btn.disabled = true;
        if (status) status.textContent = 'Ставлю задание…';
        showError('');

        fetchJSON('/api/v1/train/jobs', {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: JSON.stringify(body)
        }).then(function (job) {
            if (status) status.textContent = 'Задание ' + (job && job.id ? job.id : '') + ' поставлено.';
            return refreshJobs();
        }).catch(function (err) {
            if (status) status.textContent = '';
            showError('Задание не поставлено: ' + err.message);
        }).then(function () {
            busy = false;
            if (btn) btn.disabled = false;
        });
    }

    // ----------------------------------------------------------------- init

    function init() {
        var form = byId('trainingForm');
        if (form) form.addEventListener('submit', submitJob);
        window.addEventListener('hashchange', onHashChange);
        // Первичная проверка: гейт без ожидания перехода по ссылке.
        refreshCaps().then(function () {
            if (onPage()) startJobsTimer();
        }).catch(function () { });
        capsTimer = setInterval(function () {
            refreshCaps().catch(function () { });
        }, CAPS_EVERY_MS);
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }
})();
