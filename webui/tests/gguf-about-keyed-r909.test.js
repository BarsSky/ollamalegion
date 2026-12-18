// gguf-about-keyed-r909.test.js — R909 follow-up: keyed About detail pane.
//
// Checks the legacy ↔ ModernUI handoff without a browser:
//   - when About is active, refreshDetailPanel/refreshDetailPane update the
//     persistent ModernUI.ggufAbout shell and do not rebuild the panel HTML;
//   - switching to another tab unmounts the About shell before the legacy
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
const calls = { mount: 0, unmount: 0, legacyPanel: 0, legacyPane: 0, data: 0 };
let mounted = null;

M.state = { detailPane: 'about', detailLoading: false, detailError: null };
M.renderDetailPanel = function () {
    calls.legacyPanel++;
    return '<div class="legacy-panel"></div>';
};
M.renderDetailPane = function () {
    calls.legacyPane++;
    return '<div class="legacy-pane"></div>';
};
M.renderAboutModernData = function () {
    return {
        headerHtml: '<div class="gguf-detail-header">H</div>',
        tabsHtml: '<div class="gguf-detail-tabs">T</div>',
        left: [{ key: 'gpu', html: '<div class="gguf-about-section">GPU</div>' }],
        right: [{ key: 'worker', html: '<div class="gguf-about-section">WORKER</div>' }],
        accessHtml: '<div class="client-access">ACCESS</div>',
    };
};
M.currentBackend = function () { return { id: 'cppworker-gpu' }; };

global.ModernUI = {
    ggufAbout: {
        mount: function (panel, data) {
            calls.mount++;
            calls.data = data;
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
const pane = document.getElementById('ggufDetailContent');

// About: the persistent shell is mounted, legacy renderers are not called.
M.refreshDetailPanel();
assert.strictEqual(calls.mount, 1, 'About shell not mounted');
assert.strictEqual(calls.legacyPanel, 0, 'legacy panel rebuilt while About shell was active');
assert.ok(mounted && mounted.data.left[0].key === 'gpu', 'About data did not reach the shell');
assert.strictEqual(panel.innerHTML, '', 'legacy renderer wrote into the shell panel');

// An auto refresh updates the same shell instead of rebuilding #ggufDetailContent.
M.refreshDetailPane();
assert.strictEqual(calls.mount, 2, 'refreshDetailPane bypassed the About shell');
assert.strictEqual(calls.legacyPane, 0, 'legacy pane rebuilt while About shell was active');

// Switching away must unmount before the legacy renderer takes the panel back.
M.state.detailPane = 'models';
M.refreshDetailPanel();
assert.strictEqual(calls.unmount, 1, 'About shell was not unmounted before legacy rebuild');
assert.strictEqual(calls.legacyPanel, 1, 'legacy panel was not rendered after leaving About');
assert.strictEqual(mounted, null, 'About shell still mounted after switching tabs');
assert.ok(panel.innerHTML.indexOf('legacy-panel') !== -1, 'legacy markup missing');

// Coming back to About remounts the persistent shell.
M.state.detailPane = 'about';
M.refreshDetailPanel();
assert.strictEqual(calls.mount, 3, 'About shell not remounted on return');
assert.ok(mounted, 'About shell missing after return');

// Loading/error states are legacy states: the shell must step aside.
M.state.detailLoading = true;
M.refreshDetailPanel();
assert.strictEqual(calls.unmount, 2, 'About shell not unmounted for loading state');
assert.strictEqual(calls.legacyPanel, 2, 'loading state not rendered by legacy path');
M.state.detailLoading = false;

// local content elements still resolve through the legacy contract.
assert.ok(pane, 'ggufDetailContent test node missing');

console.log('gguf About keyed shell: OK');
