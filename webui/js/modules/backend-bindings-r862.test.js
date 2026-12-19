// backend-bindings-r862.test.js — R862 (2026-12-07): ЯВНАЯ связка «мастер → доноры»
// в окне «Объединение бэкендов».
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ НАБОР. Требование владельца: «переработать следует сразу по
// варианту точного выбора принадлежности к мастеру донора. И с явной отбивкой с
// подтверждением и проверкой статуса узла». Здесь проверяется именно ПОРЯДОК
// действий, а не разметка:
//   1. панель содержит карточку статусов узлов (bmNodesCard), карточку связок
//      (bmBindingsCard) и свёрнутый расширенный редактор (прежние id живы);
//   2. донор, привязанный к ДРУГОМУ мастеру, виден, но выключен и с именем владельца
//      (а не спрятан — иначе оператор считал бы узел потерянным);
//   3. «Проверить статус и план» — это POST dryRun:true с ВЫБРАННЫМ набором доноров,
//      после него показывается блок подтверждения;
//   4. «Применить связку» НИЧЕГО не пишет: запись делает только «Подтвердить и
//      применить» (dryRun:false), и в панели появляется результат с причиной
//      деградации;
//   5. правка галочки после проверки помечает план устаревшим и выключает применение;
//   6. отказ сервера (rejected) показывается текстом и выключает подтверждение.
//
// Инструменты — те же, что у соседнего backend-merge-dom.test.js: мок-DOM, мок-fetch
// и НАСТОЯЩИЕ словари ru.js/en.js (иначе сырые ключи в панели никто не заметит).
//
// Запуск: node webui/js/modules/backend-bindings-r862.test.js

'use strict';

const assert = require('assert');

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' - ' + (e && e.message));
    }
}
async function checkAsync(name, fn) {
    try {
        await fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' - ' + (e && e.message));
    }
}

// --- моки окружения --------------------------------------------------------

global.window = global;
const domListeners = {};
const panel = { innerHTML: '' };
global.document = {
    readyState: 'loading',
    addEventListener: function (name, fn) { domListeners[name] = fn; },
    getElementById: function (id) { return id === 'backendMergePanel' ? panel : null; },
    querySelectorAll: function () { return []; },
};

const store = {};
global.localStorage = {
    getItem: function (k) { return Object.prototype.hasOwnProperty.call(store, k) ? store[k] : null; },
    setItem: function (k, v) { store[k] = String(v); },
    removeItem: function (k) { delete store[k]; },
};

require('../i18n/ru.js');
require('../i18n/en.js');
const RU = global.I18N_RU;
const EN = global.I18N_EN;
assert.ok(RU && EN, 'ru.js и en.js должны быть загружены');

// Сырой ключ в панели — дефект: собираем такие случаи и проверяем в конце.
const missingKeys = [];
let currentLang = 'ru';
global.I18N = {
    getLang: function () { return currentLang; },
    t: function (key, vars) {
        const pack = currentLang === 'ru' ? RU : EN;
        let s = pack[key];
        if (s === undefined) {
            if (missingKeys.indexOf(key) === -1) { missingKeys.push(key); }
            s = key;
        }
        if (vars) {
            Object.keys(vars).forEach(function (p) { s = String(s).replace('{' + p + '}', vars[p]); });
        }
        return s;
    },
};

global.Api = { getAuthHeaders: function () { return { 'Content-Type': 'application/json', 'X-API-Token': 't' }; } };
global.WEBUI_CONFIG = { API_BASE: 'http://balancer.test:18081', API_TOKEN: 't' };

// fetch: маршрутизация по методу и пути, каждый вызов записывается.
const calls = [];
let routes = {};
function mockFetch(url, opts) {
    const method = (opts && opts.method) || 'GET';
    const body = opts && opts.body ? JSON.parse(opts.body) : null;
    calls.push({ method: method, url: url, body: body });
    const key = method + ' ' + url.replace('http://balancer.test:18081', '');
    const handler = routes[key];
    if (!handler) {
        return Promise.resolve({ ok: false, status: 404, text: function () { return Promise.resolve('{"error":"no route"}'); } });
    }
    const res = typeof handler === 'function' ? handler(body) : handler;
    return Promise.resolve({
        ok: res.status >= 200 && res.status < 300,
        status: res.status,
        text: function () { return Promise.resolve(JSON.stringify(res.body)); },
    });
}
global.fetch = mockFetch;

