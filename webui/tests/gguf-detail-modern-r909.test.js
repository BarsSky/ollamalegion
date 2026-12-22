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
    'gguf.tab_profiles': 'Профили моделей',
    'gguf.tab_settings': 'Настройки бэкенда',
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

// Models: every disk model becomes a keyed card with a stable params host.
M.state.detailPane = 'models';
M.state.localModels = [{
    name: 'gemma-test.gguf', filename: 'gemma-test.gguf', path: '/models/gemma-test.gguf',
    size: 1234, quantization: 'Q4_K_M',
}];
M.state.loadedModels = [];
const modelsPayload = M.renderDetailModernData();
assert.ok(modelsPayload && modelsPayload.pane === 'models', 'models modern payload missing');
assert.strictEqual(modelsPayload.backendId, 'cppworker-gpu');
assert.strictEqual(modelsPayload.cards.length, 1);
const card = modelsPayload.cards[0];
assert.ok(card.key.indexOf('gemma-test.gguf') === 0, 'model card key missing');
assert.ok(card.infoHtml.indexOf('gemma-test.gguf') !== -1, 'model card info missing');
assert.ok(card.actionsHtml.indexOf('gguf-load-btn') !== -1, 'model load button missing');
assert.ok(card.summaryHtml.indexOf('gguf.mp_open_for_model') === -1, 'summary should carry translated text');
assert.ok(card.editorHtml.indexOf('gguf-mp-editor') !== -1, 'model params editor missing in card payload');
const legacyModelsHtml = M.renderModelsPane();
assert.ok(legacyModelsHtml.indexOf('gguf-local-card') !== -1, 'legacy card markup missing');
assert.strictEqual(legacyModelsHtml.indexOf('gguf-mp-editor') !== -1, true, 'legacy card lost params editor');

// Empty disk list: keyed shell still gets an explicit empty state + inventory note.
M.state.localModels = [];
M.state.diskInventory = { 'cppworker-gpu': { count: 0, dirError: 'no mount' } };
const emptyModels = M.renderDetailModernData();
assert.ok(emptyModels && emptyModels.pane === 'models', 'empty models payload missing');
assert.strictEqual(emptyModels.cards.length, 0);
assert.ok(emptyModels.emptyHtml.indexOf('gguf-empty-state') !== -1, 'empty state missing');
assert.ok(emptyModels.noteHtml.indexOf('gguf-inventory-note') !== -1, 'inventory note missing');
M.state.diskInventory = null;

// Loaded: keyed cards with a stable params host; empty state is explicit.
M.state.detailPane = 'loaded';
M.state.loadedModels = [];
M.state.loadingModels = {};
M.state.unloadingModels = {};
M.state.activeQueries = {};
M.state.runtimeModels = {};
const emptyLoaded = M.renderDetailModernData();
assert.ok(emptyLoaded && emptyLoaded.pane === 'loaded', 'empty loaded payload missing');
assert.strictEqual(emptyLoaded.cards.length, 0);
assert.ok(emptyLoaded.emptyHtml.indexOf('gguf-empty-state') !== -1, 'loaded empty state missing');
M.state.loadedModels = [{
    model: 'gemma-loaded', name: 'gemma-loaded', path: '/models/gemma-loaded.gguf',
    ctxSize: 8192, handle: 'gemma-loaded',
}];
const loadedPayload = M.renderDetailModernData();
assert.ok(loadedPayload && loadedPayload.pane === 'loaded', 'loaded modern payload missing');
assert.strictEqual(loadedPayload.cards.length, 1);
const loadedCard = loadedPayload.cards[0];
assert.ok(loadedCard.bodyHtml.indexOf('gemma-loaded') !== -1, 'loaded card body missing model');
assert.ok(loadedCard.bodyHtml.indexOf('gguf-unload-btn') !== -1, 'loaded card unload button missing');
assert.ok(loadedCard.editorHtml.indexOf('gguf-mp-editor') !== -1, 'loaded params editor missing');
const legacyLoadedHtml = M.renderLoadedPane();
assert.ok(legacyLoadedHtml.indexOf('gguf-loaded-model-item') !== -1, 'legacy loaded card missing');
assert.ok(legacyLoadedHtml.indexOf('gguf-mp-editor') !== -1, 'legacy loaded card lost params editor');

// Settings: the pane skeleton is a keyed HTML block; its form/profiles islands
// are initialized by the shell effect through afterModernSettingsMountR910().
M.state.detailPane = 'settings';
M.state._settingsFormHtmlByBackend = {};
const settingsPayload = M.renderDetailModernData();
assert.ok(settingsPayload && settingsPayload.pane === 'settings', 'settings modern payload missing');
assert.ok(settingsPayload.settingsHtml.indexOf('gguf-settings-form') !== -1,
    'settings pane skeleton missing');
assert.ok(settingsPayload.settingsHtml.indexOf('ggufBackendOptionsContainer') !== -1,
    'settings backend-options host missing');
assert.ok(settingsPayload.settingsHtml.indexOf('cppProfilesList') === -1,
    'settings must not contain model profiles after R1102');
assert.ok(settingsPayload.settingsHtml.indexOf('data-gguf-open-profiles') !== -1,
    'settings scope banner lost link to model profiles');

// Profiles: separate tab, persistent keyed section. The pane carries the
// profiles/defaults/catalog hosts and no backend-options form.
M.state.detailPane = 'profiles';
const profilesPayload = M.renderDetailModernData();
assert.ok(profilesPayload && profilesPayload.pane === 'profiles', 'profiles modern payload missing');
assert.deepStrictEqual(profilesPayload.sections.map(function (s) { return s.key; }), ['profiles']);
const profilesHtml = profilesPayload.sections[0].html;
assert.ok(profilesHtml.indexOf('cppProfilesList') !== -1, 'profiles host missing');
assert.ok(profilesHtml.indexOf('ggufBackendOptionsContainer') === -1,
    'profiles pane must not contain backend options');
assert.ok(profilesHtml.indexOf('data-gguf-open-backend-settings') !== -1,
    'profiles scope banner lost link to backend settings');
assert.strictEqual(profilesHtml, M.renderProfilesPane(),
    'keyed profiles section must stay stable across refresh');

console.log('gguf detail modern payloads: OK');
