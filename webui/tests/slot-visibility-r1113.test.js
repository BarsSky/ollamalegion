// slot-visibility-r1113.test.js — R1113: карточка модели показывает не только
// счётчики классов, но и конкретные request/session в занятых слотах.
'use strict';

const assert = require('assert');

global.window = global;
global.Utils = {
    escapeHtml: function (s) {
        return String(s === null || s === undefined ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
    }
};
global.I18N = { t: function (key, fallback) { return fallback !== undefined ? fallback : key; } };
global.document = {
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; },
    getElementById: function () { return null; }
};
const STATE = {
    selectedBackendId: 'bk-1',
    registeredBackends: [{ id: 'bk-1', backendType: 'llama_cpp' }],
    loadedModels: [],
    modelProfiles: {},
    loadDefaults: null,
};
global.GgufModule = {
    state: STATE,
    _: function (key, fallback) { return fallback === undefined ? key : fallback; },
    formatFileSize: function (n) { return String(n); },
    stripGGUF: function (n) { return n; },
    currentBackend: function () { return { id: 'bk-1' }; },
    loadBlockedByDonor: function () { return false; },
    formatVramMB: function (n) { return String(n); },
    showToast: function () {},
};
require('../js/modules/gguf-renderer-helpers.js');
require('../js/modules/gguf-detail-models.js');
require('../js/modules/gguf-detail-params.js');
require('../js/modules/gguf-detail-settings.js');
require('../js/modules/gguf-renderer-detail-render.js');
const M = global.GgufModule;

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('R1113: активный слот класса показывает session/request в чипе classes', () => {
    const flags = M.buildLoadedFlags({
        name: 'Qwen4',
        parallel: 6,
        context_size: 262144,
        slot_classes: [{
            name: 'agent1', count: 1, ctx: 131072, active: 1, waiting: 0,
            activeSlots: [{
                slot: 0, class: 'agent1', ctx: 131072,
                requestId: 'req-abc', sessionId: 'sess-123', chatId: 'chat-1', client: 'node'
            }]
        }],
    }, {});
    const classes = flags.find(function (f) { return f.label === 'classes'; });
    assert.ok(classes, 'чип classes не найден');
    assert.ok(classes.value.indexOf('agent1 1/1@131072') !== -1, classes.value);
    assert.ok(classes.value.indexOf('#0 sess-123') !== -1, classes.value);
    assert.ok(classes.title.indexOf('req-abc') !== -1 && classes.title.indexOf('sess-123') !== -1, classes.title);
});

check('R1113: waiting и активные слоты не теряются при пустом activeSlots', () => {
    const flags = M.buildLoadedFlags({
        name: 'Qwen4',
        parallel: 2,
        slot_classes: [{ name: 'chat', count: 2, ctx: 8192, active: 0, waiting: 3 }],
    }, {});
    const classes = flags.find(function (f) { return f.label === 'classes'; });
    assert.ok(classes && classes.value.indexOf('wait 3') !== -1, classes && classes.value);
});

console.log('\nslot visibility R1113: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
