// diagnostics-load-plan-history-r997.test.js - R997 (2026-12-20): история
// планов загрузки в диагностике.
//
// Запуск: node webui/tests/diagnostics-load-plan-history-r997.test.js
'use strict';

const assert = require('assert');

let passed = 0;
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  ✓ ' + name);
    } catch (e) {
        console.error('  ✗ ' + name + ' — ' + (e && e.message));
        throw e;
    }
}

class NodeStub {
    constructor(id) {
        this.id = id;
        this.innerHTML = '';
        this.textContent = '';
        this.style = {};
        this.dataset = {};
        this.classList = { add() {}, remove() {}, contains() { return false; }, toggle() {} };
    }
    addEventListener() {}
    querySelectorAll() { return []; }
    querySelector() { return null; }
    getAttribute() { return null; }
    appendChild() {}
    remove() {}
}

global.window = global;
const nodes = {};
['diagLastLoadPlan', 'diagLoadedAt'].forEach(function (id) { nodes[id] = new NodeStub(id); });
global.document = {
    readyState: 'loading',
    documentElement: { getAttribute() { return 'dark'; } },
    getElementById: function (id) { return nodes[id] || null; },
    addEventListener() {},
    removeEventListener() {},
    querySelector() { return null; },
    querySelectorAll() { return []; },
    createElement: function () { return new NodeStub(''); },
    body: { appendChild() {}, removeChild() {} }
};
global.DataRefresh = { register() {} };
require('../js/modules/diagnostics.js');
const D = global.window.Diagnostics;
assert.ok(D && typeof D._renderWith === 'function', 'Diagnostics._renderWith недоступен');

const history = [
    { at: '2026-12-20T09:02:00Z', backend: 'b2', model: 'm2', mode: 'full_gpu', gpu_layers: 40, n_layers: 40, kv_margin_mb: 111, ram_reserve_mb: 2048, reason: 'ok' },
    { at: '2026-12-20T09:01:00Z', backend: 'b1', model: 'm1', mode: 'partial_cpu', gpu_layers: 18, n_layers: 40, kv_margin_mb: 512, ram_reserve_mb: 2048, reason: 'partial' }
];

check('_renderWith: история планов рисуется отдельной таблицей', function () {
    D._renderWith({
        last_load_plan: history[0],
        load_plan_history: history
    });
    const html = nodes.diagLastLoadPlan.innerHTML;
    assert.ok(html.indexOf('История планов загрузки') >= 0, 'нет заголовка истории');
    assert.ok(html.indexOf('m1') >= 0 && html.indexOf('m2') >= 0, 'нет моделей истории');
    assert.ok(html.indexOf('partial_cpu') >= 0 && html.indexOf('full_gpu') >= 0, 'нет режимов истории');
    assert.ok(html.indexOf('2048') >= 0, 'нет ram_reserve_mb');
});

check('_sectionText: история входит в копируемый JSON', function () {
    const text = D._sectionText('load_plan');
    assert.ok(text.indexOf('"load_plan_history"') >= 0, 'нет load_plan_history');
    assert.ok(text.indexOf('"m1"') >= 0 && text.indexOf('"m2"') >= 0, 'нет записей истории');
});

check('одна запись истории не рисует лишнюю таблицу', function () {
    D._renderWith({ last_load_plan: history[0], load_plan_history: [history[0]] });
    const html = nodes.diagLastLoadPlan.innerHTML;
    assert.ok(html.indexOf('История планов загрузки') === -1, 'таблица истории при одной записи не нужна');
});

console.log('\nPASS=' + passed);
