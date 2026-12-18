/**
 * settings-ui.js — Mode Selector, Accordion Sections, Field Visibility
 * OllamaLegion WebUI
 */
(function () {
    'use strict';

    const MODES = {
        standard: 'standard',
        replication: 'replication',
        rpc_coordinator: 'rpc_coordinator',
        virtual_router: 'virtual_router',
        distributed_inference: 'distributed_inference'
    };

    const STORAGE_KEY_SECTIONS = 'ollamalegion_settings_sections';
    const SECTIONS_UI_KEY = 'settings.sections';

    // ---- Запись в поля (R676) ----
    //
    // ЖИВАЯ ЖАЛОБА. «Постоянное обновление стирает то, что я ввёл в формы».
    // Здесь записи `radio.checked = true` / `el.value = …` шли напрямую, мимо
    // защит R512/R662 (они глушили перерисовку, но не запись). Теперь запись идёт
    // через SafeForm (js/modules/safe-form.js): поле, которое оператор менял,
    // или поле на странице со свежей несохранённой правкой не трогается.
    //
    // opts.force — для синхронизации ВЫБОРА (радио-группа режима/движка), которая
    // следует за действием оператора: клик по карточке уже переключил радио, и
    // повторная синхронизация обязана совпасть с ним, иначе подсветка карточки и
    // выбранное значение разъедутся. Значения серверного конфига пишутся БЕЗ force.
    function writeValue(el, value, opts) {
        if (!el) { return false; }
        var SF = (typeof window !== 'undefined') ? window.SafeForm : null;
        if (SF && typeof SF.setValue === 'function') { return SF.setValue(el, value, opts); }
        el.value = value;
        return true;
    }

    function writeChecked(el, value, opts) {
        if (!el) { return false; }
        var SF = (typeof window !== 'undefined') ? window.SafeForm : null;
        if (SF && typeof SF.setChecked === 'function') { return SF.setChecked(el, value, opts); }
        el.checked = !!value;
        return true;
    }

    // ---- Accordion Sections ----

    function setupAccordion() {
        document.querySelectorAll('.settings-section-header').forEach(function (header) {
            header.addEventListener('click', function () {
                var section = header.closest('.settings-section');
                var body = section.querySelector('.settings-section-body');
                var toggle = header.querySelector('.section-toggle');
                var isOpen = body.classList.contains('open');

                if (isOpen) {
                    body.classList.remove('open');
                    body.style.maxHeight = '0px';
                    body.style.opacity = '0';
                    if (toggle) toggle.textContent = '▶';
                } else {
                    body.classList.add('open');
                    // R66b: если страница настроек ещё скрыта (display:none у
                    // #settings-page), scrollHeight == 0 — не пишем inline
                    // max-height:0px, иначе секция остаётся схлопнутой, пока
                    // пользователь не кликнет по заголовку второй раз.
                    // В этом случае отдаём управление CSS .settings-section-body.open
                    // (max-height:2000px), а точную высоту подставит
                    // reapplyAccordionHeights() при показе страницы.
                    body.style.maxHeight = body.scrollHeight > 0 ? (body.scrollHeight + 'px') : 'none';
                    body.style.opacity = '1';
                    if (toggle) toggle.textContent = '▼';
                }

                saveAccordionState(header.dataset.section || '', !isOpen);
            });
        });
    }

    function readAccordionState() {
        var ui = (typeof window !== 'undefined') ? window.UIState : null;
        if (ui && typeof ui.getJSON === 'function') {
            try {
                var current = ui.getJSON(SECTIONS_UI_KEY, null);
                if (current && typeof current === 'object' && !Array.isArray(current)) {
                    return current;
                }
            } catch (e) { /* читаем legacy-ключ ниже */ }
            try {
                var legacy = JSON.parse((typeof localStorage !== 'undefined'
                    ? localStorage.getItem(STORAGE_KEY_SECTIONS) : '') || 'null');
                if (legacy && typeof legacy === 'object' && !Array.isArray(legacy)) {
                    if (typeof ui.setJSON === 'function') ui.setJSON(SECTIONS_UI_KEY, legacy);
                    if (typeof localStorage !== 'undefined') localStorage.removeItem(STORAGE_KEY_SECTIONS);
                    return legacy;
                }
            } catch (e) { /* ignore */ }
            return {};
        }
        try {
            return JSON.parse((typeof localStorage !== 'undefined'
                ? localStorage.getItem(STORAGE_KEY_SECTIONS) : '') || '{}') || {};
        } catch (e) {
            return {};
        }
    }

    function writeAccordionState(state) {
        var ui = (typeof window !== 'undefined') ? window.UIState : null;
        if (ui && typeof ui.setJSON === 'function') {
            ui.setJSON(SECTIONS_UI_KEY, state);
            try {
                if (typeof localStorage !== 'undefined') localStorage.removeItem(STORAGE_KEY_SECTIONS);
            } catch (e) { /* ignore */ }
            return;
        }
        try {
            if (typeof localStorage !== 'undefined') {
                localStorage.setItem(STORAGE_KEY_SECTIONS, JSON.stringify(state));
            }
        } catch (e) { /* ignore */ }
    }

    function saveAccordionState(sectionId, isOpen) {
        try {
            var state = readAccordionState();
            state[sectionId] = isOpen;
            writeAccordionState(state);
        } catch (e) { /* ignore */ }
    }

    function restoreAccordionState() {
        try {
            var state = readAccordionState();
            document.querySelectorAll('.settings-section').forEach(function (section) {
                var header = section.querySelector('.settings-section-header');
                var body = section.querySelector('.settings-section-body');
                var toggle = header ? header.querySelector('.section-toggle') : null;
                var sectionId = header ? (header.dataset.section || '') : '';

                // Default: open
                var shouldOpen = state[sectionId] !== false;

                if (shouldOpen) {
                    if (body) {
                        body.classList.add('open');
                        // R66b: НЕ пишем inline max-height, когда высота ещё не
                        // измерима (страница настроек скрыта на момент init →
                        // scrollHeight == 0). Раньше сюда попадал '0px', который
                        // перебивал .settings-section-body.open{max-height:2000px}
                        // и обрезал содержимое всех 11 секций (в живом UI
                        // измерялось clientHeight 32px вместо 774px у секции).
                        if (body.scrollHeight > 0) {
                            body.style.maxHeight = body.scrollHeight + 'px';
                        } else {
                            body.style.maxHeight = 'none';
                        }
                        body.style.opacity = '1';
                    }
                    if (toggle) toggle.textContent = '▼';
                } else {
                    if (body) {
                        body.classList.remove('open');
                        body.style.maxHeight = '0px';
                        body.style.opacity = '0';
                    }
                    if (toggle) toggle.textContent = '▶';
                }
            });
        } catch (e) { /* ignore */ }
    }

    /**
     * reapplyAccordionHeights — R66b: пересчитать inline max-height у открытых
     * секций, когда страница настроек УЖЕ видима. Вызывается из app.js при
     * переходе на settings (switchPage/refreshPage) — без этого схлопнутые
     * на этапе init секции остаются высотой 0 до ручного клика.
     */
    function reapplyAccordionHeights() {
        document.querySelectorAll('.settings-section').forEach(function (section) {
            var body = section.querySelector('.settings-section-body');
            if (!body || !body.classList.contains('open')) return;
            body.style.maxHeight = body.scrollHeight > 0 ? (body.scrollHeight + 'px') : 'none';
        });
    }

    // ---- Mode Selector ----

    function setupModeSelector() {
        // NOTE: Смена режима теперь полностью контролируется mode-wizard.js.
        // Этот метод только инициализирует визуальное состояние без обработчиков change,
        // чтобы избежать конфликта с мастером переформирования.
        var current = getCurrentMode();
        if (current) {
        }
    }

    /**
     * Принудительная синхронизация UI с серверным operatingMode.
     * Вызывается из app.js при загрузке настроек и после применения мастера.
     */
    function syncModeFromServer(serverMode) {
        if (!serverMode) return;
        var radio = document.querySelector('input[name="operatingMode"][value="' + serverMode + '"]');
        if (radio) {
            // R676: выбор режима — синхронизация радио-группы (см. writeChecked).
            writeChecked(radio, true, { force: true });
        }
    }

    function getCurrentMode() {
        var checked = document.querySelector('input[name="operatingMode"]:checked');
        return checked ? checked.value : 'standard';
    }


    /**
     * showModeFields(mode, rootEl) — показать набор полей выбранного режима.
     *
     * R66b (2026-09-22): id контейнеров мастера были ТАКИМИ ЖЕ, как на странице
     * Settings (`modeFields-<mode>`), поэтому document.getElementById() выбирал
     * скрытую копию страницы Settings, а fieldset мастера оставался
     * display:none — шаг 4 «Параметры режима» выглядел пустой коробкой.
     * Теперь id мастера уникальны (`wiz-modeFields-<mode>`), а rootEl
     * позволяет искать строго внутри переданного контейнера.
     */

    // R567 (W1): режимов в UI больше нет — «зависимых от режима» страниц не осталось,
    // список пуст осознанно. Независимые страницы остаются как РЕЕСТР видимости
    // сайдбара: его сверяет с разметкой тест sidebar-nav-r497.
    // R567 (W1): режимов в UI больше нет, режимного скрытия страниц тоже. Оба списка
    // остаются как РЕЕСТР видимости сайдбара (сверку с разметкой делает sidebar-nav-r497).
    // R595 (2026-11-19): списки видимости сайдбара УДАЛЕНЫ вместе с механизмом,
    // который их читал. После W1 (R560–R567: режимы снесены, `updateVariantSections`
    // и `navMap` убраны) у `navModeDependent` и `navModeIndependent` не осталось ни
    // одного потребителя — их читал только сторож в тесте. Правило проекта
    // «потребитель или удаление»: держать два массива, которые ни на что не влияют,
    // значит поддерживать иллюзию, что скрытие пунктов меню ещё существует.



    function confirmModeChange(newMode) {
        var msg = window.I18N
            ? I18N.t('settings.mode.confirm_change')
            : 'Changing the operating mode may affect active connections. Continue?';
        return confirm(msg);
    }

    // ---- Collect Mode Config ----

    function collectModeConfig() {
        var mode = getCurrentMode();
        var config = {
            enabled: mode !== 'standard'
        };

        switch (mode) {
            case 'replication':
                config.modelReplication = {
                    enabled: true,
                    defaultMinInstances: parseIntField('modelReplicationMinInstances', 1),
                    defaultMaxInstances: parseIntField('modelReplicationMaxInstances', 3),
                    idleUnloadAfter: textField('modelReplicationIdleUnload', '10m')
                };
                break;
            case 'rpc_coordinator':
                config.rpcCoordinator = {
                    enabled: true,
                    coordinatorURL: textField('rpcCoordinatorURL', ''),
                    workerPort: parseIntField('rpcCoordinatorWorkerPort', 18050),
                    protocol: textField('rpcCoordinatorProtocol', 'http'),
                    timeout: textField('rpcCoordinatorTimeout', '30s')
                };
                break;
            case 'virtual_router':
                config.virtualModels = {
                    enabled: true,
                    coordMode: textField('virtualModelsCoordMode', 'sequential'),
                    timeout: parseIntField('virtualModelsTimeout', 30000)
                };
                break;
            case 'distributed_inference':
                config.distInference = {
                    enabled: true,
                    grpcPort: parseIntField('distInferenceGrpcPort', 19000)
                };
                break;
            default:
                // Standard mode — no RPC config
                break;
        }

        return { mode: mode, config: config };
    }

    function parseIntField(id, fallback) {
        var el = document.getElementById(id);
        return el ? (parseInt(el.value) || fallback) : fallback;
    }

    function textField(id, fallback) {
        var el = document.getElementById(id);
        return el ? (el.value || fallback) : fallback;
    }

    // ---- Apply Mode Config (load from server) ----

    function applyModeConfig(serverConfig) {
        if (!serverConfig) return;

        // Determine mode from server config
        var mode = 'standard';
        if (serverConfig.modelReplication && serverConfig.modelReplication.enabled) mode = 'replication';
        else if (serverConfig.rpcCoordinator && serverConfig.rpcCoordinator.enabled) mode = 'rpc_coordinator';
        else if (serverConfig.virtualModels && serverConfig.virtualModels.enabled) mode = 'virtual_router';
        else if (serverConfig.distInference && serverConfig.distInference.enabled) mode = 'distributed_inference';

        var radio = document.querySelector('input[name="operatingMode"][value="' + mode + '"]');
        if (radio) {
            // R676: синхронизация радио-группы (см. writeChecked).
            writeChecked(radio, true, { force: true });
        }

        // Fill fields per mode
        if (serverConfig.modelReplication) {
            setFieldValue('modelReplicationMinInstances', serverConfig.modelReplication.defaultMinInstances);
            setFieldValue('modelReplicationMaxInstances', serverConfig.modelReplication.defaultMaxInstances);
            setFieldValue('modelReplicationIdleUnload', serverConfig.modelReplication.idleUnloadAfter);
        }
        if (serverConfig.rpcCoordinator) {
            setFieldValue('rpcCoordinatorURL', serverConfig.rpcCoordinator.coordinatorURL);
            setFieldValue('rpcCoordinatorWorkerPort', serverConfig.rpcCoordinator.workerPort);
            setFieldValue('rpcCoordinatorProtocol', serverConfig.rpcCoordinator.protocol);
            setFieldValue('rpcCoordinatorTimeout', serverConfig.rpcCoordinator.timeout);
        }
        if (serverConfig.virtualModels) {
            setFieldValue('virtualModelsCoordMode', serverConfig.virtualModels.coordMode);
            setFieldValue('virtualModelsTimeout', serverConfig.virtualModels.timeout);
        }
        if (serverConfig.distInference) {
            setFieldValue('distInferenceGrpcPort', serverConfig.distInference.grpcPort);
        }
    }

    function setFieldValue(id, value) {
        var el = document.getElementById(id);
        if (el && value !== undefined && value !== null) {
            // R676: значения приходят из серверного конфига — запись без force,
            // чтобы не затереть набранное оператором (см. writeValue).
            writeValue(el, value);
        }
    }

    // ---- Validation ----

    function validateModeFields() {
        var mode = getCurrentMode();
        var errors = [];

        switch (mode) {
            case 'rpc_coordinator':
                var url = textField('rpcCoordinatorURL', '');
                if (!url) errors.push('Coordinator URL is required');
                var port = parseIntField('rpcCoordinatorWorkerPort', 0);
                if (port < 1024 || port > 65535) errors.push('Worker port must be between 1024 and 65535');
                var timeout = textField('rpcCoordinatorTimeout', '');
                if (timeout && !/^\d+[smh]$/.test(timeout)) errors.push('Timeout must be like 30s, 5m, 1h');
                break;
            case 'virtual_router':
                var vmTimeout = parseIntField('virtualModelsTimeout', 0);
                if (vmTimeout < 1000) errors.push('Timeout must be at least 1000ms');
                break;
            case 'distributed_inference':
                var gPort = parseIntField('distInferenceGrpcPort', 0);
                if (gPort < 1024 || gPort > 65535) errors.push('gRPC port must be between 1024 and 65535');
                break;
            case 'replication':
                var minInst = parseIntField('modelReplicationMinInstances', 0);
                var maxInst = parseIntField('modelReplicationMaxInstances', 0);
                if (minInst < 0) errors.push('Min instances must be >= 0');
                if (maxInst < minInst) errors.push('Max instances must be >= min instances');
                break;
        }

        return errors;
    }

    // ---- Backend Engine Switch ----

    function setupBackendEngineSwitch() {
        var cards = document.querySelectorAll('#backendEngineCards .mode-card[data-backend-engine-type]');
        cards.forEach(function (card) {
            card.addEventListener('click', function (e) {
                var radio = card.querySelector('input[name="settingsBackendEngine"]');
                if (!radio) return;

                var newType = radio.value;
                // R112 (2026-10-11): карточка «Авто» — это UI-тип «Все» (тип бэкенда
                // не навязан, движок определяется составом кластера).
                var uiType = (newType === 'auto') ? 'all' : newType;
                var currentType = window.BackendTypeFilter
                    ? BackendTypeFilter.getCurrentType()
                    : (localStorage.getItem('ollamalegion_backend_type') || 'ollama');

                // Проверяем, что тип действительно меняется
                if (uiType === currentType) return;

                // Принудительно переключаем визуально (браузер уже сделал это,
                // но гарантируем синхронизацию с нашим состоянием)
                syncBackendEngineCards(uiType);

                // Проверяем совместимость режима с новым типом.
                // R112: режим и тип развязаны — доступны все режимы, сброса нет.
                var currentMode = getCurrentMode();
                var availableModes = window.BackendTypeFilter
                    ? BackendTypeFilter.getAvailableModes(uiType)
                    : ['standard', 'replication', 'rpc_coordinator', 'virtual_router', 'distributed_inference'];

                var modeNeedsReset = availableModes.indexOf(currentMode) < 0;

                var targetLabel = newType === 'auto' ? 'Авто (llama.cpp + Ollama)' : (newType === 'llama_cpp' ? 'llama.cpp' : 'Ollama API');
                var msg = window.I18N
                    ? I18N.t('wizard.backend_type_confirm_change')
                    : '\u0412\u044B \u0443\u0432\u0435\u0440\u0435\u043D\u044B, \u0447\u0442\u043E \u0445\u043E\u0442\u0438\u0442\u0435 \u0441\u043C\u0435\u043D\u0438\u0442\u044C \u0442\u0438\u043F \u0434\u0432\u0438\u0436\u043A\u0430 \u043D\u0430 \u00AB' + targetLabel + '\u00BB?';

                if (modeNeedsReset) {
                    msg += '\n\n' + (window.I18N
                        ? I18N.t('wizard.backend_type_mode_reset')
                        : '\u0422\u0435\u043A\u0443\u0449\u0438\u0439 \u0440\u0435\u0436\u0438\u043C \u0431\u0443\u0434\u0435\u0442 \u0441\u0431\u0440\u043E\u0448\u0435\u043D \u043D\u0430 \u00ABStandard\u00BB.');
                }

                if (!confirm(msg)) return;

                // Сохраняем на сервер
                // R112: 'Авто' уходит как backendEngine=auto — сервер определяет
                // движок по фактическому составу кластера (llama.cpp и Ollama
                // работают вместе), а не по сохранённому значению.
                var payload = {
                    backendEngine: newType === 'auto' ? 'auto' : (newType === 'llama_cpp' ? 'llama_cpp' : 'ollama_api')
                };

                // Если режим нужно сбросить — включаем standard
                if (modeNeedsReset) {
                    payload.operatingMode = 'standard';
                }

                var statusMsg = document.getElementById('backendEngineStatusMsg');
                if (statusMsg) {
                    statusMsg.style.display = 'block';
                    statusMsg.textContent = window.I18N ? I18N.t('wizard.applying') : '\u041F\u0440\u0438\u043C\u0435\u043D\u0435\u043D\u0438\u0435...';
                    statusMsg.style.color = 'var(--text-muted)';
                }

                // Устанавливаем флаг защиты от гонки перед сохранением
                if (window.BackendTypeFilter) {
                    BackendTypeFilter._savingInProgress = true;
                    BackendTypeFilter._lastSavedType = newType;
                }

                if (window.Api && window.Api.updateConfig) {
                    window.Api.updateConfig(payload).then(function () {
                        // Снимаем флаг с задержкой — даём серверу время обновить cluster state
                        setTimeout(function () {
                            if (window.BackendTypeFilter) {
                                BackendTypeFilter._savingInProgress = false;
                            }
                        }, 2500);

                        // Обновляем кэш
                        if (window.__lastServerConfig) {
                            window.__lastServerConfig.backendEngine = newType === 'auto' ? 'auto' : (newType === 'llama_cpp' ? 'llama_cpp' : 'ollama_api');
                            if (modeNeedsReset) {
                                window.__lastServerConfig.operatingMode = 'standard';
                            }
                        }

                        // Обновляем UI (setCurrentType сам пишет localStorage в
                        // каноническом виде: «Все» = пустая строка).
                        if (window.BackendTypeFilter) {
                            BackendTypeFilter.setCurrentType(uiType);
                        }

                        // Синхронизируем карточки режимов
                        syncBackendEngineCards(uiType);

                        if (modeNeedsReset && window.SettingsUI) {
                            SettingsUI.syncModeFromServer('standard');
                        }

                        if (statusMsg) {
                            statusMsg.textContent = newType === 'auto'
                                ? '\u2705 \u0420\u0435\u0436\u0438\u043C \u00AB\u0410\u0432\u0442\u043E\u00BB: \u0434\u0432\u0438\u0436\u043E\u043A \u043E\u043F\u0440\u0435\u0434\u0435\u043B\u044F\u0435\u0442\u0441\u044F \u0441\u043E\u0441\u0442\u0430\u0432\u043E\u043C \u043A\u043B\u0430\u0441\u0442\u0435\u0440\u0430'
                                : (newType === 'llama_cpp'
                                    ? '\u2705 \u041F\u0435\u0440\u0435\u043A\u043B\u044E\u0447\u0435\u043D\u043E \u043D\u0430 llama.cpp'
                                    : '\u2705 \u041F\u0435\u0440\u0435\u043A\u043B\u044E\u0447\u0435\u043D\u043E \u043D\u0430 Ollama API');
                            statusMsg.style.color = 'var(--success)';
                            setTimeout(function () {
                                if (statusMsg) statusMsg.style.display = 'none';
                            }, 3000);
                        }

                        if (typeof showToast === 'function') {
                            showToast(
                                newType === 'auto'
                                    ? (window.I18N ? I18N.t('wizard.backend_type_switched_auto') : '\u0414\u0432\u0438\u0436\u043E\u043A: \u0430\u0432\u0442\u043E (llama.cpp + Ollama)')
                                    : (newType === 'llama_cpp'
                                        ? (window.I18N ? I18N.t('wizard.backend_type_switched_llama') : '\u041F\u0435\u0440\u0435\u043A\u043B\u044E\u0447\u0435\u043D\u043E \u043D\u0430 llama.cpp')
                                        : (window.I18N ? I18N.t('wizard.backend_type_switched_ollama') : '\u041F\u0435\u0440\u0435\u043A\u043B\u044E\u0447\u0435\u043D\u043E \u043D\u0430 Ollama API')),
                                'success'
                            );
                        }
                    }).catch(function (err) {
                        // Снимаем флаг при ошибке сохранения
                        if (window.BackendTypeFilter) {
                            BackendTypeFilter._savingInProgress = false;
                        }
                        if (statusMsg) {
                            statusMsg.textContent = (window.I18N ? I18N.t('wizard.error') : '\u041E\u0448\u0438\u0431\u043A\u0430') + ': ' + (err.message || err);
                            statusMsg.style.color = 'var(--danger)';
                        }
                        console.error('[SettingsUI] Failed to switch backend engine:', err);
                    });
                } else {
                    // Fallback: только локально
                    // Снимаем флаг — сохранения на сервер не будет
                    if (window.BackendTypeFilter) {
                        BackendTypeFilter._savingInProgress = false;
                    }
                    if (window.BackendTypeFilter) {
                        BackendTypeFilter.setCurrentType(uiType);
                    }
                    syncBackendEngineCards(uiType);
                    if (modeNeedsReset && window.SettingsUI) {
                        SettingsUI.syncModeFromServer('standard');
                    }
                    if (statusMsg) {
                        statusMsg.textContent = '\u26A0\uFE0F \u0421\u043E\u0445\u0440\u0430\u043D\u0435\u043D\u043E \u043B\u043E\u043A\u0430\u043B\u044C\u043D\u043E (\u0441\u0435\u0440\u0432\u0435\u0440 \u043D\u0435\u0434\u043E\u0441\u0442\u0443\u043F\u0435\u043D)';
                        statusMsg.style.color = 'var(--warning)';
                    }
                }
            });
        });
    }

    /**
     * Синхронизировать карточки выбора backend engine с текущим типом.
     *
     * R112 (2026-10-11): UI-тип «Все»/'all' и смешанный кластер ('mixed')
     * соответствуют карточке «Авто» — именно она означает «тип не навязан».
     */
    function syncBackendEngineCards(type) {
        var cardValue = (type === 'all' || type === 'mixed' || type === '' || type === null || type === undefined)
            ? 'auto'
            : type;
        document.querySelectorAll('#backendEngineCards .mode-card[data-backend-engine-type]').forEach(function (card) {
            var radio = card.querySelector('input[name="settingsBackendEngine"]');
            // R676: подсветка карточки и её радио обязаны совпадать — выбор
            // двигается действием оператора, поэтому запись принудительная.
            if (radio && radio.value === cardValue) {
                writeChecked(radio, true, { force: true });
                card.classList.add('active');
            } else {
                if (radio) writeChecked(radio, false, { force: true });
                card.classList.remove('active');
            }
        });
    }

    /**
     * Инициализировать отображение backend engine карточек из текущего состояния.
     */
    function initBackendEngineCards() {
        var currentType = window.BackendTypeFilter
            ? BackendTypeFilter.getCurrentType()
            : (localStorage.getItem('ollamalegion_backend_type') || 'ollama');
        syncBackendEngineCards(currentType);
    }

    // ---- Theme Picker (R55.10) ----

    /**
     * R55.10 (2026-08-25): Theme picker — 7 swatch buttons в Settings → General.
     *
     * Поведение:
     * - Клик по swatch → window.ollamalegion_switchTheme(theme) (выставлен
     *   в app.js initTheme). Это та же функция, что используется header
     *   toggle button и Ctrl+Shift+T, поэтому header иконка
     *   автоматически синхронизируется через updateThemeToggleIcon внутри.
     * - Active state (рамка + glow) подсвечивается .active классом.
     * - Слушаем window 'theme:changed' event (broadcast из switchTheme)
     *   чтобы подсветка следовала за сменой темы из ЛЮБОГО источника
     *   (header toggle, keyboard shortcut, этот picker).
     *
     * Не дублируем setAttribute / localStorage / icon update — идём
     * через общий код-path. R55.9 validThemes list в index.html уже
     * включает все 7 тем, так что FOUC-guard на reload не откатит выбор.
     */
    function setupThemePicker() {
        var picker = document.getElementById('themePicker');
        if (!picker) return;
        var swatches = picker.querySelectorAll('.theme-swatch');

        function setActive(theme) {
            swatches.forEach(function (s) {
                var isActive = s.dataset.theme === theme;
                if (isActive) {
                    s.classList.add('active');
                    s.setAttribute('aria-checked', 'true');
                } else {
                    s.classList.remove('active');
                    s.setAttribute('aria-checked', 'false');
                }
            });
        }

        // Initial state: подсветить текущий data-theme.
        setActive(document.documentElement.getAttribute('data-theme') || 'dark');

        // Click handler — вызываем общий switchTheme.
        swatches.forEach(function (sw) {
            sw.addEventListener('click', function () {
                var t = sw.dataset.theme;
                if (!t) return;
                if (typeof window.ollamalegion_switchTheme === 'function') {
                    window.ollamalegion_switchTheme(t);
                }
                // setActive + ARIA обновятся через 'theme:changed' listener
                // ниже (broadcast из switchTheme), не дублируем здесь.
            });
        });

        // Sync с внешними сменами темы (header toggle, Ctrl+Shift+T).
        window.addEventListener('theme:changed', function (e) {
            if (e && e.detail && e.detail.theme) {
                setActive(e.detail.theme);
            }
        });
    }

    // ---- Public API ----

    window.SettingsUI = {
        setupAccordion: setupAccordion,
        restoreAccordionState: restoreAccordionState,
        // R66b (2026-09-22): пересчёт высот открытых секций, когда страница
        // настроек уже видима (вызывается из app.js при переходе на settings).
        reapplyAccordionHeights: reapplyAccordionHeights,
        setupModeSelector: setupModeSelector,
        getCurrentMode: getCurrentMode,
        // R497 (2026-11-19): updateModeCards ДОЛЖЕН быть экспортирован.
        //
        // ЖИВОЙ ДЕФЕКТ (аудит 2026-11-19 §4.4): функция определена в этом файле и
        // вызывается СНАРУЖИ (app.js:1565, config-io.js:329, mode-wizard.js:397),
        // но в объект экспорта не попала → TypeError. В applyServerConfig после
        // этой строки не выполнялись showModeFields и весь блок агента, то есть
        // часть настроек после применения конфига не обновлялась ВООБЩЕ.
        // Внутренние вызовы (syncModeFromServer/setupModeSelector) шли через
        // локальную функцию, поэтому дефект был виден только снаружи.
        syncModeFromServer: syncModeFromServer,
        collectModeConfig: collectModeConfig,
        applyModeConfig: applyModeConfig,
        validateModeFields: validateModeFields,
        setupBackendEngineSwitch: setupBackendEngineSwitch,
        initBackendEngineCards: initBackendEngineCards,
        syncBackendEngineCards: syncBackendEngineCards,
        // R55.10 (2026-08-25): Theme picker.
        setupThemePicker: setupThemePicker,
        MODES: MODES
    };

    // Auto-init on DOM ready if not already loaded
    if (document.readyState === 'complete' || document.readyState === 'interactive') {
        // Will be called explicitly from app.js
    }

})();
