/**
 * training-page.js — страница «Обучение» (тренажёр). R802 → R807.
 *
 * ИСТОРИЯ. R802 — страница и прокси вместо скриптов PowerShell. R805 — история
 * заданий переживает перезапуск воркера. R806 — продолжение с чекпоинта и
 * счётчики. R807 — оператору не хватало контекста: на КАКОМ воркере и карте идёт
 * обучение, как читать лог и метрики, что вообще нужно, чтобы обучить модель.
 *
 * ЧТО ДЕЛАЕТ СЕЙЧАС.
 *   - «Где идёт обучение»: личность тренажёра (сервис/версия/образ/коммит/хост),
 *     адрес, к которому подключён балансер, GPU (занято/всего), кто занимает
 *     карту (загруженные модели текстовых воркеров) и предупреждения воркера
 *     (VRAM-гейт откажет, датасетов нет, база не задана).
 *   - Форма задания, включая «Продолжить с задания» — списком из capabilities
 *     (только те задания, у которых реально есть чекпоинт и адаптер).
 *   - Список заданий со счётчиками, отменой и ссылками на артефакты.
 *   - «Ход задания»: кривая loss по progress.jsonl (воркер отдаёт срез) и хвост
 *     train.log — без docker exec. Плюс ETA по фактическому темпу.
 *   - Справка на странице: откуда база, что собирать, что значит параметр,
 *     что делать после прогона.
 *
 * ГЕЙТ. Пункт меню и страница видны, только пока /api/v1/train/capabilities
 * отвечает 200. Проверка раз в 15 с: контейнер можно поднять/остановить без
 * перезагрузки WebUI.
 */
