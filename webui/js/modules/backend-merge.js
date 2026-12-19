// backend-merge.js — R102 (S6 плана 2026-10-07): окно «Объединение бэкендов».
//
// ЗАЧЕМ. План §6 (S6): выбрать 2+ бэкенда → роли (мастер/воркер) → стратегия →
// предпросмотр бюджета VRAM и трафика → dry-run → применить; плюс «Разъединить».
// Серверная часть к этому моменту готова целиком:
//   - POST /api/v1/placement/plan      — предлагаемый план с числами (матрица §8,
//                                        трафик layer/row по §3);
//   - POST /api/v1/placement/validate  — сухой прогон §7 (узлы, RPC-порты,
//                                        версии сборок, сумма VRAM, KV, трафик);
//   - GET  /api/v1/placement           — состояние + СЫРЫЕ placement и backendGroups
//                                        (нужны, чтобы не затереть чужие правила);
//   - PUT  /api/v1/placement           — применить (полная замена секций).
//
// ЧТО ДЕЛАЕТ МОДУЛЬ. Рисует панель в контейнер `#backendMergePanel` и ходит по этим
// эндпоинтам. Сам ничего не решает: стратегия, роли и вердикты приходят с сервера,
// иначе окно и резолвер разошлись бы (окно считало бы «влезает», а резолвер отдавал
// 503).
//
// ЧЕСТНОСТЬ. `persisted: false` показывается как есть: в bundled-стеке config.json
// смонтирован только для чтения, и делать вид, что настройка сохранена, нельзя.
// «Разъединить» снимает и группу, И правило модели, которое на неё ссылалось, —
// иначе после разъединения запросы к этой модели начали бы получать 503
// (стратегия есть, исполнителя нет). Об этом UI говорит прямо.
//
// Тесты: webui/js/modules/backend-merge-dom.test.js (mock DOM + mock fetch).

