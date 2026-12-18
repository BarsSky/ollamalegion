// monitor-filter-state-r909.test.js — R909 follow-up: сортировка и фильтр
// таблицы бэкендов Monitor сохраняются в UIState; фильтр реально подключён.
//
// ЗАЧЕМ. monitor.html содержит #backendFilter, но setupFilter() никто не звал —
// поле было декоративным. Сортировка/фильтр также жили только в памяти модуля.
// Проверяем: (1) модуль читает сохранённые значения при загрузке; (2) sort()
// пишет смену сортировки; (3) setupFilter восстанавливает поле и сохраняет ввод;
// (4) index подключает ui-state.js до monitor-backends.js, init.js зовёт setupFilter.
//
// Запуск: node webui/js/modules/monitor-filter-state-r909.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const NodeModule = require('module');

global.window = global;
global.MonitorApp = {
    esc: function (s) { return String(s == null ? '' : s); },
    T: function (k) { return k; }
};
const input = {
    value: '',
    _listeners: {},
    addEventListener: function (type, fn) { (this._listeners[type] = this._listeners[type] || []).push(fn); },
    dispatch: function (type, ev) { (this._listeners[type] || []).forEach(function (fn) { fn(ev || {}); }); }
};
global.document = {
    readyState: 'complete',
    getElementById: function (id) { return id === 'backendFilter' ? input : null; },
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; },
    addEventListener: function () {},
    documentElement: { setAttribute: function () {} }
};
global.I18N = { t: function (k) { return k; } };

const store = {
    'monitor.backendsSort': { column: 'gpu', asc: false },
    'monitor.backendsFilter': 'Qwen'
};
global.UIState = {
    getJSON: function (key, def) { return Object.prototype.hasOwnProperty.call(store, key) ? store[key] : def; },
    setJSON: function (key, value) { store[key] = JSON.parse(JSON.stringify(value)); },
    getString: function (key, def) { return Object.prototype.hasOwnProperty.call(store, key) ? String(store[key]) : def; },
    setString: function (key, value) { store[key] = String(value); },
    remove: function (key) { delete store[key]; }
};

const SRC = path.join(__dirname, 'monitor-backends.js');
const m = new NodeModule(SRC, module);
m._compile(fs.readFileSync(SRC, 'utf8') + '\nmodule.exports = MonitorBackends;', SRC);
const MB = m.exports;

assert.strictEqual(MB.getCurrentSort().column, 'gpu', 'сохранённая сортировка не прочитана');
assert.strictEqual(MB.getCurrentSort().asc, false);
assert.strictEqual(MB.getCurrentFilter(), 'Qwen', 'сохранённый фильтр не прочитан');

MB.sort([{ id: 'a', gpu: { usagePercent: 1 } }, { id: 'b', gpu: { usagePercent: 5 } }], 'gpu', false);
assert.strictEqual(store['monitor.backendsSort'].column, 'gpu', 'сортировка не записана');
assert.strictEqual(store['monitor.backendsSort'].asc, false);

MB.setupFilter('backendFilter');
assert.strictEqual(input.value, 'Qwen', 'поле фильтра не восстановлено из UIState');
input.dispatch('input', { target: { value: 'Gemma' } });
assert.strictEqual(store['monitor.backendsFilter'], 'Gemma', 'ввод фильтра не сохранён');
assert.strictEqual(MB.getCurrentFilter(), 'Gemma', 'фильтр потерял регистр/значение');

const filtered = MB.filter([
    { id: 'qwen-1', status: 'healthy', models: [] },
    { id: 'gemma-1', status: 'healthy', models: [] }
], 'Qwen');
assert.strictEqual(filtered.length, 1, 'фильтр не применился');
assert.strictEqual(filtered[0].id, 'qwen-1');

const html = fs.readFileSync(path.join(__dirname, '..', '..', 'monitor.html'), 'utf8');
const uiStateAt = html.indexOf('js/modules/ui-state.js');
const backendsAt = html.indexOf('js/modules/monitor-backends.js');
assert.ok(uiStateAt > 0 && backendsAt > uiStateAt, 'monitor.html обязан грузить ui-state.js до monitor-backends.js');
const initJs = fs.readFileSync(path.join(__dirname, '..', 'monitor', 'init.js'), 'utf8');
assert.ok(initJs.indexOf("MonitorBackends.setupFilter('backendFilter')") > 0,
    'init.js не подключает фильтр #backendFilter');

console.log('monitor filter/sort R909: OK');
