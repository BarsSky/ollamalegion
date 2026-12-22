/**
 * gguf-renderer-refresh.js — Data refresh + active queries polling.
 *
 * R57.5d-2 (2026-09-03): extracted from webui/js/modules/gguf-renderer.js.
 *
 * Содержит функции periodic refresh:
 *   - refreshBackends() — обновить список бэкендов
 *   - updateBackendsList() — DOM-only update левой панели
 *   - refreshDetail() — обновить выбранный бэкенд
 *   - startActiveQueriesPolling() / stopActiveQueriesPolling()
 *   - refreshActiveQueriesPolling() — forced refresh (cross-tab sync)
 *   - startDownloadPolling() / stopDownloadPolling()
 *   - refreshActiveDownloads() — обновить активные загрузки
 *   - updateDetailLoading() / refreshDetailPanel() / refreshDetailPane()
 *
 * Зависимости:
 *   - window.GgufModule.state, M.renderBackendsList, M.renderDetailPanel
 *   - window.GgufApi, window.Api, window.Utils
 *
 * Загружается ДО gguf-renderer.js (в defer-цепочке).
 */
(function() {
    'use strict';

    const M = (window.GgufModule = window.GgufModule || {});

    // ---- R708: нормализация строки дискового инвентаря -----------------------
    //
    // ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. /api/models/files — «вся meta для UI» (R60.3), и
    // R708 добавил туда раскладку KV. Пока строки собирались ЛИТЕРАЛОМ в двух
    // местах (fetchDiskModelsAsync и rescanBackendModels), любое новое поле
    // приходилось протаскивать дважды, а забытое второе место выглядит как
    // «воркер не отдаёт» — ровно класс R674 (поле передали, но фабрика его не
    // прочитала). Нормализация теперь одна, и её проверяет node-тест
    // webui/tests/gguf-kv-plan-r708.test.js.
    //
    // ВАЖНО: отсутствующее поле НЕ подставляется нулём/пустой строкой.
    // Отсутствие раскладки — это состояние «старый воркер», и карточка обязана
    // промолчать, а не нарисовать «0 слоёв».
    const DISK_KV_PLAN_FIELDS = [
        'kv_plan_source', 'kv_plan_exact',
        'kv_layers', 'kv_global_layers', 'kv_swa_layers', 'kv_swa_window',
        // Ширины классов: глобальный класс — под именами /api/models (R660/R705),
        // оконный — под именами R707. Один источник — WireKVPlanFieldsR707.
        'head_dim_k', 'head_dim_v', 'n_kv_heads',
        'head_dim_swa', 'head_dim_swa_v', 'n_kv_heads_swa'
    ];

    function normalizeDiskModelRow(f) {
        f = f || {};
        const row = {
            name: f.name || '-',
            size: typeof f.size === 'number' ? f.size : (f.sizeBytes || 0),
            quantization: f.quantization || '',
            state: 'available', // не загружена
            path: f.path || ''
        };
        DISK_KV_PLAN_FIELDS.forEach(function (k) {
            if (f[k] !== undefined && f[k] !== null && f[k] !== '') row[k] = f[k];
        });
        return row;
    }
    M.normalizeDiskModelRow = normalizeDiskModelRow;

    // ---- Disk-models fallback (R60.5) ----
    // Асинхронная догрузка списка .gguf файлов на диске через /api/models/files
    // (R60.3 endpoint). Используется когда state.localModels пуст (нет загруженных
    // моделей), чтобы вкладка «Модели» не выглядела пустой.
    let _diskFetchInFlight = new Set(); // debounce: backendId, чтобы не спамить
    function fetchDiskModelsAsync(backendId, state, opts) {
        if (_diskFetchInFlight.has(backendId)) return;
        _diskFetchInFlight.add(backendId);
        const force = !!(opts && opts.force);
        // R688: пересборка после ответа диска — автоматическая, если её затребовал
        // автоматический проход (refreshDetail с {auto:true}). Иначе (явная
        // проверка каталога кнопкой) — перерисовываем сразу.
        const auto = !!(opts && opts.auto);
        const tick = (state && state._diskFetchTick) || 0;
        if (state) state._diskFetchTick = tick + 1;
        if (typeof window.GgufApi === 'undefined' || typeof window.GgufApi.listLocalModelsViaBackend !== 'function') {
            _diskFetchInFlight.delete(backendId);
            return;
        }
        window.GgufApi.listLocalModelsViaBackend(backendId)
            .then(function (filesBody) {
                // R60.3 /api/models/files: {count, dir, files: [{name, size, quantization, ...}],
                //                          scannedAt, changedAt, added, removed, dirError}
                const files = (filesBody && Array.isArray(filesBody.files)) ? filesBody.files : [];
                // Normalize: webui renderModelsPane ожидает объекты с полями
                // {name, size, quantization, state}. У файлов state всегда
                // "available" (не загружен). R708: нормализация — одна функция
                // (normalizeDiskModelRow), раскладка KV едет вместе с ней.
                const normalized = files.map(normalizeDiskModelRow);
                // R93 (2026-10-09): ПУСТОЙ ответ применяем тоже.
                //
                // Было: `if (files.length === 0) return;` — список, который
                // приехал раньше, оставался на экране, и WebUI показывал модели,
                // которых на диске уже нет (живой случай: каталог моделей был
                // bind-mount'ом, его удалили, воркер отдаёт count=0 + dirError, а
                // карточки «Qwen3-Instruct…», «Qwen3.8-27B…», «gemma…» продолжали
                // рисоваться до перезапуска контейнера). Теперь ответ воркера —
                // источник истины: пусто значит пусто.
                // R116 (2026-10-14): СЛИЯНИЕ, а не замена.
                //
                // ЗАЧЕМ. Дисковый ответ теперь запрашивается ВСЕГДА (а не только
                // когда нет загруженных), поэтому он обязан ДОПОЛНЯТЬ уже
                // известный список, а не стирать его. Живая жалоба: «загрузил одну
                // модель — остальные исчезли со страницы GGUF»; наивное «грузить
                // всегда» без слияния ловится тестом gguf-refresh-resilience
                // («localModels не заполнены»), потому что пустой/частичный ответ
                // затирал список, собранный из загруженных моделей.
                //
                // ПРАВИЛО, которое при этом сохраняем (R93): ответ воркера —
                // источник истины по СОСТАВУ ФАЙЛОВ. Удалённый с диска файл
                // исчезает; к дисковому списку добавляются только ЗАГРУЖЕННЫЕ
                // модели, которых в нём нет (они по определению существуют).
                // R137 (2026-10-16): слияние по НОРМАЛИЗОВАННОМУ имени (без .gguf).
                //
                // ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «во вкладке модели одна и та же модель
                // появилась дважды, но с разными именами — Qwen3.8-27B-UD-Q4_K_M и
                // Qwen3.8-27B-UD-Q4_K_M.gguf». Причина: сравнение имён КАК ЕСТЬ:
                // файл на диске называется с расширением, загруженный инстанс — без,
                // поэтому «уже известная» модель добавлялась вторым рядом.
                //
                // Совпавший дисковый ряд помечаем загруженным и запоминаем handle
                // ИНСТАНСА: иначе действие «Выгрузить» уходит в API с именем файла и
                // получает 404 «model not currently loaded» (тот же класс, что и
                // профиль модели, R136).
                const merged = mergeModelRows(normalized, state.loadedModels || []);

                if (force || state.localModels.length === 0 || state._diskFetchTick > tick) {
                    state.localModels = merged;
                    // R825: список собран для ЭТОГО бэкенда — метка нужна, чтобы
                    // следующий проход не счёл его чужим и не подменил панель.
                    state.localModelsFor = backendId;
                }
                // Свежесть инвентаря и причина пустоты — оператору, а не только в лог.
                state.diskInventory = state.diskInventory || {};
                state.diskInventory[backendId] = {
                    count: files.length,
                    dir: (filesBody && filesBody.dir) || '',
                    scannedAt: (filesBody && filesBody.scannedAt) || '',
                    changedAt: (filesBody && filesBody.changedAt) || '',
                    added: (filesBody && Array.isArray(filesBody.added)) ? filesBody.added : [],
                    removed: (filesBody && Array.isArray(filesBody.removed)) ? filesBody.removed : [],
                    dirError: (filesBody && filesBody.dirError) || '',
                    rescanTtlSec: (filesBody && filesBody.rescanTtlSec) || 0,
                    fetchedAt: Date.now(),
                    error: ''
                };
                // Force re-render detail pane.
                if (typeof M.refreshDetailPanel === 'function') {
                    M.refreshDetailPanel({ auto: auto });
                }
            })
            .catch(function (err) {
                // R93: сбой ТРАНСПОРТА — это не «файлов нет». Список не чистим
                // (иначе моргнувшая сеть выглядела бы как удалённые модели), но
                // помечаем, что проверка не удалась.
                if (state) {
                    state.diskInventory = state.diskInventory || {};
                    state.diskInventory[backendId] = Object.assign({}, state.diskInventory[backendId] || {}, {
                        error: String((err && err.message) || err),
                        fetchedAt: Date.now()
                    });
                }
                console.warn('[gguf-renderer] fetchDiskModelsAsync failed for', backendId, err);
            })
            .finally(function () {
                _diskFetchInFlight.delete(backendId);
            });
    }

    // ---- R93: принудительная проверка наличия моделей на диске ----------------
    //
    // Автоматически это делают воркер (CPPWORKER_MODELS_RESCAN_SEC, default 30 с) и
    // балансер (LB_MODEL_CATALOG_REFRESH_SEC, default 60 с). Кнопка нужна, когда
    // оператор только что удалил/положил файл и не хочет ждать тик: она просит
    // воркер пересканировать каталог прямо сейчас (POST /api/models/refresh) и
    // перечитывает список.
    M.rescanBackendModels = function(backendId) {
        const state = M.state;
        if (!backendId) return Promise.resolve(null);
        if (typeof window.GgufApi === 'undefined' || typeof window.GgufApi.requestViaBackend !== 'function') {
            return Promise.resolve(null);
        }
        return window.GgufApi.requestViaBackend(backendId, '/api/models/refresh', { method: 'POST' })
            .then(function (body) {
                // Ответ — тот же формат, что /api/models/files: применяем сразу,
                // без второго запроса.
                const files = (body && Array.isArray(body.files)) ? body.files : [];
                // R708: та же нормализация, что и в fetchDiskModelsAsync — иначе
                // после ручной проверки каталога пропадала бы раскладка KV.
                state.localModels = files.map(normalizeDiskModelRow);
                state.diskInventory = state.diskInventory || {};
                state.diskInventory[backendId] = {
                    count: files.length,
                    dir: (body && body.dir) || '',
                    scannedAt: (body && body.scannedAt) || '',
                    changedAt: (body && body.changedAt) || '',
                    added: (body && Array.isArray(body.added)) ? body.added : [],
                    removed: (body && Array.isArray(body.removed)) ? body.removed : [],
                    dirError: (body && body.dirError) || '',
                    rescanTtlSec: (body && body.rescanTtlSec) || 0,
                    fetchedAt: Date.now(),
                    error: ''
                };
                if (typeof M.refreshDetailPanel === 'function') M.refreshDetailPanel();
                if (typeof M.showToast === 'function') {
                    const inv = state.diskInventory[backendId];
                    const msg = inv.dirError
                        ? M._('gguf.inventory_dir_error', { error: inv.dirError })
                        : M._('gguf.inventory_found', { count: inv.count }) +
                          (inv.removed.length ? ', ' + M._('gguf.inventory_removed',
                              { removed: inv.removed.join(', ') }) : '') +
                          (inv.added.length ? ', ' + M._('gguf.inventory_added',
                              { added: inv.added.join(', ') }) : '');
                    M.showToast(msg);
                }
                return body;
            })
            .catch(function (err) {
                console.warn('[gguf-renderer] rescanBackendModels failed for', backendId, err);
                if (typeof M.showToast === 'function') {
                    M.showToast(M._('gguf.inventory_check_failed',
                        { error: (err && err.message) || err }));
                }
                return null;
            });
    };

    // rescanAllBackendModels — кнопка тулбара: проверить наличие файлов на ВСЕХ
    // llama.cpp-бэкендах. Возвращает количество опрошенных воркеров.
    M.rescanAllBackendModels = function() {
        const state = M.state;
        const list = (state && state.registeredBackends) || [];
        const targets = list.filter(function(b) {
            return b && b.id && (b.backendType === 'llama_cpp' || b.type === 'llama_cpp' || b.backendType === undefined);
        });
        if (targets.length === 0) return Promise.resolve(0);
        return Promise.all(targets.map(function(b) {
            return M.rescanBackendModels(b.id).catch(function() { return null; });
        })).then(function() { return targets.length; });
    };

    // ---- Версия воркера -------------------------------------------------------
    //
    // В панели «Инфо» поле «Версия» показывало прочерк: state.workerInfo
    // синтезируется из /api/v1/backends/{id} (BackendMetrics), а там версии нет —
    // ни у cppworker, ни у ollama-бэкенда. Версию знает сам воркер: GET /health
    // отдаёт {"status":"ok","version":"0.2.0 (real llama.cpp linked)"}, и этот путь
    // доступен через прокси балансера для ЛЮБОГО зарегистрированного бэкенда,
    // включая удалённый.
    //
    // Результат кэшируется на 10 минут: версия меняется только при обновлении
    // образа, а refreshDetail вызывается часто (выбор бэкенда, поллинг загрузок).
    const WORKER_VERSION_TTL_MS = 10 * 60 * 1000;
    const _workerVersionInFlight = new Set();
    function fetchWorkerVersionAsync(backendId) {
        // R91 (2026-10-08): КРИТИЧНО. Здесь была ссылка на `state` без объявления.
        //
        // История: изначально в этом файле был module-scope `const state =
        // M.state;`, но в R65d (коммит 15ea588) его убрали, а функции перевели на
        // параметр `state`. `fetchWorkerVersionAsync` добавили ПОЗЖЕ (коммит
        // 196d625) в старом стиле — с голым `state` — и она падала с
        // `ReferenceError: state is not defined` при КАЖДОМ обновлении деталей:
        // вызов идёт из refreshDetail ПОСЛЕ заполнения workerInfo/gpuInfo, поэтому
        // исключение обрывало остаток .then — state.localModels, state.loadedModels
        // и state.backendRuntime не заполнялись, refreshDetailPanel не вызывался.
        //
        // Живая жалоба: «пропала вообще вся информация кроме инфо — какие модели,
        // какие настройки»: «Инфо» рисуется из workerInfo/gpuInfo (они успевали
        // заполниться), а вкладки «Модели»/«Загруженные»/«Настройки» — пустые,
        // потому что их данные так и не записывались.
        const state = M.state;
        if (!backendId) return;
        const cached = state.workerVersions && state.workerVersions[backendId];
        if (cached && (Date.now() - cached.at) < WORKER_VERSION_TTL_MS) {
            if (state.workerInfo) state.workerInfo.version = cached.version;
            return;
        }
        if (_workerVersionInFlight.has(backendId)) return;
        if (typeof window.GgufApi === 'undefined' || typeof window.GgufApi.requestViaBackend !== 'function') return;
        _workerVersionInFlight.add(backendId);
        window.GgufApi.requestViaBackend(backendId, '/health')
            .then(function (body) {
                // requestViaBackend возвращает объект для application/json и строку
                // иначе — разбираем обе формы, /health у воркеров отдаёт JSON.
                let parsed = body;
                if (typeof body === 'string') {
                    try { parsed = JSON.parse(body); } catch (e) { parsed = null; }
                }
                const version = parsed && (parsed.version || parsed.build || parsed.llamaVersion);
                if (!version) return;
                if (!state.workerVersions) state.workerVersions = {};
                state.workerVersions[backendId] = { version: String(version), at: Date.now() };
                // Показываем только если этот бэкенд всё ещё выбран.
                if (state.selectedBackendId === backendId && state.workerInfo) {
                    state.workerInfo.version = String(version);
                    if (typeof M.refreshDetailPanel === 'function') M.refreshDetailPanel({ auto: true });
                }
            })
            .catch(function () {
                // best-effort: /health может быть недоступен (старый воркер,
                // чужой бэкенд) — панель просто останется с прочерком.
            })
            .finally(function () {
                _workerVersionInFlight.delete(backendId);
            });
    }

    // ---- Data refresh ----

    let _refreshInProgress = false;
    M.refreshBackends = function() {
        const state = M.state;
        if (_refreshInProgress) return Promise.resolve();
        _refreshInProgress = true;
        // R59.7 (2026-09-03): gguf-renderer.js used to fall back to `window.GgufApi`
        // here, but `GgufApi` (gguf-api.js) only exposes a per-cppworker surface
        // (setUrl / loadModel / etc.) — it has no `listBackends()` method, and
        // the IIFE never assigned itself to `window.GgufApi` (same R59.3 / R59.6
        // pattern: `const X = (function(){...})()` без trailing `window.X = X`).
        // Result: `api.listBackends` was always undefined → `refreshBackends`
        // returned `Promise.resolve()` silently → `state.registeredBackends`
        // stayed empty → GGUF page rendered "no registered backends" even
        // though dashboard/monitor showed the same backend fine. The dashboard
        // works because it uses `Api.cluster()` which has the `window.Api =
        // Api` export (api.js:544).
        //
        // Fix: call `Api.fetchGgufBackends()` directly. The `/api/v1/gguf/backends`
        // endpoint is a public admin endpoint (proxied by nginx → balancer
        // admin) and already does the per-backend dedup that the GGUF page
        // wants to display.
        if (typeof window.Api === 'undefined' || typeof window.Api.fetchGgufBackends !== 'function') {
            _refreshInProgress = false;
            return Promise.resolve();
        }
        return window.Api.fetchGgufBackends()
            .then(function (resp) {
                // Endpoint returns { backends: [...] } per api.md §GGUF
                var backends = (resp && resp.backends) || resp || [];
                state.registeredBackends = Array.isArray(backends) ? backends : [];
                state.backendDataLoaded = true;
                // R395 (2026-11-04): СЕРВЕР — источник правды о загруженном.
                // Локальная запись «модель грузится» (state.loadingModels) раньше
                // не удалялась никогда: после успешной загрузки панель продолжала
                // рисовать «Загрузка… Прошло: Ns» рядом с уже загруженной моделью,
                // и счётчик рос при каждой перерисовке. Убираем записи тех
                // моделей, которые сервер уже отдаёт загруженными (status=loaded).
                if (typeof M.pruneLoadingModels === 'function') {
                    for (var bi = 0; bi < state.registeredBackends.length; bi++) {
                        var bg = state.registeredBackends[bi];
                        if (!bg || !bg.id) continue;
                        var bgModels = Array.isArray(bg.models) ? bg.models : [];
                        var loadedOnly = [];
                        for (var mi = 0; mi < bgModels.length; mi++) {
                            var mm = bgModels[mi];
                            if (!mm) continue;
                            if (mm.status === 'loaded' || mm.state === 'loaded') loadedOnly.push(mm);
                        }
                        if (loadedOnly.length > 0) M.pruneLoadingModels(bg.id, loadedOnly);
                    }
                }
                if (typeof M.updateBackendsList === 'function') M.updateBackendsList();
            })
            .catch(function (err) {
                console.warn('refreshBackends failed:', err);
            })
            .finally(function () {
                // R91 (2026-10-08): снятие флага — в finally, а не в then/catch.
                // Иначе единственный незавершившийся промис (зависший fetch без
                // таймаута) навсегда блокирует обновление списка бэкендов.
                _refreshInProgress = false;
            });
    };

    M.updateBackendsList = function() {
        const list = document.getElementById('ggufBackendList');
        if (!list) return;
        // R909 stage 3: keyed Preact-остров владеет карточками, когда ModernUI
        // загружен. Если современный бандл отсутствует/выключен — прежний
        // innerHTML-fallback остаётся полностью рабочим.
        var MU = (typeof window !== 'undefined' && window.ModernUI && window.ModernUI.ggufBackends) || null;
        if (MU) {
            if (typeof MU.mount === 'function') MU.mount();
            if (list.dataset.modernGgufBackends === '1' && typeof MU.setBackends === 'function') {
                var visible = (typeof M.visibleBackends === 'function')
                    ? M.visibleBackends()
                    : ((M.state && M.state.registeredBackends) || []);
                MU.setBackends(visible);
                return;
            }
        }
        if (typeof M.renderBackendsList === 'function') {
            list.innerHTML = M.renderBackendsList();
        }
    };

    let _detailRefreshInProgress = false;
    // R91 (2026-10-08): момент старта текущего обновления — для сторожевого
    // предела ниже.
    let _detailRefreshStartedAt = 0;
    // DETAIL_REFRESH_STALE_MS — через сколько миллисекунд незавершённое обновление
    // считается зависшим и НЕ блокирует новое.
    //
    // ЗАЧЕМ. Флаг _detailRefreshInProgress защищает от параллельных запросов, но
    // если промис не завершается (fetch без таймаута до неотвечающего балансера),
    // флаг остаётся взведённым НАВСЕГДА, и панель деталей перестаёт обновляться:
    // оператор выбирает другой бэкенд, вкладки «Модели»/«Настройки» пустые, а
    // «Инфо» показывает последнее отрисованное. Живая жалоба 2026-10-08:
    // «с большой задержкой открываются настройки бэкенда, пропала вся информация
    // кроме инфо». Теперь у чтения есть таймаут (api.js: API_READ_TIMEOUT_MS), а
    // этот предел разблокирует панель даже если промис подвесил не fetch.
    const DETAIL_REFRESH_STALE_MS = 30000;
    // mergeModelRows — слить дисковый инвентарь и загруженные модели в ОДИН список
    // по НОРМАЛИЗОВАННОМУ имени (R137, 2026-10-16).
    //
    // ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «во вкладке модели одна и та же модель появилась
    // дважды, но с разными именами — Qwen3.8-27B-UD-Q4_K_M и
    // Qwen3.8-27B-UD-Q4_K_M.gguf». Причина: списки сливались сравнением имён КАК
    // ЕСТЬ; файл на диске называется С расширением, загруженный инстанс — БЕЗ,
    // поэтому «уже известная» модель добавлялась вторым рядом, а её дисковый ряд
    // продолжал показывать «Загрузить модель» вместо «Выгрузить».
    //
    // Совпавший дисковый ряд помечается загруженным и получает loadedHandle
    // ИНСТАНСА (без расширения): иначе действие уходит в API с именем файла и
    // получает 404 «model not currently loaded» — тот же класс, что и профиль.
    // mergeModelRows — ЕДИНСТВЕННАЯ реализация слияния (R165, 2026-10-17).
    //
    // Раньше копий было ДВЕ: здесь и в gguf-renderer-detail-render.js. Они не
    // расходились только потому, что их правили вместе: R156 («модель поднята под
    // алиасом, и карточка канонического имени её не видит») потребовал правки в
    // ОБОИХ файлах, а второй экземпляр к тому же перекрывал первый при загрузке
    // страницы. Теперь источник один: эта функция; detail-render её только
    // переиспользует (M.mergeModelRows определён ниже и загружается раньше).
    //
    // stripFn — необязательная нормализация имени (detail-render умел снимать
    // расширение по-своему); без неё поведение прежнее.
    function mergeModelRows(diskRows, loadedModels, stripFn) {
        const norm = function (nm) {
            const s = String(nm || '');
            return (typeof stripFn === 'function') ? stripFn(s) : s.replace(/\.gguf$/i, '');
        };
        const pathNorm = function (p) {
            if (typeof window !== 'undefined' && window.GgufModelKey && typeof window.GgufModelKey.path === 'function') {
                return window.GgufModelKey.path(p);
            }
            return String(p || '').trim().replace(/\\/g, '/').replace(/\/+/g, '/').replace(/\/$/, '');
        };
        const rows = (diskRows || []).map(function (m) { return Object.assign({}, m); });
        const byNorm = {};
        const byPath = {};
        rows.forEach(function (m) {
            byNorm[norm(m.name)] = m;
            // R156: дисковая строка помнит ПУТЬ файла. R935: путь — главный ключ,
            // а имя — fallback второго уровня: файл может быть поднят под алиасом.
            if (m && m.path) byPath[pathNorm(m.path)] = m;
        });
        const seen = {};
        (loadedModels || []).forEach(function (lm) {
            const nm = lm && (lm.model || lm.name || lm.handle);
            if (!nm) return;
            const key = norm(nm);
            if (seen[key]) return;
            seen[key] = true;
            const handle = lm.handle || lm.model || lm.name || nm;
            // R935: сначала ПО НОРМАЛИЗОВАННОМУ ПУТИ, затем по имени.
            const lmPath = lm && lm.path ? pathNorm(lm.path) : '';
            const diskRow = (lmPath && byPath[lmPath]) || byNorm[key];
            if (diskRow) {
                diskRow.state = 'loaded';
                diskRow.loadedHandle = handle;
                if (norm(diskRow.name) !== key) diskRow.loadedAs = nm; // загружена как алиас
                return;
            }
            // Загруженный инстанс, файла которого нет в инвентаре. Пометка
            // нужна, чтобы UI вынес его в отдельную секцию «Загружены, но нет
            // на диске»; без неё строка неотличима от обычной дисковой.
            const extra = { name: nm, state: 'loaded', loadedHandle: handle, missingOnDisk: true };
            if (lm && lm.path) extra.path = lm.path;
            rows.push(extra);
            byNorm[key] = extra;
        });
        return rows;
    }

    // R165 (2026-10-17): экспорт НА УРОВНЕ МОДУЛЯ. Раньше эта строка стояла внутри
    // refreshDetail(), то есть до первого обновления панели M.mergeModelRows не
    // существовал — тесты и detail-render получали undefined (и вторая копия в
    // detail-render это маскировала).
    M.mergeModelRows = mergeModelRows;

    M.refreshDetail = function(opts) {
        const state = M.state;
        // R688: автоматический проход (провайдер страницы, тик) передаёт
        // {auto:true}; явные действия оператора — нет. Флаг доходит до
        // refreshDetailPanel/Pane, где и решается «перерисовывать сейчас или
        // отложить, чтобы не стереть заполняемую форму».
        const auto = !!(opts && opts.auto);
        // R691 (2026-11-23): ЯВНОЕ «Обновить» — повод не доверять кэшу
        // асинхронных блоков: помечаем записи устаревшими. Пересборка панели
        // нарисует последнее отрисованное (заглушки не будет), а пришедшие
        // ответы заменят его. Автоматический проход ({auto:true}) кэш не трогает:
        // блоки всё равно перезапрашиваются после пересборки.
        if (!auto && typeof window !== 'undefined' && window.GgufAsyncCache &&
            typeof window.GgufAsyncCache.invalidate === 'function') {
            try { window.GgufAsyncCache.invalidate('refresh'); }
            catch (e) { console.warn('[gguf-renderer] async cache invalidate failed:', e); }
        }
        // R-MultiHost (2026-10-07): синхронизируем выбранный бэкенд с API-клиентом
        // ПЕРЕД любым действием с диском воркера. Выбор мог быть восстановлен не
        // через M.selectBackend (например, общим renderers.js), поэтому одной
        // синхронизации в обработчике клика недостаточно.
        if (typeof M._syncBackendToApi === 'function') M._syncBackendToApi(state.selectedBackendId);
        if (!state.selectedBackendId) return Promise.resolve();
        if (_detailRefreshInProgress) {
            const age = Date.now() - _detailRefreshStartedAt;
            if (age < DETAIL_REFRESH_STALE_MS) return Promise.resolve();
            console.warn('[gguf-renderer] предыдущее обновление деталей висит ' +
                Math.round(age / 1000) + ' с — считаю зависшим и запускаю новое');
        }
        _detailRefreshInProgress = true;
        _detailRefreshStartedAt = Date.now();
        var backend = (state.registeredBackends || []).find(function (b) { return b.id === state.selectedBackendId; });
        if (!backend) {
            _detailRefreshInProgress = false;
            return Promise.resolve();
        }
        // R59.8 (2026-09-03): call Api.getBackend directly. R57.5d-2 used
        // `window.GgufApi || window.Api` but (a) GgufApi has no getBackend
        // method (its surface is per-cppworker loadModel/unloadModel/etc.),
        // (b) the response shape it expected — {worker, gpu, localModels,
        // loadedModels, runtimeModels} — doesn't match what
        // /api/v1/backends/{id} actually returns. The endpoint
        // returns a full `BackendMetrics` with `gpu`, `system`,
        // `llamaCpp.loadedModels`, `models` (and a list of other fields);
        // we map those into the state shape the renderers expect.
        if (typeof window.Api === 'undefined' || typeof window.Api.getBackend !== 'function') {
            _detailRefreshInProgress = false;
            return Promise.resolve();
        }
        return window.Api.getBackend(backend.id)
            .then(function (data) {
                data = data || {};
                // R91 (2026-10-08): успешный ответ снимает ошибку предыдущей
                // попытки — иначе панель осталась бы с плашкой ошибки навсегда.
                state.detailError = null;
                // workerInfo: synthesised from the metric's host/port/type/status
                // — there is no separate "worker" field on the backend metrics.
                state.workerInfo = {
                    id: data.id,
                    name: data.name || data.id,
                    host: data.host,
                    cppWorkerPort: data.cppWorkerPort,
                    ollamaPort: data.ollamaPort,
                    type: data.backendType || data.type,
                    engine: data.engine,
                    status: data.status,
                    hasAgent: data.hasAgent,
                    labels: data.labels,
                    maxConcurrentRequests: data.maxConcurrentRequests,
                    vramUsagePercent: data.vramUsagePercent,
                    vramTotalGB: data.vramTotalGB,
                    vramUsedGB: data.vramUsedGB,
                    memoryUsagePercent: data.memoryUsagePercent,
                };
                // gpuInfo is at top level (BackendMetrics.GPU).
                state.gpuInfo = data.gpu || null;
                // Версия воркера: в BackendMetrics её нет, спрашиваем /health через
                // прокси балансера (best-effort, с кэшем).
                fetchWorkerVersionAsync(backend.id);
                // localModels: list of model objects that exist on the backend.
                // R60.4 (2026-09-04): switch source from `data.models` (array of strings,
                // just names) to `data.llamaCpp.loadedModels` (array of objects with
                // full meta: name, path, size, quantization, state, contextLength, etc.).
                // Before R60.4, webui gguf-renderer-detail.js:232-234 read m.size and
                // m.quantization on strings, which always returned undefined — UI showed
                // empty "Размер: -" and "Квантизация: -" even though the model was loaded.
                // For ollama backends, fall back to `data.ollama.runningModels` shape.
                if (data.backendType === 'llama_cpp' && data.llamaCpp && Array.isArray(data.llamaCpp.loadedModels)) {
                    // R825 (2026-12-02): НЕ затираем состав списка «только
                    // загруженными» на каждом тике.
                    //
                    // ЖИВОЙ ЗАМЕР (стенд): на узле загружена 1 модель, на диске
                    // 7 файлов. Каждый авто-проход делал два разных рендера
                    // панели «Модели»: сначала из этого присваивания (1 карточка),
                    // потом из ответа /api/models/files (7 карточек). Сравнение
                    // разметки (R689) считало это изменением ДАННЫХ и подменяло
                    // DOM дважды за тик — формы параметров моделей пересоздавались
                    // каждые 5 с. Это и есть «обновление страницы заставляет все
                    // формы скакать».
                    //
                    // ПРАВИЛО. Состав списка принадлежит дисковому инвентарю
                    // (он слиянием добавляет и загруженные, R116/R137); пока
                    // инвентарь этого бэкенда ещё не приехал (первый заход,
                    // переключение бэкенда) — показываем загруженные, чтобы
                    // вкладка не была пустой.
                    const inv = state.diskInventory && state.diskInventory[backend.id];
                    // localModelsFor — за какого бэкенда этот список. Без метки
                    // возврат на бэкенд с уже собранным инвентарём оставил бы на
                    // экране строки СОСЕДНЕГО узла до ответа /api/models/files.
                    if (!inv || state.localModelsFor !== backend.id) {
                        state.localModels = data.llamaCpp.loadedModels;
                        state.localModelsFor = backend.id;
                    }
                } else if (data.ollama && Array.isArray(data.ollama.runningModels)) {
                    state.localModels = data.ollama.runningModels;
                    state.localModelsFor = backend.id;
                } else {
                    state.localModels = [];
                    state.localModelsFor = backend.id;
                }
                // R60.5 (2026-09-07): fallback на /api/models/files (R60.3 endpoint) когда
                // нет загруженных моделей. Иначе вкладка "Модели" пустая если ни одна
                // модель не загружена, хотя файлы .gguf есть на диске. Догружаем
                // асинхронно, не блокируем основной refresh.
                // R116 (2026-10-14): диск запрашивается ВСЕГДА, а не только когда
                // список пуст.
                //
                // ЧТО БЫЛО НЕ ТАК (живая жалоба): localModels выше заполняется
                // ЗАГРУЖЕННЫМИ моделями, а условие `state.localModels.length === 0`
                // означало, что файлы с диска запрашиваются лишь когда загруженных
                // нет. Как только одна модель загружена, длина переставала быть
                // нулевой — и остальные модели ИСЧЕЗАЛИ со страницы GGUF, хотя
                // лежали на диске. Слияние с уже известными делает этот запрос
                // безопасным (см. fetchDiskModelsAsync).
                if (data.backendType === 'llama_cpp' && state.selectedBackendId) {
                    fetchDiskModelsAsync(backend.id, state, { auto: auto });
                }
                // loadedModels: detailed objects (BackendMetrics.llamaCpp.loadedModels).
                // For non-llama_cpp backends this is `ollama.runningModels` shape.
                if (data.backendType === 'llama_cpp' && data.llamaCpp && Array.isArray(data.llamaCpp.loadedModels)) {
                    state.loadedModels = data.llamaCpp.loadedModels;
                } else if (data.ollama && Array.isArray(data.ollama.runningModels)) {
                    state.loadedModels = data.ollama.runningModels;
                } else {
                    state.loadedModels = [];
                }
                // R395: модель здесь — уже загружена по факту от сервера, поэтому
                // локальная запись «грузится» для неё устарела. Единственное
                // место, где список загруженных приходит для выбранного бэкенда.
                if (typeof M.pruneLoadingModels === 'function') {
                    M.pruneLoadingModels(state.selectedBackendId || (backend && backend.id), state.loadedModels);
                }
                // runtimeModels: R66d (2026-09-23) — ИСПРАВЛЕНО.
                //
                // БАГ: сюда писался «бандл» {gpu, system, prediction, score,
                // llamaCpp, ollama}, а renderLoadedPane() читает это поле как
                // КАРТУ ПО ИМЕНИ МОДЕЛИ:
                //   state.runtimeModels[name] || ...basename(m.path)...
                // Из-за несовпадения форм rt всегда был null, и блок runtime-
                // параметров (ctx=, gpu_layers=, batch=, fa=, layers=,
                // gguf_max=) НИКОГДА не отрисовывался на вкладке загруженных
                // моделей. Пользователь видел только default-значения и не мог
                // понять, с какой конфигурацией модель реально загружена
                // (= «не видно информации о моделях / трудно понять
                // конфигурацию, поэтому работа медленная»).
                //
                // Теперь: бандл кладём в state.backendRuntime (для метрик
                // бэкенда), а state.runtimeModels остаётся картой имя→runtime,
                // которую асинхронно наполняем из
                // GET /api/v1/cppworker/config/runtime.
                state.backendRuntime = {
                    gpu: data.gpu || null,
                    system: data.system || null,
                    prediction: data.prediction || null,
                    score: data.score || 0,
                    llamaCpp: data.llamaCpp || null,
                    ollama: data.ollama || null,
                    // R118: замер канала до узлов раскладки (LB_RPC_LINK_* на
                    // балансере) — показывается в пометках раскладки.
                    rpcLink: data.rpcLink || null,
                    // R118.15: АВТОзамер канала балансером (отдельно от замера
                    // оператора: см. rpcLinkAutoInfo в API — числа означают разное).
                    rpcLinkAuto: data.rpcLinkAuto || null,
                    // R118.2: состояние раскладки глазами балансера (включена ли
                    // она сейчас и не работает ли в неполном составе). Раньше
                    // оператор видел только «раскладка» из /api/models воркера и
                    // не понимал, почему модель загрузилась локально.
                    rpcLayoutGuard: data.rpcLayout || null,
                };
                if (!state.runtimeModels || typeof state.runtimeModels !== 'object') {
                    state.runtimeModels = {};
                }
                // Подтягиваем реальные runtime-параметры загруженных моделей
                // (n_ctx/gpu_layers/batch/flash_attn/n_layers) — без этого
                // вкладка «Загруженные» показывает только defaults из метрик.
                fetchRuntimeModelsAsync(backend.id, state);
                // R930: счётчик незавершённых загрузок в шапке (включая
                // bundle-сироты) обновляется на каждом проходе деталей.
                if (typeof M.refreshOrphanDownloads === 'function') M.refreshOrphanDownloads();
                // R59.8: refresh BOTH the panel (header + tabs + content)
                // and the pane (just the active tab's content). The
                // header shows status pills that depend on workerInfo,
                // and tabs may need to recompute their counts from
                // loadedModels/localModels.
                if (typeof M.refreshDetailPanel === 'function') M.refreshDetailPanel({ auto: auto });
                else if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane({ auto: auto });
            })
            .catch(function (err) {
                // R91 (2026-10-08): НЕ молчим. Раньше здесь был только
                // console.warn, поэтому при неудаче/таймауте оператор видел
                // пустые вкладки без объяснения («пропала вся информация кроме
                // инфо»). Теперь причина видна в самой панели вместе с кнопкой
                // «Повторить».
                console.warn('refreshDetail failed:', err);
                const isTimeout = !!(err && err.code === 'timeout');
                const msg = (err && err.message) ? String(err.message) : String(err);
                state.detailError = (window.I18N
                    ? I18N.t(isTimeout ? 'gguf.detail_load_timeout' : 'gguf.detail_load_failed')
                    : (isTimeout ? 'Backend data timed out' : 'Failed to load backend data')) +
                    ' — ' + msg;
                if (typeof M.refreshDetailPanel === 'function') M.refreshDetailPanel({ auto: auto });
                else if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane({ auto: auto });
            })
            .finally(function () {
                // R91 (2026-10-08): флаг снимается в finally. Это главная защита
                // от «зависшей панели»: раньше снятие жило в then/catch, и любой
                // незавершившийся промис отключал обновление деталей до
                // перезагрузки страницы.
                _detailRefreshInProgress = false;
            });
    };

    /**
     * R66d: асинхронно загрузить runtime-конфигурацию загруженных моделей
     * (реальные n_ctx / gpu_layers / batch / flash_attn / n_layers) и разложить
     * её по именам в state.runtimeModels.
     *
     * Источник — GgufApi.getRuntimeConfigViaBackend(backendId) →
     * GET /api/v1/cppworker/runtime-config через прокси балансера. Ошибки
     * игнорируем: без runtime-данных вкладка просто покажет defaults (как
     * раньше), а не сломается.
     */
    function fetchRuntimeModelsAsync(backendId, state) {
        if (!backendId) return;
        if (!window.GgufApi || typeof window.GgufApi.getRuntimeConfigViaBackend !== 'function') return;
        // Защита от параллельных запросов на один и тот же бэкенд.
        state._runtimeFetchFor = state._runtimeFetchFor || {};
        if (state._runtimeFetchFor[backendId]) return;
        state._runtimeFetchFor[backendId] = true;
        window.GgufApi.getRuntimeConfigViaBackend(backendId)
            .then(function (rtData) {
                state._runtimeFetchFor[backendId] = false;
                var list = (rtData && rtData.loaded_models) || [];
                var map = {};
                list.forEach(function (m) {
                    if (m && m.name) map[m.name] = m;
                });
                state.runtimeModels = map;
                // R118 (2026-10-14): состояние раскладки слоёв (узлы, VRAM,
                // замер канала) — из того же ответа. Нужно для пометок в строке
                // загруженной модели: «раскладка на донора, слои, канал».
                state.rpcLayout = (rtData && rtData.layout) || null;
                // Если балансерный агрегатор не отдал layout (в этом развёртывании
                // WebUI ходит напрямую на воркер через прокси), собираем состояние
                // раскладки из /api/models воркера + замера канала из записи бэкенда.
                if (!state.rpcLayout) {
                    applyLayoutState(backendId, state);
                }
                // Перерисовываем только активную вкладку — не запускаем
                // refreshDetail (иначе получим цикл запросов).
                if (state.detailPane === 'models' && typeof M.refreshDetailPane === 'function') {
                    M.refreshDetailPane({ auto: true });
                }
            })
            .catch(function (err) {
                state._runtimeFetchFor[backendId] = false;
                if (window.console && console.debug) {
                    console.debug('[gguf] runtime config fetch failed:', err && err.message);
                }
            });
    }

    /**
     * resolveDeviceLayers — R118.16 (2026-10-14): какой план слоёв показывать.
     *
     * ПОРЯДОК ВАЖЕН: сначала ФАКТ, потом расчёт.
     *   1) cppworker отдал device_layers_exact — это перехваченные строки лога
     *      llama.cpp («load_tensors: layer N assigned to device X»), строим из
     *      них точный план (estimated=false);
     *   2) уже готовый объект-план (estimated=false) не перекрываем;
     *   3) расчёт — только если раскладка включена и факта нет.
     *
     * Раньше расчётная формула перекрывала device_layers безусловно, и оператор
     * видел оценку даже тогда, когда факт был известен.
     *
     * @param {Object} state состояние модуля (state.runtimeModels, state.rpcLayout)
     */
    function resolveDeviceLayers(state) {
        if (!state) return;
        var models = state.runtimeModels || {};
        if (typeof M.exactLayerPlanJS === 'function') {
            Object.keys(models).forEach(function (name) {
                var m = models[name];
                if (!m || !Array.isArray(m.device_layers_exact)) return;
                var exact = M.exactLayerPlanJS(m.device_layers_exact, m.n_layers);
                if (exact) m.device_layers = exact;
            });
        }
        if (state.rpcLayout && state.rpcLayout.active && typeof M.deriveLayerPlanJS === 'function') {
            Object.keys(models).forEach(function (name) {
                var m = models[name];
                if (!m) return;
                if (m.device_layers && m.device_layers.estimated === false) return;
                m.device_layers = M.deriveLayerPlanJS(m.n_layers, m.gpu_layers,
                    m.tensor_split, m.gpu_count, state.rpcLayout.nodes);
            });
        }
    }

    /**
     * applyLayoutState — R118 (2026-10-14): состояние раскладки слоёв для WebUI.
     *
     * ЗАЧЕМ ОТДЕЛЬНО ОТ АГРЕГАТОРА. В этом развёртывании WebUI ходит за runtime-
     * параметрами НАПРЯМУЮ на воркер через прокси балансера
     * (/api/v1/gguf/backends/<id>/proxy/...), поэтому балансерный блок layout в
     * ответе не приходит. Берём факты у воркера: /api/models отдаёт rpc_enabled,
     * rpc_servers_active, vram_*; замер канала (LB_RPC_LINK_*) — из записи бэкенда.
     * Слои по устройствам считаем из n_layers/gpu_layers/tensor_split (та же
     * формула, что и в балансере: deriveLayerPlanJS, сверена с логом llama.cpp).
     */
    function applyLayoutState(backendId, state) {
        var api = window.GgufApi;
        if (!api || typeof api.requestViaBackend !== 'function') return;
        api.requestViaBackend(backendId, '/api/models').then(function (d) {
            d = d || {};
            var link = (state.backendRuntime && state.backendRuntime.rpcLink) || null;
            var linkAuto = (state.backendRuntime && state.backendRuntime.rpcLinkAuto) || null;
            var guard = (state.backendRuntime && state.backendRuntime.rpcLayoutGuard) || null;
            state.rpcLayout = {
                active: !!d.rpc_enabled,
                // R118.2: раскладка «включена, но не в полном составе» либо
                // выключена балансером из-за недоступного узла. Причину даёт
                // балансер (rpcLayout.reason) — показываем её оператору.
                degraded: !!(guard && guard.degraded),
                degrade_reason: (guard && guard.reason) || '',
                guard_enabled: !!(guard && guard.enabled),
                guard_servers: (guard && Array.isArray(guard.servers)) ? guard.servers : [],
                nodes: Array.isArray(d.rpc_servers_active) ? d.rpc_servers_active : [],
                remote_nodes: d.vram_remote_nodes || 0,
                vram_local_free_mb: d.vram_local_free_mb || 0,
                vram_remote_free_mb: d.vram_remote_free_mb || 0,
                vram_layout_free_mb: d.vram_layout_free_mb || 0,
                link_mbps: (link && link.mbps) || 0,
                link_measured_at: (link && link.measured_at) || '',
                link_source: (link && link.source) || '',
                link_auto_mbps: (linkAuto && linkAuto.mbps) || 0,
                link_auto_at: (linkAuto && linkAuto.measured_at) || '',
                link_auto_node: (linkAuto && linkAuto.node) || ''
            };
            resolveDeviceLayers(state);
            if (state.detailPane === 'models' && typeof M.refreshDetailPane === 'function') {
                M.refreshDetailPane({ auto: true });
            }
        }).catch(function () {
            // Без данных раскладки вкладка просто не показывает пометки.
        });
    }

    M.startActiveQueriesPolling = function() {        const state = M.state;
        if (state._activeQueriesTimer) return;
        // 3s baseline, 1s when active inference detected (adaptive)
        var SLOW_INTERVAL_MS = 3000;
        var FAST_INTERVAL_MS = 1000;
        var fast = false;
        var api = window.GgufApi || window.Api;
        function tick() {
            if (!shouldPoll()) { scheduleNext(); return; }
            if (!state.selectedBackendId) {
                state.activeQueries = {};
                scheduleNext();
                return;
            }
            if (typeof api.activeQueries !== 'function') {
                scheduleNext();
                return;
            }
            api.activeQueries(state.selectedBackendId)
                .then(function (data) {
                    var next = (data && data.queries) || {};
                    var prev = state.activeQueries || {};
                    // Update if changed
                    var changed = JSON.stringify(next) !== JSON.stringify(prev);
                    state.activeQueries = next;
                    if (changed && state.detailPane === 'models') {
                        // busy badge changed — refresh detail pane
                        if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane({ auto: true });
                    }
                    // Switch to fast mode if any model has active queries
                    var hasActive = Object.values(next).some(function (n) { return n && n > 0; });
                    fast = hasActive;
                })
                .catch(function () {
                    // best-effort: опрос активных запросов не критичен
                })
                .finally(function () {
                    // R91 (2026-10-08): следующий тик планируется в finally —
                    // иначе незавершившийся (зависший) запрос останавливал опрос
                    // навсегда, и индикаторы «занято» на вкладке «Модели»
                    // замирали.
                    scheduleNext();
                });
        }
        function scheduleNext() {
            if (state._activeQueriesTimer) clearTimeout(state._activeQueriesTimer);
            state._activeQueriesTimer = setTimeout(function() {
                state._activeQueriesTimer = null;
                tick();
            }, fast ? FAST_INTERVAL_MS : SLOW_INTERVAL_MS);
        }
        state._activeQueriesTickFn = tick;
        scheduleNext();
    };

    M.stopActiveQueriesPolling = function() {
        const state = M.state;
        if (state._activeQueriesTimer) {
            clearTimeout(state._activeQueriesTimer);
            state._activeQueriesTimer = null;
        }
    };

    /**
 * shouldPoll — общее правило опроса (data-refresh.js): пауза авто-обновления и
 * скрытая вкладка останавливают и поллинги GGUF-страницы. Без этого «пауза» в
 * шапке не влияла на прогресс загрузок (проверено живьём).
 */
function shouldPoll() {
    if (window.DataRefresh && typeof window.DataRefresh.shouldPoll === 'function') {
        return window.DataRefresh.shouldPoll();
    }
    return true;
}

M.refreshActiveQueriesPolling = function() {
        // Force immediate refresh (cross-tab sync).
        const state = M.state;
        if (typeof state._activeQueriesTickFn === 'function') {
            state._activeQueriesTickFn();
        } else if (typeof M.startActiveQueriesPolling === 'function') {
            M.startActiveQueriesPolling();
        }
    };

    let _downloadsPollTimer = null;
    M.startDownloadPolling = function() {
        const state = M.state;
        if (_downloadsPollTimer) return;
        function tick() {
            if (!shouldPoll()) return;
            if (!state.activeDownloads || state.activeDownloads.length === 0) {
                if (_downloadsPollTimer) { clearInterval(_downloadsPollTimer); _downloadsPollTimer = null; }
                return;
            }
            if (typeof M.refreshActiveDownloads === 'function') M.refreshActiveDownloads();
        }
        _downloadsPollTimer = setInterval(tick, 2000);
        tick();
    };

    M.refreshActiveDownloads = function() {
        const state = M.state;
        if (!state.activeDownloads || state.activeDownloads.length === 0) {
            if (_downloadsPollTimer) { clearInterval(_downloadsPollTimer); _downloadsPollTimer = null; }
            if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane({ auto: true });
            return;
        }
        var api = window.GgufApi || window.Api;
        // R65-FIX (2026-09-16): GgufApi.getDownloadProgress, не hfDownloadProgress.
        if (typeof api.getDownloadProgress !== 'function') {
            return;
        }
        // Poll all active downloads
        var promises = state.activeDownloads.map(function (d) {
            return api.getDownloadProgress(d.modelId, d.filename)
                .then(function (progress) {
                    state.downloadProgress[d.modelId + '/' + d.filename] = progress;
                })
                .catch(function (err) {
                    // R66.3 (2026-09-16): 404 = race condition (POST ещё не дошёл),
                    // не удалять из state. Только 3+ подряд network/5xx ошибок
                    // → запись в history как "failed" + удаление.
                    if (err && err.code === 'not_found') return;
                    d._consecutiveErrors = (d._consecutiveErrors || 0) + 1;
                    if (d._consecutiveErrors >= 3) {
                        if (!state.downloadHistory) state.downloadHistory = [];
                        state.downloadHistory.push(Object.assign({}, d, {
                            status: 'failed',
                            endedAt: Date.now()
                        }));
                        state.activeDownloads = state.activeDownloads.filter(function (x) {
                            return !(x.modelId === d.modelId && x.filename === d.filename);
                        });
                    }
                });
        });
        Promise.all(promises).then(function () {
            if (typeof M.refreshDetailPane === 'function') M.refreshDetailPane({ auto: true });
        });
    };

    /**
     * R66.4 (2026-09-16): подтянуть orphan .download файлы с cppworker.
     * Это файлы, которые остались на диске после прерванных загрузок
     * (network timeout, crash, container restart) — занимают место, но
     * не привязаны ни к одной активной загрузке.
     *
     * GET /api/hf/downloads теперь возвращает { active, history, orphans[] }.
     * Кладём orphans в state, чтобы renderDownloadsPane показал их
     * отдельным блоком "Residual files" с кнопкой 🗑 Delete.
     */
    M.refreshOrphanDownloads = function() {
        const state = M.state;
        var api = window.GgufApi || window.Api;
        if (typeof api.listActiveDownloads !== 'function') return;
        api.listActiveDownloads()
            .then(function (resp) {
                // resp = { active: [], history: [], orphans: [] }
                var arr = (resp && Array.isArray(resp.orphans)) ? resp.orphans : [];
                state.orphanDownloads = arr;
                // R930: шапка показывает счётчик всегда, а тяжёлую перерисовку
                // панели делаем только на вкладке «Загрузки».
                if (typeof M.updateOrphanSummaryR930 === 'function') M.updateOrphanSummaryR930();
                if (state.detailPane === 'downloads' && typeof M.refreshDetailPane === 'function') {
                    M.refreshDetailPane({ auto: true });
                }
            })
            .catch(function () {
                // Тихо игнорируем — это cosmetic, не критично
                if (state.orphanDownloads && state.orphanDownloads.length) {
                    state.orphanDownloads = [];
                    if (typeof M.updateOrphanSummaryR930 === 'function') M.updateOrphanSummaryR930();
                    if (state.detailPane === 'downloads' && typeof M.refreshDetailPane === 'function') {
                        M.refreshDetailPane({ auto: true });
                    }
                }
            });
    };

    M.updateDetailLoading = function(loading) {
        const state = M.state;
        state.detailLoading = !!loading;
        if (typeof M.refreshDetailPanel === 'function') M.refreshDetailPanel();
    };

    // ---- Пересборка панели деталей (R909 follow-up) ------------------------
    // Legacy-fallback просто заменяет DOM; keyed shell (ModernUI.ggufDetail)
    // owns input-узлы и переживает refresh без special snapshot-модуля.
    function renderIntoDetail(node, renderFn) {
        // R909 follow-up: special snapshot/restore-модуль удалён. Keyed shell
        // сам сохраняет поля; legacy-fallback больше не откладывает
        // пересборку из-за фокуса и не переносит значения через innerHTML.
        var html = renderFn();
        if (html === null || html === undefined) { return false; }
        node.innerHTML = String(html);
        // R691: вернуть асинхронные блоки (профили, defaults, каталог,
        // параметры моделей) из кэша сразу и поставить фоновое обновление.
        restoreAsyncBlocks(node);
        mountReexportIfPaneR746();
        mountBackendOptionsModernR909();
        // R1102: профили моделей — отдельная вкладка; её асинхронные блоки
        // (профили/дефолты/каталог) инициализируются здесь после legacy-сборки.
        if (M.state && M.state.detailPane === 'profiles' && typeof M.mountProfilesPane === 'function') {
            try { M.mountProfilesPane(); } catch (e) { console.warn('[gguf] profiles mount failed:', e); }
        }
        return true;
    }

    /**
     * mountReexportIfPaneR746 — смонтировать блок ре-экспорта после перерисовки
     * панели, когда активна его вкладка.
     *
     * ЗАЧЕМ ЗДЕСЬ. Вкладка «Ре-экспорт» — это пустой #ggufReexportHost в контенте
     * детали; панель пересобирается на каждый клик/авто-обновление, и без этого
     * вызова блок оставался бы пустым до перезагрузки страницы. Модуль
     * необязателен: нет GgufReexport — молча выходим (страница живёт без него).
     */
    function mountReexportIfPaneR746() {
        if (typeof window === 'undefined') { return; }
        var Re = window.GgufReexport;
        if (!Re || typeof Re.mount !== 'function') { return; }
        var st = M.state;
        if (!st || st.detailPane !== 'reexport') { return; }
        try { Re.mount(); } catch (e) { console.warn('[gguf] reexport mount failed:', e); }
    }

    /**
     * R909 stage 3: keyed-остров формы настроек backend. Detail-панель
     * пересобирается целиком, поэтому после каждой сборки нужно заново
     * смонтировать остров и, если формы ещё нет, запустить её загрузку.
     * Стор держит секции для текущего backend, поэтому перерисовка не
     * уничтожает форму и не плодит запросы.
     */
    function mountBackendOptionsModernR909() {
        if (typeof window === 'undefined') return false;
        var MU = window.ModernUI && window.ModernUI.ggufSettingsForm;
        if (!MU || typeof MU.mount !== 'function') return false;
        var root = document.getElementById('ggufBackendOptionsContainer');
        if (!root) return false;
        try { MU.mount(root); } catch (e) {
            console.warn('[gguf] settings form modern mount failed:', e);
            return false;
        }
        var st = (typeof MU.getState === 'function') ? MU.getState() : null;
        var backend = M.state && M.state.selectedBackendId;
        if (M.state && M.state.detailPane === 'settings' && backend) {
            var mismatch = !st || st.backendId !== backend || (!st.formHtml && !st.statusHtml);
            if (mismatch && typeof M.loadAndRenderBackendOptions === 'function') {
                Promise.resolve().then(function () {
                    // Повторная проверка: пока микрозадача ждала, остров мог
                    // получить форму/статус от уже идущей загрузки.
                    var now = (typeof MU.getState === 'function') ? MU.getState() : null;
                    if (now && now.backendId === backend && (now.formHtml || now.statusHtml)) return;
                    try { M.loadAndRenderBackendOptions(); } catch (e) {
                        console.warn('[gguf] backend options load failed:', e);
                    }
                });
            }
        }
        return true;
    }

    /**
     * restoreAsyncBlocks — вернуть содержимое асинхронных блоков после подмены DOM.
     *
     * Кэш (js/modules/gguf-async-cache.js) отдаёт последнее успешно отрисованное
     * содержимое и сам ставит в очередь фоновое обновление. Здесь только
     * вызов: модуль кэша необязателен (усечённая сборка), поэтому любые ошибки
     * глушим — пересборка панели важнее украшения.
     */
    function restoreAsyncBlocks(node) {
        if (typeof window === 'undefined') { return null; }
        var C = window.GgufAsyncCache;
        if (!C || typeof C.restore !== 'function') { return null; }
        try {
            return C.restore(node);
        } catch (e) {
            console.warn('[gguf-renderer] async blocks restore failed:', e);
            return null;
        }
    }

    /**
     * R909 follow-up: общий keyed detail shell. Пока открыта перенесённая
     * вкладка (About, Downloads) и нет загрузки/ошибки, панель целиком
     * принадлежит ModernUI.ggufDetail; данные обновляются через store, а DOM
     * keyed-блоков не пересоздаётся. При переходе на неперенесённую вкладку
     * остров снимается ДО legacy-перерисовки.
     */
    function renderModernDetailR910(panel) {
        if (typeof window === 'undefined') return false;
        var MU = window.ModernUI && window.ModernUI.ggufDetail;
        if (!MU) return false;
        var st = M.state || {};
        var data = null;
        if (!st.detailLoading && !st.detailError && typeof M.renderDetailModernData === 'function') {
            try {
                data = M.renderDetailModernData();
            } catch (e) {
                console.warn('[gguf] detail modern data failed:', e);
            }
        }
        if (!data) {
            if (typeof MU.unmount === 'function') {
                try { MU.unmount(panel); } catch (e) { /* legacy rebuild продолжит работу */ }
            }
            return false;
        }
        if (typeof MU.mount !== 'function') return false;
        try {
            MU.mount(panel, data);
            // Re-export — не отдельный компонент, а опциональный модуль внутри
            // keyed-хоста #ggufReexportHost; после (пере)монтирования даём ему
            // точку входа, как это делает legacy renderIntoDetail.
            if (st.detailPane === 'reexport') mountReexportIfPaneR746();
            return true;
        } catch (e) {
            console.warn('[gguf] detail modern mount failed:', e);
            return false;
        }
    }

    /**
     * R909 follow-up: settings pane в keyed shell. В отличие от legacy-пути,
     * здесь нет полной пересборки DOM, поэтому один раз на новый
     * #ggufBackendOptionsContainer запускаем штатные загрузчики:
     * backend-options (монтирует keyed-форму и привязывает её кнопки) и
     * Per-Model Profiles/defaults/catalog (плюс bind кнопки «Добавить»).
     * Новый контейнер опознаётся по отсутствию data-маркера; повторные
     * авто-обновления при неизменном DOM ничего не запрашивают.
     */
    function afterModernSettingsMountR910() {
        if (!M.state || M.state.detailPane !== 'settings') return;
        if (typeof document === 'undefined') return;
        var container = document.getElementById('ggufBackendOptionsContainer');
        if (!container) return;
        var already = false;
        try {
            already = !!(container.dataset && container.dataset.ggufSettingsHooked === '1');
            if (container.dataset) container.dataset.ggufSettingsHooked = '1';
        } catch (e) { /* без dataset просто не дедуплицируем */ }
        if (already) return;
        try {
            if (typeof M.loadAndRenderBackendOptions === 'function') {
                Promise.resolve(M.loadAndRenderBackendOptions()).catch(function (e) {
                    console.warn('[gguf] settings backend-options load failed:', e);
                });
            }
        } catch (e) {
            console.warn('[gguf] settings modern init failed:', e);
        }
    }

    /**
     * R1105: профили моделей теперь живут в keyed-секции. Один раз на новый
     * #gguf-profiles-section запускаем штатный загрузчик CppWorkerParams;
     * auto-refresh больше не пересобирает DOM и не схлопывает открытый редактор.
     */
    function afterModernProfilesMountR1104() {
        if (!M.state || M.state.detailPane !== 'profiles') return false;
        if (typeof document === 'undefined') return false;
        var section = document.getElementById('gguf-profiles-section');
        if (!section) return false;
        try {
            if (section.dataset && section.dataset.ggufProfilesHooked === '1') return true;
            if (section.dataset) section.dataset.ggufProfilesHooked = '1';
        } catch (e) { /* без dataset просто не дедуплицируем */ }
        try {
            if (typeof M.mountProfilesPane === 'function') M.mountProfilesPane();
        } catch (e) {
            console.warn('[gguf] profiles modern init failed:', e);
        }
        return true;
    }

    M.refreshDetailPanel = function(opts) {
        const panel = document.getElementById('ggufDetailPanel');
        if (!panel) return false;
        if (renderModernDetailR910(panel)) return true;
        if (typeof M.renderDetailPanel !== 'function') return false;
        return renderIntoDetail(panel, function () { return M.renderDetailPanel(); }, opts);
    };

    M.refreshDetailPane = function(opts) {
        const panel = document.getElementById('ggufDetailPanel');
        if (panel && renderModernDetailR910(panel)) return true;
        const pane = document.getElementById('ggufDetailContent');
        if (!pane) {
            // Остров снят при смене вкладки — нужна полная legacy-сборка.
            if (panel) return M.refreshDetailPanel(opts);
            return false;
        }
        if (typeof M.renderDetailPane !== 'function') return false;
        return renderIntoDetail(pane, function () { return M.renderDetailPane(); }, opts);
    };

    // R118.16: отдельно — чтобы тест мог проверить приоритет «факт важнее
    // расчёта» без похода в сеть (applyLayoutState ходит на воркер).
    M.resolveDeviceLayers = resolveDeviceLayers;
    // R909 stage 3: используется после начальной отрисовки gguf-страницы.
    M.mountBackendOptionsModernR909 = mountBackendOptionsModernR909;
    M.afterModernSettingsMountR910 = afterModernSettingsMountR910;
    M.afterModernProfilesMountR1104 = afterModernProfilesMountR1104;
})();
