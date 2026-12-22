/**
 * gguf-renderer-state.js — State object + helpers (UNHEALTHY_STATUSES, isHealthyBackend, visibleBackends).
 *
 * R57.5b (2026-09-03): extracted from webui/js/modules/gguf-renderer.js.
 *
 * State — это ЦЕНТРАЛЬНЫЙ объект для всего GgufRenderer. 80+ функций
 * читают/пишут в state. После этого extract'а, state живёт в
 * `window.GgufModule.state` и доступен всем остальным модулям GgufRenderer
 * (list, detail, actions, refresh).
 *
 * Контракт:
 *   - window.GgufModule.state = { ... все 25+ полей ... }
 *   - window.GgufModule.healthyStatuses, isHealthyBackend, visibleBackends
 *   - window.GgufModule._ = I18N helper
 *
 * Загружается ДО gguf-renderer-list.js / -detail.js / -actions.js / -refresh.js.
 * ВАЖНО: state должен быть инициализирован ДО того, как любой другой модуль
 * GgufRenderer попытается его читать. Поэтому gguf-renderer-state.js
 * загружается ПЕРВЫМ в defer-цепочке.
 */
(function() {
    'use strict';

    const M = (window.GgufModule = window.GgufModule || {});

    // I18N helper (используется во всех GgufRenderer модулях)
    //
    // R134 (2026-10-16): ЕСЛИ ПЕРЕВОДА НЕТ — ПОКАЗЫВАЕМ ПОДПИСЬ ИЗ КОДА, А НЕ КЛЮЧ.
    //
    // ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: в карточке параметров модели вместо подписей были
    // видны строки «gguf.parallel» и «gguf.reasoning». Причина: I18N.t при
    // отсутствующем ключе возвращает САМ КЛЮЧ (и пишет warning в консоль), а
    // второй аргумент этого helper'а — человеческая подпись — трактовался как
    // {vars} для подстановки и молча терялся. То есть fallback не работал нигде:
    // каждый вызов helper'а с ключом и подписью показывал КЛЮЧ, если перевода не было.
    //
    // Теперь: строковый второй аргумент = fallback, объект = подстановка {vars}.
    // Ключ в интерфейс больше не попадает, даже если языковой пакет отстал.
    M._ = function(key, vars) {
        var fallback = (typeof vars === 'string') ? vars : null;
        var params = (vars && typeof vars === 'object') ? vars : undefined;
        if (window.I18N && typeof I18N.t === 'function') {
            var out = I18N.t(key, params);
            if (out && out !== key) return out;
        }
        return fallback || key;
    };

    // R909 follow-up: активная вкладка деталей GGUF — UI-состояние. Читаем её
    // из общего window.UIState (namespace ollamalegion.ui.v1.), чтобы F5 и
    // переходы по страницам возвращали оператору «Модели»/«Настройки»/etc.,
    // а не сбрасывали панель на «Инфо». Неизвестное значение — fallback about.
    function initialDetailPaneR909() {
        var allowed = { about: true, models: true, loaded: true, profiles: true, downloads: true, hf: true, settings: true, reexport: true };
        try {
            if (window.UIState && typeof window.UIState.getString === 'function') {
                var saved = window.UIState.getString('gguf.detailPane', 'about');
                if (typeof saved === 'string' && Object.prototype.hasOwnProperty.call(allowed, saved)) {
                    return saved;
                }
            }
        } catch (e) { /* UI-состояние не критично */ }
        return 'about';
    }

    // R909 follow-up: фильтр «показывать нерабочие бэкенды» — UI-состояние.
    // Раньше он сбрасывался на false после каждого F5, и оператор заново искал
    // переключатель, чтобы увидеть offline/unhealthy узлы.
    function initialShowUnhealthyR909() {
        try {
            if (window.UIState && typeof window.UIState.getString === 'function' &&
                window.UIState.getString('gguf.showUnhealthy', '0') === '1') {
                return true;
            }
        } catch (e) { /* UI-состояние не критично */ }
        return false;
    }

    // R909: поисковый запрос HuggingFace в панели деталей — UI-состояние.
    function initialHfQueryR909() {
        try {
            if (window.UIState && typeof window.UIState.getString === 'function') {
                return String(window.UIState.getString('gguf.hfQuery', '') || '');
            }
        } catch (e) { /* UI-состояние не критично */ }
        return '';
    }

    // ---- State ----
    M.state = {
        registeredBackends: [],
        backendDataLoaded: false,
        selectedBackendId: null,
        // Показывать нерабочие (unhealthy/offline/draining) бэкенды в GGUF-списке.
        // По умолчанию скрываем, чтобы не отображались заглушки/недоступные ноды.
        showUnhealthy: initialShowUnhealthyR909(),
        // Detail data for selected backend
        detailPane: initialDetailPaneR909(), // 'about' | 'models' | 'loaded' | 'downloads' | 'hf' | 'settings' | 'reexport'
        detailLoading: false,
        detailError: null,
        workerInfo: null,
        gpuInfo: null,
        // workerVersions — кэш «backendId -> {version, at}» для поля «Версия» в
        // панели «Инфо». Версия берётся из /health воркера через прокси балансера:
        // в BackendMetrics (GET /api/v1/backends/{id}) её нет. См.
        // fetchWorkerVersionAsync в gguf-renderer-refresh.js.
        workerVersions: {},
        localModels: [],
        loadedModels: [],
        // R93 (2026-10-09): свежесть каталога моделей на диске по бэкенду
        // (scannedAt/changedAt/added/removed/dirError из /api/models/files).
        // Нужно, чтобы вкладка «Модели» показывала не только список, но и когда
        // его проверяли и не отвалился ли каталог у воркера.
        diskInventory: {},
        // Runtime-параметры (n_ctx, gpu_layers, batch_size, flash_attn, n_layers, n_embd,
        // gguf_context_length) реально загруженных моделей. Загружаются параллельно
        // с loadedModels из /api/v1/cppworker/config/runtime. Используются в
        // renderLoadedPane() чтобы показать «default: 8192, runtime: 32768».
        runtimeModels: {},
        // R66d (2026-09-23): бандл метрик бэкенда (gpu/system/prediction/score/
        // llamaCpp/ollama) из GET /api/v1/backends/{id}. РАНЬШЕ это лежало в
        // state.runtimeModels — том же поле, которое renderLoadedPane() читает
        // как карту «имя модели → runtime-параметры». Из-за конфликта форм блок
        // runtime-параметров (ctx/gpu_layers/batch/fa/layers) никогда не
        // отрисовывался. Теперь это отдельное поле.
        backendRuntime: null,
        // === Round 26 v0.5.13: Active queries per model ===
        // Polling /api/models/active-queries каждые 3s для отображения
        // busy badge "🔴 Generating (N active)" на loaded model card.
        // Помогает UX: пользователь видит, почему apply ждёт, и не
        // путает это с "настройки заблокированы".
        activeQueries: {}, // key: model name, value: number
        _activeQueriesTimer: null,
        // === Выгрузка модели (2026-10-03) ===
        // Состояние «выгружается» живёт ТОЛЬКО в UI, потому что его нет на
        // сервере: cppworker удаляет модель из реестра В НАЧАЛЕ UnloadModel, а
        // StateUnloaded ставит уже ПОСЛЕ FreeModel() — то есть на больших
        // моделях (десятки секунд на освобождение VRAM/mmap) опрос показывает
        // либо «модели нет» (никакого фидбека), либо «ещё загружена» без
        // признака прогресса. Поэтому помним момент нажатия кнопки и рисуем
        // карточку выгрузки со спиннером и таймером до ответа HTTP.
        // { backendId: [{ name, handle, startedAt }] }
        unloadingModels: {},
        _unloadingTimer: null,
        activeDownloads: [],
        downloadProgress: {},
        // R66.4 (2026-09-16): orphan .download файлы, оставшиеся после сбоев.
        // cppworker возвращает их в /api/hf/downloads отдельной секцией "orphans".
        // Array of {filename, size, modified, path}
        orphanDownloads: [],
        // HF search within the detail view
        hfSearchQuery: initialHfQueryR909(),
        hfSearchResults: [],
        hfSearchSelected: null,
        hfModelFiles: [],
        hfSearching: false,
        // R66 (2026-09-16): последняя ошибка HF search — {title, hint}
        // рендерится как блок под полем ввода, не только как toast
        hfLastError: null,
        // Settings (load options) — per-backend but stored globally
        loadOptions: {
            gpuLayers: -1,
            ctxSize: 2048,
            batchSize: 512,
            flashAttn: false,
            numa: false,
            useMmap: true,
            tensorSplit: null,
            autoGpuDistribution: true,
            strategy: 'vram-ratio'
        },
        // Round 32 #6 (2026-08-10): cache отрендеренного HTML формы Settings.
        // Без этого фикса refreshDetailPane() (вызывается из active-queries polling
        // каждые 3 секунды) пересоздавал весь .gguf-detail-content innerHTML,
        // затирая форму на spinner-плейсхолдер. Пользователь видел форму
        // на краткий миг, потом она исчезала ("идёт в перезагрузку"). Теперь
        // renderSettingsPane() использует кэш вместо placeholder, если форма
        // уже отрендерена для текущего бэкенда. Ключ — backendId, чтобы при
        // переключении между бэкендами показывалась форма нового бэкенда.
        _settingsFormHtmlByBackend: {}, // { backendId: { html, cfg } }
        // Reference на текущую DOM-панель для делегированного обработчика кликов.
        // Нужно, чтобы onDetailPanelClick() работал даже после refreshDetailPanel(),
        // который пересоздаёт содержимое панели (но не сам узел #ggufDetailPanel —>
        // в данный момент узел не пересоздаётся, но на будущее держим ссылку).
        _detailPanel: null
    };

    // Статусы, которые считаем «нерабочими» и по умолчанию скрываем в GGUF.
    M.healthyStatuses = { unhealthy: false, offline: false, draining: false, ollama_unavailable: false };

    M.isHealthyBackend = function(b) {
        return !M.healthyStatuses[b.status];
    };

    M.visibleBackends = function() {
        if (M.state.showUnhealthy) return M.state.registeredBackends;
        return M.state.registeredBackends.filter(M.isHealthyBackend);
    };
})();
