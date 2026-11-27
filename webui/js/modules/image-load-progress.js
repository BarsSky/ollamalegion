// image-load-progress.js — R800 (2026-11-27): наблюдение за загрузкой
// image-модели (SSE с откатом на polling), отрисовка панели и живой счётчик
// времени в строке таблицы.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ МОДУЛЬ. Логика выросла из image-page.js, который упёрся в
// предел R628 («новый боевой файл >= 1500 строк»): держать в странице ещё и
// транспорт/рендер прогресса — значит гарантированно пробить потолок. Здесь
// только прогресс загрузки; страница передаёт контекст (state + зависимости) и
// получает методы. Модуль НЕ обращается к DOM напрямую: el/show/setText — из
// страницы, поэтому его можно тестировать и переиспользовать.
//
// ЧТО РЕШАЕТ (живые жалобы):
//   1) после F5 (или если загрузку запустил другой оператор/балансер) строка
//      показывала только state=loading, без стадии/времени, а панель не
//      поднималась вовсе: опрос начинался ТОЛЬКО по кнопке «Загрузить»;
//   2) ошибка движка жила в тосте в момент падения и исчезала после перезагрузки;
//   3) время в панели замирало между событиями SSE и выглядело зависанием.
(function () {
    'use strict';

    // isInProgress — стадии, в которых загрузка ещё идёт.
    function isInProgress(st) {
        var s = String(st || '').toLowerCase();
        return s === 'loading' || s === 'starting' || s === 'warming' || s === 'pending';
    }

    // normalize — формат прогресса загрузки: image-воркер
    // { progress: {state, model, stage, elapsed_ms, error, events}, state, model }
    // либо зеркало cppworker { models: [{name, state, ...}] }, либо один объект.
    // Возвращает {state, stage, elapsedMs, progressPct, error, model} либо null,
    // если записи про запрошенную модель нет (загрузка уже завершена и трекер её
    // не помнит).
    function normalize(data, name) {
        var p = data || {};
        var arr = [];
        if (Array.isArray(p)) arr = p;
        else if (Array.isArray(p.models)) arr = p.models;
        else if (p.progress && typeof p.progress === 'object') arr = [p.progress];
        else if (p.name || p.model || p.state) arr = [p];
        if (!arr.length) return null;
        var entry = null;
        for (var i = 0; i < arr.length; i++) {
            var n = arr[i].name || arr[i].model || '';
            if (!name || n === name || n === '') { entry = arr[i]; break; }
        }
        if (!entry) return null;
        return {
            state: String(entry.state || ''),
            stage: String(entry.stage || ''),
            // elapsed_ms — формат image-воркера, elapsedMs — зеркало cppworker.
            elapsedMs: Number(entry.elapsed_ms || entry.elapsedMs || 0),
            // progressPct обычно отсутствует (sd-server процента не отдаёт) —
            // оставляем NaN, чтобы UI не рисовал выдуманную полосу.
            progressPct: entry.progressPct !== undefined ? Number(entry.progressPct) : NaN,
            error: entry.error || '',
            model: entry.name || entry.model || ''
        };
    }

    // create — экземпляр наблюдателя на страницу (ctx несёт state и зависимости).
    //
    // ctx = {
    //   state, el, show, setText, t, toast, formatDuration,
    //   requestBackend, buildProxyUrl,
    //   progressPath, streamPath, timeoutControlMs, pollMs,
    //   normalize (normalizeLoadProgress страницы), reloadModels (loadModels),
    //   isMissingEndpoint (для отката «ручки ещё нет»)
    // }
    function create(ctx) {
        var state = ctx.state;
        var el = ctx.el, show = ctx.show, setText = ctx.setText, t = ctx.t, toast = ctx.toast;
        var formatDuration = ctx.formatDuration;
        var requestBackend = ctx.requestBackend, buildProxyUrl = ctx.buildProxyUrl;
        var normalize = ctx.normalize, reloadModels = ctx.reloadModels;
        var PROGRESS = ctx.progressPath, STREAM = ctx.streamPath;
        var TIMEOUT = ctx.timeoutControlMs || 15000, POLL = ctx.pollMs || 1500;
        var missingEndpoint = ctx.isMissingEndpoint || function () { return false; };

        // elapsed — сколько идёт загрузка: из снимка воркера (+время с момента
        // получения) либо от первого наблюдения state=loading (старый воркер).
        function elapsed(name) {
            var snap = state.loadSnap;
            if (snap && (!name || !snap.model || snap.model === name) && snap.elapsedMs > 0) {
                var ms = snap.elapsedMs;
                if (isInProgress(snap.state) && state.loadSnapAt > 0) {
                    ms += Date.now() - state.loadSnapAt;
                }
                return ms;
            }
            if (state.loadSeenAt && (!name || state.loadSeenAt.name === name)) {
                return Date.now() - state.loadSeenAt.at;
            }
            return 0;
        }

        function label(name) {
            var ms = elapsed(name);
            return ms > 0 ? formatDuration(ms) : '';
        }

        // errorFor — текст ошибки загрузки для строки модели: снимок прогресса,
        // затем поле load_error списка (воркер отдаёт последнюю ошибку движка).
        function errorFor(name) {
            var snap = state.loadSnap;
            if (snap && (!snap.model || snap.model === name) && snap.error) return String(snap.error);
            if (state.loadError) return String(state.loadError);
            return '';
        }

        function startTick() {
            if (state.loadTick) return;
            state.loadTick = setInterval(function () {
                var nodes = (typeof document !== 'undefined' && document.querySelectorAll)
                    ? document.querySelectorAll('[data-load-elapsed]') : [];
                for (var i = 0; i < nodes.length; i++) {
                    nodes[i].textContent = label(nodes[i].getAttribute('data-load-elapsed'));
                }
                if (state.loadSnap) render(state.loadSnap);
            }, 1000);
        }

        function stopTick() {
            if (state.loadTick) { clearInterval(state.loadTick); state.loadTick = null; }
        }

        // sync — привести наблюдение к состоянию списка: есть loading — слушаем
        // прогресс и тикаем время; нет — останавливаем таймеры.
        function sync() {
            var loading = null;
            (state.models || []).forEach(function (m) { if (!loading && isInProgress(m.state)) loading = m; });
            if (loading) {
                if (!state.loadSeenAt || state.loadSeenAt.name !== loading.name) {
                    state.loadSeenAt = { name: loading.name, at: Date.now() };
                }
                startTick();
                if (!state.loadPoll || state.loadPoll.name !== loading.name) startPolling(loading.name);
                return;
            }
            stopTick();
            if (state.loadPoll) stopPolling();
        }

        // render — панель прогресса. Процента загрузки sd-server не отдаёт,
        // поэтому показываем стадию и растущее время; полоса включается только
        // если воркер реально прислал progressPct.
        function render(snap) {
            var errEl = el('imgLoadError');
            if (!snap) {
                show('imgLoadProgress', false);
                if (errEl) { errEl.style.display = 'none'; errEl.textContent = ''; }
                return;
            }
            show('imgLoadProgress', true);
            var elapsedMs = elapsed(snap.model || '');
            var txt = elapsedMs > 0 ? formatDuration(elapsedMs) : '';
            var name = snap.model || '';
            var labelText;
            if (snap.stage && txt) {
                labelText = t('image.load_progress', 'Loading {name}: {stage} ({t})', { name: name, stage: snap.stage, t: txt });
            } else if (snap.stage) {
                labelText = t('imageModels.load_stage', 'Загрузка {name}: {stage}', { name: name, stage: snap.stage });
            } else if (txt) {
                labelText = t('image.load_progress_plain', 'Loading {name} ({t})', { name: name, t: txt });
            } else {
                labelText = t('imageModels.load_name', 'Загрузка {name}', { name: name });
            }
            setText('imgLoadProgressLabel', labelText);
            if (errEl) {
                var errText = String(snap.error || '');
                if (errText) { errEl.textContent = errText; errEl.style.display = 'block'; }
                else { errEl.style.display = 'none'; errEl.textContent = ''; }
            }
            var pct = Number(snap.progressPct);
            var hasPct = !isNaN(pct) && pct > 0;
            show('imgLoadProgressBar', hasPct);
            var fill = el('imgLoadProgressFill');
            if (fill && hasPct) fill.style.width = Math.max(0, Math.min(100, pct)) + '%';
        }

        // apply — один снимок прогресса: DOM, терминальные состояния, перечитка
        // списка моделей (истина о state).
        function apply(data, name) {
            var snap = normalize(data, name);
            if (!snap) {
                stopPolling();
                stopTick();
                state.loadSnap = null;
                state.loadSnapAt = 0;
                state.loadSeenAt = null;
                render(null);
                reloadModels();
                return null;
            }
            state.loadSnap = snap;
            state.loadSnapAt = Date.now();
            if (snap.model && (!state.loadSeenAt || state.loadSeenAt.name !== snap.model)) {
                state.loadSeenAt = { name: snap.model, at: Date.now() - Math.max(0, snap.elapsedMs || 0) };
            }
            render(snap);
            var st = snap.state;
            if (st === 'error' || st === 'failed') {
                stopPolling();
                stopTick();
                state.loadSeenAt = null;
                state.loadError = snap.error || state.loadError;
                toast(t('image.load_failed', 'Failed to load model: {error}', { error: snap.error || t('image.unknown', 'unknown') }), 'error');
                reloadModels();
            } else if (st === 'loaded' || st === 'ready') {
                stopPolling();
                stopTick();
                state.loadSeenAt = null;
                toast(t('image.load_done', 'Model loaded: {name}', { name: name }), 'success');
                reloadModels();
            } else {
                startTick();
            }
            return snap;
        }

        // startPollingFallback — опрос раз в POLL мс, если SSE недоступен.
        function startPollingFallback(name) {
            var backendId = state.selectedBackendId;
            var tick = function () {
                requestBackend(backendId, PROGRESS, { timeoutMs: TIMEOUT }).then(function (data) {
                    apply(data, name);
                }).catch(function (err) {
                    stopPolling();
                    render(null);
                    if (err && !missingEndpoint(err)) reloadModels();
                });
            };
            tick();
            state.loadPoll = { timer: setInterval(tick, POLL), name: name, mode: 'poll' };
        }

        // startPolling — SSE первым (без задержки стадий), с обязательным откатом
        // на polling: EventSource сам закрывается на 4xx/5xx, и страница не должна
        // остаться без прогресса.
        function startPolling(name) {
            stopPolling();
            var backendId = state.selectedBackendId;
            if (typeof EventSource !== 'function') {
                startPollingFallback(name);
                return;
            }
            var es;
            try {
                es = new EventSource(buildProxyUrl(backendId, STREAM));
            } catch (e) {
                startPollingFallback(name);
                return;
            }
            state.loadPoll = { es: es, name: name, timer: null, mode: 'sse' };
            es.onmessage = function (ev) {
                if (!state.loadPoll || state.loadPoll.es !== es) return;
                var data = null;
                try { data = JSON.parse(ev.data); } catch (e2) { return; }
                apply(data, name);
            };
            es.onerror = function () {
                if (typeof EventSource !== 'undefined' && es.readyState === EventSource.CLOSED) {
                    if (!state.loadPoll || state.loadPoll.es !== es) return;
                    try { es.close(); } catch (e3) { /* уже закрыт */ }
                    state.loadPoll = null;
                    startPollingFallback(name);
                }
            };
        }

        function stopPolling() {
            if (state.loadPoll && state.loadPoll.timer) clearInterval(state.loadPoll.timer);
            if (state.loadPoll && state.loadPoll.es) {
                try { state.loadPoll.es.close(); } catch (e) { /* уже закрыт */ }
            }
            state.loadPoll = null;
        }

        return {
            elapsed: elapsed,
            label: label,
            errorFor: errorFor,
            render: render,
            sync: sync,
            apply: apply,
            startPolling: startPolling,
            stopPolling: stopPolling,
            startTick: startTick,
            stopTick: stopTick
        };
    }

    window.ImageLoadProgress = { create: create, isInProgress: isInProgress, normalize: normalize };
})();
