// diagnostics-load-plan-render-r986.test.js - R986 (2026-12-20): исполняющая
// проверка рендера секции «Последний план загрузки» (R982).
//
// Запуск: node webui/tests/diagnostics-load-plan-render-r986.test.js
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

check('_renderWith: план загрузки отрисован числами', function () {
    D._renderWith({
        last_load_plan: {
            at: '2026-12-20T09:00:00Z', backend: 'b1', model: 'm1',
            mode: 'partial_cpu', gpu_layers: 18, n_layers: 40,
            weights_mb: 30000, size_bytes: 350000,
            split_parts: 2, split_parts_present: 2, split_complete: true,
            ctx: 8192, parallel: 2, kv_exact_mb: 1024, kv_margin_mb: 512,
            rpc_ready: true, donors: 1, capacity_source: 'plan',
            capacity_fresh: true, reason: 'partial'
        }
    });
    const html = nodes.diagLastLoadPlan.innerHTML;
    assert.ok(html.indexOf('b1') >= 0, 'нет backend: ' + html.slice(0, 200));
    assert.ok(html.indexOf('m1') >= 0, 'нет model');
    assert.ok(html.indexOf('partial_cpu') >= 0, 'нет mode');
    assert.ok(html.indexOf('18 / 40') >= 0, 'нет gpu_layers / n_layers');
    assert.ok(html.indexOf('2 / 2 (complete)') >= 0, 'нет split-строки');
    assert.ok(html.indexOf('1024') >= 0 && html.indexOf('512') >= 0, 'нет KV/резерва');
    assert.ok(html.indexOf('true / 1') >= 0, 'нет rpc_ready / donors');
    assert.ok(html.indexOf('partial') >= 0, 'нет причины');
});

check('_sectionText: блок копируется как JSON плана', function () {
    const text = D._sectionText('load_plan');
    assert.ok(text.indexOf('"mode": "partial_cpu"') >= 0, 'sectionText не содержит mode: ' + text.slice(0, 200));
    assert.ok(text.indexOf('"backend": "b1"') >= 0, 'sectionText не содержит backend');
});

check('пустой план: сообщение вместо таблицы', function () {
    D._renderWith({});
    const html = nodes.diagLastLoadPlan.innerHTML;
    assert.ok(/План загрузки ещё не строился|No load plan/.test(html),
        'нет сообщения об отсутствии плана: ' + html);
});

console.log('\nPASS=' + passed);
