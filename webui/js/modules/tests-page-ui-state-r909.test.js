// tests-page-ui-state-r909.test.js — R909 follow-up: выбранный бэкенд и фильтры
// истории «Тестов» восстанавливаются из UIState и сохраняют изменения.
//
// Run: node webui/js/modules/tests-page-ui-state-r909.test.js
'use strict';

const assert = require('assert');

function makeEl(id) {
    const listeners = {};
    return {
        id: id,
        checked: false,
        value: '',
        textContent: '',
        innerHTML: '',
        style: {},
        className: '',
        addEventListener: function (type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
        dispatch: function (type, ev) { (listeners[type] || []).forEach(function (fn) { fn(ev || {}); }); },
        querySelector: function () { return null; },
        querySelectorAll: function () { return []; },
        classList: { contains: function () { return false; }, add: function () {}, remove: function () {}, toggle: function () {} }
    };
}

const elements = {};
global.window = global;
global.document = {
    readyState: 'complete',
    getElementById: function (id) { return elements[id] || null; },
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; },
    addEventListener: function () {}
};
global.localStorage = { getItem: function () { return null; }, setItem: function () {}, removeItem: function () {} };

const store = {
    'tests.selectedBackend': 'gpu-2',
    'tests.historyProblems': '1',
    'tests.historySession': '0'
};
global.UIState = {
    getString: function (key, fallback) { return Object.prototype.hasOwnProperty.call(store, key) ? String(store[key]) : fallback; },
    setString: function (key, value) { store[key] = String(value); }
};

const Page = require('./tests-page.js');
assert.ok(Page, 'tests-page.js обязан экспортировать TestsPage');
assert.strictEqual(Page.state.selectedBackendId, 'gpu-2', 'сохранённый backend не прочитан при инициализации');

elements.testsHistoryProblems = makeEl('testsHistoryProblems');
elements.testsHistorySession = makeEl('testsHistorySession');
Page.mount();
assert.strictEqual(elements.testsHistoryProblems.checked, true, 'фильтр problems не восстановлен');
assert.strictEqual(elements.testsHistorySession.checked, false, 'фильтр session не восстановлен');

elements.testsHistoryProblems.checked = false;
elements.testsHistoryProblems.dispatch('change');
assert.strictEqual(store['tests.historyProblems'], '0', 'изменение фильтра problems не сохранено');
elements.testsHistorySession.checked = true;
elements.testsHistorySession.dispatch('change');
assert.strictEqual(store['tests.historySession'], '1', 'изменение фильтра session не сохранено');

const src = require('fs').readFileSync(require('path').join(__dirname, 'tests-page.js'), 'utf8');
assert.ok(src.indexOf("'tests.selectedBackend'") > 0, 'нет ключа выбранного backend');
assert.ok(src.indexOf('saveTestsSelectedBackend()') > 0, 'выбор backend не сохраняется');

console.log('tests-page UIState: OK');