(function () {
    'use strict';

    var PAGE = 'training-page';
    // R945: видимые строки страницы — через i18n с русским fallback.
    function tr(key, fallback, vars) {
        try {
            if (window.I18N && window.I18N.t) {
                var v = window.I18N.t(key, vars);
                if (v && v !== key) return v;
            }
        } catch (e) { /* без i18n — fallback */ }
        var text = String(fallback === undefined || fallback === null ? key : fallback);
        if (vars && typeof vars === 'object') {
            text = text.replace(/\{(\w+)\}/g, function (m, name) {
                return vars[name] !== undefined ? String(vars[name]) : m;
            });
        }
        return text;
    }
    var NAV = '.nav-item[data-page="training"]';
    var CAPS_EVERY_MS = 15000;
    var JOBS_EVERY_MS = 3000;
    var CHART_EVERY_MS = 10000;

    var caps = null;
    var jobs = [];
    var lastHardware = null;
    var selectedJobId = '';
    var busy = false;
    var capsTimer = null;
    var jobsTimer = null;
    var chartTimer = null;
    // R853: выбранный тренажёр из реестра бэкендов типа trainer. Пусто =
    // реестр пуст, запросы идут на TRAINER_URL (прежнее поведение).
    var trainBackends = [];
    var selectedTrainBackendId = '';

    // R909: черновик формы обучения и manifest движка переживают F5.
    var trainingFormDraftR909 = null;

    function byId(id) { return document.getElementById(id); }

    function readTrainingFormDraftR909() {
        try {
            if (window.UIState && typeof window.UIState.getJSON === 'function') {
                var d = window.UIState.getJSON('training.formDraft', null);
                if (d && typeof d === 'object' && !Array.isArray(d)) return d;
            }
        } catch (e) { /* UI-состояние не критично */ }
        return null;
    }

    function saveTrainingFormDraftR909() {
        try {
            if (!window.UIState || typeof window.UIState.setJSON !== 'function') return;
            var ids = ['trainingModel', 'trainingDataset', 'trainingEngine', 'trainingSteps', 'trainingSeq', 'trainingLr', 'trainingResume'];
            var d = {};
            var any = false;
            ids.forEach(function (id) {
                var el = byId(id);
                if (!el) return;
                var v = String(el.value === undefined || el.value === null ? '' : el.value);
                d[id] = v;
                if (v !== '') any = true;
            });
            if (!any) {
                if (typeof window.UIState.remove === 'function') window.UIState.remove('training.formDraft');
                trainingFormDraftR909 = null;
                return;
            }
            window.UIState.setJSON('training.formDraft', d);
            trainingFormDraftR909 = d;
        } catch (e) { /* UI-состояние не критично */ }
    }

    function saveTrainingManifestDraftR909() {
        try {
            var el = byId('trainingEngineManifest');
            if (!el || !window.UIState) return;
            var v = String(el.value || '');
            if (v) {
                if (typeof window.UIState.setString === 'function') window.UIState.setString('training.manifestDraft', v);
            } else if (typeof window.UIState.remove === 'function') {
                window.UIState.remove('training.manifestDraft');
            }
        } catch (e) { /* UI-состояние не критично */ }
    }

    function restoreTrainingUiR909() {
        trainingFormDraftR909 = readTrainingFormDraftR909();
        if (trainingFormDraftR909) {
            ['trainingModel', 'trainingSteps', 'trainingSeq', 'trainingLr'].forEach(function (id) {
                var el = byId(id);
                if (el && typeof trainingFormDraftR909[id] === 'string') el.value = trainingFormDraftR909[id];
            });
        }
        try {
            if (window.UIState && typeof window.UIState.getString === 'function') {
                var manifest = window.UIState.getString('training.manifestDraft', '');
                var box = byId('trainingEngineManifest');
                if (manifest && box) box.value = manifest;
                var lines = window.UIState.getString('training.logLines', '');
                var logSel = byId('trainingLogLines');
                if (lines && logSel) {
                    var ok = false;
                    Array.prototype.forEach.call(logSel.options || [], function (o) { if (o.value === lines) ok = true; });
                    if (ok) logSel.value = lines;
                }
            }
        } catch (e) { /* UI-состояние не критично */ }
    }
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
                    var errObj = data && data.error;
                    var msg = (errObj && (errObj.message || errObj)) || ('HTTP ' + r.status);
                    var hint = errObj && errObj.hint;
                    var err = new Error(hint ? msg + ' — ' + hint : msg);
                    err.status = r.status;
                    err.code = errObj && errObj.code;
                    throw err;
                }
                data = data || {};
                // Адрес воркера, к которому подключён балансер, отдаётся заголовком:
                // в теле capabilities его нет, а оператору он нужен.
                if (!data._trainerURL) {
                    var h = r.headers.get('X-Trainer-URL');
                    if (h) data._trainerURL = h;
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

    // ------------------------------------------------ выбор тренажёра (R853)
    //
    // ДО ЭТОГО страница всегда ходила на ОДИН адрес (TRAINER_URL): на стенде из
    // нескольких тренажёров нельзя было ни увидеть, к какому подключён, ни
    // переключиться, а селектор движка показывал возможности не того воркера.
    // Теперь список берётся из реестра (/api/v1/train/backends), а выбор уходит
    // в ?backend= КАЖДОГО запроса обучения — включая датасеты и артефакты.
    // Пустой реестр = прежний env-адрес: страница работает как раньше.

    /** trainBackendOptions — опции селектора из записей реестра. */
    function trainBackendOptions(backends) {
        return (backends || []).map(function (b) {
            var host = b.host ? String(b.host) + ':' + (b.trainerPort || '') : '';
            var status = String(b.status || '');
            return {
                id: b.id,
                host: host,
                status: status,
                healthy: status.toLowerCase() === 'healthy',
                label: (b.id || '') + (host ? ' (' + host + ')' : '') + ' · ' + (status || '?'),
            };
        });
    }

    /**
     * selectTrainBackend — какой тренажёр выбрать.
     * Приоритет: прежний выбор оператора → выбор сервера (он считает ту же
     * логику, что прокси) → первый здоровый → первый вообще. Пустая строка =
     * реестр пуст (env-адрес).
     */
    function selectTrainBackend(backends, wanted, serverPicked) {
        var opts = trainBackendOptions(backends);
        if (!opts.length) return '';
        for (var i = 0; i < opts.length; i++) {
            if (opts[i].id === wanted) return wanted;
        }
        for (var j = 0; j < opts.length; j++) {
            if (opts[j].id === serverPicked) return serverPicked;
        }
        var healthy = opts.filter(function (o) { return o.healthy; })[0];
        return (healthy || opts[0]).id;
    }

    /** renderTrainBackendSelect — показать/скрыть строку выбора. */
    function renderTrainBackendSelect(backends, source, envUrl) {
        var row = byId('trainingBackendRow');
        var sel = byId('trainingBackendSelect');
        var hint = byId('trainingBackendHint');
        var opts = trainBackendOptions(backends);
        if (row) row.style.display = opts.length ? '' : 'none';
        if (!sel) return;
        if (!opts.length) {
            sel.innerHTML = '';
            if (hint) {
                hint.textContent = source === 'env'
                    ? tr('training.page.backend_env', 'Тренажёр не зарегистрирован как бэкенд: используется адрес {url}.',
                        { url: envUrl || 'TRAINER_URL' })
                    : tr('training.page.backend_unregistered', 'Тренажёр не зарегистрирован как бэкенд.');
            }
            return;
        }
        sel.innerHTML = opts.map(function (o) {
            return '<option value="' + escapeHTML(o.id) + '">' + escapeHTML(o.label) + '</option>';
        }).join('');
        sel.value = selectedTrainBackendId;
        if (sel.value !== selectedTrainBackendId) {
            selectedTrainBackendId = opts[0].id;
            sel.value = selectedTrainBackendId;
        }
        if (hint) {
            var picked = opts.filter(function (o) { return o.id === selectedTrainBackendId; })[0];
            hint.textContent = tr('training.page.backend_selected',
                'Запросы обучения идут на этот тренажёр{host}.',
                { host: picked && picked.host ? ' (' + picked.host + ')' : '' });
        }
    }

    /**
     * trainURL — путь ручки обучения с выбранным бэкендом.
     * Экспортируется (через window.TrainingPage), чтобы модуль датасетов ходил
     * туда же: иначе список датасетов показывал бы один воркер, а задание
     * уходило на другой.
     */
    function trainURL(path) {
        if (!selectedTrainBackendId) return path;
        var sep = path.indexOf('?') >= 0 ? '&' : '?';
        return path + sep + 'backend=' + encodeURIComponent(selectedTrainBackendId);
    }

    /** refreshTrainBackends — перечитать реестр и обновить селектор. */
    function refreshTrainBackends() {
        return fetchJSON('/api/v1/train/backends').then(function (data) {
            trainBackends = (data && data.backends) || [];
            var prev = selectedTrainBackendId;
            selectedTrainBackendId = selectTrainBackend(trainBackends, prev, (data && data.selected) || '');
            renderTrainBackendSelect(trainBackends, (data && data.source) || '', (data && data.envUrl) || '');
            return trainBackends;
        }).catch(function () {
            // Реестр недоступен — не блокируем страницу: пусть работает env-путь,
            // а причину покажет ошибка capabilities.
            trainBackends = [];
            selectedTrainBackendId = '';
            renderTrainBackendSelect([], '', '');
            return [];
        });
    }

    /** onTrainBackendChange — переключить тренажёр и перечитать ЕГО состояние. */
    function onTrainBackendChange() {
        var sel = byId('trainingBackendSelect');
        if (!sel) return Promise.resolve();
        selectedTrainBackendId = sel.value || '';
        caps = null;
        jobs = [];
        stopJobsTimer();
        stopChartTimer();
        selectedJobId = '';
        var box = byId('trainingJobs');
        if (box) box.innerHTML = '';
        var log = byId('trainingLog');
        if (log) log.textContent = '';
        return refreshCaps()
            .then(function () { return refreshHardware(); })
            .then(function () { return refreshDatasets(); })
            .then(function () { startJobsTimer(); })
            .catch(function () { });
    }

    function statusBadgeClass(state) {
        var s = String(state || '').toLowerCase();
        if (s === 'completed' || s === 'ready') return 'badge-success';
        if (s === 'running' || s === 'queued' || s === 'canceling' || s === 'loading') return 'badge-warning';
        if (s === 'failed' || s === 'canceled' || s === 'error') return 'badge-error';
        return 'badge-info';
    }

    function setVisible(visible) {
        var n = nav();
        if (n) n.style.display = visible ? '' : 'none';
        var p = page();
        if (p) p.style.display = visible ? '' : 'none';
        if (window.NavGroups && typeof window.NavGroups.sync === 'function') window.NavGroups.sync();
        if (!visible) {
            stopJobsTimer();
            stopChartTimer();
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

    // ---------------------------------------------------------- где идёт

    function renderWhere(c, backends) {
        var box = byId('trainingWhere');
        if (!box || !c) return;
        var id = c.identity || {};
        var parts = [];
        parts.push(tr('training.page.where_trainer',
            'Тренажёр: <strong>{name}</strong> {version} (образ {image}, коммит {commit})', {
                name: escapeHTML(id.service || 'trainer'),
                version: escapeHTML(id.version || '—'),
                image: escapeHTML(id.imageTag || '—'),
                commit: escapeHTML(id.commit || '—')
            }));
        if (c.host) parts.push(tr('training.page.where_host', 'хост: {host}',
            { host: '<span style="font-family:monospace">' + escapeHTML(c.host) + '</span>' }));
        if (c._trainerURL) parts.push(tr('training.page.where_address', 'адрес: {url}',
            { url: '<span style="font-family:monospace">' + escapeHTML(c._trainerURL) + '</span>' }));
        parts.push(tr('training.page.where_runs', 'прогоны: {dir}',
            { dir: '<span style="font-family:monospace">' + escapeHTML(c.runsDir || '—') + '</span>' }));

        var gpuLine = '';
        var occupied = [];
        (backends || []).forEach(function (b) {
            if (b.gpu && b.gpu.memoryTotal) {
                var mbUnit = tr('training.units.mib', 'МБ');
                gpuLine = tr('training.page.gpu_usage',
                    'GPU: занято {used} {unit} из {total} {unit} (использование {pct} %)', {
                        used: Math.round(b.gpu.memoryUsed),
                        total: b.gpu.memoryTotal,
                        pct: b.gpu.usagePercent || 0,
                        unit: mbUnit
                    });
            }
            (b.loadedModels || []).forEach(function (m) {
                var name = typeof m === 'string' ? m : (m.name || '');
                var vram = m && m.vramUsage ? ' (' + m.vramUsage + ' ' + tr('training.units.mib', 'МБ') + ')' : '';
                if (name) occupied.push(name + vram);
            });
        });
        if (gpuLine) parts.push(gpuLine);
        parts.push(tr('training.page.on_gpu', 'На карте: {names}', {
            names: occupied.length ? '<strong>' + escapeHTML(occupied.join(', ')) + '</strong>'
                : escapeHTML(tr('training.page.on_gpu_free', 'никто (карта свободна)'))
        }));

        box.innerHTML = parts.join('<br>');
        var hg = c.vramGate || {};
        var vram = byId('trainingVram');
        if (vram) {
            var mb = tr('training.units.mib', 'МБ');
            vram.innerHTML = tr('training.page.vram_gate',
                'VRAM-гейт: {state} · свободно {free} · требуется {required} · запас {headroom}{strict}', {
                    state: hg.enabled ? tr('training.page.gate_on', 'включён')
                        : tr('training.page.gate_off', 'выключен'),
                    free: escapeHTML(hg.freeMb == null ? '—' : hg.freeMb + ' ' + mb),
                    required: escapeHTML(hg.requiredMb == null ? '—' : hg.requiredMb + ' ' + mb),
                    headroom: escapeHTML(hg.headroomMb == null ? '—' : hg.headroomMb + ' ' + mb),
                    strict: hg.strict ? tr('training.page.gate_strict', ' · строгий') : ''
                });
        }
    }

    function renderWarnings(c, clientWarns) {
        var box = byId('trainingWarnings');
        if (!box) return;
        var list = [];
        if (c && c.warnings && c.warnings.length) list = list.concat(c.warnings);
        if (clientWarns && clientWarns.length) list = list.concat(clientWarns);
        if (!list.length) { box.innerHTML = ''; return; }
        box.innerHTML = list.map(function (w) {
            return '<div class="banner" style="background:#3d2f0f;border:1px solid #f0ad4e;color:#f0d39e;padding:0.5rem;border-radius:6px;margin-bottom:0.4rem">' +
                escapeHTML(w) + '</div>';
        }).join('');
    }

    function renderCaps(c) {
        var box = byId('trainingCaps');
        if (!box) return;
        if (!c) { box.textContent = ''; return; }
        var engines = (c.engines || []).map(function (e) {
            return escapeHTML(e.name || '') + (e.status && e.status !== 'ready' ? ' (' + escapeHTML(e.status) + ')' : '');
        }).join(', ');
        var datasets = c.datasets || [];
        box.innerHTML = [
            'движок: ' + (engines || '—'),
            'база: <span style="font-family:monospace">' + escapeHTML(c.baseModel || '—') + '</span>',
            'датасеты: ' + datasets.length,
            'seq/шаги по умолчанию: ' + escapeHTML(c.seqLen || '—') + '/' + escapeHTML(c.steps || '—'),
            'потолок шагов: ' + escapeHTML((c.limits && c.limits.maxSteps) || '—'),
            'параллельных заданий: ' + escapeHTML((c.limits && c.limits.maxActive) || 1)
        ].join(' · ');
        var maxBox = byId('trainingMaxSteps');
        if (maxBox) maxBox.textContent = (c.limits && c.limits.maxSteps) ? String(c.limits.maxSteps) : '—';
        var helpDs = byId('trainingHelpDatasetsDir');
        if (helpDs && c.datasetsDir) helpDs.textContent = c.datasetsDir;
        var helpModels = byId('trainingHelpModelsDir');
        if (helpModels && c.baseModel) helpModels.textContent = c.baseModel;

        var sel = byId('trainingDataset');
        if (sel) {
            var prev = sel.value;
            sel.innerHTML = datasets.map(function (d) {
                return '<option value="' + escapeHTML(d) + '">' + escapeHTML(d) + '</option>';
            }).join('');
            if (prev && datasets.indexOf(prev) >= 0) sel.value = prev;
            var draftDataset = trainingFormDraftR909 && trainingFormDraftR909.trainingDataset;
            if (draftDataset && datasets.indexOf(draftDataset) >= 0) sel.value = draftDataset;
            var hint = byId('trainingDatasetHint');
            if (hint) hint.textContent = datasets.length ? '' : 'Датасетов нет: положите *.jsonl в каталог и обновите страницу.';
        }

        // «Продолжить с задания» — только реально возобновляемые (чекпоинт + адаптер).
        var resume = byId('trainingResume');
        if (resume) {
            var prevResume = resume.value;
            var list = c.resumable || [];
            var opts = ['<option value="">— начать с нуля —</option>'];
            list.forEach(function (r) {
                var label = (r.model ? r.model + ' · ' : '') + r.id + ' · шаг ' + r.step;
                opts.push('<option value="' + escapeHTML(r.id) + '">' + escapeHTML(label) + '</option>');
            });
            resume.innerHTML = opts.join('');
            if (prevResume && list.some(function (r) { return r.id === prevResume; })) resume.value = prevResume;
            var draftResume = trainingFormDraftR909 && trainingFormDraftR909.trainingResume;
            if (draftResume && list.some(function (r) { return r.id === draftResume; })) resume.value = draftResume;
        }

        var steps = byId('trainingSteps');
        if (steps && !steps.value) steps.value = String(c.steps || 50);
        var seq = byId('trainingSeq');
        if (seq && !seq.value) seq.value = String(c.seqLen || 512);
        var model = byId('trainingModel');
        if (model && !model.value) model.value = 'food-1.5b-v4';
        // R845: витрина движков. В capabilities она уже есть (engines), поэтому
        // отдельный запрос к /engines не нужен — страница не зовёт две ручки за
        // одним и тем же списком.
        renderEngines(c);
        renderHero(c, lastHardware);
    }

    // --------------------------------------------------- состояние (чипы)

    /**
     * renderHero — компактные плашки состояния: сервис, движок, ускоритель,
     * датасеты. R822: раньше всё это было одной длинной строкой текста, и
     * оператор не мог глазом найти «карта есть? датасеты есть?».
     *
     * Источник данных — capabilities (identity/limits/vramGate) и отдельная
     * ручка /api/v1/train/hardware. Второй источник нужен, чтобы страница
     * показывала ЖЕЛЕЗО без привязки к VRAM-гейту: обучение возможно и на CPU,
     * и на ROCm, и на слабой карте — это факт, а не ошибка.
     */
    function renderHero(capsData, hw) {
        var box = byId('trainingHero');
        if (!box) return;
        var chips = [];
        function chip(label, value, kind) {
            if (!value) return;
            chips.push('<span class="training-chip' + (kind ? ' is-' + kind : '') + '">' +
                '<span class="training-chip-label">' + escapeHTML(label) + '</span>' +
                '<strong>' + escapeHTML(value) + '</strong></span>');
        }
        var c = capsData || {};
        var id = c.identity || {};
        chip(tr('training.page.chip_service', 'сервис'),
            id.service ? (id.service + ' ' + (id.version || '') + ' ' + (id.imageTag || '')).trim() : '');
        var eng = (c.engines || []).map(function (e) { return e.name; }).join(',');
        chip(tr('training.page.chip_engine', 'движок'), eng, eng && eng !== 'mock' ? 'ok' : 'warn');
        var vg = c.vramGate || {};
        if (vg.enabled) {
            var free = vg.freeMb
                ? tr('training.page.free_mb', '{value} МБ свободно', { value: vg.freeMb })
                : tr('training.page.measuring', 'замер...');
            chip('VRAM', free, vg.allowed === false ? 'warn' : 'ok');
        }
        var ds = (c.datasets || []).length;
        chip(tr('training.page.chip_datasets', 'датасеты'),
            ds ? tr('training.page.dataset_count', '{count} шт.', { count: ds })
                : tr('training.page.none_value', 'нет'),
            ds ? 'ok' : 'warn');
        if (hw) {
            var acc = hw.accelerator || 'cpu';
            var label = acc === 'cuda' ? 'CUDA' : (acc === 'rocm' ? 'ROCm' : 'CPU');
            chip(tr('training.page.chip_accelerator', 'ускоритель'), label, acc === 'cpu' ? 'warn' : 'ok');
            if (hw.ram && hw.ram.totalMb) {
                chip('RAM', Math.round(hw.ram.totalMb / 1024) + ' ' + tr('training.units.gib', 'ГиБ'));
            }
        }
        if (c.baseModel) chip('база', c.baseModel);
        box.innerHTML = chips.join('');
    }

    function refreshHardware() {
        return fetchJSON(trainURL('/api/v1/train/hardware')).then(function (hw) {
            lastHardware = hw;
            renderHero(caps, hw);
            return hw;
        }).catch(function () { renderHero(caps, null); });
    }

    // R822: панель датасетов живёт в отдельном модуле (свои сценарии: список,
    // примеры, поиск открытых). Здесь только запускаем её, когда страница видна.
    function refreshDatasets() {
        if (window.TrainingDatasets && typeof window.TrainingDatasets.refresh === 'function') {
            return window.TrainingDatasets.refresh().catch(function () { });
        }
        return Promise.resolve();
    }
    // ------------------------------------------------------ список заданий

    function progressBar(pct) {
        var v = Math.max(0, Math.min(100, Number(pct) || 0));
        return '<div style="background:rgba(255,255,255,.10);border-radius:4px;height:6px;overflow:hidden;margin:2px 0 4px">' +
            '<div style="width:' + v + '%;height:6px;background:var(--success, #2ea043)"></div></div>';
    }

    function paramsLine(p) {
        if (!p) return '';
        var bits = [];
        if (p.dataset) bits.push(tr('training.page.params_dataset', 'датасет {name}', { name: p.dataset }));
        if (p.steps) bits.push(tr('training.page.params_steps', 'шагов {count}', { count: p.steps }));
        if (p.seq) bits.push('seq ' + p.seq);
        if (p.lr) bits.push('lr ' + p.lr);
        if (p.resumeFrom) bits.push(tr('training.page.params_resume', 'продолжение с {id}', { id: p.resumeFrom }));
        return bits.join(' · ');
    }

    function artifactsHTML(job) {
        var list = job.artifacts || [];
        if (!list.length) return '';
        return ' · ' + list.map(function (a) {
            return '<a href="' + trainURL('/api/v1/train/artifacts/' + encodeURIComponent(job.id) + '/' + encodeURIComponent(a.name)) + '" target="_blank" rel="noopener">' + escapeHTML(a.name) + '</a>';
        }).join(' ');
    }

    function renderJobs(list, stats) {
        var box = byId('trainingJobs');
        if (!box) return;
        if (stats) {
            var st = tr('training.page.stats',
                'Всего: {total} · завершено {completed} · с ошибкой {failed} · отменено {canceled} · в работе {running}', {
                    total: stats.total || 0,
                    completed: stats.completed || 0,
                    failed: stats.failed || 0,
                    canceled: stats.canceled || 0,
                    running: (stats.queued || 0) + (stats.running || 0)
                });
            var statsBox = byId('trainingStats');
            if (statsBox) statsBox.textContent = st;
        }
        if (!list || !list.length) {
            box.textContent = tr('training.page.no_jobs', 'Заданий пока нет.');
            return;
        }
        if (!selectedJobId) {
            var running = list.filter(function (j) { return j.state === 'running' || j.state === 'queued'; })[0];
            selectedJobId = (running && running.id) || list[0].id;
        }
        box.innerHTML = list.map(function (j) {
            var canCancel = j.state === 'queued' || j.state === 'running';
            var cancel = canCancel ? ' <button type="button" class="btn btn-small" data-cancel="' + escapeHTML(j.id) + '">' + escapeHTML(tr('training.page.cancel', 'Отменить')) + '</button>' : '';
            var when = j.startedAt || j.createdAt || '';
            var highlight = j.id === selectedJobId ? ';background:rgba(255,255,255,.05);border-radius:6px' : '';
            return '<div class="training-job" data-job="' + escapeHTML(j.id) + '" style="border-top:1px solid rgba(255,255,255,.08);padding:0.5rem 0;cursor:pointer' + highlight + '">' +
                '<div><strong>' + escapeHTML(j.model || '') + '</strong> ' +
                '<span class="badge ' + statusBadgeClass(j.state) + '">' + escapeHTML(j.state || '') + '</span> ' +
                '<span class="form-hint">' + escapeHTML(j.id || '') +
                (jobEngineLabel(j) ? ' · ' + escapeHTML(tr('training.page.job_engine', 'движок: {engine}', { engine: jobEngineLabel(j) })) : '') +
                (j.stage ? ' · ' + escapeHTML(tr('training.page.job_stage', 'стадия: {stage}', { stage: j.stage })) : '') + '</span>' + cancel + '</div>' +
                progressBar(j.progress) +
                '<div class="form-hint">' + (j.progress || 0) + '% · ' + escapeHTML(paramsLine(j.params)) +
                (when ? ' · ' + escapeHTML(String(when).replace('T', ' ').slice(0, 19)) : '') +
                (j.error ? ' · <span style="color:#ffa198">' + escapeHTML(j.error) + '</span>' : '') +
                (jobHasEngineManifest(j) ? ' · <span class="badge badge-info">' + escapeHTML(tr('training.page.engine_manifest', 'манифест движка')) + '</span>' : '') +
                artifactsHTML(j) + '</div></div>';
        }).join('');

        Array.prototype.forEach.call(box.querySelectorAll('[data-cancel]'), function (btn) {
            btn.addEventListener('click', function (ev) {
                ev.stopPropagation();
                cancelJob(btn.getAttribute('data-cancel'));
            });
        });
        Array.prototype.forEach.call(box.querySelectorAll('[data-job]'), function (row) {
            row.addEventListener('click', function () {
                selectedJobId = row.getAttribute('data-job');
                renderJobs(jobs, null);
                refreshChartAndLog();
            });
        });
    }

    // ----------------------------------------------------- ход задания

    function parseProgress(text) {
        var out = [];
        String(text || '').split('\n').forEach(function (line) {
            line = line.trim();
            if (!line) return;
            try {
                var ev = JSON.parse(line);
                if (ev && typeof ev.step === 'number') out.push(ev);
            } catch (e) { /* обрезанная срезом строка — пропускаем */ }
        });
        return out;
    }

    function drawChart(events) {
        var svg = byId('trainingChart');
        if (!svg) return;
        var W = 600, H = 160, pad = 6;
        if (!events.length) {
            svg.innerHTML = '<text x="' + (W / 2) + '" y="' + (H / 2) + '" fill="rgba(255,255,255,.45)" font-size="12" text-anchor="middle">' +
                escapeHTML(tr('training.page.no_progress', 'нет данных прогресса')) + '</text>';
            return;
        }
        var losses = events.map(function (e) { return Number(e.loss); }).filter(function (v) { return isFinite(v); });
        if (!losses.length) {
            svg.innerHTML = '<text x="' + (W / 2) + '" y="' + (H / 2) + '" fill="rgba(255,255,255,.45)" font-size="12" text-anchor="middle">' +
                escapeHTML(tr('training.page.no_loss', 'loss не сообщался воркером')) + '</text>';
            return;
        }
        var maxL = Math.max.apply(null, losses);
        var minL = Math.min.apply(null, losses);
        var span = Math.max(1e-9, maxL - minL);
        var pts = [];
        for (var i = 0; i < losses.length; i++) {
            var x = pad + (W - 2 * pad) * (losses.length === 1 ? 0.5 : i / (losses.length - 1));
            var y = H - pad - (H - 2 * pad) * ((losses[i] - minL) / span);
            pts.push(x.toFixed(1) + ',' + y.toFixed(1));
        }
        svg.innerHTML = '<polyline fill="none" stroke="var(--accent,#4aa3ff)" stroke-width="1.5" points="' + pts.join(' ') + '"></polyline>' +
            '<text x="' + pad + '" y="12" fill="rgba(255,255,255,.55)" font-size="10">loss ' + maxL.toFixed(3) + '</text>' +
            '<text x="' + pad + '" y="' + (H - 2) + '" fill="rgba(255,255,255,.55)" font-size="10">' + minL.toFixed(3) + '</text>';
    }

    function chartMeta(events, job) {
        var box = byId('trainingChartMeta');
        if (!box) return;
        if (!job) { box.textContent = tr('training.page.select_job', 'Выберите задание в списке.'); return; }
        var last = events.length ? events[events.length - 1] : null;
        var bits = [
            tr('training.page.meta_job', 'задание {id}', { id: job.id }),
            tr('training.page.meta_state', 'состояние {state}', { state: job.state }),
            tr('training.page.meta_stage', 'стадия {stage}', { stage: job.stage || '—' })
        ];
        if (last) {
            bits.push(tr('training.page.meta_step', 'шаг {step}/{total}', {
                step: last.step,
                total: last.total || (job.params && job.params.steps) || '?'
            }));
            if (isFinite(Number(last.loss))) bits.push('loss ' + Number(last.loss).toFixed(4));
            if (isFinite(Number(last.tok_s))) bits.push('tok/s ' + Number(last.tok_s).toFixed(1));
            if (last.at) bits.push(tr('training.page.meta_last', 'последний в {at}',
                { at: String(last.at).replace('T', ' ').slice(0, 19) }));
        }
        if (job.state === 'running' && job.startedAt && job.progress > 0 && job.progress < 100) {
            var started = Date.parse(job.startedAt);
            if (!isNaN(started)) {
                var elapsed = (Date.now() - started) / 1000;
                var total = elapsed / (job.progress / 100);
                bits.push(tr('training.page.meta_remaining', 'осталось ~{min} мин',
                    { min: Math.round(Math.max(0, total - elapsed) / 60) }));
            }
        }
        box.textContent = bits.join(' · ');
    }

    function stopChartTimer() {
        if (chartTimer) { clearInterval(chartTimer); chartTimer = null; }
    }

    function currentJob() {
        for (var i = 0; i < jobs.length; i++) {
            if (jobs[i].id === selectedJobId) return jobs[i];
        }
        return null;
    }

    function refreshChartAndLog() {
        var job = currentJob();
        if (!job) { chartMeta([], null); drawChart([]); return; }
        var id = encodeURIComponent(job.id);
        fetchJSON(trainURL('/api/v1/train/jobs/' + id + '/progress?tail=400')).then(function (data) {
            var ev = parseProgress(data && data.text);
            drawChart(ev);
            chartMeta(ev, job);
        }).catch(function (err) {
            drawChart([]);
            chartMeta([], job);
            var box = byId('trainingChartMeta');
            if (box && err.code === 'slice_missing') box.textContent = tr('training.page.progress_missing',
                'Файл прогресса ещё не создан (задание в очереди?).');
        });
        var lines = (byId('trainingLogLines') || {}).value || '200';
        fetchJSON(trainURL('/api/v1/train/jobs/' + id + '/log?tail=' + encodeURIComponent(lines))).then(function (data) {
            var pre = byId('trainingLog');
            if (pre) pre.textContent = (data && data.text) || '';
            var meta = byId('trainingLogMeta');
            if (meta) meta.textContent = (data && data.truncated
                ? tr('training.page.log_tail', 'показан хвост файла')
                : tr('training.page.log_full', 'весь файл')) +
                tr('training.page.log_lines', ' · строк {count}', { count: (data && data.lines) || 0 });
        }).catch(function (err) {
            var pre = byId('trainingLog');
            if (pre) pre.textContent = '';
            var meta = byId('trainingLogMeta');
            if (meta) meta.textContent = err.code === 'slice_missing'
                ? tr('training.page.log_missing', 'лог ещё не создан')
                : tr('training.page.log_unavailable', 'лог недоступен: {error}', { error: err.message });
        });
    }

    // --------------------------------------------------------------- данные

    function clientWarnings(c) {
        var out = [];
        var running = jobs.filter(function (j) { return j.state === 'running'; });
        var maxActive = (c && c.limits && c.limits.maxActive) || 1;
        if (running.length && running.length >= maxActive) {
            out.push(tr('training.page.queue_warning',
                'Уже идёт прогон ({id}): новое задание встанет в очередь и начнётся после него.',
                { id: running[0].id }));
        }
        return out;
    }

    function refreshBackends() {
        return fetchJSON('/api/v1/backends').then(function (data) {
            return (data && data.backends) || [];
        }).catch(function () { return []; });
    }

    function refreshCaps() {
        // R853: сначала реестр тренажёров — capabilities запрашиваются у ТОГО,
        // кого выбрали (или у env-адреса, если реестр пуст). Без этого шага
        // селектор и страница расходились бы: показан один, опрошен другой.
        return refreshTrainBackends().then(function () {
            return refreshBackends();
        }).then(function (backends) {
            return fetchJSON(trainURL('/api/v1/train/capabilities')).then(function (c) {
                caps = c;
                setVisible(true);
                showError('');
                renderWhere(c, backends);
                renderWarnings(c, clientWarnings(c));
                renderCaps(c);
                return c;
            });
        }).catch(function (err) {
            caps = null;
            // R853: если в реестре ЕСТЬ чем переключиться (больше одного
            // тренажёра), страницу не прячем. Иначе упавший выбранный воркер
            // уносил бы с собой селектор — оператор не смог бы выбрать живой,
            // хотя он есть. При одном тренажёре поведение прежнее (R802):
            // нет 200 на capabilities — нет пункта меню.
            setVisible(trainBackendOptions(trainBackends).length > 1);
            if (onPage()) showError(tr('training.page.unavailable', 'Тренажёр недоступен: {error}', { error: err.message }));
            throw err;
        });
    }

    function refreshJobs() {
        return fetchJSON(trainURL('/api/v1/train/jobs')).then(function (data) {
            jobs = (data && data.jobs) || [];
            renderJobs(jobs, (data && data.stats) || null);
            renderWarnings(caps, clientWarnings(caps || {}));
            return data;
        }).catch(function (err) {
            if (onPage()) showError(tr('training.page.jobs_failed', 'Не удалось получить задания: {error}', { error: err.message }));
            throw err;
        });
    }

    function cancelJob(id) {
        if (!id || !window.confirm(tr('training.page.cancel_confirm', 'Отменить задание {id}?', { id: id }))) return;
        fetchJSON(trainURL('/api/v1/train/jobs/' + encodeURIComponent(id)), { method: 'DELETE' })
            .then(function () { return refreshJobs(); })
            .catch(function (err) { showError(tr('training.page.cancel_failed', 'Отмена не удалась: {error}', { error: err.message })); });
    }

    function stopJobsTimer() {
        if (jobsTimer) { clearInterval(jobsTimer); jobsTimer = null; }
    }

    function startJobsTimer() {
        stopJobsTimer();
        stopChartTimer();
        refreshJobs().then(function () {
            refreshChartAndLog();
            chartTimer = setInterval(function () {
                if (!onPage()) { stopChartTimer(); return; }
                refreshChartAndLog();
            }, CHART_EVERY_MS);
        }).catch(function () { });
        jobsTimer = setInterval(function () {
            if (!onPage()) { stopJobsTimer(); return; }
            refreshJobs().catch(function () { });
        }, JOBS_EVERY_MS);
    }

    function onHashChange() {
        if (onPage()) {
            refreshCaps().then(function () {
                return refreshHardware();
            }).then(function () {
                refreshDatasets();
            }).then(startJobsTimer).catch(function () { });
        } else {
            stopJobsTimer();
            stopChartTimer();
        }
    }

    // ---------------------------------------------------------------- форма

    function submitJob(ev) {
        if (ev) ev.preventDefault();
        if (busy) return;
        var model = (byId('trainingModel') || {}).value || '';
        var dataset = (byId('trainingDataset') || {}).value || '';
        var steps = Number((byId('trainingSteps') || {}).value || 0);
        var seq = Number((byId('trainingSeq') || {}).value || 0);
        var lr = Number((byId('trainingLr') || {}).value || 0);
        var resumeFrom = (byId('trainingResume') || {}).value || '';
        if (!model || !dataset) { showError(tr('training.page.missing_model_dataset', 'Нужны имя модели и датасет')); return; }

        var body = { model: model, dataset: dataset, method: 'sft', steps: steps, seq: seq, lr: lr, batch: 1 };
        // R847: движок выбирается на задание. Пусто = активный движок воркера
        // (прежнее поведение), но список в форме всегда непуст.
        var engineSel = byId('trainingEngine');
        if (engineSel && engineSel.value) body.engine = engineSel.value;
        if (caps && caps.baseModel) body.base = caps.baseModel;
        if (resumeFrom) body.resumeFrom = resumeFrom;

        busy = true;
        var btn = byId('trainingSubmit');
        var status = byId('trainingFormStatus');
        if (btn) btn.disabled = true;
        if (status) status.textContent = tr('training.page.posting', 'Ставлю задание…');
        showError('');

        fetchJSON(trainURL('/api/v1/train/jobs'), {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: JSON.stringify(body)
        }).then(function (job) {
            if (status) status.textContent = tr('training.page.posted', 'Задание {id} поставлено.',
                { id: job && job.id ? job.id : '' });
            selectedJobId = (job && job.id) || selectedJobId;
            return refreshJobs();
        }).catch(function (err) {
            if (status) status.textContent = '';
            showError(tr('training.page.post_failed', 'Задание не поставлено: {error}', { error: err.message }));
        }).then(function () {
            busy = false;
            if (btn) btn.disabled = false;
            refreshChartAndLog();
        });
    }

    // ----------------------------------------------------------------- init

    /**
     * registerRefreshProvider — общая кнопка «Обновить» в шапке должна обновлять
     * и эту страницу: состояние, железо, датасеты и задания. R493-правило: у
     * страницы не своей кнопки обновления, её работу делает провайдер.
     */
    function registerRefreshProvider() {
        if (!window.DataRefresh || typeof window.DataRefresh.register !== 'function') return;
        window.DataRefresh.register('training', function () {
            return refreshCaps().then(function () {
                return refreshHardware();
            }).then(function () {
                refreshDatasets();
            }).then(function () {
                return refreshJobs();
            }).catch(function () { });
        });
    }

    // --------------------------------------------------- витрина движков (R845)
    //
    // ЗАЧЕМ ВИТРИНА, А НЕ ОДНА СТРОКА «ДВИЖОК: SFT-QLORA». Вопрос «какой движок
    // мне нужен» решается разницей: LoRA против полного fine-tune, SFT против
    // DPO. Список берётся из /api/v1/train/engines: там же честный статус
    // (ready/missing_script/planned) и объяснение, чего не хватает. Кнопка
    // «Проверить» — dry-run: показывает argv и проблемы ДО запуска.

    /**
     * engineRows — строки витрины из ответа воркера. Возвращает ДАННЫЕ, а не
     * HTML: тест проверяет их без DOM (webui/tests/training-engines-r845.test.js).
     */
    function engineRows(list) {
        return (list || []).map(function (e) {
            var requires = e.requires || {};
            var parts = [];
            var mb = tr('training.units.mib', 'МБ');
            if (requires.vramMb) parts.push(tr('training.page.vram_req', 'VRAM ~{mb} {unit}', { mb: requires.vramMb, unit: mb }));
            if (requires.gpu) parts.push('GPU');
            if ((requires.pythonPackages || []).length) parts.push('python: ' + requires.pythonPackages.join(', '));
            if (requires.script) parts.push(tr('training.page.script_req', 'скрипт {script}', { script: requires.script }));
            var formats = ((e.dataset || {}) && (e.dataset || {}).formats) || [];
            var status = e.status || 'planned';
            var custom = !!e.custom;
            var label = status === 'ready' ? tr('training.page.engine_ready', 'готов')
                : (status === 'planned' ? tr('training.page.engine_planned', 'не реализован')
                    : tr('training.page.engine_missing_script', 'нет скрипта в образе'));
            return {
                id: e.id,
                title: e.title || e.id,
                kind: e.kind || 'train',
                status: status,
                statusLabel: label,
                badge: status === 'ready' ? 'badge-success'
                    : (status === 'planned' ? 'badge-info' : 'badge-error'),
                teaches: e.teaches || e.note || '',
                active: !!e.active,
                methods: e.methods || [],
                formats: formats,
                requiresText: parts.join(' · '),
                note: e.statusNote || e.note || '',
                canValidate: status === 'ready',
                custom: custom,
                manifestHash: e.manifestHash || '',
                detail: engineDetail(e),
            };
        });
    }

    /**
     * engineOptions — движки для выпадающего списка формы запуска (R847).
     * Возвращает данные, а не HTML: тест проверяет их без DOM.
     *
     * Неготовые движки остаются в списке с disabled: «объявлен, но нельзя» —
     * факт, который оператор должен видеть, а не дыра в списке. Активный
     * помечен отдельно (он же выбран по умолчанию).
     */
    function engineOptions(list) {
        return (list || []).map(function (e) {
            var status = e.status || 'planned';
            var label = (e.title || e.id) +
                (status === 'ready' ? '' : ' — ' + (status === 'planned'
                    ? tr('training.page.engine_planned', 'не реализован')
                    : tr('training.page.engine_missing_script_short', 'нет скрипта')));
            if (e.active) label += tr('training.page.engine_active', ' (активен)');
            return {
                id: e.id,
                label: label,
                disabled: status !== 'ready',
                active: !!e.active,
                teaches: e.teaches || e.note || '',
                requiresText: (function () {
                    var r = e.requires || {};
                    var parts = [];
                    if (r.vramMb) parts.push(tr('training.page.vram_req', 'VRAM ~{mb} {unit}',
                        { mb: r.vramMb, unit: tr('training.units.mib', 'МБ') }));
                    if (r.gpu) parts.push('GPU');
                    if ((r.pythonPackages || []).length) parts.push('python: ' + r.pythonPackages.join(', '));
                    return parts.join(' · ');
                })(),
            };
        });
    }

    /** renderEngineSelect — заполнить select, сохранив выбор оператора. */
    function renderEngineSelect(data) {
        var sel = byId('trainingEngine');
        if (!sel) return;
        var options = engineOptions(data && data.engines);
        if (!options.length) return;
        var prev = sel.value;
        sel.innerHTML = options.map(function (o) {
            return '<option value="' + escapeHTML(o.id) + '"' +
                (o.disabled ? ' disabled' : '') + '>' + escapeHTML(o.label) + '</option>';
        }).join('');
        var keep = options.some(function (o) { return o.id === prev && !o.disabled; });
        if (keep) {
            sel.value = prev;
        } else {
            var def = options.filter(function (o) { return o.active && !o.disabled; })[0] ||
                options.filter(function (o) { return !o.disabled; })[0];
            if (def) sel.value = def.id;
        }
        var draftEngine = trainingFormDraftR909 && trainingFormDraftR909.trainingEngine;
        if (draftEngine && options.some(function (o) { return o.id === draftEngine && !o.disabled; })) {
            sel.value = draftEngine;
        }
        renderEngineHint(data);
    }

    /** renderEngineHint — что выбранный движок делает и что ему нужно. */
    function renderEngineHint(data) {
        var hint = byId('trainingEngineHint');
        var sel = byId('trainingEngine');
        if (!hint || !sel) return;
        var picked = engineOptions(data && data.engines).filter(function (o) { return o.id === sel.value; })[0];
        if (!picked) { hint.textContent = ''; return; }
        hint.textContent = picked.teaches + (picked.requiresText
            ? tr('training.page.engine_requires', ' · требует: {value}', { value: picked.requiresText }) : '');
    }
    /**
     * engineDetail — «карточка движка» для раскрывающегося блока (R848): какие
     * данные принимает, какие параметры, что оставит на диске и где о нём
     * прочитать. Всё это уже приходит в дескрипторе — страница не досочиняет.
     */
    function engineDetail(e) {
        var params = (e.params || []).map(function (p) {
            var bits = [p.title || p.name];
            if (p.type) bits.push(p.type);
            if (p.default !== undefined && p.default !== null) bits.push(tr('training.page.param_default', 'по умолчанию {value}', { value: p.default }));
            if (p.min !== undefined && p.min !== null) bits.push('min ' + p.min);
            if (p.max !== undefined && p.max !== null) bits.push('max ' + p.max);
            if ((p.options || []).length) bits.push(tr('training.page.param_options', 'варианты: {options}', { options: p.options.join('|') }));
            return bits.join(' · ');
        });
        var formats = ((e.dataset || {}) && (e.dataset || {}).formats) || [];
        return {
            formatsText: formats.length ? formats.join(', ') : tr('training.page.data_not_needed', 'данные не нужны'),
            example: ((e.dataset || {}) && (e.dataset || {}).example) || '',
            params: params,
            artifactsText: (e.artifacts || []).length ? (e.artifacts || []).join(', ') : '—',
            commandText: (e.command || []).length ? (e.command || []).join(' ') : '',
            docs: e.docs || '',
        };
    }

    /**
     * jobEngineLabel — каким движком считалось задание (R848). Поле пишется в
     * params.engine при постановке; до R847 его не было — тогда пусто, а не
     * «sft» по догадке: выдуманный движок хуже отсутствия.
     */
    function jobEngineLabel(job) {
        var params = (job && job.params) || {};
        return String(params.engine || '').trim();
    }

    /** jobHasEngineManifest — в артефактах задания есть копия манифеста своего движка. */
    function jobHasEngineManifest(job) {
        return ((job && job.artifacts) || []).some(function (a) {
            return a && a.name === 'engine-manifest.json';
        });
    }
    /** dryRunText — человеческий итог dry-run (argv + проблемы + предупреждения). */
    function dryRunText(res) {
        if (!res) return '';
        var lines = [];
        lines.push(tr('training.page.dryrun_header', 'Проверка {engine}: {result}', {
            engine: res.engine,
            result: res.ok ? tr('training.page.dryrun_run', 'можно запускать')
                : tr('training.page.dryrun_no', 'не поедет')
        }));
        (res.problems || []).forEach(function (p) { lines.push(tr('training.page.dryrun_reason', 'причина: {value}', { value: p })); });
        (res.warnings || []).forEach(function (w) { lines.push(tr('training.page.dryrun_warning', 'внимание: {value}', { value: w })); });
        if (res.plan && (res.plan.argv || []).length) {
            lines.push('argv: ' + res.plan.argv.join(' '));
        }
        if (res.dataset) {
            lines.push(tr('training.page.dryrun_dataset', 'датасет: {file} · {format} · строк {count}', {
                file: res.dataset.file || '—',
                format: res.dataset.format || '?',
                count: res.dataset.valid || 0
            }));
        }
        return lines.join('\n');
    }

    /** renderEngines — карточки витрины + общий бейдж «готово N из M». */
    function renderEngines(data) {
        var box = byId('trainingEngines');
        if (!box) return;
        var rows = engineRows(data && data.engines);
        if (!rows.length) {
            box.textContent = tr('training.page.engines_empty', 'Воркер не отдал список движков');
            return;
        }
        var badge = byId('trainingEnginesBadge');
        if (badge) {
            var ready = rows.filter(function (r) { return r.status === 'ready'; }).length;
            badge.textContent = tr('training.page.engines_ready_badge', '{ready} из {total} готово',
                { ready: ready, total: rows.length });
            badge.className = 'badge ' + (ready === rows.length ? 'badge-success'
                : (ready > 0 ? 'badge-warning' : 'badge-error'));
        }
        renderEngineSelect(data);
        box.innerHTML = rows.map(function (r) {
            var flags = '';
            if (r.custom) flags += ' <span class="badge badge-info">' + escapeHTML(tr('training.page.engine_custom_badge', 'свой')) + '</span>';
            if (r.active) flags += ' <span class="badge badge-success">' + escapeHTML(tr('training.page.engine_active_badge', 'активен')) + '</span>';
            if (r.methods.length) flags += ' <span class="badge">' + escapeHTML(r.methods.join('/')) + '</span>';
            var actions = r.canValidate
                ? ' <button type="button" class="btn btn-sm btn-secondary" data-training-engine="' + escapeHTML(r.id) + '">' + escapeHTML(tr('training.page.check_button', 'Проверить')) + '</button>'
                : '';
            if (r.custom) {
                actions += ' <button type="button" class="btn btn-sm btn-secondary" data-training-engine-delete="' +
                    escapeHTML(r.id) + '">' + escapeHTML(tr('training.page.delete_button', 'Удалить')) + '</button>';
            }
            var formats = r.formats.length ? '<div class="form-hint">' +
                escapeHTML(tr('training.page.engine_data', 'данные: {formats}', { formats: r.formats.join(', ') })) + '</div>' : '';
            var note = r.note ? '<div class="form-hint">' + escapeHTML(r.note) + '</div>' : '';
            // R848: подробности движка — в раскрывающемся блоке, чтобы карточка
            // оставалась карточкой, а не простынёй текста.
            var detail = r.detail;
            var details = '<details style="margin-top:4px"><summary class="form-hint">' +
                escapeHTML(tr('training.page.details_summary', 'Параметры, данные и артефакты')) + '</summary>' +
                '<div class="form-hint">' + escapeHTML(tr('training.page.engine_data', 'данные: {formats}', { formats: detail.formatsText })) + '</div>' +
                (detail.example ? '<div class="form-hint">' + escapeHTML(tr('training.page.example', 'пример: {value}', { value: detail.example })) + '</div>' : '') +
                (detail.params.length ? '<div class="form-hint">' +
                    escapeHTML(tr('training.page.parameters', 'параметры: {value}', { value: detail.params.join('; ') })) + '</div>' : '') +
                '<div class="form-hint">' + escapeHTML(tr('training.page.artifacts', 'оставит: {value}', { value: detail.artifactsText })) + '</div>' +
                (detail.commandText ? '<div class="form-hint">' +
                    escapeHTML(tr('training.page.command', 'команда: {value}', { value: detail.commandText })) + '</div>' : '') +
                (detail.docs ? '<div class="form-hint">' +
                    escapeHTML(tr('training.page.docs', 'документация: {value}', { value: detail.docs })) + '</div>' : '') +
                '</details>';
            return '<div class="training-engine-row" style="padding:8px 0;border-bottom:1px solid var(--border-color,#eee)">' +
                '<div><strong>' + escapeHTML(r.title) + '</strong> ' +
                '<span class="badge ' + r.badge + '">' + escapeHTML(r.statusLabel) + '</span>' + flags + actions + '</div>' +
                '<div class="form-hint">' + escapeHTML(r.teaches) + '</div>' +
                (r.requiresText ? '<div class="form-hint">' +
                    escapeHTML(tr('training.page.requires', 'требует: {value}', { value: r.requiresText })) + '</div>' : '') +
                formats + note + details + '</div>';
        }).join('');
    }

    /**
     * dryRunEngine — «Проверить» у карточки. Тело собирается из формы, когда
     * проверяется АКТИВНЫЙ движок (тогда проверка совпадает с будущим
     * заданием); у остальных движков полей формы просто нет — воркер объяснит,
     * чего не хватает, и это честнее выдуманных значений.
     */
    function dryRunEngine(id) {
        var out = byId('trainingEngineDryRun');
        if (out) out.textContent = tr('training.page.dryrun_checking', 'Проверяю {id}…', { id: id });
        var body = { engine: id };
        var dataset = byId('trainingDataset');
        var steps = byId('trainingSteps');
        var seq = byId('trainingSeq');
        var lr = byId('trainingLr');
        var model = byId('trainingModel');
        if (dataset && dataset.value) body.dataset = dataset.value;
        if (steps && steps.value) body.steps = parseInt(steps.value, 10) || undefined;
        if (seq && seq.value) body.seq = parseInt(seq.value, 10) || undefined;
        if (lr && lr.value) body.lr = parseFloat(lr.value) || undefined;
        if (model && model.value) body.out = model.value;
        return fetchJSON(trainURL('/api/v1/train/engines/validate'), {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: JSON.stringify(body),
        }).then(function (res) {
            if (out) out.textContent = dryRunText(res);
            return res;
        }).catch(function (e) {
            if (out) out.textContent = tr('training.page.dryrun_failed', 'Проверка не удалась: {error}', { error: e.message });
            return null;
        });
    }
    /**
     * saveCustomEngine — «Свой движок»: манифест engine.json из формы уходит в
     * воркер. Валидация и dry-run на стороне воркера: страница не притворяется,
     * что умеет проверить argv или пути.
     */
    function saveCustomEngine() {
        var box = byId('trainingEngineManifest');
        var out = byId('trainingEngineDryRun');
        if (!box) return Promise.resolve(null);
        var text = String(box.value || '').trim();
        if (!text) {
            if (out) out.textContent = tr('training.page.manifest_empty', 'Манифест пуст: вставьте JSON engine.json');
            return Promise.resolve(null);
        }
        return fetchJSON(trainURL('/api/v1/train/engines/custom'), {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: text,
        }).then(function (res) {
            if (out) {
                out.textContent = tr('training.page.custom_saved',
                    'Свой движок сохранён: {id}{hash}. Прогон пойдёт им, когда он станет активным (TRAINER_ENGINE).', {
                        id: res.id,
                        hash: res.manifestHash
                            ? tr('training.page.manifest_hash', ' (манифест {hash}…)', { hash: String(res.manifestHash).slice(0, 12) })
                            : ''
                    });
            }
            return refreshCaps().then(function () { return res; });
        }).catch(function (e) {
            if (out) out.textContent = tr('training.page.manifest_rejected', 'Манифест не принят: {error}', { error: e.message });
            return null;
        });
    }

    /** deleteCustomEngine — удалить свой движок (только свои: встроенные не удаляются). */
    function deleteCustomEngine(id) {
        var out = byId('trainingEngineDryRun');
        if (!window.confirm(tr('training.page.delete_confirm',
            'Удалить свой движок {id}? Манифест и каталог будут удалены.', { id: id }))) {
            return Promise.resolve(null);
        }
        return fetchJSON(trainURL('/api/v1/train/engines/custom/' + encodeURIComponent(id)), { method: 'DELETE' })
            .then(function (res) {
                if (out) out.textContent = tr('training.page.custom_deleted', 'Свой движок удалён: {id}', { id: id });
                return refreshCaps().then(function () { return res; });
            })
            .catch(function (e) {
                if (out) out.textContent = tr('training.page.delete_failed', 'Не удалось удалить: {error}', { error: e.message });
                return null;
            });
    }
    function init() {
        restoreTrainingUiR909();
        var form = byId('trainingForm');
        if (form) {
            form.addEventListener('submit', submitJob);
            form.addEventListener('input', saveTrainingFormDraftR909);
            form.addEventListener('change', saveTrainingFormDraftR909);
        }
        var manifestBox = byId('trainingEngineManifest');
        if (manifestBox) {
            manifestBox.addEventListener('input', saveTrainingManifestDraftR909);
            manifestBox.addEventListener('change', saveTrainingManifestDraftR909);
        }
        var logLines = byId('trainingLogLines');
        if (logLines) {
            logLines.addEventListener('change', function () {
                try {
                    if (window.UIState && typeof window.UIState.setString === 'function') {
                        window.UIState.setString('training.logLines', String(logLines.value || ''));
                    }
                } catch (e) { /* UI-состояние не критично */ }
                refreshChartAndLog();
            });
        }
        // R845: «Проверить» у карточки движка — делегирование: строки витрины
        // перерисовываются опросом capabilities, и обработчик на кнопке исчезал
        // бы вместе с ней.
        var enginesBox = byId('trainingEngines');
        if (enginesBox) {
            enginesBox.addEventListener('click', function (ev) {
                var del = ev.target && ev.target.closest ? ev.target.closest('[data-training-engine-delete]') : null;
                if (del) {
                    ev.preventDefault();
                    deleteCustomEngine(del.getAttribute('data-training-engine-delete'));
                    return;
                }
                var btn = ev.target && ev.target.closest ? ev.target.closest('[data-training-engine]') : null;
                if (!btn) return;
                ev.preventDefault();
                dryRunEngine(btn.getAttribute('data-training-engine'));
            });
        }
        var saveEngine = byId('trainingEngineSave');
        if (saveEngine) saveEngine.addEventListener('click', saveCustomEngine);
        var engineSelect = byId('trainingEngine');
        if (engineSelect) engineSelect.addEventListener('change', function () { renderEngineHint(caps); });
        // R853: селектор тренажёра. Выбор меняет ВСЕ ручки страницы (caps/jobs/
        // датасеты/артефакты), поэтому обработчик один и он перезапускает опрос.
        var backendSelect = byId('trainingBackendSelect');
        if (backendSelect) backendSelect.addEventListener('change', onTrainBackendChange);
        window.addEventListener('hashchange', onHashChange);
        registerRefreshProvider();
        refreshCaps().then(function () {
            if (onPage()) {
                return refreshHardware();
            }
        }).then(function () {
            if (onPage()) startJobsTimer();
        }).catch(function () { });
        capsTimer = setInterval(function () {
            refreshCaps().catch(function () { });
        }, CAPS_EVERY_MS);
    }

    // Витрина движков отдаётся наружу ради теста без DOM
    // (webui/tests/training-engines-r845.test.js): строки и итог dry-run —
    // чистые функции, их ломают данные, а не разметка.
    //
    // R853: trainURL/trainBackendOptions/selectTrainBackend отдаются ещё и
    // модулю датасетов (training-datasets.js): он обязан ходить на ТОТ ЖЕ
    // тренажёр, иначе список датасетов показывал бы один воркер, а задание
    // уходило на другой.
    window.TrainingPage = {
        engineRows: engineRows,
        dryRunText: dryRunText,
        dryRunEngine: dryRunEngine,
        saveCustomEngine: saveCustomEngine,
        deleteCustomEngine: deleteCustomEngine,
        engineOptions: engineOptions,
        engineDetail: engineDetail,
        jobEngineLabel: jobEngineLabel,
        jobHasEngineManifest: jobHasEngineManifest,
        trainURL: trainURL,
        trainBackendOptions: trainBackendOptions,
        selectTrainBackend: selectTrainBackend,
        refreshTrainBackends: refreshTrainBackends,
        getSelectedBackend: function () { return selectedTrainBackendId; },
        setSelectedBackend: function (id) {
            selectedTrainBackendId = String(id || '');
            return selectedTrainBackendId;
        }
    };

    // R909: init читает UIState (черновики формы), а ui-state.js подключён
    // ПОСЛЕ этого файла. Deferred-скрипты выполняются до DOMContentLoaded,
    // поэтому при readyState='interactive' ждём событие, а не стартуем сразу.
    if (document.readyState === 'loading' || document.readyState === 'interactive') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }
})();
