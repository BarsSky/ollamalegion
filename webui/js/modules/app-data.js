// app-data.js — R655 (2026-11-20): обновление страниц и данных, периодический
// опрос, фильтры, статус соединения и тосты вынесены из `app.js` (цель < 1500).
//
// ЗАЧЕМ ВЫНЕСЕНО. Одна тема — «как данные попадают на экран»: refreshPage для
// каждой страницы, опрос по таймеру с паузой по видимости (setupVisibilityRefresh),
// провайдеры страниц, фильтры списков (бэкенды/сессии/модели), сортировка моделей,
// бейдж движка, статус соединения и showToast. Оркестратор (init, роутинг,
// слушатели) — другое.
//
// `refreshTimer` ЖИВЁТ ЗДЕСЬ: таймер принадлежал только этому слою (проверено:
// вне его обращений нет) и переехал вместе с логикой опроса.
//
// ПОЧЕМУ ФАБРИКА. Слой берёт из `app.js` состояние (`data`), рендереры, слой
// журналов/настроек и ДОСТУП К ТЕКУЩЕЙ СТРАНИЦЕ геттером (currentPage — это let).
//
// R676 (2026-11-21): КОНТРАКТ СТРАНИЦЫ ПОЧИНЕН. Здесь стояло
// `var currentPage = ctx.currentPage;`, а вызывающий (`app.js:881`) передавал в
// это имя ФУНКЦИЮ-геттер. Внутри фабрики `currentPage` была функцией, поэтому:
// сравнение `page === currentPage` (снимок страницы) было ложным всегда, а
// `document.getElementById(currentPage + '-page')` получал строку с исходником
// функции и возвращал null. Тик не перерисовывал ни одной страницы, защита
// R662/R666/R670 в этом файле была мёртвым кодом. Теперь — как в app-logs.js:20:
// `getCurrentPage` и ВЫЗОВ в каждом чтении. В файле не должно остаться ни одного
// сравнения `currentPage === '<строка>'` (инвариант проверяет
// webui/tests/page-contract-r676.test.js).
//
// ПОВЕДЕНИЕ НЕ МЕНЯЛОСЬ: тела перенесены как есть, отступ сохранён.
(function () {
    'use strict';

    window.AppData = function (ctx) {
        var Api = ctx.Api;
        var I18N = ctx.I18N;
        var UNHEALTHY_STATUSES_UI = ctx.UNHEALTHY_STATUSES_UI;
        var Utils = ctx.Utils;
        var addLog = ctx.addLog;
        var addLogEntry = ctx.addLogEntry;
        var addProxyLog = ctx.addProxyLog;
        var backendsPage = ctx.backendsPage;
        // R676: имя страницы приходит функцией (`getCurrentPage()`), а не
        // значением — `currentPage` в app.js это `let`, который меняет switchPage.
        var getCurrentPage = ctx.getCurrentPage;
        var dashboard = ctx.dashboard;
        var data = ctx.data;
        var exportBackends = ctx.exportBackends;
        var exportLogs = ctx.exportLogs;
        var exportProxyLogs = ctx.exportProxyLogs;
        var init = ctx.init;
        var initLogsStream = ctx.initLogsStream;
        var loadSettings = ctx.loadSettings;
        var modelsPage = ctx.modelsPage;
        var predictionAlerts = ctx.predictionAlerts;
        var queuePage = ctx.queuePage;
        var renderAgentDetails = ctx.renderAgentDetails;
        var renderAgentsPage = ctx.renderAgentsPage;
        var renderLogs = ctx.renderLogs;
        var renderNotification = ctx.renderNotification;
        var renderNotificationsList = ctx.renderNotificationsList;
        var renderProxyLogs = ctx.renderProxyLogs;
        var sessionsPage = ctx.sessionsPage;
        var setupNotificationsUI = ctx.setupNotificationsUI;
        // R671 (2026-11-21): сборщики данных и вспомогательные функции, которые в
        // этом файле вызываются bare-именами. Раньше они не приходили в ctx вовсе —
        // первый же тик/рендер падал на ReferenceError, а init() умирал ещё раньше
        // (см. app.js:66). Отсутствие значения теперь не роняет файл молча.
        var fetchClusterState = ctx.fetchClusterState;
        var fetchQueue = ctx.fetchQueue;
        var fetchQueueDetails = ctx.fetchQueueDetails;
        var fetchQueueHistory = ctx.fetchQueueHistory;
        var fetchSessions = ctx.fetchSessions;
        var fetchAgents = ctx.fetchAgents;
        var fetchProxyLogs = ctx.fetchProxyLogs;
        var loadBackendLimits = ctx.loadBackendLimits;
        var startOpsAutoRefresh = ctx.startOpsAutoRefresh;
        var stopOpsAutoRefresh = ctx.stopOpsAutoRefresh;
        // R671: `_t` в этом файле никогда не был объявлен (он есть только локально в
        // app-modals.js). Заменяем на перевод через I18N с честным fallback.
        var _t = ctx._t || function (key, fallback) {
            try {
                if (I18N && typeof I18N.t === 'function') {
                    var v = I18N.t(key);
                    if (v && v !== key) { return v; }
                }
            } catch (e) { /* нет i18n — fallback */ }
            return fallback;
        };

        let refreshTimer = null;

    // R676 (2026-11-21): СТРАНИЦЫ, У КОТОРЫХ ВСЕ ЗАПИСИ В ПОЛЯ ИДУТ ЧЕРЕЗ SafeForm.
    //
    // Зачем список. R662/R666 спасали формы единственным способом — глушили
    // перерисовку «грязной» страницы целиком: ни данных, ни таблиц, ни метрик на
    // две минуты TTL. Для «Настроек» это больше не нужно: каждое поле защищает
    // сам SafeForm (правила «фокус / значение не менялось / страница чистая» в
    // js/modules/safe-form.js), поэтому данные продолжают обновляться, а
    // набранное — остаётся. Для остальных страниц защита R662 остаётся как была:
    // их модули на SafeForm ещё не переведены, и снятие заслона стёрло бы ввод
    // (это же прямо запрещено для gguf-*).
    //
    // Список растёт по мере перевода страниц, а не «по желанию»: попадание сюда
    // без покрытия записей SafeForm-ом = потеря ввода оператора.
    //
    // R688 (2026-11-22): сюда добавлен GGUF. Прежнее правило («страница грязная →
    // тик не обновляет данные вообще») на этой странице давало вторую половину
    // жалобы: пока оператор заполняет параметры загрузки, список моделей и статусы
    // бэкендов замирали на две минуты TTL (замер: 0 запросов страницы за 20 с), а
    // после истечения TTL правая панель пересобиралась целиком и набранное
    // терялось. Теперь данные обновляются всегда (тик идёт), а панель не
    // пересобирается, пока в её форме есть несохранённые правки — защиту держит
    // js/modules/gguf-detail-form-state.js (её зовут refreshDetailPanel/Pane).
    var SAFE_FORM_PAGES = { settings: true, gguf: true };

    // R689 (2026-11-23): страницы, на которых тик авто-обновления НЕ
    // останавливается, пока оператор вводит текст.
    //
    // ЧТО БЫЛО НЕ ТАК. R512 остановил тик целиком по фокусу в поле — правильно
    // для форм, которые набираются из ответа сервера, и разрушительно для
    // страницы GGUF: её данные приходят отдельными запросами (список бэкендов,
    // метрики, диск, загрузки), а перерисовку панели с R688 останавливает
    // защита формы. В результате под фокусом не было НИ запросов, НИ признака
    // свежести (замер: 0 запросов за 20 с, индикатор в шапке старел до 21 с).
    //
    // ПОЧЕМУ ТОЛЬКО GGUF, А НЕ «ВСЕ SafeForm-страницы». «Настройки» защищены
    // по-полевому (R676), но их провайдер перерисовывает страницу, и цена ошибки
    // там — снова стёртые поля. GGUF проверен замером: тик под фокусом даёт 4
    // прохода за 20 с, панель не пересобирается (0 подмен), значение 9999 цело.
    // Расширять список — только после такого же замера на конкретной странице.
    var REFRESH_WHILE_TYPING_PAGES = { gguf: true };

    /** safeFormCoversPage — защищать ли поля страницы по-полевому, а не заслоном. */
    function safeFormCoversPage(page) {
        return SAFE_FORM_PAGES[String(page || '')] === true;
    }

    function filterBackendsForUI(backends) {
        if (!Array.isArray(backends)) return backends;
        var filtered = backends.filter(function (b) {
            // Skip agent-only registrations: same host + cppWorkerPort as another backend.
            // Agent provides GPU metrics but is not a separate inference backend.
            if (b.type === 'llama_cpp' && b.hasAgent) {
                // Check if there's a non-agent backend with same host + cppWorkerPort
                var hasNonAgent = backends.some(function (bb) {
                    return bb.id !== b.id && bb.type === 'llama_cpp' &&
                           !bb.hasAgent && bb.host === b.host &&
                           bb.cppWorkerPort === b.cppWorkerPort;
                });
                if (hasNonAgent) return false; // hide agent duplicate
            }
            return !UNHEALTHY_STATUSES_UI[b.status];
        });
        if (!window.BackendTypeFilter) return filtered;
        var type = BackendTypeFilter.getCurrentType();
        return BackendTypeFilter.filterBackends(filtered, type);
    }

    // R670: какие страницы уже отрисованы хотя бы раз (ключ — имя страницы).
    var renderedPages = Object.create(null);

    function refreshPage(page, options) {
        // R909: страницу, которую уже ведёт новый Preact/Query-рантайм, старый
        // innerHTML-рендерер не трогает. Иначе обновление из старого
        // fetchQueue/fetchQueueDetails снова пересоздало бы узлы и уничтожило
        // state, ради сохранения которого страница и перенесена.
        if (window.ModernUI && typeof window.ModernUI.ownsPage === 'function' &&
            window.ModernUI.ownsPage(page)) {
            return;
        }
        // R666 (2026-11-21): ЗАЩИТА ОТ ПЕРЕРИСОВКИ — В ЕДИНСТВЕННОЙ ТОЧКЕ ВХОДА.
        //
        // Живая жалоба (продолжение R512/R662): «постоянный сброс обновлением форм
        // остался». Причина: R662 защитил ТОЛЬКО тик автообновления, а refreshPage
        // зовут ещё и обработчики WebSocket-снапшотов (app-listeners.js:213 и др.) и
        // межвкладочная рассылка. Балансер шлёт кластерное состояние каждые
        // несколько секунд, значит форма перезаполнялась мимо любого тика.
        // Теперь правило одно: пока оператор правит поля страницы (фокус — R512)
        // или у страницы есть свежая несохранённая правка (form-dirty, TTL 2 мин),
        // перерисовка этой страницы не выполняется НИ ОДНИМ вызывающим.
        // Обходной путь для осознанных случаев (первый рендер) — {force:true}.
        // R670 (2026-11-21): ЗАЩИТА НЕ ОТМЕНЯЕТ ПЕРВЫЙ РЕНДЕР.
        //
        // Живая жалоба: «на странице всё висит „Загрузка…“, метрики — прочерки, внизу
        // „Подключение…“» — то есть данные так и не нарисовались ни разу. Причина:
        // R666 поставил защиту в единственную точку входа refreshPage, и если на
        // момент загрузки страницы в документе уже есть редактируемое поле с фокусом
        // (экран входа, поле в шапке) или свежая правка, первый рендер пропускался —
        // а второго без данных не будет. Теперь защита включается только ПОСЛЕ того,
        // как страница хотя бы раз отрисована: первая отрисовка неприкосновенна.
        // R676 (2026-11-21): «ГРЯЗНАЯ СТРАНИЦА» БОЛЬШЕ НЕ ГЛУШИТ ТО, ЧТО БЕЗОПАСНО.
        //
        // Живая жалоба, третья редакция: «постоянное обновление стирает то, что я
        // ввёл». Замер: набрал 9999 → клик мимо → один refreshPage('settings') →
        // в поле 2048. Причём защита «не перерисовывать» сработать не могла: у
        // страницы «Настройки» поля заливаются напрямую (applyServerConfig), и
        // заслон отключал ВМЕСТЕ с формой и все остальные данные. Для страниц,
        // покрытых SafeForm (см. SAFE_FORM_PAGES), заслон по FormDirty снят:
        // перерисовка идёт, значения полей защищает сам SafeForm, таблицы и
        // метрики обновляются. Фокус-заслон (R512) остаётся для всех страниц — он
        // про курсор/позицию ввода, а не про значения.
        var currentPageName = getCurrentPage();
        if (!(options && options.force) && page === currentPageName && renderedPages[page] === true) {
            // R909: GGUF-страница уже полностью keyed; её поля переживают
            // обновление, поэтому legacy focus-guard больше не применим к ней
            // (тик уже обходил его через REFRESH_WHILE_TYPING_PAGES). Для
            // остальных страниц заслон сохранён.
            if (!REFRESH_WHILE_TYPING_PAGES[String(page || '')] &&
                window.RefreshGuard && typeof window.RefreshGuard.isEditingIn === 'function' &&
                window.RefreshGuard.isEditingIn(document.getElementById(page + '-page'))) {
                return;
            }
            if (!safeFormCoversPage(page) &&
                window.FormDirty && typeof window.FormDirty.isDirtyPage === 'function' &&
                window.FormDirty.isDirtyPage(page)) {
                return;
            }
        }
        renderedPages[page] = true;
        switch (page) {
            case 'dashboard':
                var filteredBackends = filterBackendsForUI(data.backends);
                // Cluster-level loaded count учитывает и ollama-, и llama_cpp-бэкенды.
                // Запрашиваем асинхронно, не блокируем рендер dashboard.
                Api.clusterModels.loaded().then(function (loadedResp) {
                    if (loadedResp && typeof loadedResp.count === 'number') {
                        // R232: здесь раньше стоял вызов _t(), а он объявлен ЛОКАЛЬНО
                        // внутри renderModelDetails* — в этой области видимости его нет,
                        // ReferenceError молча съедался .catch(), и кластерный счётчик
                        // «загружено моделей» не обновлялся никогда (в демо это было
                        // видно как «0», хотя модель уже загружена).
                        var loadedLabel = (window.I18N && window.I18N.t)
                            ? window.I18N.t('renderers.models_count_loaded', { count: loadedResp.count })
                            : ('Загружено: ' + loadedResp.count);
                        Utils.setText('loadedModels', loadedLabel);
                        Utils.setText('totalModels', loadedResp.count);
                    }
                }).catch(function () { /* тихо: fallback на ollama.runningModels внутри dashboard() */ });
                dashboard(filteredBackends, data.sessions, data.queue);
                predictionAlerts(filteredBackends);
                break;
            case 'monitor':
                sendMonitorConfig();
                break;
            case 'health':
                // R690 (2026-11-22): «Состояние» — iframe, как монитор. Конфиг
                // (apiBase/apiToken/lang) и состояние паузы отправляются на
                // КАЖДЫЙ проход этой страницы: страховка от гонки R679, когда
                // документ фрейма ещё не зарегистрировал обработчик postMessage.
                sendHealthConfig();
                break;
            case 'virtual-models':
                // R595: страница переехала из отдельного virtual-models.html в SPA.
                if (window.VirtualModelsPage) {
                    window.VirtualModelsPage.mount();
                    window.VirtualModelsPage.registerProvider();
                    window.VirtualModelsPage.load();
                }
                break;
            case 'backends':
                var filteredBackendsB = filterBackendsForUI(data.backends);
                // 2026-10-03: делегированный обработчик «Подключение клиентов»
                // (показать/скопировать ключ, копировать curl) — один на документ,
                // поэтому монтируем при первом входе на страницу «Бэкенды».
                if (window.ClientAccess && typeof window.ClientAccess.mount === 'function') {
                    window.ClientAccess.mount();
                }
                backendsPage([...filteredBackendsB].sort(function(a, b) { return (a.id || '').localeCompare(b.id || ''); }));
                // R-Image: видимость пункта «Image-бэкенды» зависит от состава
                // кластера, а не от активной страницы, поэтому синхронизируем её
                // и здесь (в дополнение к fetchClusterState).
                if (window.ImageBackendsPage) {
                    window.ImageBackendsPage.syncVisibility(data.backends);
                }
                break;
            case 'models':
                modelsPage(filterBackendsForUI(data.backends));
                // Session A — Bulk operations: после re-render моделей сбросить
                // stale selections в toolbar (selected Set живёт дольше DOM).
                // R909: при Preact-сетке toolbar обновляет сам компонент после
                // commit карточек; немедленный вызов здесь увидел бы старый DOM
                // и очистил бы только что сохранённый выбор.
                if (!(window.ModernUI && window.ModernUI.models) &&
                    window.bulkModels && typeof window.bulkModels.renderToolbar === 'function') {
                    window.bulkModels.renderToolbar();
                }
                break;
            case 'sessions':
                sessionsPage(data.sessions);
                // R909: после перерисовки строк поиск сессий не должен
                // «отпускать» — поле #sessionSearch хранит запрос, а modern-
                // остров дополнительно перечитывает его в своём эффекте.
                if (typeof filterSessions === 'function') {
                    var sessionSearchEl = document.getElementById('sessionSearch');
                    if (sessionSearchEl && sessionSearchEl.value) {
                        filterSessions(sessionSearchEl.value);
                    }
                }
                break;
            case 'queue':
                queuePage(data.queue, data.queueTasks, data.queueHistory);
                break;
            case 'tests':
                // R898: вкладка «Тесты» — монтируем один раз, данные грузим
                // при каждом входе (свежие версии/замеры канала).
                if (window.TestsPage) {
                    window.TestsPage.mount();
                    window.TestsPage.load();
                }
                break;
            case 'diagnostics':
                if (window.Diagnostics && typeof window.Diagnostics.mount === 'function') {
                    window.Diagnostics.mount();
                }
                break;
            case 'logs':
                renderLogs(data.logs);
                // Also render proxy logs when switching to logs page (only if proxy tab is active)
                var proxyTab = document.getElementById('logsTabProxy');
                if (proxyTab && proxyTab.classList.contains('active')) {
                    renderProxyLogs(data.proxyLogs);
                }
                break;
            case 'agents':
                if (data.agents) renderAgentsPage(data.agents);
                break;
            case 'gguf':
                if (window.GgufRenderer) {
                    var container = document.getElementById('ggufContainer');
                    if (container) {
                        // R493 (2026-11-17): render() — это МОНТИРОВАНИЕ страницы
                        // (container.innerHTML = buildPageHtml() + refreshBackends()),
                        // а не перерисовка из готовых данных. Пока refreshPage
                        // вызывался только при переходе на страницу, это было
                        // безвредно. Теперь его вызывает и тик авто-обновления,
                        // и оказалось, что каждые 5 секунд страница GGUF
                        // пересобиралась целиком: пары запросов
                        // GET /api/v1/gguf/backends за тик (провайдер + render),
                        // сброс введённых значений и потеря позиции.
                        //
                        // Правило: монтируем ОДИН раз (пока разметки страницы нет
                        // в DOM), дальше DOM обновляют провайдеры страницы —
                        // refreshBackends / refreshDetail / refreshActiveDownloads.
                        var mounted = container.querySelector('.gguf-master-layout');
                        if (!mounted) {
                            GgufRenderer.render(container);
                        }
                    }
                }
                break;
            case 'image':
                // R-Image Phase 9: страница «Image-модели» — табы в стиле «GGUF
                // модели». image-page.js наполняет табы «Модели на диске»,
                // «Загруженные» и «Настройки», image-models-hf.js — «HuggingFace»
                // и «Загрузки», image-backends-page.js — таб «Обзор», а шелл
                // (image-models-page.js) переключает табы и делает «Проверку бэкенда».
                if (window.ImagePage) {
                    window.ImagePage.init();
                }
                if (window.ImageModelsHf) {
                    window.ImageModelsHf.mount();
                }
                if (window.ImageModelsPage) {
                    window.ImageModelsPage.mount();
                    window.ImageModelsPage.render(data.backends);
                }
                if (window.ImageBackendsPage) {
                    window.ImageBackendsPage.mount();
                    window.ImageBackendsPage.render(data.backends);
                    window.ImageBackendsPage.syncVisibility(data.backends);
                }
                break;
            case 'reference':
                // R493 (2026-11-17): страница «Справка и шаблоны».
                //
                // Только МОНТИРОВАНИЕ, ровно как у case 'gguf' выше: refreshPage
                // вызывается и при переходе на страницу, и каждым тиком
                // авто-обновления. Если бы здесь стояла полная отрисовка, тик
                // пересобирал бы DOM и стирал введённый фильтр и выбранный
                // бэкенд. Данные обновляет провайдер 'reference' в реестре
                // DataRefresh (js/modules/reference-page.js), а mount()
                // идемпотентен — второй и последующие вызовы ничего не делают.
                if (window.ReferencePage && typeof window.ReferencePage.mount === 'function') {
                    window.ReferencePage.mount();
                }
                break;
            case 'settings':
                loadSettings();
                // R305 (этап 3 рефакторинга настроек): реестр «горячих» настроек
                // балансера — ОТДЕЛЬНЫЙ эндпоинт (GET /api/v1/settings), в
                // /api/v1/cluster/config его нет. Перечитываем при каждом входе на
                // страницу: значение могли поменять из другого браузера или через
                // API, и показывать вчерашнее effective было бы враньём.
                // Рисует и меняет значения только модуль — здесь один вызов.
                if (window.SettingsRegistry && typeof window.SettingsRegistry.load === 'function') {
                    window.SettingsRegistry.load();
                }
                setTimeout(function() { loadBackendLimits(); }, 100);
                // R66b (2026-09-22): пересчитать высоты секций аккордеона ПОСЛЕ
                // того как страница стала видимой. restoreAccordionState()
                // вызывается при загрузке, когда #settings-page ещё display:none,
                // поэтому body.scrollHeight == 0 и в inline max-height попадал 0px
                // (секции выглядели как пустые полоски и требовали двух кликов).
                if (window.SettingsUI && typeof SettingsUI.reapplyAccordionHeights === 'function') {
                    SettingsUI.reapplyAccordionHeights();
                }
                // R54.7 (2026-08-24): init AutoTune Settings
                if (window.AutoTuneSettings) {
                    window.AutoTuneSettings.init();
                }
                break;
        }
    }

    function sendMonitorConfig() {
        const frame = document.getElementById('monitorFrame');
        if (!frame || !frame.contentWindow) return;
        const CFG = window.WEBUI_CONFIG || {};
        // R60.16.1 (2026-09-08): API base fallback chain for the monitor iframe.
        // If WEBUI_CONFIG.API_BASE is empty (entrypoint.sh default), fall back to
        // window.location.origin so the iframe's fetch() calls resolve to the
        // same origin (which nginx proxies to loadbalancer). This makes the
        // monitor work in BOTH docker-network and host-browser contexts.
        const apiBase = CFG.API_BASE || (window.location && window.location.origin) || '';
        frame.contentWindow.postMessage({
            type: 'ollamalegion-config',
            apiBase: apiBase,
            apiToken: CFG.API_TOKEN || '',
            refreshInterval: 2000,
            lang: localStorage.getItem('ollamalegion_lang') || 'ru'
        }, '*');
        // R493 (2026-11-17): вместе с конфигом сообщаем текущее состояние паузы.
        //
        // Живой дефект (замер: при СОХРАНЁННОЙ паузе iframe дал 67 запросов за
        // 12 с): состояние паузы отправлялось только по событию (клик по паузе,
        // скрытие вкладки). Iframe загружается позже и о сохранённой паузе не
        // узнавал никогда — его собственный 2-секундный цикл работал всегда и
        // давал 76 % фоновых запросов WebUI (78 из 103 за 15 с), в том числе на
        // страницах, где монитор не виден.
        syncMonitorIframePause();
    }

    /**
     * monitorIframeMustPause — должен ли монитор в iframe молчать прямо сейчас.
     *
     * Правило одно и то же для трёх поводов (страница, пауза, скрытая вкладка):
     * метрики монитора нужны только когда оператор их видит.
     */
    function monitorIframeMustPause() {
        if (getCurrentPage() !== 'monitor') return true;
        if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return true;
        // R679: сессия истекла — монитор в iframe живёт СВОИМ 2-секундным циклом
        // (свои запросы к /api/v1/cluster, /sessions, /queue). Пока он не
        // остановлен, он продолжает получать 401 и писать их в консоль — это
        // часть «потока ошибок» из живой жалобы. Ждём явного входа.
        if (window.SessionExpiry && typeof window.SessionExpiry.isExpired === 'function' &&
            window.SessionExpiry.isExpired()) {
            return true;
        }
        if (window.DataRefresh && typeof window.DataRefresh.isAuto === 'function') {
            return !window.DataRefresh.isAuto();
        }
        return false;
    }

    /** syncMonitorIframePause — отправить текущее состояние паузы в iframe. */
    function syncMonitorIframePause() {
        postMonitorPause(monitorIframeMustPause());
    }

    // =====================================================================
    // R690 (2026-11-22): СТРАНИЦА «СОСТОЯНИЕ» В IFRAME — тот же контракт,
    // что у монитора (R686/R493), с одним осознанным отличием: документ
    // грузится при ПЕРВОМ открытии страницы, а не на старте панели.
    //
    // ПОЧЕМУ НЕ НА СТАРТЕ. health.html сразу после загрузки делает запрос
    // /api/v1/health/detailed. Монитор грузится в init() и потому успевает
    // сходить в API один раз даже на дашборде — это компромисс R686 (адрес
    // обязан остаться в разметке, а запуск — только у инициализированной
    // панели). У «Состояния» такой нужды нет: данные нужны только тогда, когда
    // страница открыта (правило R493: «монитор не открыт ⇒ он молчит»), а
    // стартовая загрузка документа означала бы запрос к API на дашборде, где
    // этих данных никто не видит. Поэтому src выставляется в switchPage.
    // =====================================================================

    /**
     * ensureHealthFrame — применить адрес из data-src при первом входе на страницу.
     *
     * Адрес ЖИВЁТ В РАЗМЕТКЕ (data-src), а не здесь: общий ?v= cache-токен
     * статики подставляет сборка (docker/webui/Dockerfile → sed по *.html), и
     * ссылка, переехавшая в JS, перестала бы обновляться — браузер держал бы
     * старый health.html (та же причина, что у монитора в R686).
     */
    function ensureHealthFrame() {
        var frame = document.getElementById('healthFrame');
        if (!frame || !frame.getAttribute) return null;
        var src = frame.getAttribute('data-src') || '';
        if (src && !frame.getAttribute('src')) {
            frame.setAttribute('src', src);
        }
        return frame;
    }

    /** sendHealthConfig — apiBase/apiToken/lang + текущее состояние паузы. */
    function sendHealthConfig() {
        var frame = document.getElementById('healthFrame');
        if (!frame || !frame.contentWindow) return;
        var CFG = window.WEBUI_CONFIG || {};
        // R60.16.1 (тот же fallback, что у монитора): пустой API_BASE (дефолт
        // entrypoint) означает same-origin; отдаём origin, иначе fetch внутри
        // фрейма уйдёт на "" + путь и потеряет хост в отдельных конфигурациях.
        var apiBase = CFG.API_BASE || (window.location && window.location.origin) || '';
        var lang = 'ru';
        try { lang = localStorage.getItem('ollamalegion_lang') || 'ru'; } catch (e) { /* приватный режим */ }
        try {
            frame.contentWindow.postMessage({
                type: 'ollamalegion-config',
                apiBase: apiBase,
                apiToken: CFG.API_TOKEN || '',
                lang: lang
            }, '*');
        } catch (e) { /* iframe ещё не загрузился — не критично */ }
        // R493/R679: вместе с конфигом сообщаем паузу. Сообщение может потеряться
        // (обработчик в документе фрейма регистрируется позже), поэтому пауза
        // повторяется на каждый load фрейма (app.js → init) и на каждый проход
        // страницы (refreshPage → case 'health').
        syncHealthIframePause();
    }

    /**
     * healthIframeMustPause — должен ли цикл «Состояния» молчать прямо сейчас.
     *
     * Правило РОВНО ТО ЖЕ, что у монитора (четыре повода): страница не
     * открыта, вкладка скрыта, сессия истекла, авто-обновление на паузе.
     * Разные правила у двух iframe-страниц означали бы, что «пауза» в панели
     * значит для них разное — ровно тот класс расхождений, из-за которого
     * появился R493.
     */
    function healthIframeMustPause() {
        if (getCurrentPage() !== 'health') return true;
        if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return true;
        if (window.SessionExpiry && typeof window.SessionExpiry.isExpired === 'function' &&
            window.SessionExpiry.isExpired()) {
            return true;
        }
        if (window.DataRefresh && typeof window.DataRefresh.isAuto === 'function') {
            return !window.DataRefresh.isAuto();
        }
        return false;
    }

    /** syncHealthIframePause — отправить текущее состояние паузы во фрейм. */
    function syncHealthIframePause() {
        postHealthPause(healthIframeMustPause());
    }

    /** postHealthPause — сообщение паузы (тот же канал, что у монитора). */
    function postHealthPause(paused) {
        var frame = document.getElementById('healthFrame');
        if (!frame || !frame.contentWindow) return;
        try {
            frame.contentWindow.postMessage({ type: 'ollamalegion-pause', paused: !!paused }, '*');
        } catch (e) { /* iframe ещё не загрузился — не критично */ }
    }

    /**
     * postHealthRefresh — «обновись СЕЙЧАС» для страницы «Состояние» (R695).
     *
     * ЗАЧЕМ ОТДЕЛЬНОЕ СООБЩЕНИЕ. У страницы свой цикл (js/modules/health-poll.js,
     * интервал из её селектора, по умолчанию 5 с), и до R695 кнопка «Обновить» в
     * шапке его не касалась вовсе: провайдер DataRefresh переотправлял только
     * конфиг и состояние паузы, то есть нажатие не приводило ни к одному запросу
     * /api/v1/health/detailed. Оператор видел «кнопка не работает» — ровно тот
     * класс, ради которого появился R84.
     *
     * ПОЧЕМУ НЕ В ПРОВАЙДЕРЕ DataRefresh. Провайдер страницы вызывается не только
     * кнопкой: тот же `DataRefresh.refresh(page)` дёргает тик авто-обновления
     * (startPeriodicRefresh). Сообщение «обновись сейчас» из провайдера уходило бы
     * каждые 5 секунд и давало ВТОРОЙ опрос рядом с собственным циклом страницы
     * (удвоенная нагрузка на /health/detailed). Поэтому источник сообщения —
     * именно клик по кнопке (bindHealthRefreshButton), а провайдер остаётся тем,
     * чем был: конфиг + пауза.
     */
    function postHealthRefresh() {
        var frame = document.getElementById('healthFrame');
        if (!frame || !frame.contentWindow) return false;
        try {
            frame.contentWindow.postMessage({ type: 'ollamalegion-refresh' }, '*');
            return true;
        } catch (e) {
            return false; // iframe ещё не загрузился
        }
    }

    // healthRefreshBound — слушатель кнопки навешивается ОДИН раз за жизнь
    // панели: повторный registerPageProviders() (переинициализация) не должен
    // давать второе сообщение на один клик — это был бы второй запрос страницы.
    var healthRefreshBound = false;

    /**
     * bindHealthRefreshButton — «Обновить» в шапке → ollamalegion-refresh.
     *
     * Кнопка уже имеет обработчик (app.js:469 — общие данные + провайдеры), и
     * этот слушатель НЕ его заменяет: он добавляет к тому же клику сообщение
     * вложенной странице. Второй слушатель на ту же кнопку выбран сознательно,
     * потому что кнопка обязана работать на всех страницах, а страница
     * «Состояние» — единственная, чьи данные живут в ДРУГОМ документе.
     *
     * Условие «открыта страница health» проверяется на клик, а не при
     * навешивании: адрес iframe выставляется лениво (ensureHealthFrame).
     */
    function bindHealthRefreshButton() {
        if (healthRefreshBound) return false;
        var btn = (typeof document !== 'undefined') ? document.getElementById('refreshBtn') : null;
        if (!btn || typeof btn.addEventListener !== 'function') return false;
        healthRefreshBound = true;
        btn.addEventListener('click', function () {
            if (getCurrentPage() !== 'health') return;
            postHealthRefresh();
        });
        return true;
    }

    /**
     * refreshCurrentPage — обновить данные АКТИВНОЙ страницы.
     *
     * R84 (2026-10-03): сначала провайдеры страницы (их регистрирует
     * data-refresh.js: список моделей image-бэкенда, метрики монитора, лог
     * прокси, GGUF-список и т.д.), затем перерисовка из уже обновлённого
     * состояния. Раньше здесь была ТОЛЬКО refreshPage(), то есть отрисовка
     * локальной копии data.* — кнопка «Обновить» визуально ничего не меняла.
     */
    function refreshCurrentPage() {
        // R676: имя активной страницы читается ОДИН раз на проход (геттер) и
        // дальше используется как значение — иначе между запросом и его ответом
        // страница могла смениться, и перерисовка ушла бы не туда.
        var page = getCurrentPage();
        // R909: заголовочная кнопка «Обновить» для migrated pages должна
        // перезапросить Query-кэш, а не ждать, пока старый DataRefresh найдёт
        // провайдера, которого у Preact-страницы нет.
        if (window.ModernUI && typeof window.ModernUI.ownsPage === 'function' &&
            window.ModernUI.ownsPage(page) && typeof window.ModernUI.refreshPage === 'function') {
            return Promise.resolve(window.ModernUI.refreshPage(page)).then(function () {
                return true;
            });
        }
        if (window.DataRefresh && typeof window.DataRefresh.refresh === 'function') {
            return window.DataRefresh.refresh(page).then(function () {
                // R513: у «Настроек» провайдер уже обошёл все её источники —
                // повторная перерисовка была бы вторым проходом по тем же API
                // (и вторым поводом перетереть форму).
                if (page !== 'settings') refreshPage(page);
                return true;
            });
        }
        refreshPage(page);
        return Promise.resolve(true);
    }

    function startPeriodicRefresh() {
        const interval = (window.WEBUI_CONFIG?.REFRESH_INTERVAL || 5000);
        stopPeriodicRefresh();
        // 2026-06-29: добавляем fetchClusterState() в periodic refresh. Без этого
        // метрики дашборда (totalBackends, healthyBackends и т.д.) обновлялись
        // ТОЛЬКО через WebSocket — если WS не подключён (балансер за прокси,
        // CORS preflight, таймаут рукопожатия), карточки метрик оставались
        // с дефолтом "-" из HTML (webui/index.html:138-139). Periodic REST-poll
        // гарантирует, что метрики обновятся даже при неработающем WS.
        //
        // R84 (2026-10-03):
        //   - fetchAgents() здесь НЕ БЫЛ вызван, хотя комментарий это обещал:
        //     страница «Агенты» обновлялась только вручную (кнопкой, которую мы
        //     удалили) — теперь агенты в общем цикле;
        //   - цикл уважает паузу авто-обновления (иконка в шапке) и скрытую
        //     вкладку: 24/7-дашборд больше не молотит API в фоне;
        //   - по завершении тика обновляется индикатор свежести.
        refreshTimer = setInterval(() => {
            if (periodicRefreshPaused()) return;
            if (window.DataRefresh && !window.DataRefresh.isAuto()) return;
            // R679: сессия истекла — тик молчит. Каждый запрос получил бы 401,
            // каждый модуль показал бы свою ошибку, и индикатор свежести краснел
            // бы каждые 5 секунд (ровно тот «поток ошибок» из живой жалобы).
            // Опрос возобновится после явного входа (App.resumeAfterAuth).
            if (window.SessionExpiry && typeof window.SessionExpiry.isExpired === 'function' &&
                window.SessionExpiry.isExpired()) {
                return;
            }
            // R676: страница тика читается ОДИН раз (геттер), дальше это значение:
            // пока тик ходит по сети, оператор может уйти на другой раздел, и
            // перерисовка обязана остаться про ту страницу, для которой тик начат.
            var page = getCurrentPage();
            // R512 (2026-11-18): НЕ перерисовывать страницу, пока оператор вводит
            // текст. Живая жалоба: «обновление держит новую информацию, но не даёт
            // работать с формами — постоянно их скрывая». Причина: refreshPage для
            // настроек заново заполняет поля из ответа сервера каждые 5 секунд —
            // набранный символ затирался, курсор уезжал, секции схлопывались.
            // Фокус в поле ввода = «прямо сейчас идёт набор», тик пропускается
            // целиком (и запросы, и перерисовка): следующий тик после ухода из поля
            // принесёт свежие данные. Логика «что считается вводом» — в
            // js/modules/refresh-guard.js (там же объяснение, почему не «dirty»-флаг).
            //
            // R689 (2026-11-23): ЗАСЛОН НЕ ГЛУШИТ ДАННЫЕ ТАМ, ГДЕ DOM УЖЕ ЗАЩИЩЁН.
            //
            // Живая жалоба (дословно): «Когда же есть фокус на поле для ввода, то
            // обновления скачками пропадают, и не понятно, обновляется ли статус».
            // Причина ровно здесь: пока фокус в поле, тик возвращался ЦЕЛИКОМ —
            // не запрашивались ни кластер, ни источники страницы GGUF (замер на
            // стенде: 0 запросов GET /api/v1/backends/<id> за 20 с с фокусом в
            // поле), и индикатор свежести в шапке честно старел до 21 с. Оператор
            // видел «обновление пропало», хотя защищать надо было только DOM.
            //
            // Для страниц из REFRESH_WHILE_TYPING (GGUF) тик идёт дальше: запросы
            // выполняются, а панель не пересобирается — её держит защита формы
            // (gguf-detail-form-state.js, {auto:true}), а оператор видит строку
            // #ggufAutoStatus «данные обновлены 3 с назад · перерисовка
            // приостановлена, пока вы вводите». Перерисовку самой страницы всё
            // равно не делает refreshPage: у него собственный фокус-заслон.
            if (window.RefreshGuard && typeof window.RefreshGuard.isEditingIn === 'function') {
                var editingPageEl = document.getElementById(page + '-page');
                if (window.RefreshGuard.isEditingIn(editingPageEl) &&
                    !REFRESH_WHILE_TYPING_PAGES[String(page || '')]) {
                    return;
                }
            }
            // R662 (2026-11-20): ФОКУС — НЕ ЕДИНСТВЕННОЕ «ИДЁТ ВВОД».
            //
            // Живая жалоба (продолжение R512): набрал значение → кликнул чекбокс,
            // вкладку или пустое место → фокус уже не в текстовом поле → следующий
            // тик перерисовывает страницу и затирает набранное. Модуль form-dirty.js
            // помнит время последней ПРАВКИ на странице и не даёт тику её стирать.
            // Ограничители: TTL 2 минуты (авто-обновление возвращается само) и сброс
            // на submit формы — то есть «заморозки навсегда» из комментария R512 нет.
            //
            // R676 (2026-11-21): ЗАСЛОН ОСТАЁТСЯ ТОЛЬКО ТАМ, ГДЕ НЕТ SafeForm.
            //
            // Для страниц из SAFE_FORM_PAGES (сейчас — «Настройки») тик больше не
            // пропускается: значения полей защищает SafeForm по каждому полю, а
            // остальные данные (таблицы, цифры, effective-значения) обязаны
            // обновляться. Раньше «грязная» страница означала «данные встали на две
            // минуты», и жалоба «обновление не показывает новое» была второй
            // половиной той же болезни.
            if (!safeFormCoversPage(page) &&
                window.FormDirty && typeof window.FormDirty.isDirtyPage === 'function' &&
                window.FormDirty.isDirtyPage(page)) {
                return;
            }
            fetchClusterState().then(function () {
                if (window.DataRefresh) window.DataRefresh.markFresh();
            }).catch(function (e) {
                if (window.DataRefresh) window.DataRefresh.markError(e);
            });
            // R493 (2026-11-17): ТАЙМЕР ОБЯЗАН ДЕЛАТЬ ТО ЖЕ, ЧТО КНОПКА.
            //
            // Живой дефект (жалоба оператора «авто-обновление не работает, а на
            // странице GGUF загруженные модели видны только после F5»): тик
            // обновлял общие данные (cluster, очередь, сессии, агенты) и НЕ
            // дёргал провайдеров активной страницы — их вызывала только кнопка
            // «Обновить». Собственные источники страниц (GGUF-список и панель
            // деталей, image-модели и загрузки, диагностика) оставались
            // замороженными до ручного обновления, хотя индикатор в шапке
            // показывал «Обновлено только что».
            //
            // Правило теперь одно на оба входа: провайдеры страницы + перерисовка
            // страницы из уже обновлённого состояния.
            var DR = window.DataRefresh;
            var pageHasOwnSources = !!(DR && typeof DR.hasProvider === 'function' && DR.hasProvider(page));
            if (!pageHasOwnSources) {
                // Страницы без собственных провайдеров (dashboard, backends, help)
                // живут на общем наборе запросов — как и раньше.
                fetchAgents();
                fetchQueue();
                fetchQueueDetails();
                fetchQueueHistory();
                fetchSessions();
            }
            if (DR && typeof DR.refresh === 'function') {
                DR.refresh(page).then(function () {
                    // Перерисовка: fetch-функции обновляют `data.*`, но не DOM
                    // страницы. Без этого авто-обновление обновляло данные, а
                    // оператор видел прежние числа (ровно то, на что жаловались).
                    //
                    // R513 (2026-11-19): для «Настроек» перерисовка НЕ нужна —
                    // провайдер уже обошёл все её источники (серверный конфиг,
                    // реестр, лимиты, AutoTune), и повторный refreshPage только
                    // сделал бы второй проход по тем же API. Раньше четыре
                    // перерисовки за тик и были причиной «формы пропадают».
                    if (page === 'settings') { return; }
                    refreshPage(page);
                }).catch(function () { /* ошибку покажет индикатор свежести */ });
                return;
            }
            fetchAgents();
            fetchQueue();
            fetchQueueDetails();
            fetchQueueHistory();
            fetchSessions();
            // R66b (2026-09-22): пока открыта вкладка Settings, обновляем таблицу
            // «Лимиты бэкендов». Раньше единственным триггером был вход на вкладку
            // (refreshPage → loadBackendLimits), и если в тот момент список бэкендов
            // был пуст/недоступен, loadBackendLimits() оставлял строку
            // «Загрузка...» НАВСЕГДА — periodic refresh её не перерисовывал.
            // R493: при живом DataRefresh это делает провайдер 'settings'.
            if (page === 'settings') {
                loadBackendLimits();
            }
        }, interval);
    }

    /**
     * postMonitorPause — сообщить iframe монитора о паузе/возобновлении.
     *
     * Монитор — отдельный документ со своим 2-секундным циклом и своим
     * sparkline-поллером: из родителя его таймеры не остановить, поэтому
     * договариваемся сообщением (тот же канал, что и ollamalegion-config).
     */
    function postMonitorPause(paused) {
        var frame = document.getElementById('monitorFrame');
        if (!frame || !frame.contentWindow) return;
        try {
            frame.contentWindow.postMessage({ type: 'ollamalegion-pause', paused: !!paused }, '*');
        } catch (e) { /* iframe ещё не загрузился — не критично */ }
    }

    /** stopPeriodicRefresh — снять таймер (повторный вызов безопасен). */
    function stopPeriodicRefresh() {
        if (refreshTimer) clearInterval(refreshTimer);
        refreshTimer = null;
    }

    /**
     * periodicRefreshPaused — опрос остановлен из-за скрытой вкладки.
     *
     * ЗАЧЕМ: WebUI часто держат открытым сутками в фоне; раньше цикл раз в 5 с
     * продолжал ходить в API и на скрытой вкладке. При возврате на вкладку
     * данные обновляются сразу (см. setupVisibilityRefresh), поэтому пауза
     * незаметна для оператора.
     */
    function periodicRefreshPaused() {
        return !!(typeof document !== 'undefined' && document.visibilityState === 'hidden');
    }

    /**
     * setupVisibilityRefresh — пауза опроса на скрытой вкладке и мгновенное
     * обновление при возврате.
     */
    function setupVisibilityRefresh() {
        if (typeof document === 'undefined' || !document.addEventListener) return;
        document.addEventListener('visibilitychange', function () {
            if (document.visibilityState === 'hidden') {
                stopPeriodicRefresh();
                syncMonitorIframePause();
                // R690: цикл «Состояния» тоже останавливается на скрытой вкладке
                // (у страницы есть и свой visibilitychange, но панель обязана
                // сказать это сама: «пауза» в панели не должна значить разное
                // для двух iframe-страниц).
                syncHealthIframePause();
                if (window.DataRefresh && window.DataRefresh.isAuto()) stopOpsAutoRefresh();
                return;
            }
            syncMonitorIframePause();
            // R690: возврат на вкладку = немедленное обновление данных health
            // (переход «пауза → работа» в js/modules/health-poll.js).
            syncHealthIframePause();
            if (window.DataRefresh && window.DataRefresh.isAuto()) startOpsAutoRefresh();
            startPeriodicRefresh();
            if (window.DataRefresh && !window.DataRefresh.isAuto()) return;
            fetchClusterState().then(function () {
                if (window.DataRefresh) window.DataRefresh.markFresh();
            }).catch(function () { /* индикатор уже покажет состояние */ });
            refreshPage(getCurrentPage());
        });
    }

    /**
     * registerPageProviders — что обновляет страница при нажатии «Обновить».
     *
     * R84 (2026-10-03): до этого у страниц были СВОИ кнопки «Обновить», и часть
     * из них обновляла лишь локальную копию данных. Теперь источники описаны
     * здесь, а кнопка и индикатор в шапке — одни на приложение.
     */
    function registerPageProviders() {
        if (!window.DataRefresh || typeof window.DataRefresh.register !== 'function') return;
        var DR = window.DataRefresh;
        // Модели: перечитать состав кластера и перерисовать карточки/тулбар.
        DR.register('models', function () {
            return Promise.resolve(fetchClusterState()).then(function () {
                modelsPage(data.backends);
                // R909: см. case 'models' — при Preact-сетке toolbar обновляется
                // компонентом после commit карточек.
                if (!(window.ModernUI && window.ModernUI.models) &&
                    window.bulkModels && typeof window.bulkModels.renderToolbar === 'function') {
                    window.bulkModels.renderToolbar();
                }
            });
        });
        DR.register('agents', function () { return fetchAgents(); });
        DR.register('logs', function () { return fetchProxyLogs(); });
        DR.register('sessions', function () { return fetchSessions(); });
        DR.register('queue', function () {
            return Promise.all([fetchQueue(), fetchQueueDetails(), fetchQueueHistory()]);
        });
        DR.register('monitor', function () {
            // Метрики монитора живут в отдельном iframe и своём цикле
            // (fetchAllSafe); кнопка «Обновить» раньше их не касалась вовсе.
            if (typeof window.fetchAllSafe === 'function') return window.fetchAllSafe();
            sendMonitorConfig();
            return true;
        });
        // R690 (2026-11-22): «Состояние» — по образцу монитора. Своих запросов у
        // панели для этой страницы нет (данные тянет сам health.html по своему
        // интервалу), поэтому провайдер ровно тот же: переотправить конфиг и
        // состояние паузы. Заодно это снимает с панели общий 5-секундный опрос
        // на странице «Состояние»: hasProvider('health') = true, дублировать
        // чужие данные вторым запросом незачем (см. data-refresh.js → hasProvider).
        DR.register('health', function () {
            sendHealthConfig();
            return true;
        });
        // R695: «Обновить» в шапке → сообщение ollamalegion-refresh странице
        // «Состояние» (см. postHealthRefresh: почему не в провайдере выше).
        bindHealthRefreshButton();
        // R513 (2026-11-19): «Настройки» — единственная страница, которую тик
        // раньше перерисовывал ЦЕЛИКОМ: refreshPage('settings') заново тянул
        // серверный конфиг (заливал ~40 полей), реестр горячих настроек
        // (innerHTML панели), лимиты бэкендов (innerHTML таблицы с input'ами) и
        // AutoTune — по одному и тому же таймеру, четырьмя проходами. Теперь все
        // её источники — в одном провайдере, и каждый рисует только СВОЮ панель.
        // Пропуск перерисовки при вводе делает не этот код, а сами модули
        // (js/modules/refresh-guard.js): так правило одно и для тика, и для
        // кнопки «Обновить», и для клика по индикатору свежести.
        DR.register('settings', function () {
            loadSettings();
            if (window.SettingsRegistry && typeof window.SettingsRegistry.load === 'function') {
                window.SettingsRegistry.load();
            }
            return Promise.resolve(loadBackendLimits());
        });
    }


    // ---- Filtering ----

    function filterBackends(query) {
        const rows = document.querySelectorAll('#backendsTableBody tr');
        const lower = query.toLowerCase();
        rows.forEach(row => {
            row.style.display = row.textContent.toLowerCase().includes(lower) ? '' : 'none';
        });
    }

    function filterSessions(query) {
        const rows = document.querySelectorAll('#sessionsTableBody tr');
        const lower = query.toLowerCase();
        rows.forEach(row => {
            row.style.display = row.textContent.toLowerCase().includes(lower) ? '' : 'none';
        });
    }

    /**
     * Filter + search + type-filter для карточек моделей на Models tab.
     *
     * Логика:
     * - `query` (search) — подстрочный поиск по всему тексту карточки.
     * - `activeType` (из #modelsTypeFilter) — фильтр по типу бэкенда (ollama/llama_cpp/all).
     * - Результат: card.style.display = 'none' для не подходящих, '' для подходящих.
     *
     * Session B — Filter/Search + Sort improvements:
     * - Добавлено отображение счётчика видимых карточек в #modelsCount (если есть).
     * - Добавлен empty-state #modelsEmpty.
     * - Сохраняем query в localStorage для восстановления после refresh страницы.
     */
    function filterModels(query) {
        const cards = document.querySelectorAll('#modelsGrid .model-card');
        const lower = (query || '').toLowerCase();

        // Текущий выбранный тип бэкенда
        var activeTypeBtn = document.querySelector('#modelsTypeFilter .filter-btn.active');
        var activeType = activeTypeBtn ? activeTypeBtn.dataset.filterType : 'all';

        var visibleCount = 0;
        cards.forEach(function (card) {
            var text = card.textContent.toLowerCase();
            var matchQuery = !lower || text.indexOf(lower) !== -1;

            // Определяем тип бэкенда по data-атрибуту карточки или по badge
            var cardType = card.dataset.backendType || card.getAttribute('data-backend-type') || '';
            if (!cardType) {
                // Fallback: ищем в badge тексте 🦙 Ollama / 🦒 llama.cpp
                if (text.indexOf('🦙 ollama') !== -1) cardType = 'ollama';
                else if (text.indexOf('🦒 llama.cpp') !== -1) cardType = 'llama_cpp';
            }
            var matchType = (activeType === 'all') || (cardType === activeType);

            var show = matchQuery && matchType;
            card.style.display = show ? '' : 'none';
            if (show) visibleCount++;
        });

        // Session B: показываем счётчик "X из Y" в #modelsCount, если есть.
        var counter = document.getElementById('modelsCount');
        if (counter) {
            if (cards.length > 0) {
                var total = cards.length;
                if (visibleCount === total) {
                    counter.textContent = _t('models.filter_count_all', { count: total });
                } else {
                    counter.textContent = _t('models.filter_count_filtered', { visible: visibleCount, total: total });
                }
                counter.style.display = '';
            } else {
                counter.style.display = 'none';
            }
        }

        // Показываем/скрываем empty-state
        var empty = document.getElementById('modelsEmpty');
        if (empty) {
            if (cards.length > 0 && visibleCount === 0) {
                empty.hidden = false;
            } else {
                empty.hidden = true;
            }
        }

        // Сохраняем query в localStorage для восстановления при refresh.
        try {
            localStorage.setItem('ollamalegion_models_search', lower || '');
        } catch (e) { /* localStorage недоступен — ignore */ }
    }

    /**
     * Применить сортировку карточек моделей в соответствии с #modelsSortBy.
     * Поддерживает: name-asc, name-desc, size-desc, size-asc, vram-desc, vram-asc, backend-asc.
     * Карточки сортируются in-place через appendChild (DOM reordering).
     *
     * Session B — Filter/Search + Sort improvements: добавлены VRAM-режимы.
     * VRAM-режимы полезны для планирования GPU-нагрузки (какие модели занимают
     * больше всего видеопамяти — отображаются первыми при vram-desc).
     */
    function applyModelsSort() {
        var grid = document.getElementById('modelsGrid');
        if (!grid) return;
        var sortSelect = document.getElementById('modelsSortBy');
        if (!sortSelect) return;
        var sortKey = sortSelect.value || 'name-asc';

        var cards = Array.prototype.slice.call(grid.querySelectorAll('.model-card'));
        if (cards.length === 0) return;

        function getName(card) {
            return (card.dataset.modelName || card.querySelector('.model-card-title')?.textContent || '').trim().toLowerCase();
        }
        function getSize(card) {
            // Размер в байтах из data-size-bytes, иначе парсим текст
            var v = card.dataset.sizeBytes;
            if (v) return parseInt(v, 10) || 0;
            var t = card.textContent || '';
            var m = t.match(/([\d.]+)\s*(GB|MB|KB|B)\b/i);
            if (!m) return 0;
            var n = parseFloat(m[1]) || 0;
            var u = m[2].toUpperCase();
            if (u === 'GB') return n * 1024 * 1024 * 1024;
            if (u === 'MB') return n * 1024 * 1024;
            if (u === 'KB') return n * 1024;
            return n;
        }
        function getVram(card) {
            // VRAM в MB из data-vram-mb (Session B).
            var v = card.dataset.vramMb;
            if (v !== undefined && v !== '') return parseInt(v, 10) || 0;
            // Fallback: парсим "VRAM: 1234 MB" из текста карточки.
            var t = card.textContent || '';
            var m = t.match(/VRAM[^\d]*([\d.]+)\s*MB/i);
            if (!m) return 0;
            return Math.round(parseFloat(m[1])) || 0;
        }
        function getBackend(card) {
            return (card.dataset.backendId || card.dataset.backend || '').toLowerCase();
        }

        cards.sort(function (a, b) {
            switch (sortKey) {
                case 'name-desc':
                    return getName(b).localeCompare(getName(a));
                case 'size-desc':
                    return getSize(b) - getSize(a);
                case 'size-asc':
                    return getSize(a) - getSize(b);
                case 'vram-desc':
                    return getVram(b) - getVram(a);
                case 'vram-asc':
                    return getVram(a) - getVram(b);
                case 'backend-asc':
                    var ba = getBackend(a), bb = getBackend(b);
                    if (ba !== bb) return ba.localeCompare(bb);
                    return getName(a).localeCompare(getName(b));
                case 'name-asc':
                default:
                    return getName(a).localeCompare(getName(b));
            }
        });

        // Перемещаем карточки в DOM в новом порядке
        var fragment = document.createDocumentFragment();
        cards.forEach(function (c) { fragment.appendChild(c); });
        grid.appendChild(fragment);
    }

    // ---- UI Utilities ----

    /**
     * Обновление маркера типа движка инференса в сайдбаре.
     * Принимает clusterState (или любой объект с полями backendEngine, backendTypeCounts, operatingMode).
     * Отображает: 🦙 Ollama API, 🦒 llama.cpp, 🦒🦙 llama.cpp + Ollama, или 🔌 Автоопределение...
     *
     * R112 (2026-10-11): ЕДИНАЯ реализация маркера — BackendTypeFilter.updateEngineBadge
     * (он учитывает фактический состав кластера: clusterComposition). Здесь раньше
     * лежала ВТОРАЯ копия той же логики — две копии неизбежно расходились, поэтому
     * функция делегирует, а старая ветка оставлена только как аварийный fallback
     * на случай, если модуль фильтра не загрузился.
     */
    function updateBackendEngineBadge(state) {
        if (window.BackendTypeFilter && window.BackendTypeFilter.updateEngineBadge) {
            BackendTypeFilter.updateEngineBadge((state && state.effectiveBackendType) || '', false);
            return;
        }
        var badge = document.getElementById('backendEngineBadge');
        var label = document.getElementById('backendEngineLabel');
        if (!badge || !label) return;

        // Приоритет: выбор пользователя (localStorage через BackendTypeFilter) > cluster state
        var userType = window.BackendTypeFilter ? BackendTypeFilter.getCurrentType() : null;
        var effectiveType = (state && state.effectiveBackendType) || '';
        var engine = (state && state.backendEngine) || '';
        var counts = (state && state.backendTypeCounts) || {};

        // Remove old colour classes
        badge.classList.remove('engine-ollama', 'engine-llama_cpp', 'engine-image_cpp', 'engine-auto');

        var icon = '🔌';
        var text = (window.I18N ? I18N.t('dashboard.engine_auto') : 'Автоопределение...');
        var cssClass = 'engine-auto';
        var title = (window.I18N ? I18N.t('dashboard.engine_hint_auto') : 'Тип движка: автоопределение');

        // Приоритет 1: выбор пользователя (localStorage)
        if (userType === 'llama_cpp') {
            icon = '🦒';
            text = 'llama.cpp';
            cssClass = 'engine-llama_cpp';
            title = (window.I18N ? I18N.t('dashboard.engine_hint_llama_cpp') : 'Движок: llama.cpp');
        } else if (userType === 'ollama') {
            icon = '🦙';
            text = 'Ollama API';
            cssClass = 'engine-ollama';
            title = (window.I18N ? I18N.t('dashboard.engine_hint_ollama') : 'Движок: Ollama API');
        } else if (userType === 'all') {
            // Round 18g: пользователь выбрал "Все" — показываем нейтральный badge.
            icon = '🔌';
            text = (window.I18N ? I18N.t('dashboard.engine_all') : 'Все движки');
            cssClass = 'engine-auto';
            title = (window.I18N ? I18N.t('dashboard.engine_hint_all') : 'Движок: все');
        } else if (userType === 'image_cpp') {
            // R-Image Phase 5: пользователь выбрал фильтр «image.cpp» в type switcher.
            // Без этой ветки badge откатывался к серверному текстовому движку на
            // каждом cluster update (2 с) — выбор фильтра выглядел «непринятым».
            icon = '🎨';
            text = 'image.cpp';
            cssClass = 'engine-image_cpp';
            title = (window.I18N ? I18N.t('dashboard.engine_hint_image_cpp') : 'Движок: image.cpp (stable-diffusion.cpp)');
        } else if (effectiveType === 'llama_cpp') {
            icon = '🦒';
            text = 'llama.cpp';
            cssClass = 'engine-llama_cpp';
            title = (window.I18N ? I18N.t('dashboard.engine_hint_llama_cpp') : 'Движок: llama.cpp');
        } else if (effectiveType === 'ollama') {
            icon = '🦙';
            text = 'Ollama API';
            cssClass = 'engine-ollama';
            title = (window.I18N ? I18N.t('dashboard.engine_hint_ollama') : 'Движок: Ollama API');
        } else if (engine === 'llama_cpp') {
            icon = '🦒';
            text = 'llama.cpp';
            cssClass = 'engine-llama_cpp';
            title = (window.I18N ? I18N.t('dashboard.engine_hint_llama_cpp') : 'Движок: llama.cpp');
        } else if (engine === 'ollama_api') {
            icon = '🦙';
            text = 'Ollama API';
            cssClass = 'engine-ollama';
            title = (window.I18N ? I18N.t('dashboard.engine_hint_ollama') : 'Движок: Ollama API');
        }

        // Append per-type counts to title if available
        if (counts && Object.keys(counts).length > 0) {
            var parts = [];
            if (counts.ollama) parts.push('🦙 Ollama: ' + counts.ollama);
            if (counts.llama_cpp) parts.push('🦒 llama.cpp: ' + counts.llama_cpp);
            if (parts.length > 0) {
                title += ' | ' + parts.join(', ');
            }
        }

        var iconEl = badge.querySelector('.engine-icon');
        if (iconEl) iconEl.textContent = icon;
        label.textContent = text;
        badge.classList.add(cssClass);
        badge.title = title;
    }

    function updateConnectionStatus(connected) {
        const status = document.getElementById('connectionStatus');
        if (!status) return;
        const dot = status.querySelector('.status-dot');
        const text = status.querySelector('.status-text');
        if (!dot || !text) return;

        if (connected) {
            dot.classList.remove('disconnected');
            dot.classList.add('connected');
            text.textContent = window.I18N ? I18N.t('common.connected') : 'Connected';
        } else {
            dot.classList.remove('connected');
            dot.classList.add('disconnected');
            text.textContent = window.I18N ? I18N.t('common.disconnected') : 'Disconnected';
        }
    }

    function showToast(message, type = 'info') {
        const container = document.getElementById('toastContainer');
        if (!container) return;
        const toast = document.createElement('div');
        toast.className = `toast ${type}`;
        toast.innerHTML = `<span>${Utils.escapeHtml(message)}</span>`;
        container.appendChild(toast);

        setTimeout(() => {
            toast.style.opacity = '0';
            toast.style.transform = 'translateX(100%)';
            setTimeout(() => toast.remove(), 300);
        }, 4000);
    }

    /**
     * Добавить запись лога в data.logs и (если пользователь на Logs tab) перерисовать.
     *
     * F.2 (Session F): поддерживает 2 формата входа:
     *   1. addLog(message, level) — старая сигнатура, используется для локальных событий WebUI.
     *   2. addLogEntry(entry) — новая, для записей из WebSocket /ws/logs. entry = {time, level, message, source}.
     *
     * Backend присылает time как ISO-строку (RFC3339) или Date; здесь мы нормализуем
     * к локализованному HH:MM:SS для совместимости с renderLogs().
     */

        return {
            filterBackendsForUI: filterBackendsForUI,
            refreshPage: refreshPage,
            sendMonitorConfig: sendMonitorConfig,
            monitorIframeMustPause: monitorIframeMustPause,
            syncMonitorIframePause: syncMonitorIframePause,
            // R690: страница «Состояние» в iframe — тот же контракт, что у монитора.
            ensureHealthFrame: ensureHealthFrame,
            sendHealthConfig: sendHealthConfig,
            healthIframeMustPause: healthIframeMustPause,
            syncHealthIframePause: syncHealthIframePause,
            postHealthPause: postHealthPause,
            // R695: «обновись сейчас» для страницы «Состояние» (кнопка «Обновить»).
            postHealthRefresh: postHealthRefresh,
            refreshCurrentPage: refreshCurrentPage,
            startPeriodicRefresh: startPeriodicRefresh,
            postMonitorPause: postMonitorPause,
            stopPeriodicRefresh: stopPeriodicRefresh,
            periodicRefreshPaused: periodicRefreshPaused,
            setupVisibilityRefresh: setupVisibilityRefresh,
            registerPageProviders: registerPageProviders,
            filterBackends: filterBackends,
            filterSessions: filterSessions,
            filterModels: filterModels,
            applyModelsSort: applyModelsSort,
            updateBackendEngineBadge: updateBackendEngineBadge,
            updateConnectionStatus: updateConnectionStatus,
            showToast: showToast
        };
    };
})();
