// unimate-page-ui-state-r909.test.js — R909 follow-up: выбранные backend, model
// и asset страницы «Анимация» читаются из UIState и сохраняются.
//
// Run: node webui/js/modules/unimate-page-ui-state-r909.test.js
'use strict';

const assert = require('assert');
const path = require('path');

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; }
};
global.localStorage = { getItem() { return null; }, setItem() {} };
global.CustomEvent = function () {};
global.I18N = undefined;

const store = {
    'unimate.selectedBackend': 'gpu-2',
    'unimate.selectedModel': 'unimate-uniml3d/unimate_uniml3d_f60_v3',
    'unimate.selectedAsset': 'rig-1'
};
global.UIState = {
    getString: function (key, fallback) { return Object.prototype.hasOwnProperty.call(store, key) ? String(store[key]) : fallback; },
    setString: function (key, value) { store[key] = String(value); }
};

require(path.join(__dirname, 'unimate-page.js'));
const U = global.window.UnimatePage;
assert.ok(U && U._state, 'unimate-page.js обязан экспортировать состояние');

assert.strictEqual(U._state.selectedBackend, 'gpu-2', 'backend не прочитан из UIState');
assert.strictEqual(U._state.selectedModel, 'unimate-uniml3d/unimate_uniml3d_f60_v3', 'model не прочитан');
assert.strictEqual(U._state.selectedAsset, 'rig-1', 'asset не прочитан');

U._state.selectedBackend = 'gpu-3';
U._state.selectedModel = 'mock-unimate/mock-walk';
U._state.selectedAsset = 'rig-2';
U._saveUIState();
assert.strictEqual(store['unimate.selectedBackend'], 'gpu-3');
assert.strictEqual(store['unimate.selectedModel'], 'mock-unimate/mock-walk');
assert.strictEqual(store['unimate.selectedAsset'], 'rig-2');

console.log('unimate UIState: OK');
