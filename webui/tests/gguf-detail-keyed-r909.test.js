// gguf-detail-keyed-r909.test.js — R909 follow-up: persistent keyed GGUF panes.
//
// Checks the legacy ↔ ModernUI detail-shell handoff without a browser:
//   - About and Downloads update the persistent ModernUI.ggufDetail shell and
//     do not rebuild the panel HTML;
//   - switching to an unmigrated pane unmounts the shell before the legacy
//     renderer writes its own markup;
//   - loading/error states fall back to the legacy panel.
'use strict';

const assert = require('assert');

const elements = {};
function makeEl(id) {
    return { id: id, innerHTML: '', dataset: {}, style: {} };
}
global.window = global;
global.document = {
    getElementById: function (id) {
        if (!elements[id]) elements[id] = makeEl(id);
        return elements[id];
    },
    querySelectorAll: function () { return []; },
};
global.console = console;

const M = global.GgufModule = {};
const calls = { mount: 0, unmount: 0, legacyPanel: 0, legacyPane: 0 };
let mounted = null;

const aboutData = {
    pane: 'about',
    headerHtml: '<div class="gguf-detail-header">H</div>',
    tabsHtml: '<div class="gguf-detail-tabs">T</div>',
    about: {
        left: [{ key: 'gpu', html: '<div class="gguf-about-section">GPU</div>' }],
        right: [{ key: 'worker', html: '<div class="gguf-about-section">WORKER</div>' }],
        accessHtml: '<div class="client-access">ACCESS</div>',
    },
};
const downloadsData = {
    pane: 'downloads',
    headerHtml: '<div class="gguf-detail-header">H</div>',
    tabsHtml: '<div class="gguf-detail-tabs">T</div>',
    sections: [
        { key: 'active', html: '<div class="gguf-downloads-section">ACTIVE</div>' },
        { key: 'orphans', html: '<div class="gguf-downloads-section">ORPHANS</div>' },
    ],
};
const modelsData = {
    pane: 'models',
    backendId: 'cppworker-gpu',
    headerHtml: '<div class="gguf-detail-header">H</div>',
    tabsHtml: '<div class="gguf-detail-tabs">T</div>',
    noteHtml: '',
    emptyHtml: '',
    cards: [{ key: 'm.gguf|/models/m.gguf', name: 'm.gguf', infoHtml: 'INFO', actionsHtml: 'ACT', summaryHtml: 'SUM', editorHtml: 'EDITOR' }],
};
const loadedData = {
    pane: 'loaded',
    backendId: 'cppworker-gpu',
    headerHtml: '<div class="gguf-detail-header">H</div>',
    tabsHtml: '<div class="gguf-detail-tabs">T</div>',
    unloadingHtml: '',
    loadingHtml: '',
    emptyHtml: '',
    cards: [{ key: 'm|h', name: 'm', bodyHtml: 'BODY', summaryHtml: 'SUM', editorHtml: 'EDITOR' }],
};
const settingsData = {
    pane: 'settings',
    backendId: 'cppworker-gpu',
    headerHtml: '<div class="gguf-detail-header">H</div>',
    tabsHtml: '<div class="gguf-detail-tabs">T</div>',
    settingsHtml: '<div class="gguf-settings-form">SETTINGS</div>',
};

M.state = { detailPane: 'about', detailLoading: false, detailError: null };
M.renderDetailPanel = function () {
    calls.legacyPanel++;
    return '<div class="legacy-panel"></div>';
};
M.renderDetailPane = function () {
    calls.legacyPane++;
    return '<div class="legacy-pane"></div>';
};
M.renderDetailModernData = function () {
    if (M.state.detailPane === 'about') return aboutData;
    if (M.state.detailPane === 'downloads') return downloadsData;
    if (M.state.detailPane === 'models') return modelsData;
    if (M.state.detailPane === 'loaded') return loadedData;
    if (M.state.detailPane === 'settings') return settingsData;
    return null;
};

global.ModernUI = {
    ggufDetail: {
        mount: function (panel, data) {
            calls.mount++;
            mounted = { panel: panel, data: data };
        },
        unmount: function (panel) {
            calls.unmount++;
            if (mounted && mounted.panel === panel) mounted = null;
        },
    },
};

require('../js/modules/gguf-renderer-refresh.js');
const panel = document.getElementById('ggufDetailPanel');

// About: the persistent shell is mounted, legacy renderers are not called.
M.refreshDetailPanel();
assert.strictEqual(calls.mount, 1, 'About shell not mounted');
assert.strictEqual(calls.legacyPanel, 0, 'legacy panel rebuilt while About shell was active');
assert.ok(mounted && mounted.data.pane === 'about', 'About data did not reach the shell');
assert.strictEqual(panel.innerHTML, '', 'legacy renderer wrote into the shell panel');