// Модуль подписывается на i18n:changed и регистрирует провайдера backends
// в DataRefresh; перехватываем и слушатель, и регистрацию ДО require.
const winListeners = {};
const refreshProviders = {};
global.addEventListener = function (name, fn) { winListeners[name] = fn; };
global.DataRefresh = {
    register: function (page, fn) {
        if (!refreshProviders[page]) { refreshProviders[page] = []; }
        refreshProviders[page].push(fn);
        return true;
    },
};

require('./backend-merge.js');
const BM = global.BackendMerge;
assert.ok(BM, 'модуль должен публиковать window.BackendMerge');

const URL_BINDINGS = 'http://balancer.test:18081/api/v1/backends/bindings';

// --- данные ----------------------------------------------------------------

function rpcNode(opts) {
    return Object.assign({ known: true, enabled: true, running: true, listening: true, reachable: true, port: 50052 }, opts || {});
}

function backend(id, extra) {
    return Object.assign({
        id: id,
        name: '',
        host: '10.0.0.' + id.slice(-1),
        type: 'llama_cpp',
        status: 'healthy',
        role: '',
        disabled: false,
        disabledReason: '',
        rpcNode: rpcNode(),
        llamaBuild: 'b5000-abcd1234',
        boundTo: '',
        models: [],
    }, extra || {});
}

// Три узла: node-a — мастер, node-b — свободный донор, node-c — мастер-конкурент.
function threeNodes() {
    return [
        backend('node-a', { name: 'Alpha', role: 'main', host: '10.0.0.1' }),
        backend('node-b', { name: 'Beta', role: 'donor', host: '10.0.0.2' }),
        backend('node-c', { name: 'Gamma', role: 'main', host: '10.0.0.3' }),
    ];
}

// installState — состояние панели для обработчиков (они работают с модульным state).
function installState(opts) {
    const st = BM.state;
    st.backends = opts.backends;
    st.bindings = opts.bindings || {};
    st.bindMasterId = opts.master || '';
    st.bindSel = opts.sel || {};
    st.bindSelMaster = opts.master || '';
    st.bindPlan = null;
    st.bindPlanDirty = false;
    st.bindConfirm = false;
    st.bindResult = null;
    st.bindError = '';
    st.bindHint = '';
    st.bindBusy = false;
    st.bindStatusAt = '';
    st.bindHistory = [];
    st.roleDraft = {};
    st.rolePending = [];
    st.selected = {};
    st.masterId = '';
    st.model = '';
    st.errorKey = '';
    st.plan = null;
    st.report = null;
    st.result = null;
    return st;
}

// donorEvent — событие галочки донора. id пустой НАМЕРЕННО: модуль отличает эту
// ветку от остальных именно по нему (у заглушек getAttribute отдаёт первый атрибут).
function donorEvent(id, checked) {
    return {
        target: {
            id: '',
            checked: checked,
            getAttribute: function (name) { return name === 'data-bind-donor' ? id : null; },
        },
    };
}

// GET-окружение после применения: панель перечитывает узлы, ошибки не критичны.
function baseRoutes(backends) {
    return {
        'GET /api/v1/backends': { status: 200, body: { backends: backends } },
        'GET /api/v1/placement': { status: 200, body: { success: true, placement: {}, backendGroups: [], groups: [] } },
        'GET /api/v1/backends/bindings': {
            status: 200,
            body: {
                bindings: { 'node-a': ['node-b'] },
                nodes: backends,
                masters: [backends[0]],
                donors: [backends[1]],
                layout: {},
                generatedAt: '2026-12-07T10:11:12Z',
            },
        },
        'GET /api/v1/backends/bindings/history?limit=20': {
            status: 200,
            body: { entries: [], available: true, limit: 20 },
        },
    };
}

// --- 1. структура панели ---------------------------------------------------

