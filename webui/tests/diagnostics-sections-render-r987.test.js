// diagnostics-sections-render-r987.test.js - R987 (2026-12-20): исполняющая
// проверка секций «Флаги бэкендов» и «Обрезанные ответы» (R786/R790).
//
// Запуск: node webui/tests/diagnostics-sections-render-r987.test.js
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
['diagBackendFlags', 'diagTruncations'].forEach(function (id) { nodes[id] = new NodeStub(id); });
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

check('_renderWith: флаги бэкендов показывают env/effective/models/error', function () {
    D._renderWith({
        backend_flags: {
            b1: {
                version: { image_tag: 'r1' },
                env: { CUDA_VISIBLE_DEVICES: '0', API_TOKEN: '<redacted>' },
                effective: { gpu_layers: 48, nested: { x: 1 } },
                models: [{
                    name: 'm1', context_size: 8192, kv_cache_type: 'f16',
                    use_mmap: true, gpu_layers: 48, parallel: 2, reasoning_enabled: true
                }]
            },
            b2: { error: 'worker down' }
        }
    });
    const html = nodes.diagBackendFlags.innerHTML;
    assert.ok(html.indexOf('b1') >= 0, 'нет backend id');
    assert.ok(html.indexOf('CUDA_VISIBLE_DEVICES') >= 0, 'нет env-ключа');
    assert.ok(html.indexOf('&lt;redacted&gt;') >= 0, 'секрет не экранирован');
    assert.ok(html.indexOf('m1') >= 0, 'нет модели');
    assert.ok(html.indexOf('worker down') >= 0, 'нет ошибки второго бэкенда');
});

check('_renderWith: обрезанные ответы показывают total/by_model/events', function () {
    D._renderWith({
        truncations: {
            total: 2,
            by_model: { qwen: 2 },
            events: [{
                time: 't1', model: 'qwen', backend_id: 'b1', done_reason: 'length',
                prompt_tokens: 100, eval_tokens: 200, hint: 'уменьшите prompt'
            }]
        }
    });
    const html = nodes.diagTruncations.innerHTML;
    assert.ok(html.indexOf('qwen') >= 0, 'нет модели');
    assert.ok(html.indexOf('length') >= 0, 'нет done_reason');
    assert.ok(html.indexOf('100') >= 0 && html.indexOf('200') >= 0, 'нет токенов');
    assert.ok(html.indexOf('уменьшите prompt') >= 0, 'нет подсказки');
});

check('_sectionText: секции копируются отдельно', function () {
    D._renderWith({
        backend_flags: { b1: { env: { A: '1' } } },
        truncations: { total: 2 }
    });
    const flagsText = D._sectionText('backend_flags');
    assert.ok(flagsText.indexOf('"b1"') >= 0, 'backend_flags не попал в копию');
    const truncText = D._sectionText('truncations');
    assert.ok(truncText.indexOf('"total": 2') >= 0, 'truncations не попал в копию');
});

console.log('\nPASS=' + passed);
