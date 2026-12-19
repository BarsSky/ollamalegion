// settings-form-drafts-r909.test.js — R909 follow-up: стабильные поля
// «Настроек» сами владеют значением; legacy SafeForm/FormDirty/RefreshGuard
// удалены. Проверяем фокус, UIState-черновик, force и восстановление.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const store = {};
const listeners = {};
const els = {};
let active = null;

global.window = global;
global.UIState = {
    getJSON: function (key, fallback) { return Object.prototype.hasOwnProperty.call(store, key) ? store[key] : fallback; },
    setJSON: function (key, value) { store[key] = value; },
    remove: function (key) { delete store[key]; }
};
global.document = {
    get activeElement() { return active; },
    set activeElement(v) { active = v; },
    addEventListener: function (type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    getElementById: function (id) { return els[id] || null; },
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; },
    createElement: function () { return {}; }
};

const D = require(path.join(__dirname, '..', 'js', 'modules', 'settings-form-drafts.js'));
assert.ok(D && typeof D.writeValue === 'function', 'settings-form-drafts.js не экспортировал API');

function field(id, value, type) {
    const el = { id: id, value: value === undefined ? '' : String(value), type: type || 'text', checked: false };
    els[id] = el;
    return el;
}

const ctx = field('ctxSize', '2048', 'number');
assert.strictEqual(D.writeValue(ctx, '4096'), true, 'чистое поле не записалось');
assert.strictEqual(ctx.value, '4096');

active = ctx;
assert.strictEqual(D.writeValue(ctx, '8192'), false, 'поле в фокусе перетёрто');
assert.strictEqual(ctx.value, '4096');
active = null;

// input/change → UIState-черновик только для полей формы настроек.
ctx.value = '4096';
(listeners.input || []).forEach(function (fn) { fn({ target: ctx }); });
assert.strictEqual(store['settings.formDraft'].ctxSize, 4096 + '', 'черновик ctxSize не сохранён');
const other = field('modelsSearch', 'smoke');
(listeners.input || []).forEach(function (fn) { fn({ target: other }); });
assert.ok(!Object.prototype.hasOwnProperty.call(store['settings.formDraft'], 'modelsSearch'),
    'в черновик попало поле другой страницы');

assert.strictEqual(D.writeValue(ctx, '2048'), false, 'серверная запись перетёрла черновик');
assert.strictEqual(ctx.value, '4096');
assert.strictEqual(D.writeValue(ctx, '32768', { force: true }), true, 'force-запись отклонена');
assert.strictEqual(ctx.value, '32768');
D.noteEdit(ctx); // пресет/порт-детект фиксируют force-значение в черновике

const cb = field('flashAttn', '', 'checkbox');
cb.checked = true;
(listeners.change || []).forEach(function (fn) { fn({ target: cb }); });
assert.strictEqual(store['settings.formDraft'].flashAttn, true, 'checkbox-черновик не сохранён');

// Восстановление черновика после F5.
ctx.value = '1';
cb.checked = false;
const applied = D.restoreDraft();
assert.ok(applied >= 2, 'restoreDraft не восстановил поля');
assert.strictEqual(ctx.value, '32768');
assert.strictEqual(cb.checked, true);

D.clearDraft();
assert.strictEqual(store['settings.formDraft'], undefined, 'черновик не очищен');
assert.strictEqual(D.writeValue(ctx, '2048'), true, 'после clear серверная запись снова не проходит');
assert.strictEqual(ctx.value, '2048');

// Интеграция с настоящей фабрикой AppSettings: серверный конфиг не трогает
// поле с черновиком, но обновляет соседние поля.
global.Utils = {};
global.Api = undefined;
field('batchSize', '512');
field('gpuLayers', '-2');
ctx.value = '8192';
(listeners.input || []).forEach(function (fn) { fn({ target: ctx }); });
require(path.join(__dirname, '..', 'js', 'modules', 'app-settings.js'));
const appSettings = global.window.AppSettings({
    data: {},
    getCurrentPage: function () { return 'settings'; },
    refreshPage: function () {},
    showToast: function () {},
    updateConnectionStatus: function () {},
    updateBackendEngineBadge: function () {}
});
appSettings.applyServerConfig({ llamaCpp: { contextLength: 2048, batchSize: 4096, numGpuLayers: -2 } });
assert.strictEqual(ctx.value, '8192', 'applyServerConfig перетёр ctxSize с черновиком');
assert.strictEqual(els.batchSize.value, '4096', 'applyServerConfig не обновил чистое поле batchSize');
assert.strictEqual(els.gpuLayers.value, '-2', 'applyServerConfig не обновил чистое поле gpuLayers');

// Проводка: app-settings/settings-ui используют новый слой, а не legacy-заслоны.
const root = path.join(__dirname, '..');
const settings = fs.readFileSync(path.join(root, 'js', 'modules', 'app-settings.js'), 'utf8');
const ui = fs.readFileSync(path.join(root, 'js', 'modules', 'settings-ui.js'), 'utf8');
assert.ok(settings.indexOf('SettingsFormDraftsR909') > 0, 'app-settings не использует новый слой');
assert.ok(ui.indexOf('SettingsFormDraftsR909') > 0, 'settings-ui не использует новый слой');
const indexHtml = fs.readFileSync(path.join(root, 'index.html'), 'utf8');
assert.strictEqual(indexHtml.indexOf('safe-form.js'), -1, 'safe-form.js всё ещё подключён');
assert.strictEqual(indexHtml.indexOf('form-dirty.js'), -1, 'form-dirty.js всё ещё подключён');
assert.strictEqual(indexHtml.indexOf('refresh-guard.js'), -1, 'refresh-guard.js всё ещё подключён');
assert.ok(indexHtml.indexOf('settings-form-drafts.js') > 0, 'settings-form-drafts.js не подключён');
assert.ok(indexHtml.indexOf('settings-form-drafts.js') < indexHtml.indexOf('settings-ui.js'),
    'settings-form-drafts.js должен грузиться до settings-ui.js');
const appData = fs.readFileSync(path.join(root, 'js', 'modules', 'app-data.js'), 'utf8');
assert.strictEqual(appData.indexOf('window.RefreshGuard'), -1, 'app-data всё ещё читает RefreshGuard');
assert.strictEqual(appData.indexOf('window.FormDirty'), -1, 'app-data всё ещё читает FormDirty');

console.log('settings form drafts: OK');
