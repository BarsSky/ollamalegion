/**
 * gguf-renderer-actions.js — Backend action handlers (load, unload, cancel, download, HF search).
 *
 * R57.5d (2026-09-03): extracted from webui/js/modules/gguf-renderer.js.
 *
 * Содержит action handlers которые вызываются из delegated click handler
 * (onDetailPanelClick) или из bindings:
 *   - selectBackend(id) — выбор бэкенда
 *   - loadOnSelectedBackend(model) — загрузить модель
 *   - unloadOnSelectedBackend(handle) — выгрузить модель
 *   - deleteOnSelectedBackend(model) — удалить модель
 *   - markLoadingModel / markLoadFailed — busy state tracking
 *   - cancelActiveGeneration(modelName) — отмена генерации
 *   - doHfSearch() — HF search
 *   - quickDownloadHf(model) / viewHfFiles / startDownload / cancelDownload
 *   - deleteDownloadedFile(modelId, filename)
 *   - showInlineHfFileProgress / startDownloadPolling
 *
 * Зависимости:
 *   - window.GgufModule.state, M.refreshDetail, M.refreshBackends (cross-module calls)
 *   - window.GgufModule._ (I18N), M.showToast, M.stripGGUF (from helpers)
 *   - window.GgufApi, window.Api, window.Utils
 *
 * ВАЖНО: т.к. R57.5d — это ВТОРАЯ часть (R57.5d-1 = actions, R57.5d-2 = refresh
 * в следующем коммите), все references на not-yet-extracted функции
 * (refreshDetail, refreshBackends) вызываются через window.GgufModule
 * (после их extract'а в R57.5d-2) или через прямую ссылку.
 *
 * Загружается ДО gguf-renderer.js (в defer-цепочке).
 */