check('panelHtml: карточки статусов, связок и свёрнутый расширенный редактор', function () {
    const st = {
        backends: threeNodes(),
        bindings: {},
        bindMasterId: 'node-a',
        bindSel: { 'node-b': true },
        roleDraft: {},
        rolePending: [],
        selected: {},
        masterId: '',
        model: '',
        strategy: 'layer',
    };
    const html = BM.panelHtml(st);
    assert.ok(html.indexOf('bmNodesCard') >= 0, 'нет карточки статусов/ролей (bmNodesCard)');
    assert.ok(html.indexOf('bmBindingsCard') >= 0, 'нет карточки связок (bmBindingsCard)');
    assert.ok(html.indexOf('id="bmBindMaster"') >= 0, 'нет выбора мастера');
    assert.ok(html.indexOf('data-bind-donor="node-b"') >= 0, 'нет галочки донора node-b');
    assert.ok(html.indexOf('id="bmBindCheck"') >= 0, 'нет кнопки проверки статуса и плана');
    assert.ok(html.indexOf('id="bmBindStatusRefresh"') >= 0, 'нет кнопки обновления статусов связки');
    assert.ok(html.indexOf('id="bmNodesStatusRefresh"') >= 0, 'нет кнопки обновления статусов узлов');
    assert.ok(html.indexOf('id="bmBindApply"') >= 0, 'нет кнопки применения связки');
    // Расширенный ручной редактор обязан остаться рабочим: его id ловят обработчики
    // (и старый набор тестов), поэтому он свёрнут, но не выпилен.
    assert.ok(html.indexOf('id="bmModel"') >= 0, 'поле модели расширенного редактора пропало');
    assert.ok(html.indexOf('id="bmApply"') >= 0, 'кнопка применения расширенного редактора пропала');
    assert.ok(html.indexOf('id="bmAdvanced"') >= 0, 'нет свёрнутого блока расширенного редактора');
    assert.ok(html.indexOf('<summary>') >= 0, 'у свёрнутого блока нет подписи summary');
    // Порядок повторяет порядок работы оператора: статусы → связки → расширенное.
    const nodesAt = html.indexOf('bmNodesCard');
    const bindAt = html.indexOf('bmBindingsCard');
    const advAt = html.indexOf('bmAdvanced');
    assert.ok(nodesAt < bindAt && bindAt < advAt,
        'карточки должны идти в порядке статусы → связки → расширенный редактор');
    // Выбранный донор отмечен, а не просто отрисован.
    assert.ok(/data-bind-donor="node-b"[^>]*checked/.test(html), 'выбранный донор должен быть отмечен');
});

check('карточка статусов: состояние, RPC-узел и сборка видны оператору', function () {
    const st = {
        backends: [
            backend('node-a', {
                name: 'Alpha', role: 'main', status: 'healthy',
                rpcNode: rpcNode({ running: true, listening: true, reachable: true }),
                llamaBuild: 'b5000-abcd1234',
            }),
            backend('node-b', {
                name: 'Beta', role: 'donor', status: 'offline',
                rpcNode: rpcNode({ known: false, running: false, listening: false, reachable: false }),
                llamaBuild: '',
            }),
        ],
        bindings: {},
        bindMasterId: 'node-a',
        bindSel: {},
        roleDraft: {},
        rolePending: [],
        selected: {},
        model: '',
        strategy: 'layer',
    };
    const html = BM.panelHtml(st);
    // node-a: всё поднято — зелёные ярлыки.
    assert.ok(html.indexOf(RU['merge.nodes.statusHealthy']) >= 0, 'нет ярлыка «онлайн»');
    assert.ok(html.indexOf(RU['merge.nodes.rpcRunning']) >= 0, 'нет ярлыка «запущен»');
    assert.ok(html.indexOf(RU['merge.nodes.rpcListening']) >= 0, 'нет ярлыка «порт слушается»');
    assert.ok(html.indexOf(RU['merge.nodes.rpcReachable']) >= 0, 'нет ярлыка «доступен»');
    assert.ok(html.indexOf('b5000-abcd1234') >= 0, 'сборка узла должна быть видна');
    // node-b: узел офлайн и ещё не отчитался — это РАЗНЫЕ сообщения.
    assert.ok(html.indexOf(RU['merge.nodes.statusOffline']) >= 0, 'нет ярлыка «офлайн»');
    assert.ok(html.indexOf(RU['merge.nodes.rpcUnknown']) >= 0,
        'узел без отчёта должен быть помечен «не отчитался», а не «остановлен»');
    assert.ok(html.indexOf('merge.nodes.rpcUnknown') < 0, 'сырой ключ перевода в панели недопустим');
    // Сборка, которую узел не сообщил, — прочерк, а не пустая ячейка.
    assert.ok(html.indexOf('—') >= 0, 'пустая сборка должна быть прочерком');
});