// Auto refresh of the active pane updates the same shell.
M.refreshDetailPane();
assert.strictEqual(calls.mount, 2, 'refreshDetailPane bypassed the detail shell');
assert.strictEqual(calls.legacyPane, 0, 'legacy pane rebuilt while detail shell was active');

// Downloads got its own keyed payload through the same persistent shell.
M.state.detailPane = 'downloads';
M.refreshDetailPanel();
assert.strictEqual(calls.mount, 3, 'Downloads pane did not mount through the detail shell');
assert.ok(mounted && mounted.data.pane === 'downloads', 'Downloads data did not reach the shell');
assert.strictEqual(mounted.data.sections.length, 2, 'Downloads keyed sections missing');
assert.strictEqual(calls.legacyPanel, 0, 'Downloads pane rebuilt by legacy renderer');

// Models use the same shell with keyed cards and stable editor payloads.
M.state.detailPane = 'models';
M.refreshDetailPanel();
assert.strictEqual(calls.mount, 4, 'Models pane did not mount through the detail shell');
assert.ok(mounted && mounted.data.pane === 'models', 'Models data did not reach the shell');
assert.strictEqual(mounted.data.cards.length, 1, 'Models keyed cards missing');
assert.strictEqual(calls.legacyPanel, 0, 'Models pane rebuilt by legacy renderer');

// Loaded models use the same shell with stable editor payloads.
M.state.detailPane = 'loaded';
M.refreshDetailPanel();
assert.strictEqual(calls.mount, 5, 'Loaded pane did not mount through the detail shell');
assert.ok(mounted && mounted.data.pane === 'loaded', 'Loaded data did not reach the shell');
assert.strictEqual(mounted.data.cards.length, 1, 'Loaded keyed cards missing');
assert.strictEqual(calls.legacyPanel, 0, 'Loaded pane rebuilt by legacy renderer');

// Settings uses the keyed shell too; its post-mount loader is separate.
M.state.detailPane = 'settings';
M.refreshDetailPanel();
assert.strictEqual(calls.mount, 6, 'Settings pane did not mount through the detail shell');
assert.ok(mounted && mounted.data.pane === 'settings', 'Settings data did not reach the shell');
assert.ok(mounted.data.settingsHtml.indexOf('gguf-settings-form') !== -1, 'Settings HTML missing');
assert.strictEqual(calls.legacyPanel, 0, 'Settings pane rebuilt by legacy renderer');

// Fallback (no modern payload, e.g. unknown pane/loading) unmounts before legacy.
M.state.detailPane = 'legacy_test';
M.refreshDetailPanel();
assert.strictEqual(calls.unmount, 1, 'detail shell was not unmounted before legacy rebuild');
assert.strictEqual(calls.legacyPanel, 1, 'legacy panel was not rendered after leaving keyed panes');
assert.strictEqual(mounted, null, 'detail shell still mounted after switching panes');
assert.ok(panel.innerHTML.indexOf('legacy-panel') !== -1, 'legacy markup missing');

// Coming back to About remounts the persistent shell.
M.state.detailPane = 'about';
M.refreshDetailPanel();
assert.strictEqual(calls.mount, 7, 'About shell not remounted on return');
assert.ok(mounted && mounted.data.pane === 'about', 'About shell missing after return');

// Loading/error states are legacy states: the shell must step aside.
M.state.detailLoading = true;
M.refreshDetailPanel();
assert.strictEqual(calls.unmount, 2, 'detail shell not unmounted for loading state');
assert.strictEqual(calls.legacyPanel, 2, 'loading state not rendered by legacy path');
M.state.detailLoading = false;

// Settings post-mount loader runs once per fresh #ggufBackendOptionsContainer.
// R1102: profiles are a separate tab, so Settings no longer mounts them.
let settingsOptionsLoads = 0;
let profilesLoads = 0;
M.loadAndRenderBackendOptions = function () { settingsOptionsLoads++; return Promise.resolve(); };
M.mountProfilesPane = function () { profilesLoads++; };
M.state.detailPane = 'settings';
const settingsHost = document.getElementById('ggufBackendOptionsContainer');
M.afterModernSettingsMountR910();
assert.strictEqual(settingsOptionsLoads, 1, 'settings backend-options loader not started');
assert.strictEqual(profilesLoads, 0, 'settings pane must not mount model profiles after R1102');
M.afterModernSettingsMountR910();
assert.strictEqual(settingsOptionsLoads, 1, 'settings options loader duplicated on same DOM');
assert.strictEqual(profilesLoads, 0, 'settings pane duplicated profiles mount');
delete settingsHost.dataset.ggufSettingsHooked;
M.afterModernSettingsMountR910();
assert.strictEqual(settingsOptionsLoads, 2, 'settings options loader did not run for a fresh DOM');
assert.strictEqual(profilesLoads, 0, 'settings pane mounted profiles from a fresh DOM');

console.log('gguf detail keyed shell: OK');
