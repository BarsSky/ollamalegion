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
        parts.push('Тренажёр: <strong>' + escapeHTML(id.service || 'trainer') + '</strong> ' +
            escapeHTML(id.version || '—') +
            ' (образ ' + escapeHTML(id.imageTag || '—') + ', коммит ' + escapeHTML(id.commit || '—') + ')');
        if (c.host) parts.push('хост: <span style="font-family:monospace">' + escapeHTML(c.host) + '</span>');
        if (c._trainerURL) parts.push('адрес: <span style="font-family:monospace">' + escapeHTML(c._trainerURL) + '</span>');
        parts.push('прогоны: <span style="font-family:monospace">' + escapeHTML(c.runsDir || '—') + '</span>');

        var gpuLine = '';
        var occupied = [];
        (backends || []).forEach(function (b) {
            if (b.gpu && b.gpu.memoryTotal) {
                gpuLine = 'GPU: занято ' + Math.round(b.gpu.memoryUsed) + ' МБ из ' + b.gpu.memoryTotal +
                    ' МБ (использование ' + (b.gpu.usagePercent || 0) + ' %)';
            }
            (b.loadedModels || []).forEach(function (m) {
                var name = typeof m === 'string' ? m : (m.name || '');
                var vram = m && m.vramUsage ? ' (' + m.vramUsage + ' МБ)' : '';
                if (name) occupied.push(name + vram);
            });
        });
        if (gpuLine) parts.push(gpuLine);
        parts.push('На карте: ' + (occupied.length ? '<strong>' + escapeHTML(occupied.join(', ')) + '</strong>' : 'никто (карта свободна)'));

        box.innerHTML = parts.join('<br>');
        var hg = c.vramGate || {};
        var vram = byId('trainingVram');
        if (vram) {
            vram.innerHTML = 'VRAM-гейт: ' + (hg.enabled ? 'включён' : 'выключен') +
                ' · свободно ' + escapeHTML(hg.freeMb == null ? '—' : hg.freeMb + ' МБ') +
                ' · требуется ' + escapeHTML(hg.requiredMb == null ? '—' : hg.requiredMb + ' МБ') +
                ' · запас ' + escapeHTML(hg.headroomMb == null ? '—' : hg.headroomMb + ' МБ') +
                (hg.strict ? ' · строгий' : '');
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
        }

        var steps = byId('trainingSteps');
        if (steps && !steps.value) steps.value = String(c.steps || 50);
        var seq = byId('trainingSeq');
        if (seq && !seq.value) seq.value = String(c.seqLen || 512);
        var model = byId('trainingModel');
        if (model && !model.value) model.value = 'food-1.5b-v4';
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
        chip('сервис', id.service ? (id.service + ' ' + (id.version || '') + ' ' + (id.imageTag || '')).trim() : '');
        var eng = (c.engines || []).map(function (e) { return e.name; }).join(',');
        chip('движок', eng, eng && eng !== 'mock' ? 'ok' : 'warn');
        var vg = c.vramGate || {};
        if (vg.enabled) {
            var free = vg.freeMb ? vg.freeMb + ' МБ свободно' : 'замер...';
            chip('VRAM', free, vg.allowed === false ? 'warn' : 'ok');
        }
        var ds = (c.datasets || []).length;
        chip('датасеты', ds ? (ds + ' шт.') : 'нет', ds ? 'ok' : 'warn');
        if (hw) {
            var acc = hw.accelerator || 'cpu';
            var label = acc === 'cuda' ? 'CUDA' : (acc === 'rocm' ? 'ROCm' : 'CPU');
            chip('ускоритель', label, acc === 'cpu' ? 'warn' : 'ok');
            if (hw.ram && hw.ram.totalMb) chip('RAM', Math.round(hw.ram.totalMb / 1024) + ' ГиБ');
        }
        if (c.baseModel) chip('база', c.baseModel);
        box.innerHTML = chips.join('');
    }

    function refreshHardware() {
        return fetchJSON('/api/v1/train/hardware').then(function (hw) {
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
        if (p.dataset) bits.push('датасет ' + p.dataset);
        if (p.steps) bits.push('шагов ' + p.steps);
        if (p.seq) bits.push('seq ' + p.seq);
        if (p.lr) bits.push('lr ' + p.lr);
        if (p.resumeFrom) bits.push('продолжение с ' + p.resumeFrom);
        return bits.join(' · ');
    }

    function artifactsHTML(job) {
        var list = job.artifacts || [];
        if (!list.length) return '';
        return ' · ' + list.map(function (a) {
            return '<a href="/api/v1/train/artifacts/' + encodeURIComponent(job.id) + '/' + encodeURIComponent(a.name) + '" target="_blank" rel="noopener">' + escapeHTML(a.name) + '</a>';
        }).join(' ');
    }

    function renderJobs(list, stats) {
        var box = byId('trainingJobs');
        if (!box) return;
        if (stats) {
            var st = 'Всего: ' + (stats.total || 0) + ' · завершено ' + (stats.completed || 0) +
                ' · с ошибкой ' + (stats.failed || 0) + ' · отменено ' + (stats.canceled || 0) +
                ' · в работе ' + ((stats.queued || 0) + (stats.running || 0));
            var statsBox = byId('trainingStats');
            if (statsBox) statsBox.textContent = st;
        }
        if (!list || !list.length) {
            box.textContent = 'Заданий пока нет.';
            return;
        }
        if (!selectedJobId) {
            var running = list.filter(function (j) { return j.state === 'running' || j.state === 'queued'; })[0];
            selectedJobId = (running && running.id) || list[0].id;
        }
        box.innerHTML = list.map(function (j) {
            var canCancel = j.state === 'queued' || j.state === 'running';
            var cancel = canCancel ? ' <button type="button" class="btn btn-small" data-cancel="' + escapeHTML(j.id) + '">Отменить</button>' : '';
            var when = j.startedAt || j.createdAt || '';
            var highlight = j.id === selectedJobId ? ';background:rgba(255,255,255,.05);border-radius:6px' : '';
            return '<div class="training-job" data-job="' + escapeHTML(j.id) + '" style="border-top:1px solid rgba(255,255,255,.08);padding:0.5rem 0;cursor:pointer' + highlight + '">' +
                '<div><strong>' + escapeHTML(j.model || '') + '</strong> ' +
                '<span class="badge ' + statusBadgeClass(j.state) + '">' + escapeHTML(j.state || '') + '</span> ' +
                '<span class="form-hint">' + escapeHTML(j.id || '') + (j.stage ? ' · стадия: ' + escapeHTML(j.stage) : '') + '</span>' + cancel + '</div>' +
                progressBar(j.progress) +
                '<div class="form-hint">' + (j.progress || 0) + '% · ' + escapeHTML(paramsLine(j.params)) +
                (when ? ' · ' + escapeHTML(String(when).replace('T', ' ').slice(0, 19)) : '') +
                (j.error ? ' · <span style="color:#ffa198">' + escapeHTML(j.error) + '</span>' : '') +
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
            svg.innerHTML = '<text x="' + (W / 2) + '" y="' + (H / 2) + '" fill="rgba(255,255,255,.45)" font-size="12" text-anchor="middle">нет данных прогресса</text>';
            return;
        }
        var losses = events.map(function (e) { return Number(e.loss); }).filter(function (v) { return isFinite(v); });
        if (!losses.length) {
            svg.innerHTML = '<text x="' + (W / 2) + '" y="' + (H / 2) + '" fill="rgba(255,255,255,.45)" font-size="12" text-anchor="middle">loss не сообщался воркером</text>';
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
        if (!job) { box.textContent = 'Выберите задание в списке.'; return; }
        var last = events.length ? events[events.length - 1] : null;
        var bits = ['задание ' + job.id, 'состояние ' + job.state, 'стадия ' + (job.stage || '—')];
        if (last) {
            bits.push('шаг ' + last.step + '/' + (last.total || (job.params && job.params.steps) || '?'));
            if (isFinite(Number(last.loss))) bits.push('loss ' + Number(last.loss).toFixed(4));
            if (isFinite(Number(last.tok_s))) bits.push('tok/s ' + Number(last.tok_s).toFixed(1));
            if (last.at) bits.push('последний в ' + String(last.at).replace('T', ' ').slice(0, 19));
        }
        if (job.state === 'running' && job.startedAt && job.progress > 0 && job.progress < 100) {
            var started = Date.parse(job.startedAt);
            if (!isNaN(started)) {
                var elapsed = (Date.now() - started) / 1000;
                var total = elapsed / (job.progress / 100);
                bits.push('осталось ~' + Math.round(Math.max(0, total - elapsed) / 60) + ' мин');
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
        fetchJSON('/api/v1/train/jobs/' + id + '/progress?tail=400').then(function (data) {
            var ev = parseProgress(data && data.text);
            drawChart(ev);
            chartMeta(ev, job);
        }).catch(function (err) {
            drawChart([]);
            chartMeta([], job);
            var box = byId('trainingChartMeta');
            if (box && err.code === 'slice_missing') box.textContent = 'Файл прогресса ещё не создан (задание в очереди?).';
        });
        var lines = (byId('trainingLogLines') || {}).value || '200';
        fetchJSON('/api/v1/train/jobs/' + id + '/log?tail=' + encodeURIComponent(lines)).then(function (data) {
            var pre = byId('trainingLog');
            if (pre) pre.textContent = (data && data.text) || '';
            var meta = byId('trainingLogMeta');
            if (meta) meta.textContent = (data && data.truncated ? 'показан хвост файла' : 'весь файл') + ' · строк ' + ((data && data.lines) || 0);
        }).catch(function (err) {
            var pre = byId('trainingLog');
            if (pre) pre.textContent = '';
            var meta = byId('trainingLogMeta');
            if (meta) meta.textContent = err.code === 'slice_missing' ? 'лог ещё не создан' : ('лог недоступен: ' + err.message);
        });
    }

    // --------------------------------------------------------------- данные

    function clientWarnings(c) {
        var out = [];
        var running = jobs.filter(function (j) { return j.state === 'running'; });
        var maxActive = (c && c.limits && c.limits.maxActive) || 1;
        if (running.length && running.length >= maxActive) {
            out.push('Уже идёт прогон (' + running[0].id + '): новое задание встанет в очередь и начнётся после него.');
        }
        return out;
    }

    function refreshBackends() {
        return fetchJSON('/api/v1/backends').then(function (data) {
            return (data && data.backends) || [];
        }).catch(function () { return []; });
    }

    function refreshCaps() {
        return refreshBackends().then(function (backends) {
            return fetchJSON('/api/v1/train/capabilities').then(function (c) {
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
            setVisible(false);
            if (onPage()) showError('Тренажёр недоступен: ' + err.message);
            throw err;
        });
    }

    function refreshJobs() {
        return fetchJSON('/api/v1/train/jobs').then(function (data) {
            jobs = (data && data.jobs) || [];
            renderJobs(jobs, (data && data.stats) || null);
            renderWarnings(caps, clientWarnings(caps || {}));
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
        if (!model || !dataset) { showError('Нужны имя модели и датасет'); return; }

        var body = { model: model, dataset: dataset, method: 'sft', steps: steps, seq: seq, lr: lr, batch: 1 };
        if (caps && caps.baseModel) body.base = caps.baseModel;
        if (resumeFrom) body.resumeFrom = resumeFrom;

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
            selectedJobId = (job && job.id) || selectedJobId;
            return refreshJobs();
        }).catch(function (err) {
            if (status) status.textContent = '';
            showError('Задание не поставлено: ' + err.message);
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

    function init() {
        var form = byId('trainingForm');
        if (form) form.addEventListener('submit', submitJob);
        var logLines = byId('trainingLogLines');
        if (logLines) logLines.addEventListener('change', function () { refreshChartAndLog(); });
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

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }
})();