(function() {
    'use strict';

    const M = (window.GgufModule = window.GgufModule || {});

    /**
     * syncBackendToApi — R-MultiHost (2026-10-07): передать выбранный бэкенд в
     * API-клиент, чтобы операции с диском воркера (скачать модель, прогресс,
     * отмена, удалить мусор, активные загрузки) адресовались ИМЕННО ему.
     *
     * Раньше эти операции шли прямым запросом из браузера: URL собирался как
     * http://<host>:<port> из записи бэкенда и уходил с машины оператора в
     * воркер, минуя балансер. Для удалённого воркера это либо не работало
     * (имя контейнера из браузера не резолвится), либо уходило не на тот
     * воркер — например, 13.6 GB модели могли лечь на первую машину.
     */
    function syncBackendToApi(backendId) {
        var api = window.GgufApi;
        if (api && typeof api.setBackendId === 'function') {
            api.setBackendId(backendId || '');
        }
    }
    M._syncBackendToApi = syncBackendToApi;

    // ---- Action handlers ----

    M.selectBackend = function(backendId) {
        const state = M.state;
        if (state.selectedBackendId === backendId) return;
        state.selectedBackendId = backendId;
        // R-MultiHost (2026-10-07): сообщаем API-клиенту, на какой бэкенд
        // адресовать операции с диском (скачивание, прогресс, отмена, чистка).
        // Без этого они уходили прямым запросом из браузера по URL последнего
        // соединения — то есть могли попасть не на тот воркер.
        syncBackendToApi(backendId);
        // Invalidate cached Settings form (R32 #6) для нового бэкенда
        // (cache живёт до явной очистки, но renderSettingsPane() перерисует
        // когда панель будет открыта).
        // R59.8 (2026-09-03): trigger refreshDetail so the right panel actually
        // loads workerInfo / gpuInfo / loadedModels for the new backend.
        // Before this, the detail panel was stuck on the empty state because
        // refreshBackends only redraws the LEFT (backends list), and no one
        // called refreshDetail. Now: redraw list (so the `.active` class
        // moves to the new item) + load backend metrics.
        if (typeof M.updateBackendsList === 'function') M.updateBackendsList();
        if (typeof M.refreshDetail === 'function') M.refreshDetail();
    };

    M.currentBackend = function() {
        const state = M.state;
        if (!state.selectedBackendId) return null;
        return state.registeredBackends.find(function (b) { return b.id === state.selectedBackendId; }) || null;
    };

    // ---- R304 (2026-10-30): донор держит ТОЛЬКО память мастера ----
    //
    // ДОКТРИНА ОПЕРАТОРА: «если бэкенд становится донором, он уже не может
    // подымать свои копии моделей — он становится именно донором мастера и
    // может только делить память с мастером».
    //
    // ЗАЧЕМ ЗДЕСЬ, А НЕ ТОЛЬКО В РАЗМЕТКЕ. Кнопку «Загрузить» на GGUF-странице
    // можно нажать и обойти (delegated click, восстановленная вкладка, вызов из
    // консоли) — блокировка в разметке это удобство, а ОТКАЗ обязан жить в самом
    // действии (loadOnSelectedBackend ниже). Оба места спрашивают один разбор —
    // этот.
    //
    // Источник роли — УЖЕ загруженный список бэкендов: App.context.data (тот же
    // /api/v1/backends, что рисует панель), запасной — state.registeredBackends
    // (GET /api/v1/gguf/backends, там полей роли может не быть). Новый fetch не
    // заводим: пометка не стоит лишнего запроса.
    M.donorMarkFor = function(backendId) {
        const state = M.state || {};
        const id = backendId || state.selectedBackendId || '';
        if (!id) return null;
        const ctx = (typeof window !== 'undefined' && window.App && window.App.context &&
            window.App.context.data && Array.isArray(window.App.context.data.backends))
            ? window.App.context.data.backends : null;
        const list = ctx || [];
        let backend = null;
        for (let i = 0; i < list.length; i++) {
            if (list[i] && list[i].id === id) { backend = list[i]; break; }
        }
        if (!backend) {
            const reg = Array.isArray(state.registeredBackends) ? state.registeredBackends : [];
            for (let j = 0; j < reg.length; j++) {
                if (reg[j] && reg[j].id === id) { backend = reg[j]; break; }
            }
        }
        if (!backend) return null;
        const U = (typeof window !== 'undefined' && window.Utils) ? window.Utils : null;
        return (U && typeof U.donorMark === 'function') ? U.donorMark(backend, list) : null;
    };

    // loadBlockedByDonor — донору нельзя поднимать свои копии (R304).
    M.loadBlockedByDonor = function(backendId) {
        const mark = M.donorMarkFor(backendId);
        return !!(mark && !mark.canLoad);
    };

    /**
     * R66d (2026-09-23): параметры загрузки для balancer API из формы Settings.
     *
     * Раньше этого не было вообще: `loadOnSelectedBackend` вызывал
     * `api.loadModel(handle, model.name, {path})`, то есть НЕ использовал
     * `state.loadOptions`. Весь код синхронизации настроек
     * (`bindSettingsChange`, `syncLoadOptionsFromConfig`, `saveBackendOptions`,
     * `markLoadOptionsCustom`) писал в `state.loadOptions`, но при загрузке
     * значение игнорировалось — модель всегда грузилась с дефолтами cppworker.
     * Симптом: «не могу изменить контекстное окно на большое значение» — в форме
     * 32768, а в VRAM модель с 2048.
     *
     * Ключи — как в balancer.ModelOpRequest (internal/balancer/model_management.go)
     * и в cppworker /api/models/load: contextSize, gpuLayers, batchSize,
     * flashAttn (-1/0/1), useMmap, kvCacheType.
     *
     * ВАЖНО (R66d, вторая итерация): параметры отправляются ТОЛЬКО если
     * пользователь их явно сохранил в Settings — `state._loadOptionsCustom[backendId]`
     * (этот флаг ставит saveBackendOptions при нажатии Save). Иначе возвращаем
     * пустой набор и решение отдаём серверной цепочке
     * «явный запрос > per-model профиль > дефолт cppworker».
     *
     * Почему: `state.loadOptions` инициализируется хардкодом ctxSize=2048
     * (gguf-renderer-state.js), а синхронизация с дефолтами бэкенда происходит
     * только при открытии вкладки Settings. На свежей странице кнопка
     * «Загрузить» отправляла contextSize=2048 и грузила модель с крошечным
     * контекстом вместо дефолта стека (CPPWORKER_CTX_SIZE=32768) — это и
     * выглядело как «контекст не тот / настройки не применяются».
     *
     * @param {string} [backendId] — id бэкенда (ключ для _loadOptionsCustom)
     */
    // R1093: sampling is a per-model recommendation, not a backend setting.
    // Warn at load time when the profile has no recommendation: requests
    // without an explicit client sampling will otherwise use fallback/R249.
    // The check is advisory; it never blocks the load.
    M.warnIfNoSamplingR1093 = function(modelName) {
        var api = (typeof window !== 'undefined') ? window.Api : null;
        var profiles = api && api.cppworkerModelProfiles;
        if (!profiles || typeof profiles.get !== 'function' || !modelName) return;
        var warn = function() {
            var msg = (typeof M._ === 'function')
                ? M._('gguf.sampling_recommendation_missing',
                    'Sampling recommendations are not set for this model. Requests without explicit sampling will use fallback (R249 greedy fallback is possible). Set recommendedSampling in the model profile.')
                : 'Sampling recommendations are not set for this model';
            if (typeof M.showToast === 'function') M.showToast(msg, 'warning');
        };
        profiles.get(modelName).then(function(res) {
            var profile = (res && (res.profile || res)) || {};
            var rec = profile.recommendedSampling;
            var has = !!(rec && (
                (rec.temperature !== undefined && rec.temperature !== null) ||
                (rec.topP !== undefined && rec.topP !== null) ||
                (rec.topK !== undefined && rec.topK !== null)
            ));
            if (!has) warn();
        }).catch(function(err) {
            // No profile for the model means no recommendation either.
            if (/404|not found/i.test(String(err && (err.message || err)))) warn();
        });
    };

    M.buildLoadOptions = function(backendId) {
        const st = M.state || {};
        const lo = st.loadOptions || {};
        var opts = {};
        var custom = !!(st._loadOptionsCustom && backendId && st._loadOptionsCustom[backendId]);
        if (!custom) {
            // Пользователь ничего не сохранял — не навязываем хардкод-дефолты.
            return opts;
        }
        if (typeof lo.ctxSize === 'number' && lo.ctxSize > 0) opts.contextSize = lo.ctxSize;
        if (typeof lo.gpuLayers === 'number') opts.gpuLayers = lo.gpuLayers;
        if (typeof lo.batchSize === 'number' && lo.batchSize > 0) opts.batchSize = lo.batchSize;
        // В форме flashAttn — bool, cppworker/балансер ждут *int (-1=auto, 0=off, 1=on).
        if (typeof lo.flashAttn === 'boolean') opts.flashAttn = lo.flashAttn ? 1 : 0;
        if (typeof lo.useMmap === 'boolean') opts.useMmap = lo.useMmap;
        if (typeof lo.kvCacheType === 'string' && lo.kvCacheType !== '') opts.kvCacheType = lo.kvCacheType;
        return opts;
    };

    M.loadOnSelectedBackend = function(model) {
        const state = M.state;
        const backend = M.currentBackend();
        if (!backend) {
            M.showToast(M._('gguf.no_backend_selected') || 'No backend selected', 'error');
            return;
        }
        // Модель может прийти объектом (карточка локального файла) или строкой.
        var modelName = '';
        var modelPath = null;
        if (model && typeof model === 'object') {
            modelName = model.name || model.model || model.path || '';
            modelPath = model.path || null;
        } else if (typeof model === 'string') {
            modelName = model;
        }
        if (!modelName) {
            M.showToast('loadOnSelectedBackend: model name is empty', 'error');
            return;
        }
        // R304: донор своих копий не поднимает. Это ПОСЛЕДНИЙ уровень перед API:
        // блокировку кнопки в разметке легко обойти (delegated click, вызов из
        // консоли), поэтому отказывает само действие — до markLoadingModel и до
        // любого запроса, иначе строка «модель грузится» висела бы на доноре,
        // которому грузить нечего.
        if (M.loadBlockedByDonor(backend.id)) {
            M.showToast(M._('models.donor_load_blocked') || 'Donor does not load its own model copies', 'error');
            return;
        }
        var handle = backend.id;
        // Mark as loading immediately
        M.markLoadingModel(handle, modelName, modelPath);

        // R66d (2026-09-23): в API уходит КАНОНИЧЕСКОЕ имя модели — без
        // расширения .gguf. cppworker регистрирует загруженную модель как
        // basename(path) без ".gguf", поэтому запрос с расширением приводил к
        // рассинхрону имён: балансер 5 поллов подряд не находил модель в
        // /api/models и объявлял загрузку провалившейся («Ошибка загрузки» в
        // WebUI), хотя cppworker её реально загрузил. Для показа (тосты,
        // карточка) оставляем прежнее имя с расширением.
        var apiModelName = (typeof M.stripGGUF === 'function') ? M.stripGGUF(modelName) : modelName;
        if (!apiModelName) apiModelName = modelName;

        if (typeof M.warnIfNoSamplingR1093 === 'function') {
            M.warnIfNoSamplingR1093(apiModelName);
        }

        var api = window.GgufApi || window.Api;
        var opts = (typeof M.buildLoadOptions === 'function') ? M.buildLoadOptions(handle) : {};

        var onFail = function (errMsg) {
            M.markLoadFailed(handle, modelName, errMsg);
            M.showToast('Load failed: ' + errMsg, 'error');
        };

        // === Основной путь: через балансер ===
        // manageModel → POST /api/v1/backends/{id}/models
        //   * применяет per-model профиль (override-tensors) и переданные параметры,
        //   * сам поллит /api/models/load/progress и корректно переживает
        //     длинную холодную загрузку (per-op timeout 5 мин),
        //   * возвращает {success:false, error} вместо throw — сообщение об
        //     ошибке попадает в UI как есть.
        if (api && typeof api.manageModel === 'function') {
            api.manageModel(handle, 'load', apiModelName, opts)
                .then(function (result) {
                    if (result && result.success === false) {
                        // R395: 202 «ещё грузится» — не ошибка. Балансер честно
                        // сказал, что загрузка продолжается в воркере и статус
                        // надо спросить позже. Раньше этот ответ превращался в
                        // «Load failed: unknown error», а запись «грузится»
                        // оставалась в UI навсегда (жалоба оператора).
                        if (result.stillLoading === true) {
                            M.showToast(M._('gguf.load_still_loading',
                                'Model is still loading on the worker — the status will update automatically'), 'info');
                            M.watchLoadCompletionR395(handle, modelName, result.pollAfterSec);
                            // Статус спросим и сразу: воркер мог уже догрузить.
                            if (typeof M.refreshBackends === 'function') M.refreshBackends();
                            if (typeof M.refreshDetail === 'function') M.refreshDetail();
                            return;
                        }
                        onFail(result.error || 'unknown error');
                        return;
                    }
                    // R395: модель загружена — локальная запись «грузится»
                    // больше не нужна (она и была той строкой со счётчиком,
                    // которая висела рядом с загруженной моделью).
                    M.clearLoadingModel(handle, modelName);
                    M.clearLoadingModel(handle, apiModelName);
                    var detail = (result && (result.message || result.status)) ? ' (' + (result.message || result.status) + ')' : '';
                    M.showToast((M._('gguf.model_loaded') || 'Model loaded: ' + modelName) + detail, 'success');
                    if (typeof M.refreshDetail === 'function') M.refreshDetail();
                    if (typeof M.refreshBackends === 'function') M.refreshBackends();
                })
                .catch(function (err) {
                    onFail((err && err.message) || String(err));
                });
            return;
        }

        // === Fallback: прямой cppworker (старые сборки без balancer-API) ===
        // ВАЖНО: сигнатура GgufApi.loadModel(modelName, options) — раньше сюда
        // передавали (backendId, modelName, {path}), поэтому в cppworker уходило
        // имя бэкенда вместо модели и ctxSize по умолчанию.
        if (typeof api.loadModel !== 'function') {
            M.showToast('loadModel API not available', 'error');
            M.markLoadFailed(handle, modelName, 'API not available');
            return;
        }
        api.loadModel(apiModelName, {
            path: modelPath || '',
            ctxSize: opts.contextSize,
            batchSize: opts.batchSize,
            gpuLayers: opts.gpuLayers,
            flashAttn: opts.flashAttn === undefined ? undefined : (opts.flashAttn !== 0),
            useMmap: opts.useMmap
        })
            .then(function () {
                // R395: тот же инвариант на резервном пути — загрузили, значит
                // локальная запись «грузится» больше не отражает реальность.
                M.clearLoadingModel(handle, modelName);
                M.clearLoadingModel(handle, apiModelName);
                M.showToast(M._('gguf.model_loaded') || 'Model loaded: ' + modelName, 'success');
                if (typeof M.refreshDetail === 'function') M.refreshDetail();
            })
            .catch(function (err) {
                onFail((err && err.message) || String(err));
            });
    };

    // =====================================================================
    // R395 (2026-11-04): локальная запись «модель грузится» обязана исчезать.
    //
    // ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «если загружать модель в gguf models WebUI, то
    // повисает состояние загрузки модели со счётчиком и остаётся, даже если
    // модель уже загружена».
    //
    // ПРИЧИНА 1. markLoadingModel() кладёт запись в state.loadingModels, и её
    // НИКТО не удалял: ни успешная загрузка, ни обновление данных с сервера.
    // Панель деталей и сайдбар рисуют такую запись строкой
    // «Загрузка… Прошло: Ns», где N пересчитывается при каждой перерисовке
    // (её вызывает поллинг загрузок раз в 2 с) — поэтому счётчик рос вечно
    // рядом с уже загруженной моделью.
    //
    // ПРИЧИНА 2. Балансер на «ещё грузится» отвечает 202 +
    // {success:false, stillLoading:true, pollAfterSec:30} (R262) — это НЕ
    // ошибка. WebUI видел success:false, звал markLoadFailed (state='error') и
    // показывал тост «Load failed: unknown error», хотя воркер продолжал
    // грузить модель. Записи в состоянии «error» тоже никто не убирал.
    //
    // ПРАВИЛО ТЕПЕРЬ ОДНО: источник правды о загруженном — сервер. Как только
    // модель появляется в списке загруженных (refreshDetail / refreshBackends),
    // локальная запись удаляется (pruneLoadingModels); успешный ответ
    // manageModel удаляет её сразу (clearLoadingModel), а 202 оставляет запись
    // «грузится» и включает наблюдение (watchLoadCompletionR395).
    // =====================================================================

    /**
     * normModelNameL395 — одно имя для сравнения: basename, без ".gguf", нижний
     * регистр. Модель на диске зовут `Qwen3.8-27B-UD-Q4_K_M.gguf`, а загруженный
     * инстанс — `Qwen3.8-27B-UD-Q4_K_M`, путь может быть `/app/models/…`.
     */
    function normModelNameL395(name) {
        var s = String(name || '').trim();
        if (!s) return '';
        var cut = Math.max(s.lastIndexOf('/'), s.lastIndexOf('\\'));
        if (cut >= 0) s = s.slice(cut + 1);
        s = s.replace(/\.gguf$/i, '');
        return s.toLowerCase();
    }

    /** loadingListFor — локальные записи «грузится» бэкенда (создаёт массив при необходимости). */
    function loadingListFor(backendId) {
        const state = M.state;
        if (!state.loadingModels) state.loadingModels = {};
        if (!state.loadingModels[backendId]) state.loadingModels[backendId] = [];
        return state.loadingModels[backendId];
    }

    /**
     * clearLoadingModel — убрать локальную запись «грузится» конкретной модели.
     * Возвращает число удалённых записей. Рендер не вызывает: вызывающий сам
     * обновляет панель (иначе получился бы цикл refresh → clear → refresh).
     */
    M.clearLoadingModel = function(backendId, name) {
        const state = M.state;
        const arr = state.loadingModels && state.loadingModels[backendId];
        const want = normModelNameL395(name);
        if (!arr || arr.length === 0 || !want) return 0;
        var next = [];
        var removed = 0;
        for (var i = 0; i < arr.length; i++) {
            if (normModelNameL395(arr[i] && arr[i].name) === want) removed++;
            else next.push(arr[i]);
        }
        if (removed > 0) state.loadingModels[backendId] = next;
        return removed;
    };

    /**
     * pruneLoadingModels — убрать записи, которые СЕРВЕР уже считает
     * загруженными. loadedList — массив имён или объектов с полями
     * model/name/path/handle (формы: llamaCpp.loadedModels, gguf/backends.models,
     * ollama.runningModels).
     *
     * СВЕЖУЮ запись (< PRUNE_FRESH_MS_L395) не трогаем сознательно. При
     * перезагрузке модели с ДРУГИМИ параметрами воркер сначала выгружает старый
     * инстанс, и в это короткое окно сервер ещё отдаёт её как loaded. А
     * refreshBackends/refreshDetail вызываются прямо из markLoadingModel — без
     * этого предела бейдж «грузится» исчезал бы сразу после нажатия на уже
     * загруженную модель. Явную очистку по успешному ответу делает
     * clearLoadingModel (там предела нет: сервер уже сказал «загружено»).
     */
    const PRUNE_FRESH_MS_L395 = 10000;

    M.pruneLoadingModels = function(backendId, loadedList) {
        const state = M.state;
        const arr = state.loadingModels && state.loadingModels[backendId];
        if (!arr || arr.length === 0) return 0;
        const list = Array.isArray(loadedList) ? loadedList : [];
        var loaded = Object.create(null);
        for (var i = 0; i < list.length; i++) {
            var it = list[i];
            var raw = (typeof it === 'string')
                ? it
                : (it && (it.model || it.name || it.path || it.handle));
            var k = normModelNameL395(raw);
            if (k) loaded[k] = true;
        }
        var next = [];
        var removed = 0;
        const now = Date.now();
        for (var j = 0; j < arr.length; j++) {
            // R1218: an error is a terminal load state and must not live in the
            // "loaded models" pane forever. The toast/log keeps the reason; a
            // server refresh is the event that removes the terminal row.
            if (arr[j] && arr[j].state === 'error') {
                removed++;
                continue;
            }
            var km = normModelNameL395(arr[j] && arr[j].name);
            if (!km || !loaded[km]) { next.push(arr[j]); continue; }
            // Свежая запись — ещё не факт, что сервер говорит про неё (см. выше).
            var startedMs = arr[j] && arr[j].loadingStartedAt ? Date.parse(arr[j].loadingStartedAt) : 0;
            if (startedMs && (now - startedMs) < PRUNE_FRESH_MS_L395) { next.push(arr[j]); continue; }
            removed++;
        }
        if (removed > 0) state.loadingModels[backendId] = next;
        return removed;
    };

    /**
     * watchLoadCompletionR395 — «ещё грузится» (202 от балансера): не ошибка,
     * а долгая работа. Держим запись «грузится» и периодически спрашиваем
     * сервер; как только модель появится в загруженных, pruneLoadingModels
     * уберёт запись, а наблюдение остановится само (записи больше нет).
     */
    M.watchLoadCompletionR395 = function(backendId, modelName, pollAfterSec) {
        const state = M.state;
        if (!state._loadWatchR395) state._loadWatchR395 = Object.create(null);
        const want = normModelNameL395(modelName);
        const key = String(backendId) + '|' + want;
        if (state._loadWatchR395[key]) return; // уже наблюдаем за этой моделью
        const delay = Math.max(5, Number(pollAfterSec) || 30) * 1000;
        var attempts = 0;
        function isPending() {
            const arr = state.loadingModels && state.loadingModels[backendId];
            if (!arr || arr.length === 0) return false;
            for (var i = 0; i < arr.length; i++) {
                if (normModelNameL395(arr[i] && arr[i].name) !== want) continue;
                // R1222: a terminal failure is finished; do not keep polling it.
                if (arr[i] && (arr[i].state === 'error' || arr[i].state === 'failed')) continue;
                return true;
            }
            return false;
        }
        function tick() {
            delete state._loadWatchR395[key];
            if (!isPending()) return; // модель уже признана загруженной
            if (typeof M.refreshBackends === 'function') M.refreshBackends();
            if (typeof M.refreshDetail === 'function') M.refreshDetail();
            attempts++;
            // Час наблюдения: дальше это уже не «долгая загрузка», а что-то
            // другое (воркер пропал) — не крутим таймер вечно.
            if (attempts < 120) {
                state._loadWatchR395[key] = setTimeout(tick, delay);
            }
        }
        state._loadWatchR395[key] = setTimeout(tick, delay);
    };

    M.markLoadingModel = function(backendId, name, path) {
        const state = M.state;
        const arr = loadingListFor(backendId);
        const want = normModelNameL395(name);
        // R395: повторный клик по той же модели перезапускает отсчёт, а не
        // добавляет вторую строку — иначе в списке копились дубли «грузится».
        for (var i = 0; i < arr.length; i++) {
            if (normModelNameL395(arr[i] && arr[i].name) === want) {
                arr[i].state = 'loading';
                arr[i].error = '';
                arr[i].loadingStartedAt = new Date().toISOString();
                arr[i].elapsedMs = 0;
                if (typeof M.refreshBackends === 'function') M.refreshBackends();
                if (typeof M.refreshDetail === 'function') M.refreshDetail();
                return;
            }
        }
        arr.push({
            name: name,
            path: path,
            state: 'loading',
            loadingStartedAt: new Date().toISOString(),
            elapsedMs: 0
        });
        if (typeof M.refreshBackends === 'function') M.refreshBackends();
        if (typeof M.refreshDetail === 'function') M.refreshDetail();
    };

    M.markLoadFailed = function(backendId, name, errMsg) {
        const state = M.state;
        if (state.loadingModels && state.loadingModels[backendId]) {
            // R395: сравнение каноническое (без пути/расширения/регистра) — иначе
            // запись, созданная по имени файла, не находилась по имени без .gguf,
            // и строка «Загрузка… Ns» продолжала тикать уже после ошибки.
            const want = normModelNameL395(name);
            const item = state.loadingModels[backendId].find(function (lm) {
                return normModelNameL395(lm && lm.name) === want;
            });
            if (item) {
                item.state = 'error';
                // R395: фиксируем момент неудачи — по нему рендер больше не
                // показывает растущий счётчик «прошло N s» у ошибки.
                item.finishedAt = new Date().toISOString();
            }
        }
        // R1222: cancel the 202-completion watcher for this model. Without this
        // a failed load could keep a timer alive until the next refresh/prune.
        if (state._loadWatchR395) {
            const watchKey = String(backendId) + '|' + normModelNameL395(name);
            if (state._loadWatchR395[watchKey]) {
                clearTimeout(state._loadWatchR395[watchKey]);
                delete state._loadWatchR395[watchKey];
            }
        }
        if (errMsg && typeof M.addLog === 'function') M.addLog('Load failed: ' + name + ' — ' + errMsg, 'error');
        if (typeof M.refreshBackends === 'function') M.refreshBackends();
        if (typeof M.refreshDetail === 'function') M.refreshDetail();
    };

    // =====================================================================
    // Выгрузка модели: состояние «выгружается» (2026-10-03)
    //
    // ЗАЧЕМ: UnloadModel в cppworker — синхронная операция, и на больших
    // моделях освобождение VRAM/mmap занимает десятки секунд. Всё это время
    // UI не показывал НИЧЕГО: модель либо ещё висела в списке загруженных без
    // признаков жизни, либо уже исчезала из него (cppworker удаляет запись из
    // реестра в начале выгрузки) — и оператор не понимал, идёт работа или
    // интерфейс завис. Теперь нажатие кнопки сразу рисует состояние
    // «Выгружается… (Ns)» и блокирует повторную выгрузку.
    //
    // ПОЧЕМУ В UI, А НЕ С СЕРВЕРА: у cppworker нет состояния unloading (есть
    // только loaded/loading/error/unloaded), а FreeModel() не сообщает
    // прогресс. Рисовать «примерно 40%» было бы выдумкой; честный минимум —
    // факт выгрузки + прошедшее время, как это уже сделано для загрузки.
    // =====================================================================

    function unloadingState() {
        const state = M.state;
        if (!state.unloadingModels) state.unloadingModels = {};
        return state.unloadingModels;
    }

    /** Список выгружаемых моделей бэкенда: [{name, handle, startedAt}]. */
    M.unloadingList = function(backendId) {
        const map = unloadingState();
        return (backendId && map[backendId]) || [];
    };

    /** Идёт ли выгрузка конкретной модели (сравниваем и handle, и имя). */
    M.isUnloading = function(backendId, handle) {
        const want = String(handle || '');
        if (!want) return false;
        return M.unloadingList(backendId).some(function(item) {
            return item.handle === want || item.name === want;
        });
    };

    /** Перерисовка состояния выгрузки без сетевых запросов (для таймера). */
    function repaintUnloading() {
        if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane();
        if (typeof M.updateBackendsList === 'function') M.updateBackendsList();
    }

    /**
     * Таймер выгрузки: раз в секунду перерисовывает панель, чтобы счётчик
     * времени рос. Живёт только пока есть хотя бы одна выгрузка — иначе это
     * был бы вечный setInterval на пустом месте.
     */
    function syncUnloadingTimer() {
        const state = M.state;
        const map = unloadingState();
        const any = Object.keys(map).some(function(k) { return (map[k] || []).length > 0; });
        if (any && !state._unloadingTimer) {
            state._unloadingTimer = setInterval(repaintUnloading, 1000);
        } else if (!any && state._unloadingTimer) {
            clearInterval(state._unloadingTimer);
            state._unloadingTimer = null;
        }
    }

    /**
     * Отметить начало выгрузки модели.
     *
     * Идемпотентно: повторный вызов для той же модели НЕ сбрасывает startedAt
     * (иначе таймер начинал бы отсчёт заново при каждом перерисовывании) и не
     * создаёт дубликат записи.
     */
    M.markUnloading = function(backendId, handle) {
        if (!backendId || !handle) return false;
        const map = unloadingState();
        if (!map[backendId]) map[backendId] = [];
        if (!M.isUnloading(backendId, handle)) {
            map[backendId].push({
                // name — то, что показываем оператору, handle — то, чем адресуем
                // модель в API (у cppworker это путь/имя файла).
                name: String(handle),
                handle: String(handle),
                startedAt: Date.now()
            });
        }
        syncUnloadingTimer();
        repaintUnloading();
        return true;
    };

    /** Снять отметку выгрузки (успех, ошибка, отказ, отмена). */
    M.clearUnloading = function(backendId, handle) {
        const map = unloadingState();
        if (backendId && map[backendId]) {
            map[backendId] = map[backendId].filter(function(item) {
                return item.handle !== handle && item.name !== handle;
            });
        }
        syncUnloadingTimer();
        repaintUnloading();
        return true;
    };

    M.unloadOnSelectedBackend = function(handle, force) {
        const backend = M.currentBackend();
        if (!backend) {
            M.showToast(M._('gguf.no_backend_selected') || 'No backend selected', 'error');
            return;
        }
        var api = window.GgufApi || window.Api;
        if (typeof api.unloadModel !== 'function') {
            M.showToast('unloadModel API not available', 'error');
            return;
        }
        // Повторный клик по «Выгрузить» (в том числе по другой карточке той же
        // модели) не должен запускать вторую выгрузку: cppworker ответил бы
        // «model not found», и оператор увидел бы ошибку там, где всё идёт.
        if (M.isUnloading(backend.id, handle)) {
            M.showToast(M._('gguf.unload_in_progress', 'Выгрузка этой модели уже идёт') ||
                'Unload is already in progress', 'info');
            return;
        }
        // R66c (2026-09-22): force=true выгружает ЗАНЯТУЮ модель.
        //
        // cppworker отказывает в unload, если по модели есть активные
        // inference-запросы: 409 + "model is busy with active inference
        // requests", и принимает ?force=true (обрывает генерации). Раньше
        // балансер этот флаг не прокидывал, и в UI не было никакого выхода:
        // пользователь видел "Unload failed: ... busy" и модель оставалась
        // в VRAM. Теперь на busy предлагаем подтверждение и повторяем с force.
        M.markUnloading(backend.id, handle);
        return api.unloadModel(backend.id, handle, force ? { force: true } : {})
            .then(function (result) {
                if (result && result.success === false) {
                    // Отказ — это НЕ выгрузка: снимаем состояние сразу, иначе
                    // карточка «Выгружается…» висела бы на живой модели.
                    M.clearUnloading(backend.id, handle);
                    if (result.retryWithForce || result.busy || result.status === 409) {
                        var msg = M._('gguf.confirm_unload_force');
                        if (typeof confirm !== 'function' || !confirm(msg)) return;
                        return M.unloadOnSelectedBackend(handle, true);
                    }
                    M.showToast('Unload failed: ' + (result.error || 'unknown error'), 'error');
                    return;
                }
                M.clearUnloading(backend.id, handle);
                M.showToast(M._('gguf.model_unloaded') || 'Model unloaded', 'success');
                if (typeof M.refreshDetail === 'function') M.refreshDetail();
                if (typeof M.refreshBackends === 'function') M.refreshBackends();
            })
            .catch(function (err) {
                M.clearUnloading(backend.id, handle);
                M.showToast('Unload failed: ' + ((err && err.message) || err), 'error');
            });
    };

    /**
     * shareOnSelectedBackend — R89: перенести модель на другой бэкенд.
     *
     * Зачем: на второй машине модель часто отсутствует, и качать те же гигабайты
     * из HuggingFace заново бессмысленно — балансер стримит файл с того узла, где
     * он уже лежит. UI (выбор целей + прогресс) живёт в modules/model-share.js.
     */
    M.shareOnSelectedBackend = function(model) {
        const backend = M.currentBackend();
        if (!backend) {
            M.showToast(M._('gguf.no_backend_selected') || 'No backend selected', 'error');
            return;
        }
        var modelName = (model && typeof model === 'object') ? (model.name || model.path) : model;
        if (!modelName) {
            M.showToast('shareOnSelectedBackend: model name is empty', 'error');
            return;
        }
        if (!window.ModelShare || typeof window.ModelShare.open !== 'function') {
            M.showToast('ModelShare is not available', 'error');
            return;
        }
        window.ModelShare.open({ backendId: backend.id, model: modelName, kind: 'text' });
    };

    M.deleteOnSelectedBackend = function(model) {
        const backend = M.currentBackend();
        if (!backend) {
            M.showToast(M._('gguf.no_backend_selected') || 'No backend selected', 'error');
            return;
        }
        var modelName = (model && typeof model === 'object') ? (model.name || model.path) : model;
        if (!modelName) {
            M.showToast('deleteOnSelectedBackend: model name is empty', 'error');
            return;
        }
        if (!confirm(M._('gguf.confirm_delete_model', { name: modelName }) ||
                      'Delete model ' + modelName + '?')) return;
        var api = window.GgufApi || window.Api;
        // R66d (2026-09-23): БАГ — здесь проверялось `api.deleteModel`, которого у
        // GgufApi НЕТ (есть deleteModelOnBackend / deleteModelAt /
        // deleteModelViaBackend). Кнопка удаления модели всегда показывала тост
        // "deleteModel API not available" и ничего не удаляла.
        if (typeof api.deleteModelOnBackend !== 'function') {
            M.showToast('GgufApi.deleteModelOnBackend is not available', 'error');
            return;
        }
        api.deleteModelOnBackend(backend.id, modelName)
            .then(function (result) {
                if (result && result.success === false) {
                    M.showToast('Delete failed: ' + (result.error || 'unknown error'), 'error');
                    return;
                }
                M.showToast(M._('gguf.model_deleted') || 'Model deleted', 'success');
                if (typeof M.refreshDetail === 'function') M.refreshDetail();
                if (typeof M.refreshBackends === 'function') M.refreshBackends();
            })
            .catch(function (err) {
                M.showToast('Delete failed: ' + ((err && err.message) || err), 'error');
            });
    };

    M.cancelActiveGeneration = function(modelName) {
        const state = M.state;
        const backend = M.currentBackend();
        if (!backend) return;
        var api = window.GgufApi || window.Api;
        if (typeof api.cancelGeneration !== 'function') {
            M.showToast('cancelGeneration API not available', 'error');
            return;
        }
        api.cancelGeneration(backend.id, modelName)
            .then(function () {
                M.showToast(M._('gguf.generation_cancelled') || 'Generation cancelled', 'info');
                if (typeof M.refreshActiveQueriesPolling === 'function') M.refreshActiveQueriesPolling();
            })
            .catch(function (err) {
                M.showToast('Cancel failed: ' + ((err && err.message) || err), 'error');
            });
    };

    // ---- HF search actions ----

    /**
     * Translate GgufApi error → user-friendly title + hint.
     * Использует err.code, который ставит и request(), и requestViaBackend().
     * Возвращает {title, hint, toastKind}.
     */
    function formatHfError(err) {
        const code = err && err.code;
        const baseHint = err && err.message ? String(err.message) : '';
        switch (code) {
            case 'auth_required':
                return {
                    title: 'HuggingFace token required',
                    hint: 'Save your HF token in the bar above (gated or private repo).',
                    toastKind: 'warn'
                };
            case 'not_found':
                return {
                    title: 'Model or repo not found',
                    hint: baseHint || 'No such repository on HuggingFace Hub.',
                    toastKind: 'warn'
                };
            case 'rate_limited':
                return {
                    title: 'HuggingFace rate limit',
                    hint: 'Add an HF token (free account lifts limits) and try again in a minute.',
                    toastKind: 'warn'
                };
            case 'timeout':
                return {
                    title: 'cppworker is not responding',
                    hint: baseHint,
                    toastKind: 'error'
                };
            case 'server_error':
                return {
                    title: 'cppworker error',
                    hint: baseHint || 'Backend returned 5xx. Check cppworker logs.',
                    toastKind: 'error'
                };
            case 'network':
                return {
                    title: 'Network error',
                    hint: baseHint || 'Check connection to cppworker.',
                    toastKind: 'error'
                };
            default:
                return {
                    title: 'HF search failed',
                    hint: baseHint,
                    toastKind: 'error'
                };
        }
    }

    M.doHfSearch = function() {
        const state = M.state;
        if (state.hfSearching) return;
        if (!state.hfSearchQuery || state.hfSearchQuery.trim().length < 2) {
            M.showToast(M._('gguf.hf_query_too_short') || 'Query too short (min 2 chars)', 'warn');
            return;
        }
        state.hfSearching = true;
        if (typeof M.refreshDetail === 'function') M.refreshDetail();
        var api = window.GgufApi || window.Api;
        var q = state.hfSearchQuery.trim();
        // R65-FIX (2026-09-16): GgufApi называет метод searchModels, не hfSearch.
        // Старое имя заставляло всегда срабатывать guard "API not available".
        if (typeof api.searchModels !== 'function') {
            state.hfSearching = false;
            M.showToast('GgufApi.searchModels is not available', 'error');
            return;
        }
        api.searchModels(q, 20)
            .then(function (resp) {
                // R66.2 (2026-09-16): cppworker возвращает {count, query, results: [...]}.
                // Если записать весь объект в state.hfSearchResults, .filter() падает
                // с TypeError "filter is not a function" → "infinite loading".
                // Берём только массив results (или пустой массив если формат неожиданный).
                var arr = (resp && Array.isArray(resp.results)) ? resp.results :
                          (Array.isArray(resp) ? resp : []);
                state.hfSearchResults = arr;
                state.hfSearching = false;
                state.hfLastError = null;
                if (typeof M.refreshDetail === 'function') M.refreshDetail();
            })
            .catch(function (err) {
                state.hfSearching = false;
                const formatted = formatHfError(err);
                state.hfLastError = { title: formatted.title, hint: formatted.hint };
                if (typeof M.showToast === 'function') {
                    M.showToast(formatted.title + ': ' + formatted.hint, formatted.toastKind);
                }
                if (typeof M.refreshDetail === 'function') M.refreshDetail();
            });
    };

    M.quickDownloadHf = function(model) {
        // R66.3 (2026-09-16): раньше вызов "Скачать рекомендуемое" просто открывал
        // список файлов (viewHfFiles). Это вводило в заблуждение — кнопка с молнией
        // намекает на немедленное скачивание, а на деле требовала ещё один клик.
        // Теперь: если у модели есть recommended файл (cppworker возвращает поле
        // recommended в результатах search), сразу стартуем скачивание. Иначе —
        // fallback на список файлов (например, для моделей без GGUF-тегов).
        if (model && model.recommended) {
            if (typeof M.startDownload === 'function') {
                M.startDownload(model.id, model.recommended);
                return;
            }
        }
        if (typeof M.viewHfFiles === 'function') M.viewHfFiles(model);
    };

    M.viewHfFiles = function(model) {
        const state = M.state;
        if (!model || !model.id) {
            M.showToast('No model selected', 'error');
            return;
        }
        state.hfSearchSelected = model;
        state.hfModelFiles = [];
        if (typeof M.refreshDetail === 'function') M.refreshDetail();
        var api = window.GgufApi || window.Api;
        // R65-FIX (2026-09-16): GgufApi.listModelFiles, не hfListFiles.
        if (typeof api.listModelFiles !== 'function') {
            M.showToast('GgufApi.listModelFiles is not available', 'error');
            return;
        }
        api.listModelFiles(model.id)
            .then(function (resp) {
                // R66.2 (2026-09-16): cppworker возвращает {count, modelId, files: [...]}.
                var arr = (resp && Array.isArray(resp.files)) ? resp.files :
                          (Array.isArray(resp) ? resp : []);
                state.hfModelFiles = arr;
                if (typeof M.refreshDetail === 'function') M.refreshDetail();
            })
            .catch(function (err) {
                M.showToast('HF list files failed: ' + ((err && err.message) || err), 'error');
            });
    };

    M.startDownload = function(modelId, filename) {
        const state = M.state;
        if (!state.activeDownloads) state.activeDownloads = [];
        state.activeDownloads.push({ modelId: modelId, filename: filename, startedAt: Date.now() });
        if (typeof M.startDownloadPolling === 'function') M.startDownloadPolling();
        var api = window.GgufApi || window.Api;
        // R65-FIX (2026-09-16): GgufApi.startDownload, не hfDownload.
        if (typeof api.startDownload !== 'function') {
            M.showToast('GgufApi.startDownload is not available', 'error');
            return;
        }
        api.startDownload(modelId, filename)
            .then(function () {
                M.showToast(M._('gguf.download_started') || 'Download started: ' + filename, 'success');
                if (typeof M.refreshActiveDownloads === 'function') M.refreshActiveDownloads();
            })
            .catch(function (err) {
                M.showToast('Download failed: ' + ((err && err.message) || err), 'error');
                state.activeDownloads = state.activeDownloads.filter(function (d) {
                    return !(d.modelId === modelId && d.filename === filename);
                });
                if (typeof M.refreshActiveDownloads === 'function') M.refreshActiveDownloads();
            });
    };

    M.cancelDownload = function(modelId, filename) {
        var api = window.GgufApi || window.Api;
        // R66d (2026-09-23): БАГ — проверялось `api.hfCancel`, которого нет
        // (метод называется cancelDownload, см. gguf-api.js:401). Кнопка Cancel у
        // загрузки всегда показывала "hfCancel API not available", и отменить
        // скачивание из UI было нельзя.
        if (typeof api.cancelDownload !== 'function') {
            M.showToast('GgufApi.cancelDownload is not available', 'error');
            return;
        }
        api.cancelDownload(modelId, filename)
            .then(function () {
                M.showToast(M._('gguf.download_cancelled') || 'Download cancelled', 'info');
                if (typeof M.refreshActiveDownloads === 'function') M.refreshActiveDownloads();
            })
            .catch(function (err) {
                M.showToast('Cancel failed: ' + ((err && err.message) || err), 'error');
            });
    };

    M.deleteDownloadedFile = function(modelId, filename) {
        const state = M.state;
        if (!confirm(M._('gguf.confirm_delete_file', { name: filename }) ||
                      'Delete ' + filename + '?')) return;
        var api = window.GgufApi || window.Api;
        // R66.4 (2026-09-16): правильное имя метода — deleteDownload, не hfDelete.
        if (typeof api.deleteDownload !== 'function') {
            M.showToast('GgufApi.deleteDownload is not available', 'error');
            return;
        }
        api.deleteDownload(modelId, filename)
            .then(function (resp) {
                if (resp && resp.status === 'noop') {
                    M.showToast(M._('gguf.file_not_found') || 'File not found (already deleted?)', 'info');
                } else {
                    var freed = (resp && resp.result && resp.result.bytesFreed) || 0;
                    var msg = M._('gguf.file_deleted') || 'File deleted';
                    if (freed > 0) {
                        msg += '. ' + (M._('gguf.disk_freed', { size: formatBytesShort(freed) }) || ('Disk freed: ' + formatBytesShort(freed)));
                    }
                    M.showToast(msg, 'success');
                }
                // Удаляем из обоих списков — activeDownloads + downloadHistory + orphanDownloads
                state.activeDownloads = (state.activeDownloads || []).filter(function (d) {
                    return !(d.modelId === modelId && d.filename === filename);
                });
                state.downloadHistory = (state.downloadHistory || []).filter(function (d) {
                    return !(d.modelId === modelId && d.filename === filename);
                });
                state.orphanDownloads = (state.orphanDownloads || []).filter(function (d) {
                    return d.filename !== filename;
                });
                // R930: обновить счётчик в шапке, если удалили orphan-файл.
                if (typeof M.updateOrphanSummaryR930 === 'function') M.updateOrphanSummaryR930();
                if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane();
            })
            .catch(function (err) {
                M.showToast('Delete failed: ' + ((err && err.message) || err), 'error');
            });
    };

    // R66.4 (2026-09-16): пакетное удаление всех orphan .download файлов.
    // Полезно когда на диске скопилось несколько недокачанных файлов и пользователь
    // хочет разом всё почистить. Последовательно вызывает deleteDownload для каждого.
    M.cleanupAllOrphans = function() {
        const state = M.state;
        var orphans = state.orphanDownloads || [];
        if (orphans.length === 0) {
            M.showToast(M._('gguf.no_orphans_to_cleanup') || 'No residual files', 'info');
            return;
        }
        var totalSize = orphans.reduce(function (s, o) { return s + (o.size || 0); }, 0);
        var msg = (M._('gguf.confirm_cleanup_all_orphans', { count: orphans.length, size: formatBytesShort(totalSize) }) ||
                  ('Delete ' + orphans.length + ' residual files (' + formatBytesShort(totalSize) + ')?'));
        if (!confirm(msg)) return;
        var api = window.GgufApi || window.Api;
        if (typeof api.deleteDownload !== 'function') {
            M.showToast('GgufApi.deleteDownload is not available', 'error');
            return;
        }
        // Последовательно — параллельные DELETE могут нагрузить cppworker.
        // Каждый callback уменьшает state.orphanDownloads и обновляет UI.
        var totalFreed = 0;
        var i = 0;
        function next() {
            if (i >= orphans.length) {
                M.showToast(M._('gguf.disk_freed', { size: formatBytesShort(totalFreed) }) ||
                            ('Freed ' + formatBytesShort(totalFreed)), 'success');
                if (typeof M.updateOrphanSummaryR930 === 'function') M.updateOrphanSummaryR930();
                if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane();
                return;
            }
            var o = orphans[i++];
            api.deleteDownload('', o.filename)
                .then(function (resp) {
                    if (resp && resp.result && resp.result.bytesFreed) totalFreed += resp.result.bytesFreed;
                    state.orphanDownloads = (state.orphanDownloads || []).filter(function (d) {
                        return d.filename !== o.filename;
                    });
                    if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane();
                })
                .catch(function () {
                    // Продолжаем даже если один файл не удалился
                })
                .then(next);
        }
        next();
    };

    // Local helper для красивого показа freed size
    function formatBytesShort(b) {
        if (!b || b === 0) return '0 B';
        var u = ['B', 'KB', 'MB', 'GB', 'TB'];
        var i = Math.floor(Math.log(b) / Math.log(1024));
        return (b / Math.pow(1024, i)).toFixed(i > 0 ? 1 : 0) + ' ' + u[i];
    }
})();
