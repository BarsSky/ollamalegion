// gguf-layout-en-r1040.test.js - R1040 (2026-12-20): English layout/channel
// strings are actually produced through the new gguf.layout.* keys.
'use strict';

const assert = require('assert');

global.window = global;
global.Utils = { escapeHtml: function (s) { return String(s === null || s === undefined ? '' : s); } };
require('../i18n/en.js');
const EN = global.I18N_EN;
function lookup(key, vars) {
    let out = EN[key];
    if (out === undefined || out === null) return key;
    out = String(out);
    if (vars && typeof vars === 'object') {
        out = out.replace(/\{(\w+)\}/g, function (m, name) {
            return vars[name] !== undefined ? String(vars[name]) : m;
        });
    }
    return out;
}
global.I18N = { getLang: function () { return 'en'; }, t: function (key, vars) { return lookup(key, vars); } };

global.GgufModule = {
    state: {
        selectedBackendId: 'bk-1',
        registeredBackends: [{ id: 'bk-1', backendType: 'llama_cpp' }],
        detailPane: 'models',
        localModels: [], loadedModels: [], runtimeModels: {},
        rpcLayout: null, workerInfo: null, gpuInfo: null, diskInventory: {}
    },
    _: function (key, fallback) {
        const value = lookup(key, undefined);
        return value === key && fallback !== undefined ? fallback : value;
    },
    stripGGUF: function (n) { return n; },
    formatFileSize: function () { return '-'; },
    formatVramMB: function (n) { return String(n); },
    showToast: function () {},
    refreshDetailPane: function () {},
    refreshDetailPanel: function () {}
};
global.GgufApi = {
    getRuntimeConfigViaBackend: function () { return Promise.resolve({ loaded_models: [] }); },
    listLocalModelsViaBackend: function () { return Promise.resolve({ files: [] }); },
    requestViaBackend: function () { return Promise.resolve({ files: [] }); }
};
require('./gguf-renderer-refresh.js');
require('./gguf-detail-models.js');
require('./gguf-detail-params.js');
require('./gguf-detail-settings.js');
require('./gguf-renderer-detail-render.js');
const M = global.GgufModule;

const layout = {
    active: true,
    nodes: ['192.0.2.10:50052'],
    link_mbps: 889,
    link_measured_at: '2026-10-14',
    link_source: 'scripts/measure-network.ps1'
};
const model = {
    name: 'm',
    device_layers: {
        total_layers: 42, gpu_layers: 10, cpu_layers: 33, estimated: true,
        note: 'estimated from n_layers/gpu_layers/tensor_split',
        devices: [
            { device: 'CUDA0', kind: 'local', count: 6, from: 33, to: 38 },
            { device: 'RPC0', kind: 'rpc', node: '192.0.2.10:50052', count: 4, from: 39, to: 42 }
        ]
    }
};

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); throw e; }
}

check('layout chip is English and keeps data', function () {
    const flags = M.buildLayoutFlags(model, layout);
    const lay = flags.filter(function (f) { return f.label === 'layout'; })[0];
    assert.ok(lay, 'no layout chip: ' + JSON.stringify(flags));
    assert.ok(lay.value.indexOf('donor 192.0.2.10:50052') >= 0, lay.value);
    assert.ok(lay.value.indexOf('CUDA0 33–38 (6)') >= 0, lay.value);
    assert.ok(lay.title.indexOf('Layer layout is enabled') >= 0, lay.title);
});

check('channel chip is English and keeps source', function () {
    const flags = M.buildLayoutFlags(model, layout);
    const link = flags.filter(function (f) { return f.label === 'link'; })[0];
    assert.ok(link, 'no link chip: ' + JSON.stringify(flags));
    assert.strictEqual(link.value, '889 Mbit/s (111.1 MB/s)');
    assert.ok(link.title.indexOf('Link bandwidth to the layout node') >= 0, link.title);
    assert.ok(link.title.indexOf('measure-network.ps1') >= 0, link.title);
});

console.log('\nPASS=' + passed);
