/**
 * backend-type-filter.js — Backend Type Filter & GGUF Tab Visibility
 * OllamaLegion WebUI
 *
 * Управляет видимостью вкладки GGUF и фильтрацией режимов в зависимости
 * от выбранного типа бэкенда (Ollama / llama.cpp).
 */
(function () {
    'use strict';

    const STORAGE_KEY = 'ollamalegion_backend_type';

    // === R680 (2026-11-21): КОНТРАКТ СТРАНИЦЫ ДЛЯ СИНГЛТОНА ===
    //
    // ЖИВОЙ ДЕФЕКТ (закрыт здесь). toggleGgufTab/toggleImageTab решали «оператор
    // сейчас на этой странице?» чтением `window.ui.currentPage`, а объект `ui`
    // (const в app.js, публикуется как window.ui) этого свойства НЕ ПУБЛИКУЕТ —
    // его там нет ни значением, ни геттером. Вторая зависимость того же места,
    // `window.ui.switchPage`, тоже отсутствует: switchPage объявлен внутри IIFE
    // app.js и в возвращаемый объект не попадает. Следствие: обе ветки
    // «активной страницы больше нет → уйти на дефолтную» были МЁРТВЫ, и когда
    // состав кластера прятал страницу (GGUF на чисто image-стенде, Image-модели
    // на чисто текстовом), оператор оставался на скрытом пункте меню.
    //
    // КАК ПРАВИЛЬНО. Во всех фабриках проекта страница уже читается геттером
    // `getCurrentPage()` (app-logs.js:20, app-data.js:42, app-models.js:37,
    // app-settings.js:26; контракт закреплён тестом
    // webui/tests/page-contract-r676.test.js). Этот модуль — СИНГЛТОН, а не
    // фабрика `window.X = function (ctx)`, поэтому оба действия (прочитать
    // страницу и уйти с неё) передаются ему явной привязкой из app.js —
    // владельца состояния `currentPage`:
    //
    //     BackendTypeFilter.bindPage({
    //         getCurrentPage: function () { return currentPage; },
    //         switchPage: switchPage
    //     });
    //
    // Передаются ФУНКЦИИ, а не значения: снимок страницы — ровно тот класс
    // дефекта, который здесь закрывается (R493/R676).
    var pageApi = { getCurrentPage: null, switchPage: null };

    /**
     * bindPage — принять контракт страницы от владельца состояния (app.js).
     *
     * Частичная привязка допустима: тесты и другие страницы могут дать только
     * геттер. Возвращает true, если принят хотя бы один метод.
     */
    function bindPage(ctx) {
        if (!ctx || typeof ctx !== 'object') return false;
        var taken = false;
        if (typeof ctx.getCurrentPage === 'function') {
            pageApi.getCurrentPage = ctx.getCurrentPage;
            taken = true;
        }
        if (typeof ctx.switchPage === 'function') {
            pageApi.switchPage = ctx.switchPage;
            taken = true;
        }
        return taken;
    }

    /**
     * currentPageName — имя активной страницы ('' — неизвестно).
     *
     * Страница читается ВЫЗОВОМ геттера на каждом обращении. Прямого чтения
     * `window.ui.currentPage` в модуле не осталось: его значение всегда
     * undefined, и любая проверка с ним ложна навсегда.
     */
    function currentPageName() {
        if (typeof pageApi.getCurrentPage !== 'function') return '';
        try {
            return String(pageApi.getCurrentPage() || '');
        } catch (e) {
            return '';
        }
    }

    /**
     * leaveHiddenPage — уйти с только что скрытой страницы на дефолтную.
     *
     * @param {string} page имя страницы, которую сейчас прячут
     * @returns {boolean} true — переход выполнен
     */
    function leaveHiddenPage(page) {
        if (!page || currentPageName() !== page) return false;
        var go = pageApi.switchPage;
        if (typeof go !== 'function') return false;
        try {
            go('dashboard');
            return true;
        } catch (e) {
            console.warn('[BackendTypeFilter] switchPage after hiding ' + page + ' failed:', e && e.message);
            return false;
        }
    }

    /**
     * BackendTypeFilter — центральный модуль фильтрации
     */
    const BackendTypeFilter = {
        /**
         * Флаг защиты от гонки данных: если идёт сохранение на сервер,
         * временные обновления cluster state не должны перезаписывать тип.
         */
        _savingInProgress: false,
        _lastSavedType: null,

        // R94 (2026-10-09): данные балансера, по которым считается видимость
        // engine-страниц и бейдж режима (см. applyChrome / resolvedEngineType).
        _serverEngineType: '',
        _clusterTypeCounts: null,

        /**
         * Получить текущий тип бэкенда.
         * Приоритет: localStorage > cluster state > API config > fallback (ollama).
         * ВАЖНО: fallback на ollama — только если API config недоступен.
         */
        /**
         * Флаг: была ли уже попытка синхронной загрузки конфига.
         * Защита от множественных синхронных XHR при повторных вызовах.
         */
        _syncAttempted: false,

        /**
         * R680: контракт страницы (getCurrentPage/switchPage) от app.js.
         * См. блок «КОНТРАКТ СТРАНИЦЫ ДЛЯ СИНГЛТОНА» выше.
         */
        bindPage: bindPage,

        getCurrentType: function () {
            // 1. Проверяем кэш localStorage
            var cached = localStorage.getItem(STORAGE_KEY);
            if (cached === 'llama_cpp' || cached === 'ollama' || cached === 'image_cpp') {
                return cached;
            }
            // Round 18g: '' = пользователь явно выбрал "Все". Возвращаем 'all',
            // иначе fallthrough на server config (который может вернуть 'ollama')
            // и active-state в switcher не обновится при выборе "Все".
            if (cached === '') {
                return 'all';
            }

            // 2. Пытаемся получить из API config через кэш (серверный конфиг)
            try {
                var cachedConfig = window.__lastServerConfig;
                if (cachedConfig && cachedConfig.backendEngine) {
                    var bt2 = this._engineToType(cachedConfig.backendEngine);
                    // Сохраняем в localStorage для будущих вызовов
                    this._storeType(bt2);
                    return bt2;
                }
            } catch (e) { /* ignore */ }

            // 3. ОДИН синхронный запрос к серверу при первой загрузке
            //    (до того как clusterState / async config успели загрузиться)
            //
            // R66c (2026-09-22): путь был /api/v1/config — такого эндпоинта в
            // балансере НЕТ (404 на каждой первой загрузке страницы). Реальный
            // конфиг кластера: GET /api/v1/cluster/config, и он за
            // AuthMiddleware — без токена вернёт 401. Поэтому синхронный запрос
            // делаем только когда токен доступен; иначе тихо пропускаем и
            // полагаемся на кэш/localStorage и асинхронный путь ниже.
            if (!this._syncAttempted && window.Api && window.Api.config) {
                this._syncAttempted = true;
                var syncToken = (window.WEBUI_CONFIG && window.WEBUI_CONFIG.API_TOKEN) ||
                    localStorage.getItem('apiToken') || '';
                // Без токена синхронный запрос бессмысленен (401) — сразу
                // переходим к асинхронному пути ниже.
                if (syncToken) {
                    try {
                        var xhr = new XMLHttpRequest();
                        xhr.open('GET', (window.WEBUI_CONFIG && window.WEBUI_CONFIG.API_BASE || '') + '/api/v1/cluster/config', false);
                        xhr.setRequestHeader('X-API-Token', syncToken);
                        // R66b (2026-09-22): НЕ ставим xhr.timeout на синхронный запрос —
                        // Chrome бросает InvalidAccessError ("Timeouts cannot be set for
                        // synchronous requests"), из-за чего вся ветка синхронизации
                        // падала в catch и в консоли появлялся warning на каждой загрузке.
                        // Таймаут синхронного XHR всё равно не поддерживается — его роль
                        // выполняет асинхронный путь ниже (_fetchConfigAsync).
                        xhr.send();
                        if (xhr.status >= 200 && xhr.status < 300) {
                            var serverConfig = JSON.parse(xhr.responseText);
                            window.__lastServerConfig = serverConfig;
                            if (serverConfig && serverConfig.backendEngine) {
                                var type = this._engineToType(serverConfig.backendEngine);
                                this._storeType(type);
                                this.updateUI(type);
                                return type;
                            }
                        }
                    } catch (e) {
                        console.warn('[BackendTypeFilter] Sync config fetch failed:', e);
                    }
                }
            } else {
                // Помечаем что попытка была (даже если API недоступен)
                this._syncAttempted = true;
            }

            // 4. Запускаем асинхронную загрузку для будущих вызовов
            this._fetchConfigAsync();

            // 5. Возвращаем null — UI покажет нейтральное состояние (Автоопределение...)
            //    вместо хардкода 'ollama'. Когда конфиг загрузится асинхронно —
            //    updateUI обновит badge и фильтры.
            return null;
        },

        /**
         * Загрузить конфиг асинхронно и обновить кэш.
         * Вызывается когда нет ни localStorage, ни clusterState.
         */
        _fetchConfigAsync: function () {
            if (!window.Api || !window.Api.config) return;
            var self = this;
            window.Api.config().then(function (serverConfig) {
                window.__lastServerConfig = serverConfig;
                if (serverConfig && serverConfig.backendEngine) {
                    var type = self._engineToType(serverConfig.backendEngine);
                    // Не перезаписываем если уже есть валидное значение в localStorage
                    // (R-Image Phase 5: 'image_cpp' — тоже валидный UI-фильтр).
                    // R112: '' (пользователь выбрал «Все») — тоже валидный выбор,
                    // раньше он молча перезаписывался серверным движком.
                    var existing = localStorage.getItem(STORAGE_KEY);
                    if (existing !== 'llama_cpp' && existing !== 'ollama' && existing !== 'image_cpp' && existing !== '') {
                        self._storeType(type);
                        self.updateUI(type);
                    }
                }
            }).catch(function () {
                // API недоступен — остаёмся на fallback
            });
        },

        /**
         * Преобразование backendEngine (серверный формат) в тип (UI формат).
         */
        _engineToType: function (engine) {
            if (engine === 'llama_cpp') return 'llama_cpp';
            // R-Image Phase 5: image_cpp — третий engine. Без этой ветки смешанный
            // кластер с backendEngine=image_cpp показывался бы как Ollama.
            if (engine === 'image_cpp') return 'image_cpp';
            if (engine === 'ollama_api') return 'ollama';
            // R112 (2026-10-11): auto = «тип не навязан, движок определяется
            // составом кластера». В UI это ровно фильтр «Все» (localStorage ''),
            // поэтому смешанный стенд llama.cpp + Ollama больше не схлопывается
            // в один тип при первой же загрузке страницы.
            if (engine === 'auto') return 'all';
            return 'all';
        },

        /**
         * _storeType — записать UI-тип в localStorage в каноническом виде.
         *
         * Round 18g: «Все» хранится ПУСТОЙ строкой; 'all' — только внутреннее
         * представление (getCurrentType возвращает 'all' для ''). Без этой
         * нормализации в хранилище попадало бы 'all', и следующий вызов
         * getCurrentType() не узнавал бы собственное значение.
         */
        _storeType: function (type) {
            localStorage.setItem(STORAGE_KEY, type === 'all' ? '' : type);
        },

        /**
         * Установить тип бэкенда и обновить UI (только локально).
         * Сохранение на сервер происходит при завершении Setup Wizard (buildWizardPayload)
         * или при явном изменении в настройках (settings-ui.js).
         */
        setCurrentType: function (type) {
            // Round 18f: добавили 'all' как 3-й вариант (показывать все бэкенды).
            // R-Image Phase 5: 'image_cpp' — четвёртый вариант (только image-бэкенды).
            // ВАЖНО: image_cpp НЕ уезжает на сервер как backendEngine —
            // _saveToServer() для него выходит сразу (текстовые бэкенды не трогаем).
            if (type !== 'ollama' && type !== 'llama_cpp' && type !== 'all' && type !== 'image_cpp') return;
            if (type === 'all') {
                localStorage.setItem(STORAGE_KEY, '');
            } else {
                localStorage.setItem(STORAGE_KEY, type);
            }
            this.updateUI(type);
        },

        /**
         * Сохранить тип бэкенда на сервер через API config.
         * Сервер должен быть источником истины для backendEngine.
         * Включает текущий operatingMode для консистентности конфига,
         * так как toggleModeCards мог автоматически переключить режим на standard
         * если предыдущий был несовместим с новым типом бэкенда.
         * Устанавливает _savingInProgress = true ДО запроса, чтобы заблокировать
         * syncFromClusterState от перезаписи на время сохранения.
         * После сохранения снимает флаг _savingInProgress.
         */
        _saveToServer: function (type) {
            // R-Image Phase 5: image_cpp — ортогональный класс бэкендов, он не
            // является «типом движка кластера». Если отправить его как
            // backendEngine, серверный резолвер превратит значение в ollama_api
            // и текстовые бэкенды поедут по ollama-пути.
            if (type === 'image_cpp') {
                this._savingInProgress = false;
                return;
            }
            if (!window.Api || !window.Api.updateConfig) {
                this._savingInProgress = false;
                return;
            }
            var self = this;
            // Устанавливаем флаг ДО запроса — это критически важно для защиты от гонки
            self._savingInProgress = true;
            self._lastSavedType = type;
            var payload = {
                // R112: 'all' («Все») означает «тип не навязан» — на сервер уходит
                // auto, чтобы движок определялся составом кластера. Раньше сюда
                // уезжал ollama_api, и смешанный стенд оставался без llama.cpp.
                backendEngine: type === 'all' ? 'auto' : (type === 'llama_cpp' ? 'llama_cpp' : 'ollama_api')
            };
            // Включаем текущий operatingMode — при смене типа бэкенда
            // toggleModeCards мог переключить режим на standard.
            var modeRadio = document.querySelector('input[name="operatingMode"]:checked');
            if (modeRadio) {
                payload.operatingMode = modeRadio.value;
            }
            window.Api.updateConfig(payload).then(function () {
                // Обновляем кэш серверного конфига
                if (window.__lastServerConfig) {
                    window.__lastServerConfig.backendEngine = type === 'all' ? 'auto' : (type === 'llama_cpp' ? 'llama_cpp' : 'ollama_api');
                    if (modeRadio) {
                        window.__lastServerConfig.operatingMode = modeRadio.value;
                    }
                }
                console.log('[BackendTypeFilter] Successfully saved backend type to server:', type);
            }).catch(function (err) {
                console.warn('[BackendTypeFilter] Failed to save backend type to server:', err);
                // При ошибке — откатываем localStorage к тому что было на сервере
                // (будет пересинхронизировано при следующем cluster state)
            }).finally(function () {
                // Задержка перед снятием флага — даём cluster state время обновиться
                setTimeout(function () {
                    self._savingInProgress = false;
                }, 2000);
            });
        },

        /**
         * Синхронизировать тип из ClusterState API.
         * Пропускает обновление если идёт сохранение на сервер (защита от гонки).
         * Если backendEngine пустой — загружает из конфига API.
         */
        syncFromClusterState: function (state) {
            if (!state) return;

            // Защита от гонки: не перезаписываем тип во время сохранения на сервер
            if (this._savingInProgress) {
                window.__lastClusterState = state;
                return;
            }

            // Защита wizard: не перезаписываем тип из cluster state, пока wizard активен
            if (document.getElementById('firstRunCard')) {
                window.__lastClusterState = state;
                return;
            }

            // СИНХРОНИЗАЦИЯ: сервер — источник истины для backendEngine.
            // Если _savingInProgress — пропускаем (защита уже сработала выше).
            // Если wizard активен — пропускаем (защита уже сработала выше).
            // В остальных случаях: серверное значение перезаписывает localStorage.
            var localStorageType = localStorage.getItem(STORAGE_KEY);
            var serverEngine = (state.backendEngine || '');
            var effectiveType = state.effectiveBackendType || '';

            // R94 (2026-10-09): запоминаем серверный режим и СОСТАВ КЛАСТЕРА —
            // по ним считается видимость engine-страниц и бейдж режима, даже
            // когда пользовательский фильтр («Все»/«image.cpp») не даёт звать
            // updateUI (ветка ниже выходит раньше).
            this._serverEngineType = effectiveType || serverEngine || '';
            this._clusterTypeCounts = state.backendTypeCounts || this._clusterTypeCounts || null;

            console.log('[BackendTypeFilter.syncFromClusterState] localStorage:', localStorageType, 'serverEngine:', serverEngine, 'effectiveBackendType:', effectiveType);

            // Round 18g: пользователь явно выбрал "Все" (localStorage === '').
            // НЕ перезаписываем на serverEngine — иначе выбор "Все" теряется
            // при каждом cluster update (2с цикл) и выделение не перешагивает.
            //
            // R-Image Phase 5: то же правило для явного выбора "image.cpp"
            // (localStorage === 'image_cpp'). Сервер не знает про UI-фильтр
            // image_cpp (getEffectiveBackendType считает только текстовые типы),
            // поэтому без этого guard'а 2-секундный cluster update возвращал бы
            // фильтр к ollama/llama_cpp и вкладка «Изображения» мигала.
            if (localStorageType === '' || localStorageType === 'image_cpp') {
                window.__lastClusterState = state;
                // R94: chrome (сайдбар + бейдж режима) обновляем ВСЕГДА — иначе
                // после выбора «Все»/«image.cpp» страница GGUF пропадала из
                // сайдбара, а бейдж застревал на «Автоопределение…».
                try { this.applyChrome(); } catch (e) { /* chrome не критичен */ }
                // UI уже показывает выбранный фильтр — updateUI не нужен.
                return localStorageType === '' ? 'all' : 'image_cpp';
            }

            // R112 (2026-10-11): сервер ЯВНО сообщает «доминирующего типа нет»
            // (backendEngine=auto) — это смешанный кластер llama.cpp + Ollama.
            // Раньше такая комбинация считалась «сервер не знает тип», и код уходил
            // в ветку ниже, где _engineToType('auto') возвращал 'all' — то есть
            // пользовательский фильтр «llama.cpp»/«Ollama» сбрасывался на «Все»
            // каждые 2 секунды (cluster update). Теперь фильтр сохраняется, а если
            // его не было — показываем все бэкенды.
            if ((serverEngine === 'auto' || serverEngine === '') && !effectiveType) {
                window.__lastClusterState = state;
                try { this.applyChrome(); } catch (e) { /* chrome не критичен */ }
                if (!localStorageType || localStorageType === 'all') {
                    this._storeType('all');
                    this.updateUI('all');
                    return 'all';
                }
                return localStorageType;
            }

            // Определяем целевой тип из серверных данных
            // Приоритет: effectiveBackendType > backendEngine
            var targetType = null;
            if (effectiveType === 'llama_cpp') {
                targetType = 'llama_cpp';
            } else if (effectiveType === 'ollama') {
                targetType = 'ollama';
            } else if (effectiveType === 'image_cpp') {
                targetType = 'image_cpp';
            } else if (serverEngine === 'llama_cpp') {
                targetType = 'llama_cpp';
            } else if (serverEngine === 'image_cpp') {
                targetType = 'image_cpp';
            } else if (serverEngine === 'ollama_api') {
                targetType = 'ollama';
            }

			window.__lastClusterState = state;

			if (targetType) {
				// Сервер — источник истины для backendEngine.
				// ВСЕГДА синхронизируем localStorage и UI из серверных данных.
				// Исключение: если пользовательское значение совпадает с серверным —
				// просто обновляем UI без перезаписи localStorage (избегаем лишних записей).
				if (localStorageType === targetType) {
					console.log('[BackendTypeFilter] localStorage already matches server (' + targetType + '). Updating UI only.');
					this.updateUI(targetType);
					return targetType;
				}
				// Серверное значение отличается от localStorage (или localStorage пуст) —
				// перезаписываем localStorage из сервера
				console.log('[BackendTypeFilter] Server is source of truth. Syncing localStorage from ' + (localStorageType || 'null') + ' to ' + targetType);
				localStorage.setItem(STORAGE_KEY, targetType);
				this.updateUI(targetType);
				return targetType;
			}

            // Сервер не знает тип (backendEngine пуст, effective пуст) —
            // пытаемся получить из API config
            var self = this;
            if (window.Api && window.Api.config) {
                window.Api.config().then(function (serverConfig) {
                    window.__lastServerConfig = serverConfig;
                    if (serverConfig && serverConfig.backendEngine) {
                        var configType = self._engineToType(serverConfig.backendEngine);
                        self._storeType(configType);
                        self.updateUI(configType);
                    }
                }).catch(function () {
                    // API недоступен — остаёмся на текущем типе из localStorage
                });
            }
        },

        /**
         * Обновить UI: показать/скрыть вкладку GGUF и режимы.
         *
         * fromFilter = true: type пришёл от пользовательского фильтра («Все» /
         * «Ollama» / «llama.cpp» / «image.cpp») — маркер обязан подтвердить выбор.
         */
        updateUI: function (type) {
            this.toggleGgufTab(type);
            this.toggleImageTab();
            this.toggleAgentsTab(type);
            this.toggleModeCards(type);
            this.toggleBackendFormFields(type);
            this.updateSettingSections(type);
            this.updateEngineBadge(type, true);
        },

        /**
         * clusterComposition — ФАКТИЧЕСКИЙ состав кластера по типам бэкендов.
         *
         * R112 (2026-10-11): маркер в главном меню обязан показывать, какие типы
         * бэкендов реально обслуживают запросы. Раньше при кластере
         * «llama.cpp + Ollama» бейдж называл ОДИН тип (llama.cpp) — вторая
         * половина стенда была невидима, и оператор считал, что она не
         * подключилась. Теперь состав берётся из backendTypeCounts балансера.
         *
         * Возвращает null, если данных о составе нет.
         */
        clusterComposition: function () {
            var counts = this._clusterTypeCounts;
            if (!counts) return null;
            var items = [];
            if (counts.llama_cpp) items.push({ label: 'llama.cpp', icon: '🦒' });
            if (counts.ollama) items.push({ label: 'Ollama', icon: '🦙' });
            if (counts.image_cpp) items.push({ label: 'image.cpp', icon: '🎨' });
            // R903: анимация - ортогональный класс бэкендов; в текстовый фильтр
            // не входит, но в фактическом составе кластера должна быть видна.
            if (counts.unimate) items.push({ label: 'unimate', icon: '🏃' });
            if (items.length === 0) return null;
            return {
                items: items,
                text: items.map(function (i) { return i.label; }).join(' + '),
                icon: items.map(function (i) { return i.icon; }).join(''),
            };
        },

        /**
         * Обновить маркер типа движка в сайдбаре.
         *
         * fromFilter = true — значение пришло от пользовательского фильтра,
         * поэтому называем выбранный тип (подтверждение выбора). Иначе маркер
         * описывает СОСТАВ кластера: при нескольких типах — «llama.cpp + Ollama»
         * (R112), при одном — как раньше.
         */
        updateEngineBadge: function (type, fromFilter) {
            var badge = document.getElementById('backendEngineBadge');
            var label = document.getElementById('backendEngineLabel');
            if (!badge || !label) return;

            // R94: пустой/неизвестный тип больше не оставляет «Автоопределение…» —
            // режим восстанавливается из данных балансера.
            type = this.resolvedEngineType(type);

            badge.classList.remove('engine-ollama', 'engine-llama_cpp', 'engine-image_cpp', 'engine-auto', 'engine-mixed');

            var icon = '🔌';
            var text = (window.I18N ? I18N.t('dashboard.engine_auto') : 'Автоопределение...');
            var cssClass = 'engine-auto';
            var title = (window.I18N ? I18N.t('dashboard.engine_hint_auto') : 'Тип движка: автоопределение');

            if (type === 'llama_cpp') {
                icon = '🦒';
                text = 'llama.cpp';
                cssClass = 'engine-llama_cpp';
                title = (window.I18N ? I18N.t('dashboard.engine_hint_llama_cpp') : 'Движок: llama.cpp');
            } else if (type === 'image_cpp') {
                // R-Image Phase 5: выбран фильтр «image.cpp» — маркер в сайдбаре тоже
                // должен это показать (иначе смена фильтра выглядит как «ничего не произошло»).
                icon = '🎨';
                text = 'image.cpp';
                cssClass = 'engine-image_cpp';
                title = (window.I18N ? I18N.t('dashboard.engine_hint_image_cpp') : 'Движок: image.cpp (stable-diffusion.cpp)');
            } else if (type === 'ollama') {
                icon = '🦙';
                text = 'Ollama API';
                cssClass = 'engine-ollama';
                title = (window.I18N ? I18N.t('dashboard.engine_hint_ollama') : 'Движок: Ollama API');
            } else if (type === 'mixed') {
                // R94: смешанный кластер (есть и текстовые, и image-бэкенды) —
                // раньше показывался нейтральный «Автоопределение…», и оператор
                // не понимал, в каком режиме WebUI. Теперь режим назван явно.
                icon = '🦒';
                text = 'llama.cpp + image.cpp';
                cssClass = 'engine-mixed';
                title = 'В кластере есть и текстовые (llama.cpp), и image-бэкенды';
            }

            // R112: состав кластера важнее «доминирующего» типа. Показываем его,
            // когда тип не выбран пользователем вручную и в кластере больше одного
            // типа бэкендов (llama.cpp + Ollama — штатный смешанный стенд).
            var composition = this.clusterComposition();
            if (!fromFilter && composition && composition.items.length > 1) {
                icon = composition.icon;
                text = composition.text;
                cssClass = 'engine-mixed';
                title = 'Бэкенды в кластере: ' + composition.text;
                if (typeof badge.setAttribute === 'function') {
                    badge.setAttribute('data-cluster-composition', composition.text);
                }
            }

            var iconEl = badge.querySelector('.engine-icon');
            if (iconEl) iconEl.textContent = icon;
            label.textContent = text;
            badge.classList.add(cssClass);
            badge.title = title;

            // Синхронизируем карточки в настройках если они есть
            if (window.SettingsUI && window.SettingsUI.syncBackendEngineCards) {
                window.SettingsUI.syncBackendEngineCards(composition && composition.items.length > 1 ? 'mixed' : type);
            }
        },

        /**
        /**
         * Вкладка Agents в сайдбаре — ВСЕГДА видна (R134, 2026-10-16).
         *
         * БЫЛО: при типе движка llama_cpp пункт получал display:none. На стенде,
         * где единственный живой текстовый бэкенд — llama.cpp, это скрывало
         * вкладку при ЛЮБОЙ ширине окна, и оператор видел «в панели нет вкладки
         * агенты», хотя она есть в разметке (data-page="agents").
         *
         * Тот же урок, что у toggleGgufTab (R94): видимость пункта меню не должна
         * зависеть от ФИЛЬТРА по типу движка — иначе пункт исчезает, а вернуть его
         * оператор может только чисткой localStorage. Раз агентов нет — это
         * показывает сама страница (пустое состояние, agents.no_agents), а не
         * пропажа пункта меню.
         */
        toggleAgentsTab: function (type) {
            var agentsNav = document.querySelector('.nav-item[data-page="agents"]');
            if (!agentsNav) return;
            agentsNav.style.display = '';
            agentsNav.title = '';
            if (window.NavGroups && typeof window.NavGroups.sync === 'function') window.NavGroups.sync();
        },

        /**
         * Показать/скрыть вкладку GGUF в сайдбаре.
         *
         * R94 (2026-10-09): видимость решает СОСТАВ КЛАСТЕРА (есть ли текстовые
         * бэкенды), а не текущий UI-фильтр.
         *
         * БЫЛО: `type === 'llama_cpp' ? показать : скрыть`. Достаточно было
         * выбрать «Все» (localStorage === '') или «image.cpp», чтобы страница
         * «GGUF models» исчезла из сайдбара — а syncFromClusterState для этих
         * значений выходит раньше и обратно её уже не показывал. Оператор видел
         * «не может определить, в каком он режиме, и не отображает gguf models
         * страницу» и вернуться мог только чисткой localStorage.
         */
        toggleGgufTab: function (type) {
            var ggufNav = document.querySelector('.nav-item[data-page="gguf"]');
            if (!ggufNav) return;

            var show = this.clusterHasText();
            ggufNav.style.display = show ? '' : 'none';
            ggufNav.title = show ? '' : (window.I18N ? I18N.t('dashboard.engine_hint_auto') : '');
            // R680: страница читается геттером (см. bindPage выше). Раньше здесь
            // стояло `window.ui.currentPage === 'gguf'` — свойства не существует,
            // условие было ложным ВСЕГДА, и оператор оставался на скрытой странице.
            if (!show) leaveHiddenPage('gguf');
            if (window.NavGroups && typeof window.NavGroups.sync === 'function') window.NavGroups.sync();
        },

        /**
         * R94: страница «Image-модели» — видна, когда в кластере есть image-бэкенды.
         * Раньше её видимость никто не согласовывал, и на чисто текстовом стенде
         * она могла висеть пустой (или наоборот пропадать после смены режима).
         */
        toggleImageTab: function () {
            var nav = document.querySelector('.nav-item[data-page="image"]');
            if (!nav) return;
            var show = this.clusterHasImage();
            nav.style.display = show ? '' : 'none';
            // R680: тот же контракт страницы, что и в toggleGgufTab выше.
            if (!show) leaveHiddenPage('image');
            if (window.NavGroups && typeof window.NavGroups.sync === 'function') window.NavGroups.sync();
        },

        /**
         * clusterTypeCounts — состав кластера из последнего /api/v1/cluster
         * (backendTypeCounts). Источник истины по типам бэкендов.
         */
        clusterTypeCounts: function () {
            if (this._clusterTypeCounts) return this._clusterTypeCounts;
            var st = window.__lastClusterState;
            return (st && st.backendTypeCounts) || null;
        },

        /**
         * clusterHasText — есть ли в кластере текстовые бэкенды (llama.cpp/Ollama).
         * Состав неизвестен → true (лучше показать страницу, чем спрятать).
         */
        clusterHasText: function () {
            var c = this.clusterTypeCounts();
            if (!c) return true;
            return ((c.llama_cpp || 0) + (c.ollama || 0)) > 0;
        },

        /** clusterHasImage — есть ли в кластере image-бэкенды. */
        clusterHasImage: function () {
            var c = this.clusterTypeCounts();
            if (!c) return true;
            return (c.image_cpp || 0) > 0;
        },

        /**
         * resolvedEngineType — РЕЖИМ, который показывает WebUI.
         *
         * R94: раньше при «пустом» фильтре бейдж оставался «Автоопределение…»
         * навсегда (жалоба «пропала определённость»). Теперь при отсутствии
         * явного типа берём серверный backendEngine/effectiveBackendType, а если
         * и его нет — состав кластера (в т.ч. смешанный режим).
         */
        resolvedEngineType: function (type) {
            if (type === 'llama_cpp' || type === 'ollama' || type === 'image_cpp') return type;
            var server = this._serverEngineType || '';
            if (server === 'llama_cpp' || server === 'image_cpp') return server;
            if (server === 'ollama' || server === 'ollama_api') return 'ollama';
            if (this.clusterHasText() && this.clusterHasImage()) return 'mixed';
            if (this.clusterHasImage()) return 'image_cpp';
            if (this.clusterHasText()) return 'llama_cpp';
            return '';
        },

        /**
         * applyChrome — привести сайдбар и бейдж режима в соответствие с данными
         * балансера. Вызывается на каждом cluster-update (в т.ч. когда
         * пользовательский фильтр «Все»/«image.cpp» не даёт звать updateUI).
         */
        applyChrome: function () {
            // Пользовательский фильтр (если он конкретный) имеет приоритет над
            // составом кластера: иначе после клика по «llama.cpp» маркер через
            // 2 секунды (следующий cluster update) снова показывал бы весь
            // состав, и выбор выглядел бы сброшенным.
            var filterType = null;
            try { filterType = this.getCurrentType(); } catch (e) { /* не критично */ }
            var explicit = (filterType === 'llama_cpp' || filterType === 'ollama' || filterType === 'image_cpp')
                ? filterType
                : null;

            this.toggleGgufTab(this.resolvedEngineType(null));
            this.toggleImageTab();
            // fromFilter = true только когда тип выбран пользователем; иначе
            // маркер описывает состав кластера («llama.cpp + Ollama + image.cpp»).
            this.updateEngineBadge(explicit || this.resolvedEngineType(null), !!explicit);
        },

        /**
         * Показать/скрыть карточки режимов в настройках.
         *
         * R112 (2026-10-11): режим и тип бэкенда развязаны, поэтому режимные
         * карточки БОЛЬШЕ НЕ СКРЫВАЮТСЯ по типу: любой режим работает с любым
         * типом. Раньше при фильтре «llama.cpp» прятались replication /
         * rpc_coordinator (а при «Ollama» — virtual_router /
         * distributed_inference), и выбранный режим молча сбрасывался на
         * standard — то есть смена типа бэкенда меняла режим работы кластера.
         * Теперь карточки всегда видимы; скрывать их может только серверная
         * совместимость (types.ModeBackendTypes, с R112 — все режимы для всех).
         */
        toggleModeCards: function (type) {
            var modeCards = document.querySelectorAll('.mode-card');
            modeCards.forEach(function (card) {
                if (!card.getAttribute('data-mode')) return;
                card.style.display = '';
            });
        },

        /**
         * Показать/скрыть поля в форме добавления бэкенда.
         * R-Image Phase 5: у каждого типа ровно один свой блок полей —
         * llama-поля (cppWorkerPort/grpcPort) для image_cpp скрыты, иначе оператор
         * заполнял бы поля, которые сервер игнорирует (у image-бэкенда imagePort).
         */
        toggleBackendFormFields: function (type) {
            var ollamaFields = document.querySelectorAll('.backend-field-ollama');
            var llamaCppFields = document.querySelectorAll('.backend-field-llama');
            var imageFields = document.querySelectorAll('.backend-field-image');

            ollamaFields.forEach(function (f) {
                f.style.display = (type === 'ollama') ? '' : 'none';
            });
            llamaCppFields.forEach(function (f) {
                f.style.display = (type === 'llama_cpp') ? '' : 'none';
            });
            imageFields.forEach(function (f) {
                f.style.display = (type === 'image_cpp') ? '' : 'none';
            });
            // R1100: для llama.cpp операторские maxConcurrent/maxModels —
            // искусственные потолки; UI их не предлагает. Для остальных типов
            // (image/ollama) эти поля остаются доступными.
            document.querySelectorAll('.backend-field-operator-limit').forEach(function (f) {
                f.style.display = (type === 'llama_cpp') ? 'none' : '';
            });
        },

        /**
         * Показать/скрыть секции настроек в зависимости от типа бэкенда.
         */
        updateSettingSections: function (type) {
            // Ollama-специфичные секции
            var ollamaSections = document.querySelectorAll('.settings-section-ollama');
            ollamaSections.forEach(function (s) {
                s.style.display = (type === 'ollama') ? '' : 'none';
            });

            // llama.cpp-специфичные секции
            var llamaCppSections = document.querySelectorAll('.settings-section-llama');
            llamaCppSections.forEach(function (s) {
                s.style.display = (type === 'llama_cpp') ? '' : 'none';
            });
        },

        /**
         * Возвращает список режимов, доступных для данного типа бэкенда.
         *
         * R112 (2026-10-11): режим и тип бэкенда больше не связаны — любой режим
         * работает с любым типом (llama.cpp и Ollama обслуживают одну и ту же
         * Ollama-поверхность /api/*). Серверная модель — types.ModeBackendTypes,
         * где у всех режимов один и тот же набор типов.
         */
        getAvailableModes: function (type) {
            return ['standard', 'replication', 'rpc_coordinator', 'virtual_router', 'distributed_inference'];
        },

        /**
         * Проверяет, разрешён ли режим для текущего типа бэкенда.
         */
        isModeAvailable: function (mode, type) {
            var modes = this.getAvailableModes(type || this.getCurrentType());
            return modes.indexOf(mode) >= 0;
        },

        /**
         * Фильтрует массив бэкендов по текущему типу.
         * Используется как клиентский fallback, если сервер не отфильтровал.
         * При type='ollama' — оставляет только ollama (или пустой тип как ollama).
         * При type='llama_cpp' — оставляет только llama_cpp.
         * При type='image_cpp' — оставляет только image_cpp.
         * При type=null/undefined — возвращает все без фильтрации.
         * Если после фильтрации результат пуст — возвращает ВСЕ бэкенды (fallback),
         * чтобы UI не оставался пустым при несоответствии типов.
         *
         * R-Image Phase 5: image_cpp — ортогональный класс, поэтому при текстовом
         * фильтре (ollama/llama_cpp) image-бэкенды НЕ выбрасываются. Иначе
         * зарегистрированный image-бэкенд исчезал бы со страницы «Бэкенды» при
         * backendEngine=llama_cpp и оператор не смог бы его ни увидеть, ни удалить.
         */
        filterBackends: function (backends, type) {
            if (!backends || !Array.isArray(backends)) return backends || [];
            if (!type) return backends;
            var filtered = backends.filter(function (b) {
                var bt = b.backend_type || b.BackendType || b.type || '';
                if (type === 'ollama') {
                    return bt === 'ollama' || bt === '' || bt === 'ollama_api' || bt === 'image_cpp';
                }
                if (type === 'llama_cpp') {
                    return bt === 'llama_cpp' || bt === 'image_cpp';
                }
                if (type === 'image_cpp') {
                    return bt === 'image_cpp';
                }
                return true;
            });
            // Fallback: если после фильтрации пусто — показываем все (нет ни одного бэкенда нужного типа)
            if (filtered.length === 0) {
                console.debug('[BackendTypeFilter] No backends match type ' + type + '. Showing all backends.');
                return backends;
            }
            return filtered;
        }
    };

    // Экспорт в глобальную область
    window.BackendTypeFilter = BackendTypeFilter;

})();