check('карточка связок без мастера: предлагает любой узел и объясняет повышение', function () {
    const st = {
        backends: [backend('node-a', { name: 'Alpha' }), backend('node-b', { name: 'Beta' })],
        bindings: {},
        bindMasterId: '',
        bindSel: {},
        roleDraft: {},
        rolePending: [],
        selected: {},
        model: '',
        strategy: 'layer',
    };
    const html = BM.panelHtml(st);
    assert.ok(html.indexOf('id="bmBindNoMaster"') >= 0, 'нет подсказки «мастер не назначен»');
    assert.ok(html.indexOf(RU['merge.bindings.masterPlaceholder']) >= 0, 'нет пустого варианта выбора мастера');
    assert.ok(html.indexOf(RU['merge.bindings.promote']) >= 0,
        'вариант без роли main должен быть подписан «станет мастером»');
    // Применять нечего: план не проверялся, кнопка выключена.
    assert.ok(/id="bmBindApply"[^>]*disabled/.test(html), 'без плана применение должно быть выключено');
});

// --- 2. донор другого мастера ---------------------------------------------

check('донор, привязанный к другому мастеру, виден, но выключен и с именем владельца', function () {
    const st = {
        backends: threeNodes(),
        bindings: { 'node-a': [], 'node-c': ['node-b'] },
        bindMasterId: 'node-a',
        bindSel: {},
        roleDraft: {},
        rolePending: [],
        selected: {},
        model: '',
        strategy: 'layer',
    };
    const html = BM.panelHtml(st);
    const found = /<tr data-bind-row="node-b"[\s\S]*?<\/tr>/.exec(html);
    assert.ok(found, 'строки донора node-b не должно быть потеряно');
    const row = found[0];
    assert.ok(row.indexOf(' disabled') >= 0, 'галочка чужого донора должна быть выключена');
    assert.ok(row.indexOf('node-c') >= 0, 'в строке должен быть назван мастер-владелец');
    assert.ok(row.indexOf(RU['merge.bindings.boundToOther'].split('{master}')[0].trim()) >= 0,
        'строка должна объяснять, что донор занят другим мастером');
    assert.ok(row.indexOf(' checked') < 0, 'чужой донор не может быть отмечен');
});

// --- 3. проверка статуса и плана ------------------------------------------

