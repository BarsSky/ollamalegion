// R906.1: профиль модели несёт placementPolicy. Проверяем, что поле доезжает
// из API в wizard и обратно в тело сохранения, а форма предлагает все три режима.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const WEBUI = path.join(__dirname, '..');
const SRC = fs.readFileSync(path.join(WEBUI, 'js', 'modules', 'cppworker-params.js'), 'utf8');

global.window = global;
global.addEventListener = function () {};
global.removeEventListener = function () {};
global.confirm = function () { return false; };
const store = {};
global.localStorage = {
    getItem: function (k) { return Object.prototype.hasOwnProperty.call(store, k) ? store[k] : null; },
    setItem: function (k, v) { store[k] = String(v); },
    removeItem: function (k) { delete store[k]; }
};
global.MutationObserver = function () {
    this.observe = function () {};
    this.disconnect = function () {};
    this.takeRecords = function () { return []; };
};

require(path.join(WEBUI, 'js', 'i18n', 'ru.js'));
require(path.join(WEBUI, 'js', 'i18n', 'en.js'));
const RU = global.I18N_RU;
const EN = global.I18N_EN;
global.I18N = {
    getLang: function () { return 'ru'; },
    t: function (key, vars) {
        let text = Object.prototype.hasOwnProperty.call(RU, key) ? RU[key] : key;
        if (vars && typeof vars === 'object') {
            Object.keys(vars).forEach(function (k) {
                text = String(text).split('{' + k + '}').join(String(vars[k]));
            });
        }
        return text;
    }
};
global.Utils = {
    escapeHtml: function (s) { return String(s == null ? '' : s); },
    updateGpuLayersBadge: function () {}
};
global.showToast = function () {};

function makeElement(id) {
    return {
        id: id, style: {}, _html: '', textContent: '', value: '', checked: false,
        addEventListener: function () {}, removeEventListener: function () {},
        getAttribute: function () { return null; }, setAttribute: function () {},
        querySelector: function () { return null; }, querySelectorAll: function () { return []; },
        closest: function () { return null; }, appendChild: function () {},
        removeChild: function () {}, remove: function () {}, focus: function () {},
        classList: { add: function () {}, remove: function () {}, contains: function () { return false; }, toggle: function () {} }
    };
}
const elements = {};
function getEl(id) {
    if (!Object.prototype.hasOwnProperty.call(elements, id)) elements[id] = makeElement(id);
    return elements[id];
}
global.document = {
    getElementById: getEl,
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; },
    createElement: function (tag) { return makeElement('created-' + tag); },
    body: { appendChild: function () {}, removeChild: function () {} },
    addEventListener: function () {}
};
global.Api = {
    cppworkerModelProfiles: {
        list: function () { return Promise.resolve({ models: {} }); },
        get: function (name) { return Promise.resolve({ model: name, profile: {} }); },
        upsert: function (name, body) { return Promise.resolve({ profile: body }); },
        remove: function () { return Promise.resolve({}); },
        apply: function () { return Promise.resolve({ status: 'ok' }); }
    },
    cppworkerLoadDefaults: {
        get: function () { return Promise.resolve({ defaultModelProfile: {}, effective: {}, source: {}, cppworker: {} }); },
        save: function (body) { return Promise.resolve({ status: 'ok', profile: body }); },
        catalog: function () { return Promise.resolve({ files: [] }); }
    },
    cppworkerActiveQueries: { get: function () { return Promise.resolve({}); } },
    cppworkerApplyProgress: {
        streamProgress: function () { return { close: function () {} }; },
        pollStatus: function () { return Promise.resolve({}); }
    }
};

require(path.join(WEBUI, 'js', 'modules', 'cppworker-params.js'));
const P = window.CppWorkerParams;
assert.ok(P, 'CppWorkerParams must be exposed');

const state = P.profileToWizardState({ placementPolicy: 'require_full_vram' });
assert.strictEqual(state.placementPolicy, 'require_full_vram');
const body = P.wizardStateToProfileBody(state);
assert.strictEqual(body.placementPolicy, 'require_full_vram');

const defaultState = P.profileToWizardState({});
assert.strictEqual(defaultState.placementPolicy, 'auto');
assert.strictEqual(P.wizardStateToProfileBody(defaultState).placementPolicy, 'auto');

for (const key of [
    'settings.profiles.placement_policy',
    'settings.profiles.placement_auto',
    'settings.profiles.placement_require_full_vram',
    'settings.profiles.placement_allow_partial_offload',
    'settings.profiles.placement_policy_help'
]) {
    assert.ok(Object.prototype.hasOwnProperty.call(RU, key), 'missing RU key ' + key);
    assert.ok(Object.prototype.hasOwnProperty.call(EN, key), 'missing EN key ' + key);
}
assert.ok(/id="wizPlacementPolicy"/.test(SRC), 'wizard must render the placementPolicy selector');
assert.ok(/body\.placementPolicy = state\.placementPolicy/.test(SRC), 'save body must carry placementPolicy');
assert.ok(SRC.indexOf("require_full_vram") > 0, 'form must offer require_full_vram');

console.log('cppworker-placement-policy-r906: ok');
