// gguf-detail-modern-r909.test.js — R909 follow-up: keyed pane payloads.
//
// Verifies the renderer side of the persistent detail shell without a browser:
//   - Downloads returns stable active/history/orphans section keys whose HTML
//     matches the legacy renderDownloadsPane output;
//   - About returns the two-column payload;
//   - an unmigrated pane returns null so the legacy path/form guard stays in
//     charge.
'use strict';

const assert = require('assert');

global.window = global;
global.GgufModule = {};
require('../js/modules/gguf-renderer-helpers.js');
const M = global.GgufModule;

const RU = {
    'gguf.tab_about': 'О бэкенде',
    'gguf.tab_models': 'Модели',
    'gguf.tab_loaded': 'Загруженные',
    'gguf.tab_downloads': 'Загрузки',
    'gguf.tab_hf': 'HuggingFace',
    'gguf.tab_settings': 'Настройки',
    'gguf.no_active_downloads': 'Нет активных загрузок',
    'gguf.active_downloads_for_backend': 'Активные загрузки',
    'gguf.download_history': 'История',
    'gguf.residual_downloads': 'Остатки',
    'gguf.orphans_hint': 'Остатки загрузок',
    'gguf.cleanup_all_orphans': 'Очистить',
    'gguf.delete_from_disk': 'Удалить',
    'gguf.gpu_info': 'GPU',
    'gguf.host_info': 'Хост',
    'gguf.worker_info': 'Воркер',
    'gguf.models_on_disk': 'Модели',
    'gguf.about_models_on_disk': 'на диске',
};
M._ = function (key, fallback) { return RU[key] || fallback || key; };
M.stripGGUF = function (name) { return String(name || '').replace(/\.gguf$/i, ''); };
M.showToast = function () {};
M.state = {
    detailPane: 'downloads',
    selectedBackendId: 'cppworker-gpu',
    registeredBackends: [],
    activeDownloads: [],
    downloadHistory: [],
    orphanDownloads: [],
    downloadProgress: {},
    localModels: [],
    loadedModels: [],
    gpuInfo: null,
    backendRuntime: null,
    workerInfo: null,
};
M.currentBackend = function () { return { id: 'cppworker-gpu', host: '192.0.2.10', url: 'http://192.0.2.10:18092' }; };
global.Utils = { escapeHtml: function (s) { return String(s == null ? '' : s); } };
global.I18N = { t: M._ };
global.GgufApi = { buildBackendWorkerUrl: function (b) { return (b && b.url) || ''; } };
require('../js/modules/gguf-detail-models.js');
require('../js/modules/gguf-detail-params.js');
require('../js/modules/gguf-detail-settings.js');
require('../js/modules/gguf-renderer-detail-render.js');

// Downloads: every section has a stable key and joins back into legacy HTML.
M.state.activeDownloads = [
    { modelId: 'Qwen/test', filename: 'one.gguf', totalBytes: 1000, downloaded: 400, status: 'downloading' },
];
M.state.downloadHistory = [
    { modelId: 'Qwen/old', filename: 'old.gguf', totalBytes: 2000, downloaded: 2000, status: 'completed' },
];
M.state.orphanDownloads = [
    { filename: 'leftover.gguf.download', size: 1234, modified: 1700000000 },
];
M.state.detailPane = 'downloads';
const downloads = M.renderDetailModernData();
assert.ok(downloads, 'Downloads modern payload missing');
assert.strictEqual(downloads.pane, 'downloads');
assert.deepStrictEqual(downloads.sections.map(function (s) { return s.key; }), ['active', 'history', 'orphans']);
assert.strictEqual(downloads.sections.map(function (s) { return s.html; }).join(''),
    M.renderDownloadsPane(), 'keyed downloads sections diverged from legacy render');
assert.ok(downloads.sections[0].html.indexOf('one.gguf') !== -1, 'active download missing');
assert.ok(downloads.sections[1].html.indexOf('old.gguf') !== -1, 'history missing');
assert.ok(downloads.sections[2].html.indexOf('leftover.gguf.download') !== -1, 'orphan missing');

// About: the same dispatch returns the two-column payload.
M.state.detailPane = 'about';
const about = M.renderDetailModernData();
assert.ok(about && about.pane === 'about' && about.about, 'About modern payload missing');
assert.ok(about.about.left.some(function (s) { return s.key === 'gpu'; }), 'About GPU section missing');
assert.ok(about.about.right.some(function (s) { return s.key === 'worker'; }), 'About worker section missing');

// HF: search form is data for the Preact input; results/files stay keyed blocks.
M.state.detailPane = 'hf';
M.state.hfSearchQuery = 'Qwen3';
M.state.hfSearching = false;
M.state.hfSearchResults = [];
M.state.hfLastError = null;
M.state.hfSearchSelected = null;
const hf = M.renderDetailModernData();
assert.ok(hf && hf.pane === 'hf' && hf.search, 'HF modern payload missing');
assert.strictEqual(hf.search.query, 'Qwen3');
assert.deepStrictEqual(hf.sections.map(function (s) { return s.key; }), ['results', 'files']);
assert.ok(hf.sections[0].html.indexOf('id="ggufHfSearchResults"') !== -1, 'HF results host missing');
assert.ok(hf.sections[1].html.indexOf('id="ggufHfModelFiles"') !== -1, 'HF files host missing');

// Re-export: the shell owns only the empty host; the optional module mounts in it.
M.state.detailPane = 'reexport';
const reexport = M.renderDetailModernData();
assert.ok(reexport && reexport.pane === 'reexport', 'Re-export modern payload missing');
assert.deepStrictEqual(reexport.sections.map(function (s) { return s.key; }), ['host']);
assert.ok(reexport.sections[0].html.indexOf('id="ggufReexportHost"') !== -1,
    'Re-export host id missing');

// Unmigrated panes must stay on the legacy path (and keep their form guard).
M.state.detailPane = 'models';
assert.strictEqual(M.renderDetailModernData(), null, 'models pane must not get a modern payload');

console.log('gguf detail modern payloads: OK');