(async function run() {
    await checkAsync('«Проверить статус и план»: POST dryRun:true с выбранными донорами → блок подтверждения', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: {}, master: 'node-a', sel: { 'node-b': true, 'node-c': true } });
        const posts = [];
        routes = baseRoutes(backends);
        routes['POST /api/v1/backends/bindings'] = function (body) {
            posts.push(body);
            return {
                status: 200,
                body: {
                    status: 'dry_run', dryRun: true, bindings: body.bindings,
                    plans: [{
                        masterId: 'node-a', masterHost: '10.0.0.1', donorIds: body.bindings['node-a'],
                        donors: [], servers: ['10.0.0.2:50052', '10.0.0.3:50052'], warnings: [], nodeUp: true,
                    }],
                    roleChanges: [
                        { backendId: 'node-c', from: 'main', to: 'donor' },
                    ],
                    rejected: [], warnings: [], deferred: [],
                },
            };
        };
        calls.length = 0;
        const out = await BM.handleClick({ target: { id: 'bmBindCheck' } });
        assert.ok(out, 'проверка должна вернуть план');

        assert.strictEqual(posts.length, 1, 'проверка — ровно один POST');
        assert.strictEqual(posts[0].dryRun, true, 'проверка обязана идти с dryRun:true');
        assert.deepStrictEqual(posts[0].bindings['node-a'], ['node-b', 'node-c'],
            'на сервер должен уйти выбранный оператором набор доноров');
        // Карта связок отправляется целиком: иначе применение снесло бы чужие связки.
        assert.deepStrictEqual(Object.keys(posts[0].bindings), ['node-a'], 'в карте должен быть выбранный мастер');

        const html = panel.innerHTML;
        assert.ok(html.indexOf('id="bmBindConfirm"') >= 0, 'после проверки должен появиться блок подтверждения');
        assert.ok(html.indexOf(RU['merge.bindings.planTitle']) >= 0, 'нет заголовка плана');
        assert.ok(html.indexOf('10.0.0.2:50052') >= 0, 'адреса, которые уйдут мастеру, должны быть видны');
        assert.ok(html.indexOf(RU['merge.bindings.planRoleChanges']) >= 0, 'нет блока смен ролей');
        assert.ok(html.indexOf('main') >= 0 && html.indexOf('donor') >= 0, 'смена роли показывается как A → B');
        assert.strictEqual(BM.state.bindPlanDirty, false, 'свежий план не может быть устаревшим');
        assert.strictEqual(BM.state.bindConfirm, true, 'отбивка должна быть раскрыта сразу после проверки');
    });

    // --- 4. подтверждение и применение ------------------------------------

    await checkAsync('«Применить связку» ничего не пишет; запись — только по подтверждению', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: {}, master: 'node-a', sel: { 'node-b': true } });
        const posts = [];
        routes = baseRoutes(backends);
        routes['POST /api/v1/backends/bindings'] = function (body) {
            posts.push(body);
            if (body.dryRun) {
                return {
                    status: 200,
                    body: {
                        status: 'dry_run', dryRun: true, bindings: body.bindings,
                        plans: [{
                            masterId: 'node-a', masterHost: '10.0.0.1', donorIds: ['node-b'],
                            donors: [], servers: ['10.0.0.2:50052'], warnings: [], nodeUp: true,
                        }],
                        roleChanges: [{ backendId: 'node-b', from: '', to: 'donor' }],
                        rejected: [], warnings: [], deferred: [],
                    },
                };
            }
            return {
                status: 200,
                body: {
                    status: 'applied', dryRun: false, bindings: { 'node-a': ['node-b'] },
                    plans: [], roleChanges: [], rejected: [],
                    warnings: [{ backendId: 'node-a', message: 'порт rpc-server не отвечает с балансера (сеть/фаервол)' }],
                    deferred: [{ backendId: 'node-b', role: 'donor', reason: 'busy', activeStreams: 2 }],
                    applied: [{
                        masterId: 'node-a', degraded: true,
                        servers: ['10.0.0.2:50052'], reason: 'донор node-b не отвечает',
                    }],
                },
            };
        };
        calls.length = 0;
        await BM.handleClick({ target: { id: 'bmBindCheck' } });
        assert.strictEqual(posts.length, 1, 'проверка — один POST');

        // «Применить связку» — только раскрывает отбивку, запись не делает.
        await BM.handleClick({ target: { id: 'bmBindApply' } });
        assert.strictEqual(posts.length, 1, 'до подтверждения писать нельзя');
        assert.ok(panel.innerHTML.indexOf('id="bmBindConfirm"') >= 0, 'блок подтверждения должен остаться на экране');

        // Подтверждение — уже запись.
        const applied = await BM.handleClick({ target: { id: 'bmBindConfirmOk' } });
        assert.ok(applied, 'применение должно вернуть результат');
        assert.strictEqual(posts.length, 2, 'запись — ровно один POST после подтверждения');
        assert.strictEqual(posts[1].dryRun, false, 'подтверждение обязано отправлять dryRun:false');
        assert.deepStrictEqual(posts[1].bindings['node-a'], ['node-b'],
            'пишется именно тот набор, который подтвердили');

        const html = panel.innerHTML;
        assert.ok(html.indexOf('id="bmBindResult"') >= 0, 'результат применения должен быть на экране');
        assert.ok(html.indexOf(RU['merge.bindings.resultTitle']) >= 0, 'нет заголовка результата');
        assert.ok(html.indexOf('ДЕГРАДИРОВАЛА') >= 0,
            'оператор обязан видеть, что раскладка НЕ в том составе, который задан');
        assert.ok(html.indexOf('донор node-b не отвечает') >= 0, 'причина деградации должна быть видна');
        assert.ok(html.indexOf('порт rpc-server не отвечает') >= 0, 'предупреждения сервера должны доехать');
        assert.ok(html.indexOf('стримов: 2') >= 0, 'отложенная смена роли должна быть показана');
        assert.ok(html.indexOf(RU['merge.bindings.statusAt'].split('{at}')[0].trim()) >= 0,
            'результат должен быть привязан ко времени');
        assert.strictEqual(BM.state.bindConfirm, false, 'после записи отбивка закрывается');
        assert.strictEqual(BM.state.bindPlan, null, 'план после применения уже неактуален');
        assert.strictEqual(BM.state.bindResult.bindings['node-a'][0], 'node-b',
            'состояние связок должно обновиться ответом сервера');
    });

    // --- 5. устаревший план ----------------------------------------------

    await checkAsync('правка галочки после проверки: план устарел, применение выключено', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: {}, master: 'node-a', sel: {} });
        routes = baseRoutes(backends);
        routes['POST /api/v1/backends/bindings'] = function (body) {
            return {
                status: 200,
                body: {
                    status: 'dry_run', dryRun: true, bindings: body.bindings,
                    plans: [{ masterId: 'node-a', donorIds: body.bindings['node-a'], donors: [], servers: [], nodeUp: true }],
                    roleChanges: [], rejected: [], warnings: [], deferred: [],
                },
            };
        };
        await BM.handleClick({ target: { id: 'bmBindCheck' } });
        assert.ok(/id="bmBindApply"(?![^>]*disabled)/.test(panel.innerHTML),
            'после свежей проверки применение должно быть доступно');

        // Оператор передумал: отметил другого донора уже после проверки.
        await BM.handleInput(donorEvent('node-b', true));
        assert.strictEqual(BM.state.bindPlanDirty, true, 'план обязан стать устаревшим');
        assert.strictEqual(BM.state.bindConfirm, false, 'подтверждать устаревший план нельзя');
        const html = panel.innerHTML;
        assert.ok(html.indexOf(RU['merge.bindings.stale']) >= 0, 'нужна подсказка «план устарел»');
        assert.ok(/id="bmBindApply"[^>]*disabled/.test(html), 'устаревший план нельзя применять');
        assert.ok(html.indexOf('id="bmBindConfirm"') < 0, 'блок подтверждения устаревшего плана не показываем');
    });

    // --- 5b. смена мастера ------------------------------------------------

    await checkAsync('смена мастера: набор доноров берётся из его связки, старый план устаревает', async function () {
        const backends = threeNodes();
        installState({
            backends: backends,
            bindings: { 'node-a': [], 'node-c': ['node-b'] },
            master: 'node-a',
            sel: {},
        });
        // План от предыдущего мастера ещё висит — после смены он не должен считаться свежим.
        BM.state.bindPlan = { status: 'dry_run', plans: [], rejected: [] };
        BM.state.bindPlanDirty = false;
        BM.state.bindConfirm = true;
        await BM.handleInput({ target: { id: 'bmBindMaster', value: 'node-c' } });
        assert.strictEqual(BM.state.bindMasterId, 'node-c', 'мастер должен смениться');
        assert.deepStrictEqual(BM.state.bindSel, { 'node-b': true },
            'галочки доноров обязаны прийти из сохранённой связки нового мастера');
        assert.strictEqual(BM.state.bindPlanDirty, true, 'план другого мастера обязан считаться устаревшим');
        assert.strictEqual(BM.state.bindConfirm, false, 'подтверждение старого плана закрывается');
    });

    // --- 6. отказ сервера ------------------------------------------------

    await checkAsync('отказ плана (rejected): ошибка видна, подтверждение выключено, записи нет', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: {}, master: 'node-a', sel: { 'node-b': true } });
        const posts = [];
        routes = baseRoutes(backends);
        routes['POST /api/v1/backends/bindings'] = function (body) {
            posts.push(body);
            return {
                status: 200,
                body: {
                    status: 'rejected', dryRun: true, bindings: body.bindings, plans: [],
                    roleChanges: [],
                    rejected: [{ backendId: 'node-b', error: 'сборки llama.cpp не совпадают с мастером' }],
                    warnings: [], deferred: [],
                },
            };
        };
        await BM.handleClick({ target: { id: 'bmBindCheck' } });
        const html = panel.innerHTML;
        assert.ok(html.indexOf(RU['merge.bindings.planRejected']) >= 0, 'нет блока отказов');
        assert.ok(html.indexOf('сборки llama.cpp не совпадают с мастером') >= 0,
            'причина отказа сервера должна быть видна текстом');
        assert.ok(/id="bmBindConfirmOk"[^>]*disabled/.test(html),
            'при отказе подтверждение обязано быть выключено (сервер не применит НИЧЕГО)');

        // Даже прямой клик по подтверждению не должен ничего записать.
        await BM.handleClick({ target: { id: 'bmBindConfirmOk' } });
        assert.strictEqual(posts.length, 1, 'при отказе плана запись не выполняется');
        assert.ok(BM.state.bindError.indexOf('сборки llama.cpp') >= 0 ||
            BM.state.bindError.indexOf(RU['merge.bindings.planRejected']) >= 0,
            'причина отказа должна остаться в состоянии панели');
    });

    // --- 7. реакции на ошибки сети и загрузка связок ----------------------

    await checkAsync('отказ сети при проверке показан в панели (без необработанного промиса)', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: {}, master: 'node-a', sel: { 'node-b': true } });
        routes = baseRoutes(backends);
        // POST-маршрута нет → мок отвечает 404.
        const out = await BM.handleClick({ target: { id: 'bmBindCheck' } });
        assert.strictEqual(out, null, 'ошибка не должна выбрасываться наружу');
        assert.ok(BM.state.bindError.indexOf(RU['merge.bindings.checkFailed']) >= 0,
            'оператор должен видеть, что проверка не удалась');
        assert.ok(panel.innerHTML.indexOf(RU['merge.bindings.checkFailed']) >= 0, 'текст ошибки должен быть в панели');
        assert.strictEqual(BM.state.bindBusy, false, 'флаг занятости обязан сниматься');
    });

    await checkAsync('loadBindingsR862: связки, статус узлов и первый мастер из ответа', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: {}, master: '', sel: {} });
        routes = baseRoutes(backends);
        const resp = await BM.loadBindingsR862();
        assert.ok(resp, 'ответ должен вернуться');
        assert.deepStrictEqual(BM.state.bindings, { 'node-a': ['node-b'] }, 'карта связок должна попасть в состояние');
        assert.strictEqual(BM.state.bindMasterId, 'node-a', 'без выбора мастером становится первый main');
        assert.deepStrictEqual(BM.state.bindSel, { 'node-b': true },
            'галочки доноров должны набраться из сохранённой связки');
        assert.strictEqual(BM.state.bindStatusAt, '2026-12-07 10:11:12 UTC',
            'время снимка статуса показывается в читаемом виде');
    });

    await checkAsync('обновление статусов не сбрасывает план, подтверждение и выбор доноров', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: { 'node-a': ['node-b'] }, master: 'node-a', sel: { 'node-b': true } });
        BM.state.bindPlan = { status: 'dry_run', plans: [], rejected: [] };
        BM.state.bindPlanDirty = true;
        BM.state.bindConfirm = true;
        const planBefore = BM.state.bindPlan;
        const selBefore = Object.assign({}, BM.state.bindSel);
        routes = baseRoutes(backends);
        const start = calls.length;
        const out = await BM.handleClick({ target: { id: 'bmBindStatusRefresh' } });
        assert.strictEqual(out, true, 'обновление статусов должно завершиться успешно');
        assert.strictEqual(BM.state.bindPlan, planBefore, 'план не должен сбрасываться при GET-обновлении');
        assert.strictEqual(BM.state.bindPlanDirty, true, 'флаг устаревшего плана не должен сбрасываться');
        assert.strictEqual(BM.state.bindConfirm, true, 'подтверждение не должно закрываться');
        assert.deepStrictEqual(BM.state.bindSel, selBefore, 'выбор доноров не должен меняться');
        assert.ok(calls.slice(start).every(function (c) { return c.method === 'GET'; }),
            'обновление статусов не должно выполнять POST-запросы');
        assert.strictEqual(BM.state.bindStatusAt, '2026-12-07 10:11:12 UTC',
            'время снимка должно обновиться из GET /bindings');
    });

    await checkAsync('DataRefresh: провайдер backends обновляет статусы, сохраняя грязный план', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: { 'node-a': ['node-b'] }, master: 'node-a', sel: { 'node-b': true } });
        BM.state.bindPlan = { status: 'dry_run', plans: [], rejected: [] };
        BM.state.bindPlanDirty = true;
        const planBefore = BM.state.bindPlan;
        const selBefore = Object.assign({}, BM.state.bindSel);
        routes = baseRoutes(backends);
        const provider = (refreshProviders.backends || [])[0];
        assert.strictEqual(typeof provider, 'function', 'BackendMerge обязан зарегистрировать провайдер backends');
        const out = await provider();
        assert.strictEqual(out, true, 'провайдер должен успешно обновиться');
        assert.strictEqual(BM.state.bindPlan, planBefore, 'провайдер не должен сбрасывать план');
        assert.strictEqual(BM.state.bindPlanDirty, true, 'грязный черновик должен сохраниться');
        assert.deepStrictEqual(BM.state.bindSel, selBefore, 'выбор доноров не должен меняться');
    });

    await checkAsync('R928: история применений загружается и рисуется свёрнутым списком', async function () {
        const backends = threeNodes();
        installState({ backends: backends, bindings: { 'node-a': ['node-b'] }, master: 'node-a', sel: { 'node-b': true } });
        routes = baseRoutes(backends);
        routes['GET /api/v1/backends/bindings/history?limit=20'] = {
            status: 200,
            body: {
                entries: [{
                    at: '2026-12-07T10:11:12Z',
                    actor: 'alice',
                    status: 'applied',
                    masters: [{ masterId: 'node-a', donorIds: ['node-b'], degraded: true }],
                    deferred: [{ backendId: 'node-b', role: 'donor' }],
                }],
                available: true,
                limit: 20,
            },
        };
        await BM.loadBindHistoryR928();
        assert.strictEqual(BM.state.bindHistory.length, 1, 'история не попала в состояние');
        const html = BM.panelHtml(BM.state);
        assert.ok(html.indexOf('id="bmBindHistory"') >= 0, 'нет свёрнутой истории применений');
        assert.ok(html.indexOf('alice') >= 0, 'в истории не показан автор');
        assert.ok(html.indexOf('Alpha') >= 0 && html.indexOf('Beta') >= 0,
            'в истории не показаны мастер и доноры');
        assert.ok(html.indexOf(RU['merge.bindings.history.degraded']) >= 0,
            'в истории не показана деградация');
        assert.ok(html.indexOf(RU['merge.bindings.history.deferred'].replace('{count}', '1')) >= 0,
            'в истории не показаны отложенные роли');
    });

    check('статус RPC-узла показывает время последней проверки', function () {
        const st = {
            backends: [backend('node-a', {
                role: 'main',
                rpcNode: rpcNode({ checkedAt: '2026-12-07T10:11:12Z' }),
            })],
            bindings: {}, bindMasterId: 'node-a', bindSel: {}, bindStatusAt: '2026-12-07 10:11:12 UTC',
            roleDraft: {}, rolePending: [], selected: {}, masterId: '', model: '', strategy: 'layer',
        };
        const html = BM.panelHtml(st);
        assert.ok(html.indexOf('id="bmNodesStatusAt"') >= 0, 'в карточке узлов нет строки снимка статусов');
        const checked = RU['merge.nodes.rpcCheckedAt'].replace('{at}', '2026-12-07 10:11:12 UTC');
        assert.ok(html.indexOf(checked) >= 0, 'рядом с RPC-чипами нет отметки времени проверки');
    });

    // --- 8. словари -------------------------------------------------------

    check('новые ключи объявлены в ru.js и en.js и не оставили сырых ключей в панели', function () {
        const prefixes = ['merge.nodes.', 'merge.bindings.'];
        const ruKeys = Object.keys(RU).filter(function (k) {
            return prefixes.some(function (p) { return k.indexOf(p) === 0; });
        });
        assert.ok(ruKeys.length >= 30, 'ожидались ключи merge.nodes.*/merge.bindings.*, найдено ' + ruKeys.length);
        const missingEN = ruKeys.filter(function (k) { return EN[k] === undefined; });
        const missingRU = Object.keys(EN).filter(function (k) {
            return prefixes.some(function (p) { return k.indexOf(p) === 0; });
        }).filter(function (k) { return RU[k] === undefined; });
        assert.deepStrictEqual(missingEN, [], 'нет переводов en: ' + missingEN.join(', '));
        assert.deepStrictEqual(missingRU, [], 'нет переводов ru: ' + missingRU.join(', '));
        assert.deepStrictEqual(missingKeys, [], 'панель запросила несуществующие ключи: ' + missingKeys.join(', '));
    });

    // --- итог -------------------------------------------------------------

    console.log('\n' + passed + ' passed, ' + failures.length + ' failed');
    if (missingKeys.length) {
        console.log('Не найденные ключи: ' + missingKeys.join(', '));
    }
    if (failures.length) {
        failures.forEach(function (f) { console.error('  - ' + f); });
        process.exit(1);
    }
})();