(function () {
    'use strict';

    var MOUNT_ID = 'backendMergePanel';
    var DEFAULT_TPS = 30;

    // R909 follow-up: раскрытый блок «Ручная раскладка группами (расширенно)» —
    // UI-состояние. Храним в общем window.UIState, чтобы писать в API/язык/
    // повторную отрисовку не схлопывали его и F5 возвращал оператору открытый
    // блок. Сам модуль обдува/раскладки это не меняет.
    function initialAdvancedOpenR909() {
        try {
            if (globalThis.UIState && typeof globalThis.UIState.getString === 'function') {
                return globalThis.UIState.getString('backendMerge.advanced', '0') === '1';
            }
        } catch (e) { /* UI-состояние не критично */ }
        return false;
    }

    // R909: выбранные, но ещё не применённые роли — черновик формы. Храним в
    // UIState по backendId; после F5 оператор не теряет начатую раскладку.
    function initialRoleDraftR909() {
        try {
            if (globalThis.UIState && typeof globalThis.UIState.getJSON === 'function') {
                var d = globalThis.UIState.getJSON('backendMerge.roleDraft', null);
                if (d && typeof d === 'object' && !Array.isArray(d)) {
                    var out = {};
                    Object.keys(d).forEach(function (k) {
                        if (typeof d[k] === 'string') out[k] = d[k];
                    });
                    return out;
                }
            }
        } catch (e) { /* UI-состояние не критично */ }
        return {};
    }

    function persistRoleDraftR909() {
        try {
            if (!globalThis.UIState) return;
            var has = state.roleDraft && Object.keys(state.roleDraft).length > 0;
            if (has && typeof globalThis.UIState.setJSON === 'function') {
                globalThis.UIState.setJSON('backendMerge.roleDraft', state.roleDraft);
            } else if (!has && typeof globalThis.UIState.remove === 'function') {
                globalThis.UIState.remove('backendMerge.roleDraft');
            }
        } catch (e) { /* UI-состояние не критично */ }
    }

    // R909: черновик карточки «мастер → доноры»: выбранный мастер и отмеченные
    // доноры. После F5 оператор продолжает начатый выбор, а не начинает заново.
    function initialBindMasterR909() {
        try {
            if (globalThis.UIState && typeof globalThis.UIState.getString === 'function') {
                return String(globalThis.UIState.getString('backendMerge.bindMaster', '') || '');
            }
        } catch (e) { /* UI-состояние не критично */ }
        return '';
    }

    function persistBindMasterR909() {
        try {
            if (!globalThis.UIState) return;
            if (state.bindMasterId) {
                if (typeof globalThis.UIState.setString === 'function') {
                    globalThis.UIState.setString('backendMerge.bindMaster', String(state.bindMasterId));
                }
            } else if (typeof globalThis.UIState.remove === 'function') {
                globalThis.UIState.remove('backendMerge.bindMaster');
            }
        } catch (e) { /* UI-состояние не критично */ }
    }

    function initialBindDraftR909() {
        try {
            if (globalThis.UIState && typeof globalThis.UIState.getJSON === 'function') {
                var d = globalThis.UIState.getJSON('backendMerge.bindDraft', null);
                // dirty — признак того, что это правка оператора, а не серверный
                // baseline: иначе F5 мог бы вернуть устаревший набор доноров.
                if (d && d.dirty === true && typeof d === 'object' && !Array.isArray(d)) {
                    var sel = {};
                    if (d.sel && typeof d.sel === 'object' && !Array.isArray(d.sel)) {
                        Object.keys(d.sel).forEach(function (k) {
                            if (d.sel[k] === true) sel[k] = true;
                        });
                    }
                    return {
                        masterId: typeof d.masterId === 'string' ? d.masterId : '',
                        sel: sel,
                        selMaster: typeof d.selMaster === 'string' ? d.selMaster : ''
                    };
                }
            }
        } catch (e) { /* UI-состояние не критично */ }
        return { masterId: '', sel: {}, selMaster: '' };
    }

    function clearBindDraftR909() {
        try {
            if (globalThis.UIState && typeof globalThis.UIState.remove === 'function') {
                globalThis.UIState.remove('backendMerge.bindDraft');
            }
        } catch (e) { /* UI-состояние не критично */ }
    }

    function persistBindDraftR909() {
        try {
            if (!globalThis.UIState) return;
            var st = state;
            var has = !!(st.bindMasterId || Object.keys(st.bindSel || {}).length || st.bindSelMaster);
            if (has && typeof globalThis.UIState.setJSON === 'function') {
                globalThis.UIState.setJSON('backendMerge.bindDraft', {
                    masterId: String(st.bindMasterId || ''),
                    sel: st.bindSel || {},
                    selMaster: String(st.bindSelMaster || ''),
                    dirty: true
                });
            } else if (!has && typeof globalThis.UIState.remove === 'function') {
                globalThis.UIState.remove('backendMerge.bindDraft');
            }
        } catch (e) { /* UI-состояние не критично */ }
    }

    var initialBindMaster = initialBindMasterR909();
    var initialBindDraft = initialBindDraftR909();

    var state = {
        advancedOpen: initialAdvancedOpenR909(),
        lang: 'ru',
        backends: [],
        selected: {},      // backendId -> true
        masterId: '',
        strategy: 'layer',
        model: '',
        sizeBytes: 0,
        hiddenSize: 0,
        layers: 0,
        nCtx: 0,
        plan: null,
        report: null,
        result: null,
        errorKey: '',
        busy: false,
        // R249/R250: результат последнего переключения настройки узла (роль /
        // «не использовать») и узел, по которому сейчас идёт запрос.
        roleBusy: '',
        roleHint: '',
        // R770 (2026-11-26): «роль на бэкенд + Применить».
        //
        // roleDraft — выбранные, но ЕЩЁ НЕ применённые роли (backendId → role).
        // Раньше роль уходила на сервер сразу по change; требование владельца —
        // «выбрать роль, нажать применить, и балансер запомнит статус», то есть
        // одна осознанная операция вместо N мгновенных.
        // rolePending — изменения, которые сервер принял, но держит до конца
        // генерации (GET /api/v1/backends/roles/status): без их показа нажатие на
        // занятом узле выглядело бы как «не сработало».
        roleDraft: initialRoleDraftR909(),
        rolePending: [],
        roleApplyBusy: false,
        roleApplyHint: '',
        flagBusy: '',
        flagHint: '',
        // R862 (2026-12-07): ЯВНАЯ связка «мастер → доноры».
        //
        // Живая жалоба владельца: «непонятно, что и как отрабатывает, есть ли реакция
        // на действия … переработать следует сразу по варианту точного выбора
        // принадлежности к мастеру донора». Поэтому окно больше не спрашивает «пусть
        // балансер решит»: оператор выбирает МАСТЕРА и конкретных ДОНОРОВ, видит
        // dryRun-отчёт (смены ролей, адреса, отказы, статусы узлов) и только после
        // явного подтверждения состав уходит на запись.
        //
        // bindings      — сохранённая карта master → [donor] (GET /api/v1/backends/bindings);
        // bindMasterId  — выбранный в окне мастер; bindSel — отмеченные доноры (черновик);
        // bindSelMaster — для какого мастера набран bindSel (иначе перезагрузка стирала
        //                 бы галочки, которые оператор ещё не применил);
        // bindPlan      — ответ dryRun (план/смены ролей/отказы) ДО подтверждения;
        // bindPlanDirty — набор меняли после проверки (план устарел, применять нельзя);
        // bindConfirm   — блок «отбивки» раскрыт: запись возможна только из него;
        // bindResult    — ответ применения (что получилось на самом деле);
        // bindStatusAt  — когда снят статус узлов (снимок статуса на экране).
        bindings: {},
        bindMasterId: initialBindDraft.masterId || initialBindMaster,
        bindSel: initialBindDraft.masterId ? initialBindDraft.sel : {},
        bindSelMaster: initialBindDraft.masterId ? initialBindDraft.selMaster : '',
        bindPlan: null,
        bindPlanDirty: false,
        bindConfirm: false,
        bindResult: null,
        bindHint: '',
        bindError: '',
        bindBusy: false,
        bindStatusAt: '',
        // R928: последние применения связки (GET .../bindings/history).
        bindHistory: []
    };

    // --- i18n и сеть ------------------------------------------------------

    function T(key, vars) {
        if (globalThis.T) { return globalThis.T(key, vars); }
        if (globalThis.I18N && globalThis.I18N.t) { return globalThis.I18N.t(key, vars); }
        return key;
    }

    function apiBase() {
        if (globalThis.WEBUI_CONFIG && globalThis.WEBUI_CONFIG.API_BASE) { return globalThis.WEBUI_CONFIG.API_BASE; }
        return '';
    }

    function authHeaders() {
        if (globalThis.Api && globalThis.Api.getAuthHeaders) { return globalThis.Api.getAuthHeaders(); }
        return { 'Content-Type': 'application/json' };
    }

    function request(method, path, body) {
        var opts = { method: method, headers: authHeaders() };
        if (body !== undefined) { opts.body = JSON.stringify(body); }
        return fetch(apiBase() + path, opts).then(function (resp) {
            return resp.text().then(function (text) {
                var parsed = null;
                try { parsed = text ? JSON.parse(text) : null; } catch (e) { parsed = null; }
                if (!resp.ok) {
                    var err = new Error((parsed && (parsed.error || parsed.message)) || ('HTTP ' + resp.status));
                    err.status = resp.status;
                    err.body = parsed;
                    throw err;
                }
                return parsed;
            });
        });
    }

    function getJSON(path) { return request('GET', path); }
    function postJSON(path, body) { return request('POST', path, body); }
    function putJSON(path, body) { return request('PUT', path, body); }

    // --- чистые функции (тестируются напрямую) ----------------------------

    function escapeHtml(s) {
        return String(s === undefined || s === null ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    // R628/R3: разметка вынесена в backend-merge-html.js. В браузере файл грузится
    // тегом script ДО этого модуля; в Node-тестах подтягивается через require.
    var htmlMod = (typeof module !== 'undefined' && module.exports && typeof require === 'function')
        ? require('./backend-merge-html.js')
        : (typeof globalThis !== 'undefined' ? globalThis.BackendMergeHtml : null);
    if (!htmlMod || typeof htmlMod.create !== 'function') {
        throw new Error('backend-merge-html.js не подключён: скрипт должен идти перед backend-merge.js');
    }
    var HTML = htmlMod.create(T, escapeHtml);

    // Обёртки сохраняют прежние имена и аргументы: остальной код и api модуля не менялись.
    function actionHintHtml() { return HTML.actionHintHtml.apply(HTML, arguments); }
    function assignedElsewhere() { return HTML.assignedElsewhere.apply(HTML, arguments); }
    function backendByID() { return HTML.backendByID.apply(HTML, arguments); }
    function backendsHtml() { return HTML.backendsHtml.apply(HTML, arguments); }
    function bindConfirmHtml() { return HTML.bindConfirmHtml.apply(HTML, arguments); }
    function bindMasters() { return HTML.bindMasters.apply(HTML, arguments); }
    function bindResultHtml() { return HTML.bindResultHtml.apply(HTML, arguments); }
    function bindingOwnerOf() { return HTML.bindingOwnerOf.apply(HTML, arguments); }
    function bindingsCardHtml() { return HTML.bindingsCardHtml.apply(HTML, arguments); }
    function checkLabel() { return HTML.checkLabel.apply(HTML, arguments); }
    function chipHtml() { return HTML.chipHtml.apply(HTML, arguments); }
    function collectModels() { return HTML.collectModels.apply(HTML, arguments); }
    function describeFirstPlan() { return HTML.describeFirstPlan.apply(HTML, arguments); }
    function effectiveMasterId() { return HTML.effectiveMasterId.apply(HTML, arguments); }
    function formatAt862() { return HTML.formatAt862.apply(HTML, arguments); }
    function groupIdFor() { return HTML.groupIdFor.apply(HTML, arguments); }
    function groupsHtml() { return HTML.groupsHtml.apply(HTML, arguments); }
    function issuesHtml() { return HTML.issuesHtml.apply(HTML, arguments); }
    function levelLabel() { return HTML.levelLabel.apply(HTML, arguments); }
    function loadedModelsFor() { return HTML.loadedModelsFor.apply(HTML, arguments); }
    function modelCoverage() { return HTML.modelCoverage.apply(HTML, arguments); }
    function modelCoverageHtml() { return HTML.modelCoverageHtml.apply(HTML, arguments); }
    function modelCoverageText() { return HTML.modelCoverageText.apply(HTML, arguments); }
    function modelNamesOf() { return HTML.modelNamesOf.apply(HTML, arguments); }
    function modelOptionsHtml() { return HTML.modelOptionsHtml.apply(HTML, arguments); }
    function nodeLabel() { return HTML.nodeLabel.apply(HTML, arguments); }
    function nodesCardHtml() { return HTML.nodesCardHtml.apply(HTML, arguments); }
    function nowLabel862() { return HTML.nowLabel862.apply(HTML, arguments); }
    function panelHtml() { return HTML.panelHtml.apply(HTML, arguments); }
    function resultHtml() { return HTML.resultHtml.apply(HTML, arguments); }
    function roleOfNode() { return HTML.roleOfNode.apply(HTML, arguments); }
    function rpcChipsOf() { return HTML.rpcChipsOf.apply(HTML, arguments); }
    function selectedIDs() { return HTML.selectedIDs.apply(HTML, arguments); }
    function splitConfirmMessage() { return HTML.splitConfirmMessage.apply(HTML, arguments); }
    function statusChipOf() { return HTML.statusChipOf.apply(HTML, arguments); }
    function trafficHtml() { return HTML.trafficHtml.apply(HTML, arguments); }
    function trafficOf() { return HTML.trafficOf.apply(HTML, arguments); }
    function warnItemsHtml() { return HTML.warnItemsHtml.apply(HTML, arguments); }
    function warningsAsIssues() { return HTML.warningsAsIssues.apply(HTML, arguments); }

    // buildGroup — композиция из состояния формы; null, если собрать нечего.
    //
    // Правила те же, что у серверного валидатора: минимум два узла, ровно один
    // мастер, у воркеров обязателен RPC-эндпоинт. Локальная проверка нужна,
    // чтобы не гонять заведомо неполный запрос и сразу объяснить, чего не хватает.
    function buildGroup(st) {
        var ids = selectedIDs(st);
        if (ids.length < 2) { return null; }
        if (!st.model) { return null; }
        var master = st.masterId && st.selected[st.masterId] ? st.masterId : ids[0];
        var members = ids.map(function (id) {
            var backend = backendByID(st, id);
            if (id === master) { return { backendId: id, role: 'master' }; }
            return {
                backendId: id,
                role: 'worker',
                rpcEndpoint: rpcEndpointFor(backend)
            };
        });
        return {
            id: groupIdFor(st.model),
            model: st.model,
            strategy: st.strategy,
            members: members
        };
    }

    // rpcEndpointFor — адрес RPC-сервера воркера.
    //
    // Порт по умолчанию 50052 (тот же, что предлагает серверный план): реальный
    // знает только оператор, и валидатор скажет, если порт закрыт. Угадать и
    // промолчать нельзя — поэтому значение видно в форме и его можно поправить.
    function rpcEndpointFor(backend) {
        var host = backend && backend.host ? backend.host : '';
        if (!host) { return ''; }
        return host + ':50052';
    }

    function ruleForModel(model) {
        return {
            model: model,
            strategy: 'auto',
            reason: T('merge.appliedReason'),
            auto: { prefer: ['sharded', 'single'] }
        };
    }

    // buildApplyPayload — тело PUT: текущее состояние + наша группа и правило.
    //
    // PUT заменяет секции целиком, поэтому чужие правила и группы переносятся как
    // есть: окно объединения не должно стирать настройки, которых не касается.
    function buildApplyPayload(st, current) {
        var group = buildGroup(st);
        if (!group) { return null; }
        var placement = { enabled: true, fallback: 'error' };
        if (current && current.placement) {
            Object.keys(current.placement).forEach(function (k) { placement[k] = current.placement[k]; });
        }
        placement.models = (placement.models || []).filter(function (r) { return r.model !== st.model; });
        placement.models.push(ruleForModel(st.model));

        var groups = [];
        if (current && current.backendGroups) {
            groups = current.backendGroups.filter(function (g) { return g.id !== group.id; });
        }
        groups.push(group);
        return { placement: placement, backendGroups: groups, splitRules: [] };
    }

    // buildSplitPayload — тело PUT для «Разъединить».
    //
    // Снимаем и группу, И правила моделей этой группы: оставить правило значит
    // после разъединения получить 503 на каждый запрос к модели (стратегия есть,
    // исполнителя нет). Что именно снято — возвращаем списком, чтобы UI сказал это
    // оператору, а не сделал молча.
    function buildSplitPayload(current, groupId) {
        var group = null;
        var groups = [];
        (current && current.backendGroups ? current.backendGroups : []).forEach(function (g) {
            if (g.id === groupId) { group = g; } else { groups.push(g); }
        });
        if (!group) { return null; }

        var placement = { enabled: true, fallback: 'error' };
        if (current && current.placement) {
            Object.keys(current.placement).forEach(function (k) { placement[k] = current.placement[k]; });
        }
        var removed = [];
        placement.models = (placement.models || []).filter(function (r) {
            if (r.model && group.model && r.model === group.model) { removed.push(r.model); return false; }
            return true;
        });
        return { placement: placement, backendGroups: groups, removedRules: removed };
    }

    // --- выбор модели из кластера (R240) ---------------------------------
    //
    // ЖАЛОБА. Поле «Модель» было свободным текстом: имя надо было помнить и
    // вводить символ в символ, иначе группа не собиралась (модель «не найдена»).
    // При этом имена уже приходят в cluster state: у llama.cpp это
    // llamaCpp.loadedModels, у Ollama - ollama.backendCapacity.availableModels.
    // Берём их и подсказываем: datalist в поле + сколько выбранных узлов модель
    // реально видят. Свободный ввод остаётся - можно указать имя, которого в
    // кластере ещё нет (подготовка к загрузке).

    // applyRolesR770 — отправить ВЫБРАННЫЕ роли одним пакетом.
    //
    // Отправляем только изменённые: сервер отвечает по каждому узлу, а лишние
    // записи «роль та же» создавали бы шум в логе и лишний пересчёт раскладки.
    function applyRolesR770() {
        var st = state;
        var roles = {};
        var changed = 0;
        (st.backends || []).forEach(function (b) {
            var draft = st.roleDraft[b.id];
            if (draft === undefined) { return; }
            if (String(draft) === String(b.role || '')) { return; }
            roles[b.id] = String(draft);
            changed++;
        });
        if (!changed) {
            st.roleApplyHint = T('merge.roles.nothing');
            render();
            return Promise.resolve(null);
        }
        st.roleApplyBusy = true;
        st.roleApplyHint = '';
        render();
        return postJSON('/api/v1/backends/roles', { roles: roles }).then(function (resp) {
            var applied = (resp && resp.applied) || [];
            var deferred = (resp && resp.deferred) || [];
            var rejected = (resp && resp.rejected) || [];
            var bits = [];
            if (applied.length) { bits.push(T('merge.roles.applied', { count: String(applied.length) })); }
            if (deferred.length) {
                bits.push(T('merge.roles.deferred', { count: String(deferred.length) }));
            }
            if (rejected.length) {
                bits.push(T('merge.roles.rejected', { count: String(rejected.length) }) + ': ' +
                    rejected.map(function (r) { return (r.backendId || '') + ' — ' + (r.error || ''); }).join('; '));
            }
            st.roleApplyHint = bits.join(' · ');
            st.roleDraft = {};
            persistRoleDraftR909();
            return refreshRolesStatusR770();
        }).then(function () {
            return loadBackends();
        }).then(function () {
            st.roleApplyBusy = false;
            return render();
        }).catch(function (err) {
            st.roleApplyBusy = false;
            st.roleApplyHint = T('merge.roleFailed') + ': ' + ((err && err.message) || String(err));
            return render();
        });
    }

    // refreshRolesStatusR770 — что сервер принял, но ещё держит (занят генерацией).
    function refreshRolesStatusR770() {
        return getJSON('/api/v1/backends/roles/status').then(function (resp) {
            state.rolePending = (resp && resp.pending) || [];
            render();
            return state.rolePending;
        }).catch(function () {
            // Старый сервер без ручки статуса — не ломаем панель: ожидание просто
            // не показывается (сервер сам применит роль, когда освободится).
            state.rolePending = [];
            return [];
        });
    }

    // --- R862: ЯВНАЯ связка «мастер → доноры» -----------------------------
    //
    // Требование владельца (2026-12-07): «переработать следует сразу по варианту
    // точного выбора принадлежности к мастеру донора. И с явной отбивкой с
    // подтверждением и проверкой статуса узла».
    //
    // Отсюда три правила, которые держит весь блок ниже:
    //  1. НИЧЕГО не решается за оператора: он указывает конкретного мастера и
    //     конкретных доноров (автоподбор остался только на сервере и только для
    //     узлов без явной связки);
    //  2. перед записью — кнопка «Проверить статус и план» (POST dryRun:true), она
    //     показывает смены ролей, будущие адреса мастера, предупреждения и ОТКАЗЫ
    //     (несовпадение сборок и т.п.), ничего не меняя;
    //  3. запись возможна ТОЛЬКО из блока подтверждения: «Применить связку» лишь
    //     раскрывает его, а POST dryRun:false отправляет кнопка «Подтвердить и
    //     применить». Один случайный клик раскладку кластера не меняет.

    // selectedDonorIDs — черновик выбора. Сортируем: тело запроса должно быть
    // предсказуемым (и в логе балансера, и в тестах), сервер всё равно нормализует.
    function selectedDonorIDs(st) {
        return Object.keys(st.bindSel || {}).filter(function (id) {
            return !!st.bindSel[id];
        }).sort();
    }

    // rebuildBindSel — набрать доноров из СОХРАНЁННОЙ связки выбранного мастера.
    function rebuildBindSel(st, masterId) {
        var sel = {};
        var list = (masterId && st.bindings && st.bindings[masterId]) ? st.bindings[masterId] : [];
        list.forEach(function (id) { sel[id] = true; });
        st.bindSel = sel;
        st.bindSelMaster = String(masterId || '');
    }

    // syncBindMasterR862 — привести выбор мастера и набор доноров к данным сервера.
    //
    // Набор доноров пересобирается ТОЛЬКО при смене мастера: иначе перезагрузка панели
    // (после применения ролей) стирала бы галочки, которые оператор ещё не применил.
    function syncBindMasterR862() {
        var st = state;
        var master = effectiveMasterId(st);
        if (String(st.bindMasterId || '') !== master) { st.bindMasterId = master; }
        if (String(st.bindSelMaster || '') !== master) { rebuildBindSel(st, master); }
        return master;
    }

    // bindBody — тело POST /api/v1/backends/bindings.
    //
    // Карта связок отправляется ЦЕЛИКОМ (так её ждёт сервер), поэтому в ней остаются
    // записи других мастеров: иначе применение из этого окна молча сняло бы их связки.
    function bindBody(st, dryRun) {
        var master = effectiveMasterId(st);
        var map = {};
        Object.keys(st.bindings || {}).forEach(function (m) {
            map[m] = (st.bindings[m] || []).slice();
        });
        if (master) { map[master] = selectedDonorIDs(st); }
        return { bindings: map, dryRun: !!dryRun };
    }

    // markBindPlanStaleR862 — набор изменили после проверки: план относится к старым
    // галочкам. Подтверждение закрываем (подтверждать нечего), план оставляем —
    // оператор видит «план устарел», а не пустоту.
    function markBindPlanStaleR862() {
        if (state.bindPlan) {
            state.bindPlanDirty = true;
            state.bindConfirm = false;
        }
        state.bindError = '';
        state.bindHint = '';
    }

    // loadBindingsR862 — GET связок и статусов узлов.
    //
    // Ошибку НЕ пробрасываем: карточка связок обязана открываться и на сборке без этой
    // ручки (тот же приём, что у раскладки в R249) — просто покажет пустое состояние.
    // loadBindHistoryR928 — последние применения связки. Ошибка истории не
    // должна ломать саму карточку связок: это дополнительный контекст.
    function loadBindHistoryR928() {
        return getJSON('/api/v1/backends/bindings/history?limit=20').then(function (resp) {
            state.bindHistory = (resp && Array.isArray(resp.entries)) ? resp.entries : [];
            return state.bindHistory;
        }).catch(function () {
            return state.bindHistory || [];
        });
    }

    function loadBindingsR862(keepBindDraft) {
        return getJSON('/api/v1/backends/bindings').then(function (resp) {
            state.bindings = (resp && resp.bindings) || {};
            state.bindStatusAt = formatAt862(resp && resp.generatedAt);
            if (!keepBindDraft) { syncBindMasterR862(); }
            return loadBindHistoryR928().then(function () {
                return resp || null;
            });
        }).catch(function () {
            state.bindings = state.bindings || {};
            return null;
        });
    }

    // checkBindingsR862 — «Проверить статус и план»: POST dryRun:true, ничего не меняет.
    function checkBindingsR862() {
        var st = state;
        if (!effectiveMasterId(st)) {
            st.bindError = T('merge.bindings.nothingToApply');
            st.bindConfirm = false;
            render();
            return Promise.resolve(null);
        }
        st.bindBusy = true;
        st.bindError = '';
        st.bindHint = T('merge.bindings.checking');
        st.bindPlan = null;
        st.bindPlanDirty = false;
        st.bindConfirm = false;
        render();
        return postJSON('/api/v1/backends/bindings', bindBody(st, true)).then(function (resp) {
            st.bindBusy = false;
            st.bindHint = '';
            st.bindPlan = resp || null;
            st.bindPlanDirty = false;
            // Отчёт dryRun — это и есть «отбивка»: показываем его сразу и ждём
            // отдельного подтверждения. Отказ (rejected) тоже показываем здесь же.
            st.bindConfirm = !!(resp && (resp.status === 'dry_run' || resp.status === 'rejected'));
            st.bindStatusAt = nowLabel862();
            render();
            return st.bindPlan;
        }).catch(function (err) {
            st.bindBusy = false;
            st.bindHint = '';
            // Отказ уже нарисован в панели, поэтому пробрасывать его нельзя: иначе
            // получилось бы необработанное отклонение промиса.
            st.bindError = T('merge.bindings.checkFailed') + ': ' + ((err && err.message) || String(err));
            render();
            return null;
        });
    }

    // refreshBindStatusR862 — обновить статусы узлов, НЕ сбрасывая текущий
    // план/подтверждение/выбор доноров. В отличие от checkBindingsR862 (dryRun)
    // здесь только GET-перечитывание /backends, /placement и /bindings.
    function refreshBindStatusR862() {
        var st = state;
        st.bindError = '';
        return loadBackends(true).then(function () {
            render();
            return true;
        }).catch(function (err) {
            st.bindError = T('merge.bindings.statusRefreshFailed') + ': ' + ((err && err.message) || String(err));
            render();
            return null;
        });
    }

    // openBindConfirmR862 — показать блок подтверждения (сеть не трогаем).
    function openBindConfirmR862() {
        var st = state;
        st.bindError = '';
        if (!st.bindPlan) {
            st.bindError = T('merge.bindings.nothingToApply');
            render();
            return Promise.resolve(null);
        }
        if (st.bindPlanDirty) {
            st.bindError = T('merge.bindings.stale');
            render();
            return Promise.resolve(null);
        }
        st.bindConfirm = true;
        render();
        return Promise.resolve(null);
    }

    function cancelBindingsR862() {
        var st = state;
        st.bindConfirm = false;
        st.bindPlan = null;
        st.bindPlanDirty = false;
        st.bindError = '';
        st.bindHint = '';
        render();
        return Promise.resolve(null);
    }

    // applyBindingsR862 — ЗАПИСЬ связки (POST dryRun:false).
    //
    // Вызывается ТОЛЬКО кнопкой подтверждения. Проверяем ровно три условия: план есть,
    // он свежий, отказов нет. В любом другом случае пишем причину текстом и уходим.
    function applyBindingsR862() {
        var st = state;
        if (!st.bindConfirm) {
            // Первый клик «Применить связку» ничего не пишет: он раскрывает отбивку.
            return openBindConfirmR862();
        }
        if (!st.bindPlan || st.bindPlanDirty) {
            st.bindError = T('merge.bindings.stale');
            st.bindConfirm = false;
            render();
            return Promise.resolve(null);
        }
        var rejected = st.bindPlan.rejected || [];
        if (rejected.length) {
            st.bindError = T('merge.bindings.planRejected') + ': ' + rejected.map(function (r) {
                return (r.backendId || '') + ' — ' + (r.error || '');
            }).join('; ');
            st.bindConfirm = false;
            render();
            return Promise.resolve(null);
        }
        st.bindBusy = true;
        st.bindError = '';
        st.bindHint = T('merge.bindings.applying');
        render();
        return postJSON('/api/v1/backends/bindings', bindBody(st, false)).then(function (resp) {
            st.bindBusy = false;
            st.bindHint = '';
            st.bindResult = resp || null;
            if (st.bindResult) { st.bindResult.at = nowLabel862(); }
            if (resp && resp.bindings) { st.bindings = resp.bindings; }
            st.bindConfirm = false;
            st.bindPlan = null;
            st.bindPlanDirty = false;
            st.bindStatusAt = nowLabel862();
            rebuildBindSel(st, effectiveMasterId(st));
            clearBindDraftR909();
            persistBindMasterR909();
            render();
            // Состав и роли изменились на сервере — перечитываем узлы, но результат
            // применения из панели НЕ убираем: оператор должен его увидеть.
            return loadBackends().then(function () {
                render();
                return st.bindResult;
            }, function () {
                render();
                return st.bindResult;
            });
        }).catch(function (err) {
            st.bindBusy = false;
            st.bindHint = '';
            st.bindError = T('merge.bindings.applyFailed') + ': ' + ((err && err.message) || String(err));
            render();
            return null;
        });
    }

    // --- действия ---------------------------------------------------------

    // registerProvider — единая кнопка «Обновить» и авто-опрос должны обновлять
    // панель бэкендов, не пересобирая текущий план и выбор доноров. Провайдер
    // безопасен и при «грязном» черновике: refreshBindStatusR862 сохраняет
    // bindPlan/bindPlanDirty/bindSel и только перечитывает статусы.
    var providerRegistered = false;
    function registerProvider() {
        if (providerRegistered) { return false; }
        if (!globalThis.DataRefresh || typeof globalThis.DataRefresh.register !== 'function') { return false; }
        globalThis.DataRefresh.register('backends', function () { return refreshBindStatusR862(); });
        providerRegistered = true;
        return true;
    }

    function render(rootId) {
        if (!globalThis.document || !globalThis.document.getElementById) { return false; }
        var root = globalThis.document.getElementById(rootId || MOUNT_ID);
        if (!root) { return false; }
        root.innerHTML = panelHtml(state);
        return true;
    }

    function mount(rootId) {
        loadLinkSetting(state);
        state.lang = (globalThis.I18N && globalThis.I18N.getLang) ? globalThis.I18N.getLang() : state.lang;
        return loadBackends().then(function () {
            return render(rootId);
        }).catch(function (err) {
            state.errorKey = 'merge.backendsFailed';
            render(rootId);
            throw err;
        });
    }

    // modelsOfBackend — имена моделей узла из разных источников.
    //
    // /api/v1/backends отдаёт конфигурацию и статусы, но не список моделей;
    // модели лежат в cluster state (его держит app.js): llama_cpp - в
    // llamaCpp.loadedModels, Ollama - в ollama.backendCapacity.availableModels.
    // Читаем через window.App.context.data, чтобы панель не делала лишних
    // запросов и показывала то же, что страница «Модели».
    function modelsOfBackend(backend) {
        var out = [];
        function add(name) {
            var n = String(name || '').trim();
            if (n && out.indexOf(n) < 0) { out.push(n); }
        }
        if (backend && Array.isArray(backend.models)) {
            backend.models.forEach(add);
        }
        var cpp = backend && backend.llamaCpp && Array.isArray(backend.llamaCpp.loadedModels)
            ? backend.llamaCpp.loadedModels : [];
        cpp.forEach(function (m) { if (m && m.name) { add(m.name); } });
        // AvailableModels - GGUF-инвентарь узла (cppworker /api/models), а не
        // только загруженное сейчас: для объединения нужна именно модель, которая
        // есть на узлах, а загружать её будет мастер после применения.
        var cppAvailable = backend && backend.llamaCpp && Array.isArray(backend.llamaCpp.availableModels)
            ? backend.llamaCpp.availableModels : [];
        cppAvailable.forEach(function (m) { if (m && m.name) { add(m.name); } });
        var ollama = backend && backend.ollama && backend.ollama.backendCapacity
            && Array.isArray(backend.ollama.backendCapacity.availableModels)
            ? backend.ollama.backendCapacity.availableModels : [];
        ollama.forEach(function (m) { if (m && m.name) { add(m.name); } });
        return out;
    }

    function clusterBackends() {
        try {
            var data = globalThis.App && globalThis.App.context && globalThis.App.context.data;
            return (data && Array.isArray(data.backends)) ? data.backends : [];
        } catch (e) {
            return [];
        }
    }

    function clusterBackendByID(id) {
        var list = clusterBackends();
        for (var i = 0; i < list.length; i++) {
            if (list[i] && list[i].id === id) { return list[i]; }
        }
        return null;
    }

    function addModelName(backend, name) {
        var n = String(name || '').trim();
        if (!n || !backend) { return; }
        if (!Array.isArray(backend.models)) { backend.models = []; }
        if (backend.models.indexOf(n) < 0) { backend.models.push(n); }
    }

    // enrichModels — догрузить инвентарь моделей по узлам.
    //
    // ВАЖНО: не блокирует первую отрисовку. Живой случай: cppworker одного из
    // узлов не отвечает, /api/v1/backends/{id}/models висит, и Promise.all
    // оставлял панель ПУСТОЙ (рендер ждал мёртвый узел). Теперь панель рисуется
    // сразу, а список моделей дополняется, когда узлы ответили (или отвалились
    // по таймауту).
    var MODEL_TIMEOUT_MS = 5000;

    function withTimeout(promise, ms) {
        return new Promise(function (resolve, reject) {
            var timer = setTimeout(function () { reject(new Error('timeout')); }, ms);
            promise.then(function (v) { clearTimeout(timer); resolve(v); },
                function (e) { clearTimeout(timer); reject(e); });
        });
    }

    // refreshModelOptionsUI — точечное обновление вариантов и подсказки.
    // Полная перерисовка сбросила бы фокус, если оператор уже начал вводить имя.
    function refreshModelOptionsUI() {
        var doc = globalThis.document;
        if (!doc || !doc.getElementById) { return; }
        var dl = doc.getElementById('bmModelList');
        if (dl) { dl.innerHTML = modelOptionsHtml(state); }
        updateModelHint();
    }

    function enrichModels() {
        var jobs = state.backends.map(function (b) {
            return withTimeout(
                getJSON('/api/v1/backends/' + encodeURIComponent(b.id) + '/models'),
                MODEL_TIMEOUT_MS
            ).then(function (res) {
                var models = (res && (res.models || res.data)) || [];
                models.forEach(function (m) { addModelName(b, m && (m.name || m.model)); });
                // Каждый ответ обновляет список сразу: один медленный узел не
                // должен задерживать варианты моделей с уже ответивших.
                refreshModelOptionsUI();
            }).catch(function () { /* узел не ответил - подсказка неполная, но панель жива */ });
        });
        return Promise.all(jobs).then(refreshModelOptionsUI);
    }

    function loadBackends(keepBindDraft) {
        // R249 (2026-10-28): тянем и текущую раскладку. Без неё таблица не знала,
        // какие узлы уже заняты ДРУГОЙ группой, и оператор мог добавить того же
        // донора второму мастеру — сервер это отвергал, но уже на «Применить».
        // Ошибку получения раскладки намеренно глотаем: фильтрация — удобство,
        // панель обязана открываться и без неё.
        var placementPromise = getJSON('/api/v1/placement').then(function (resp) {
            state.current = resp || null;
            return resp;
        }).catch(function () {
            state.current = null;
            return null;
        });
        // R862: тот же приём для связок мастер↔донор. Из этого ответа берём и статус
        // КАЖДОГО узла (rpcNode/llamaBuild/boundTo) — без него таблицы не могут
        // ответить на вопрос «поедет ли раскладка на этом доноре».
        var bindingsPromise = loadBindingsR862(keepBindDraft);
        return Promise.all([getJSON('/api/v1/backends'), placementPromise, bindingsPromise]).then(function (results) {
            var resp = results[0];
            var bindState = results[2];
            var nodeInfo = {};
            ((bindState && bindState.nodes) || []).forEach(function (n) {
                if (n && n.id) { nodeInfo[n.id] = n; }
            });
            var list = (resp && resp.backends) || [];
            state.backends = list.filter(function (b) {
                return b && b.type === 'image_cpp' ? false : (b.type === 'llama_cpp' || b.type === '');
            }).map(function (b) {
                var fromCluster = clusterBackendByID(b.id);
                var node = nodeInfo[b.id] || null;
                return {
                    id: b.id,
                    // R862: имя нужно таблицам (оператор ищет узел глазами по имени,
                    // а не по id из конфига); берём из связок, если /backends не отдал.
                    name: String(b.name || (node && node.name) || ''),
                    host: b.host,
                    type: b.type,
                    status: b.status || (node && node.status) || '',
                    // R770: текущая роль узла. Раньше она не переносилась в состояние
                    // панели, и таблица ролей показывала «авто» у всех узлов — теперь
                    // селект показывает то, что на сервере.
                    role: String(b.role || (node && node.role) || ''),
                    // R250 (2026-10-28): «не использовать бэкенд» — состояние
                    // тумблера. Читаем из /api/v1/backends: сервер обязан отдавать
                    // флаг в списке, иначе панель показывала бы выключенный узел
                    // рабочим (и повторное нажатие «включить» было бы вслепую).
                    disabled: !!b.disabled,
                    disabledReason: String(b.disabledReason || ''),
                    // R862: статус RPC-узла, сборка и явная привязка к мастеру.
                    rpcNode: (node && node.rpcNode) || null,
                    llamaBuild: String((node && node.llamaBuild) || b.llamaBuild || ''),
                    boundTo: String((node && node.boundTo) || ''),
                    // R240: имена моделей для подсказки в поле «Модель».
                    models: modelsOfBackend(fromCluster || b)
                };
            });
            // Выбор мастера и набор доноров выправляем ПОСЛЕ узлов: иначе связка
            // ссылалась бы на роли из предыдущей загрузки. При обновлении только
            // статусов (keepBindDraft) текущий план и черновик не пересобираем.
            if (!keepBindDraft) { syncBindMasterR862(); }
            // Инвентарь узла: GET /api/v1/backends/{id}/models отдаёт модели,
            // которые лежат на диске (включая незагруженные). Именно они нужны
            // для объединения; cluster state знает только загруженное сейчас.
            state.modelsReady = enrichModels();
            return state.backends;
        });
    }

    // --- канал между узлами (R166, 2026-10-17) ---------------------------
    //
    // ЗАЧЕМ ЯВНОЕ ПОЛЕ. Пропускная способность канала — ключевой параметр раскладки:
    // по ней оценивается трафик (composition.EstimateTraffic) и решается, тянет ли
    // layer-split по сети. До R166 число бралось только из .env (LB_RPC_LINK_MBPS) и
    // молча устаревало; теперь балансер САМ замеряет канал до узлов при старте
    // (и далее раз в период), а здесь оператор может перезамерить и/или задать
    // значение руками — с явным указанием, чей это замер.
    var LINK_STORAGE_KEY = 'ollamalegion_link_mbps';

    function loadLinkSetting(st) {
        try {
            var v = globalThis.localStorage.getItem(LINK_STORAGE_KEY);
            var n = v ? parseInt(v, 10) : 0;
            if (n > 0) { st.bandwidthMbps = n; }
        } catch (e) { /* localStorage недоступен — работаем как «авто» */ }
    }

    function saveLinkSetting(mbps) {
        try {
            if (mbps > 0) { globalThis.localStorage.setItem(LINK_STORAGE_KEY, String(mbps)); }
            else { globalThis.localStorage.removeItem(LINK_STORAGE_KEY); }
        } catch (e) { /* noop */ }
    }

    // linkHint — человекочитаемое «что пойдёт в оценку» (из ответа балансера).
    function linkHintFrom(bw) {
        if (!bw) { return ''; }
        var src = bw.source || '';
        var mbps = bw.mbps_bits || 0;
        var mBps = bw.mbps || 0;
        if (!mbps && !mBps) { return ''; }
        return T('merge.linkApplied') + ': ' + mbps + ' ' + T('merge.mbps') +
            ' (' + Math.round(mBps) + ' ' + T('merge.mBps') + '), ' + T('merge.source') + ': ' +
            (src === 'auto' ? T('merge.source.auto') : src === 'request' ? T('merge.source.request')
                : src === 'env' ? T('merge.source.env') : T('merge.source.default'));
    }

    function planBody(st) {
        return {
            models: [{ name: st.model, sizeBytes: st.sizeBytes || 0, hiddenSize: st.hiddenSize || 0, layers: st.layers || 0, nCtx: st.nCtx || 0 }],
            lang: st.lang,
            tokensPerSecond: st.tokensPerSecond || DEFAULT_TPS,
            // R166: 0 = «пусть балансер решит сам» (автозамер/env/дефолт).
            bandwidthMBps: st.bandwidthMbps > 0 ? Math.round(st.bandwidthMbps / 8) : 0
        };
    }

    function validateBody(st, group) {
        return {
            group: group,
            model: {
                name: st.model,
                backendType: 'llama_cpp',
                sizeBytes: st.sizeBytes || 0,
                hiddenSize: st.hiddenSize || 0,
                layers: st.layers || 0,
                nCtx: st.nCtx || 0
            },
            lang: st.lang,
            bandwidthMBps: st.bandwidthMbps > 0 ? Math.round(st.bandwidthMbps / 8) : 0
        };
    }

    // measureLink — «Замерить»: просим балансер замерить канал до узлов сейчас.
    //
    // Почему это делает балансер, а не браузер: слои передаёт cppworker, то есть
    // путь «контейнер ↔ контейнер». Замер из браузера показал бы путь до WebUI
    // (nginx) и к делу не относится.
    function measureLink() {
        state.busy = true;
        state.linkHint = T('merge.measuring');
        render();
        return postJSON('/api/v1/rpc/link/measure', {}).then(function (res) {
            state.busy = false;
            var rows = (res && res.results) || [];
            var eff = (res && res.effective) || null;
            var parts = rows.map(function (r) {
                if (r.error) { return (r.backendId || '?') + ': ' + T('merge.linkFailed'); }
                return (r.backendId || '?') + ': ' + r.mbps + ' ' + T('merge.mbps');
            });
            state.linkHint = (parts.length ? parts.join(' · ') + ' | ' : '') + linkHintFrom(eff);
            // Поле оператора НЕ заполняем автоматически: пустое поле означает «авто»,
            // и затирать этот выбор замером — значит прятать, откуда число.
            render();
            return res;
        }).catch(function (err) {
            state.busy = false;
            state.linkHint = T('merge.linkMeasureFailed');
            render();
            throw err;
        });
    }

    // check — сухой прогон: числа плана + замечания §7. Ничего не сохраняет.
    function check() {
        var group = buildGroup(state);
        state.result = null;
        if (!group) {
            state.errorKey = selectedIDs(state).length < 2 ? 'merge.selectTwo' : 'merge.needModel';
            render();
            return Promise.resolve(null);
        }
        state.errorKey = '';
        state.busy = true;
        render();
        return Promise.all([
            postJSON('/api/v1/placement/plan', planBody(state)),
            postJSON('/api/v1/placement/validate', validateBody(state, group))
        ]).then(function (out) {
            state.plan = out[0];
            state.report = out[1];
            // R166: показываем, какая скорость канала реально ушла в оценку.
            var bw = (out[0] && out[0].bandwidth) || (out[1] && out[1].bandwidth) || null;
            if (bw) { state.linkHint = linkHintFrom(bw); }
            state.busy = false;
            render();
            return { plan: state.plan, report: state.report };
        }).catch(function (err) {
            state.busy = false;
            state.errorKey = 'merge.checkFailed';
            render();
            throw err;
        });
    }

    // apply — запись политики (PUT): полная замена секций, но чужие правила и
    // группы переносятся из текущего состояния как есть.
    function apply() {
        var group = buildGroup(state);
        if (!group) {
            state.errorKey = selectedIDs(state).length < 2 ? 'merge.selectTwo' : 'merge.needModel';
            render();
            return Promise.resolve(null);
        }
        state.errorKey = '';
        state.busy = true;
        render();
        return getJSON('/api/v1/placement').then(function (current) {
            var payload = buildApplyPayload(state, current);
            if (!payload) { throw new Error('payload'); }
            return putJSON('/api/v1/placement', {
                placement: payload.placement,
                backendGroups: payload.backendGroups
            });
        }).then(function (res) {
            state.result = res;
            state.busy = false;
            render();
            return res;
        }).catch(function (err) {
            state.busy = false;
            state.errorKey = 'merge.applyFailed';
            if (err && err.body && err.body.warnings) { state.report = { issues: warningsAsIssues(err.body.warnings) }; }
            render();
            throw err;
        });
    }

    // split — «Разъединить»: снять группу и правила её модели.
    //
    // Порядок важен: сначала ЧИТАЕМ состояние (нужно и для payload, и для списка
    // выгрузки), показываем оператору, что именно потеряется, и только потом
    // записываем. Раньше подтверждение было вслепую: «снять группу?» без ответа на
    // вопрос «а что с загруженными моделями».
    function split(groupId) {
        state.busy = true;
        render();
        return getJSON('/api/v1/placement').then(function (current) {
            var payload = buildSplitPayload(current, groupId);
            if (!payload) { throw new Error('group not found: ' + groupId); }
            if (globalThis.confirm && !globalThis.confirm(splitConfirmMessage(current, groupId))) {
                state.busy = false;
                render();
                return null;
            }
            state.splitInfo = { removedRules: payload.removedRules };
            return putJSON('/api/v1/placement', {
                placement: payload.placement,
                backendGroups: payload.backendGroups
            });
        }).then(function (res) {
            state.busy = false;
            if (res === null) { return null; }
            state.result = res;
            render();
            return res;
        }).catch(function (err) {
            state.busy = false;
            state.errorKey = 'merge.splitFailed';
            render();
            throw err;
        });
    }

    // --- обработчики (проверяются тестом с поддельным событием) ------------

    function handleInput(ev) {
        var t = ev && ev.target;
        if (!t) { return; }
        if (t.id === 'bmModel') {
            state.model = String(t.value || '').trim();
            // Подсказку обновляем точечно: полная перерисовка потеряла бы фокус
            // и позицию каретки прямо во время ввода.
            updateModelHint();
            return;
        }
        if (t.id === 'bmStrategy') { state.strategy = String(t.value || 'layer'); return; }
        // R862: смена мастера в карточке связок. Набор доноров набирается заново из
        // СОХРАНЁННОЙ связки нового мастера, а прежний план помечается устаревшим:
        // подтверждать состав другого мастера было бы ошибкой.
        if (t.id === 'bmBindMaster') {
            state.bindMasterId = String(t.value || '');
            rebuildBindSel(state, state.bindMasterId);
            clearBindDraftR909();
            persistBindMasterR909();
            // План относился к ДРУГОМУ мастеру: помечаем его устаревшим (оператор видит
            // подсказку «проверьте заново»), а не делаем вид, что он актуален.
            markBindPlanStaleR862();
            render();
            return;
        }
        if (t.id === 'bmLinkMbps') {
            // R166: явный override канала. Пустое = «авто» (автозамер балансера).
            var mbps = parseInt(t.value, 10);
            if (isNaN(mbps) || mbps < 0) { mbps = 0; }
            state.bandwidthMbps = mbps;
            saveLinkSetting(mbps);
            state.linkHint = mbps > 0 ? T('merge.linkManualHint') : T('merge.linkAutoHint');
            return;
        }
        var backendId = t.getAttribute ? t.getAttribute('data-backend') : t.dataset && t.dataset.backend;
        // R770: выбор роли в таблице «Роли бэкендов» только ЗАПОМИНАЕТСЯ —
        // на сервер уходит по кнопке «Применить» (одна осознанная операция).
        //
        // Ветка по id, а не по data-атрибуту: у заглушек элементов в тестах
        // getAttribute игнорирует имя и возвращает значение первого атрибута,
        // поэтому любая ветка вида getAttribute('data-...') перехватывала бы
        // чужие события (задетыми оказывались выбор узла и радио «мастер»).
        var roleSelectPrefix = 'bmRoleSelect-';
        if (t.id && String(t.id).indexOf(roleSelectPrefix) === 0) {
            state.roleDraft[String(t.id).slice(roleSelectPrefix.length)] = String(t.value || '');
            persistRoleDraftR909();
            // R862: черновик роли может поменять СПИСОК МАСТЕРОВ в карточке связок
            // (роль main — единственный кандидат). Приводим выбор мастера к нему,
            // иначе селект мастера показывал бы узел, которого в списке уже нет.
            syncBindMasterR862();
            render();
            return;
        }
        if (t.id === 'bmBackend' && backendId) {
            state.selected[backendId] = !!t.checked;
            if (!state.selected[backendId] && state.masterId === backendId) { state.masterId = ''; }
            updateModelHint();
            return;
        }
        if (t.id === 'bmMaster' && backendId) {
            state.masterId = backendId;
            state.selected[backendId] = true;
            updateModelHint();
            return;
        }
        // R249 (2026-10-28): смена РОЛИ узла (главный / донор / самодостаточный).
        //
        // Серверный API был готов давно (POST /api/v1/backends/{id}/role, персист
        // в backend-roles.json), но в UI контрола не существовало — оператор не
        // мог «поставить галочку донор» и думал, что флаг из env перестал
        // работать. Роль не блокирует панель: ответ приходит быстро (узел
        // поднимается в фоне), а причину/состояние показываем оператору.
        if (t.id === 'bmRole' && backendId) {
            setBackendRole(backendId, String(t.value || ''));
            return;
        }
        // R250 (2026-10-28): «не использовать бэкенд» — тумблер в таблице узлов.
        // Флаг проверяет СЕЛЕКТОР балансера, поэтому уже идущие запросы не рвутся:
        // узел доигрывает их и перестаёт получать новые. Именно это оператор и
        // просил вместо `docker stop` (узел пропадал из панели) и снятия роли.
        if (t.id === 'bmDisabled' && backendId) {
            setBackendDisabled(backendId, !!t.checked);
            return;
        }
        // R862: донор в карточке связок. Ветка СТРОГО последняя и только для элемента
        // БЕЗ id: у заглушек элементов в тестах getAttribute(имя) отдаёт первый
        // атрибут независимо от имени, и ветка по data-атрибуту выше перехватила бы
        // выбор узла/мастера/роли (тот же урок, что и в R770).
        var donorId = t.getAttribute
            ? t.getAttribute('data-bind-donor')
            : (t.dataset && t.dataset.bindDonor);
        if (donorId && !t.id) {
            if (t.checked) { state.bindSel[String(donorId)] = true; }
            else { delete state.bindSel[String(donorId)]; }
            persistBindDraftR909();
            markBindPlanStaleR862();
            render();
        }
    }

    // setBackendDisabled — R250: POST /api/v1/backends/{id}/enabled.
    //
    // Ответ приходит сразу (на сервере нет вызовов к узлу), и в нём есть
    // loadedModels: если на узле сейчас работает модель, она ОСТАНЕТСЯ
    // загруженной. Молчать об этом нельзя — «выключил, а GPU занята» выглядит
    // поломкой, хотя это ожидаемое поведение.
    function setBackendDisabled(backendId, disabled) {
        state.flagBusy = backendId;
        state.flagHint = '';
        state.errorKey = '';
        render();
        return postJSON('/api/v1/backends/' + encodeURIComponent(backendId) + '/enabled', {
            enabled: !disabled,
            // Причина нужна для аудита в записи бэкенда: через неделю оператор
            // должен видеть, почему узел был исключён, а не пустой флажок.
            reason: disabled ? T('merge.useReasonDefault') : ''
        }).then(function (resp) {
            state.flagBusy = '';
            var isOff = !!(resp && resp.enabled === false);
            var bits = [isOff ? T('merge.useOffDone') : T('merge.useOnDone')];
            if (resp && resp.reason && isOff) {
                bits.push(T('merge.useReason', { reason: resp.reason }));
            }
            var loaded = (resp && resp.loadedModels) || [];
            if (isOff && loaded.length) {
                bits.push(T('merge.useStillLoaded') + ': ' + loaded.join(', '));
            }
            if (resp && resp.persisted === false) {
                bits.push(String(resp.warning || 'not persisted'));
            }
            state.flagHint = bits.join(' · ');
            for (var i = 0; i < state.backends.length; i++) {
                if (state.backends[i].id === backendId) {
                    state.backends[i].disabled = isOff;
                    state.backends[i].disabledReason = isOff ? String((resp && resp.reason) || '') : '';
                }
            }
            if (isOff) {
                // Выключенный узел не может остаться в наборе группы: сервер его
                // всё равно не выберет, а подсвеченный набор выглядел бы рабочим.
                delete state.selected[backendId];
                if (state.masterId === backendId) { state.masterId = ''; }
            }
            render();
        }).catch(function () {
            state.flagBusy = '';
            state.errorKey = 'merge.useFailed';
            render();
        });
    }

    // setBackendRole — POST роли и показ результата без перезагрузки страницы.
    function setBackendRole(backendId, role) {
        state.roleBusy = backendId;
        state.roleHint = '';
        state.errorKey = '';
        render();
        postJSON('/api/v1/backends/' + encodeURIComponent(backendId) + '/role', { role: role })
            .then(function (resp) {
                state.roleBusy = '';
                var node = (resp && resp.rpcNode) || {};
                var bits = [];
                if (resp && resp.role) { bits.push('role=' + resp.role); }
                if (node && node.addr) {
                    bits.push('node=' + node.addr + (node.reachable ? ' reachable' : ' unreachable'));
                }
                if (resp && resp.warning) { bits.push(String(resp.warning)); }
                if (resp && resp.persist_warning) { bits.push(String(resp.persist_warning)); }
                state.roleHint = bits.join(' · ');
                if (state.backends && state.backends.length) {
                    for (var i = 0; i < state.backends.length; i++) {
                        if (state.backends[i].id === backendId) { state.backends[i].role = role; }
                    }
                }
                render();
            })
            .catch(function () {
                state.roleBusy = '';
                state.errorKey = 'merge.roleFailed';
                render();
            });
    }

    // updateModelHint — пересчитать «модель есть на X из Y узлов» без re-render.
    function updateModelHint() {
        var doc = globalThis.document;
        if (!doc || !doc.getElementById) { return; }
        var host = doc.getElementById('bmModelHint');
        if (!host) { return; }
        var text = modelCoverageText(state, state.model);
        host.textContent = text;
        var cov = state.model ? modelCoverage(state, state.model) : null;
        host.className = !cov ? 'bm-model-hint'
            : (cov.have.length === cov.total ? 'bm-model-hint ok'
                : (cov.have.length ? 'bm-model-hint warn' : 'bm-model-hint bad'));
        host.hidden = !text;
    }

    function handleClick(ev) {
        var t = ev && ev.target;
        if (!t || !t.id) { return null; }
        if (t.id === 'bmMeasure') { return measureLink(); }
        if (t.id === 'bmRolesApply') { return applyRolesR770(); }
        // R862: две РАЗНЫЕ кнопки, и это не дубль:
        //   bmBindCheck     — dryRun:true, показывает план и отказы (ничего не меняет);
        //   bmBindApply     — только раскрывает блок подтверждения;
        //   bmBindConfirmOk — единственная кнопка, которая пишет (dryRun:false).
        // Так один случайный клик не может переложить раскладку кластера.
        if (t.id === 'bmBindStatusRefresh' || t.id === 'bmNodesStatusRefresh') { return refreshBindStatusR862(); }
        if (t.id === 'bmBindCheck') { return checkBindingsR862(); }
        if (t.id === 'bmBindApply') { return openBindConfirmR862(); }
        if (t.id === 'bmBindConfirmOk') { return applyBindingsR862(); }
        if (t.id === 'bmBindCancel') { return cancelBindingsR862(); }
        if (t.id === 'bmCheck') { return check(); }
        if (t.id === 'bmApply') { return apply(); }
        if (t.id === 'bmSplit') {
            var groupId = t.getAttribute ? t.getAttribute('data-group') : t.dataset && t.dataset.group;
            return split(groupId);
        }
        return null;
    }

    function reset() {
        state.selected = {};
        state.masterId = '';
        state.plan = null;
        state.report = null;
        state.result = null;
        state.errorKey = '';
        state.splitInfo = null;
        // R862: черновик связки — тоже состояние формы (данные из GET не трогаем:
        // их перечитывает loadBackends).
        state.bindPlan = null;
        state.bindPlanDirty = false;
        state.bindConfirm = false;
        state.bindError = '';
        state.bindHint = '';
    }

    var api = {
        MOUNT_ID: MOUNT_ID,
        state: state,
        mount: mount,
        bindEvents: bindEvents,
        render: render,
        check: check,
        apply: apply,
        split: split,
        reset: reset,
        handleInput: handleInput,
        handleClick: handleClick,
        panelHtml: panelHtml,
        issuesHtml: issuesHtml,
        trafficHtml: trafficHtml,
        autoMount: autoMount,
        // чистые функции
        buildGroup: buildGroup,
        buildApplyPayload: buildApplyPayload,
        buildSplitPayload: buildSplitPayload,
        loadedModelsFor: loadedModelsFor,
        splitConfirmMessage: splitConfirmMessage,
        groupIdFor: groupIdFor,
        rpcEndpointFor: rpcEndpointFor,
        ruleForModel: ruleForModel,
        selectedIDs: selectedIDs,
        loadBackends: loadBackends,
        enrichModels: enrichModels,
        // R250: тумблер «не использовать бэкенд» (тест дергает его напрямую)
        setBackendDisabled: setBackendDisabled,
        // R240: подсказка моделей
        collectModels: collectModels,
        modelCoverage: modelCoverage,
        modelCoverageText: modelCoverageText,
        modelsOfBackend: modelsOfBackend,
        // R862: явная связка «мастер → доноры» (карточка статусов и карточка связок).
        // Экспортируем и карточки, и действия: тест проверяет их напрямую, как и
        // остальные функции модуля.
        nodesCardHtml: nodesCardHtml,
        bindingsCardHtml: bindingsCardHtml,
        bindConfirmHtml: bindConfirmHtml,
        bindResultHtml: bindResultHtml,
        statusChipOf: statusChipOf,
        rpcChipsOf: rpcChipsOf,
        bindBody: bindBody,
        bindingOwnerOf: bindingOwnerOf,
        loadBindingsR862: loadBindingsR862,
        loadBindHistoryR928: loadBindHistoryR928,
        refreshBindStatusR862: refreshBindStatusR862,
        registerProvider: registerProvider,
        checkBindingsR862: checkBindingsR862,
        applyBindingsR862: applyBindingsR862,
        openBindConfirmR862: openBindConfirmR862,
        cancelBindingsR862: cancelBindingsR862,
        syncBindMasterR862: syncBindMasterR862
    };

    // autoMount — подключение без правок app.js: если контейнер есть, панель
    // рисуется сама. Ошибка загрузки бэкендов не летит в консоль необработанной:
    // она уже нарисована в панели текстом.
    // bindEvents — привязать обработчики к панели ОДИН раз.
    //
    // ЖИВОЙ ДЕФЕКТ (R166, 2026-10-17). Слушателей у панели не было НИКОГДА: в
    // репозитории handleClick/handleInput вызывали только тесты, а autoMount лишь
    // рисовал разметку. То есть кнопки «Проверить», «Применить», «Разъединить»
    // (и новое поле канала) в живом WebUI не срабатывали — панель выглядела
    // рабочей, но клики уходили в пустоту.
    //
    // Почему на КОРНЕ: render() заменяет root.innerHTML, а слушатели на контейнере
    // живут дальше — привязка не нужна на каждой перерисовке.
    function bindEvents() {
        if (!globalThis.document || !globalThis.document.getElementById) { return; }
        var root = globalThis.document.getElementById(MOUNT_ID);
        if (!root || !root.addEventListener) { return; }
        if (root.getAttribute && root.getAttribute('data-bm-bound') === '1') { return; }
        if (root.setAttribute) { root.setAttribute('data-bm-bound', '1'); }
        root.addEventListener('click', function (e) {
            var res = handleClick(e);
            if (res && typeof res.catch === 'function') {
                // Отказ показывается в панели (state.errorKey), поэтому здесь только
                // гасим unhandled rejection.
                res.catch(function () {});
            }
        });
        root.addEventListener('input', handleInput);
        root.addEventListener('change', handleInput);
        // R909 follow-up: <details id="bmAdvanced"> не всплывает — ловим toggle
        // в фазе захвата и запоминаем состояние в общем UIState.
        root.addEventListener('toggle', function (e) {
            var t = e && e.target;
            if (!t || t.id !== 'bmAdvanced') { return; }
            state.advancedOpen = !!t.open;
            if (globalThis.UIState && typeof globalThis.UIState.setString === 'function') {
                globalThis.UIState.setString('backendMerge.advanced', state.advancedOpen ? '1' : '0');
            }
        }, true);
    }

    // onLanguageChanged — перерисовать панель при смене языка интерфейса.
    //
    // ЖИВОЙ ДЕФЕКТ (R238e). Панель рисуется JS-ом один раз (mount) с T() на
    // момент отрисовки. Переключатель языка в шапке переводит только data-i18n
    // разметку, поэтому «Объединение бэкендов» оставалось на прежнем языке до
    // перезагрузки страницы. Теперь на i18n:changed панель перерисовывается из
    // того же state (выбор узлов/мастера/стратегия сохраняются).
    function onLanguageChanged() {
        state.lang = (globalThis.I18N && globalThis.I18N.getLang) ? globalThis.I18N.getLang() : state.lang;
        if (!globalThis.document || !globalThis.document.getElementById) { return; }
        var root = globalThis.document.getElementById(MOUNT_ID);
        // Панель ещё не смонтирована (или mount в процессе) — перерисовывать нечего.
        if (!root || !root.innerHTML) { return; }
        render(MOUNT_ID);
    }

    if (globalThis.window && globalThis.window.addEventListener) {
        globalThis.window.addEventListener('i18n:changed', onLanguageChanged);
    }

    // Регистрируем провайдера до старта общего авто-опроса: data-refresh.js
    // загружается раньше этого модуля (index.html).
    registerProvider();

    function autoMount() {
        if (!globalThis.document || !globalThis.document.getElementById) { return; }
        if (!globalThis.document.getElementById(MOUNT_ID)) { return; }
        mount(MOUNT_ID).then(bindEvents, bindEvents);
    }

    if (globalThis.document) {
        if (globalThis.document.readyState === 'loading' && globalThis.document.addEventListener) {
            globalThis.document.addEventListener('DOMContentLoaded', autoMount);
        } else if (typeof setTimeout === 'function') {
            setTimeout(autoMount, 0);
        }
    }

    if (typeof window !== 'undefined') { window.BackendMerge = api; }
    if (typeof module !== 'undefined' && module.exports) { module.exports = api; }
})();
