// apply-scope-wording-r826.test.js — R826 (2026-12-02).
//
// ЖИВАЯ ЖАЛОБА (дословно): «перезагрузка на одном бэкенде параметров модели
// помечается как перезагрузка этой модели на всех бэкендах — это опечатка в окне
// или реально модель перезагружается на всех бэкендах?»
//
// ФАКТ. Применение профиля из карточки бэкенда (и из «Параметров запуска модели»
// на странице GGUF) идёт с `?backend=<id>` и перезагружает ТОЛЬКО выбранный
// бэкенд: и sync-, и async-путь отбирают состав одним `matchesBackendFilter`
// (R228; отдельный тест — internal/api/apply_scope_r228_test.go, а R398
// запрещает брать состав двумя вызовами GetAllBackends). А окно прогресса
// называло шаг множественным числом — «Reload модели на бэкендах…». Оператор
// читал это как «трогает все», и читал правильно: текст врал.
//
// Проверяется:
//   1. со скоупом текст называет бэкенд и единственное число;
//   2. без скоупа поведение прежнее (применение ко всем, где модель загружена);
//   3. статически: окно берёт текст из функции скоупа, а не из литерала — иначе
//      регресс вернётся при следующей правке разметки.
//
// Запуск: node webui/tests/apply-scope-wording-r826.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const WEBUI = path.join(__dirname, '..');
const MODULE_PATH = path.join(WEBUI, 'js', 'modules', 'cppworker-params.js');
const MODULE_SRC = fs.readFileSync(MODULE_PATH, 'utf8');

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}

// --- окружение модуля --------------------------------------------------------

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
assert.ok(RU, 'window.I18N_RU должен быть загружен из ru.js');
assert.ok(EN, 'window.I18N_EN должен быть загружен из en.js');

global.I18N = {
    getLang: function () { return 'ru'; },
    t: function (key, vars) {
        const dict = RU;
        let text = Object.prototype.hasOwnProperty.call(dict, key) ? dict[key] : key;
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

// --- DOM-заглушки (нужны модулю при загрузке) --------------------------------

const elements = {};
function makeElement(id) {
    const el = {
        id: id, style: {}, _html: '', textContent: '', value: '', checked: false,
        disabled: false, _listeners: {},
        addEventListener: function (type, fn) { (this._listeners[type] = this._listeners[type] || []).push(fn); },
        removeEventListener: function () {},
        getAttribute: function () { return null; },
        setAttribute: function () {},
        querySelector: function () { return null; },
        querySelectorAll: function () { return []; },
        closest: function () { return null; },
        appendChild: function () {},
        removeChild: function () {},
        remove: function () {},
        focus: function () {},
        classList: { add: function () {}, remove: function () {}, contains: function () { return false; }, toggle: function () {} }
    };
    Object.defineProperty(el, 'innerHTML', {
        get: function () { return this._html; },
        set: function (v) { this._html = String(v); }
    });
    return el;
}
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

require(MODULE_PATH);
const P = window.CppWorkerParams;
assert.ok(P, 'window.CppWorkerParams должен быть определён');

// --- проверки ---------------------------------------------------------------

check('R826: модуль отдаёт функции скоупа текста', function () {
    assert.strictEqual(typeof P.scopeReloadText, 'function', 'нет scopeReloadText — текст окна снова будет литералом');
    assert.strictEqual(typeof P.scopeAppliedText, 'function', 'нет scopeAppliedText — итог применения не назовёт скоуп');
});

check('R826: применение на одном бэкенде названо единственным числом', function () {
    const one = P.scopeReloadText('cppworker-gpu-bundled-agent');
    assert.ok(/cppworker-gpu-bundled-agent/.test(one), 'текст не называет бэкенд: ' + one);
    assert.ok(!/на бэкендах/.test(one), 'текст всё ещё говорит «на бэкендах» (множественное число): ' + one);
    assert.ok(/на бэкенде\s/.test(one), 'нет единственного числа «на бэкенде»: ' + one);
});

check('R826: без скоупа поведение прежнее (применяем ко всем, где загружена)', function () {
    const all = P.scopeReloadText('');
    assert.ok(/на бэкендах/.test(all), 'потерян текст применения «на бэкендах»: ' + all);
});

check('R826: итоговый тост тоже называет скоуп', function () {
    const ok = P.scopeAppliedText('gpu-1', false);
    assert.ok(/gpu-1/.test(ok), 'успех не назвал бэкенд: ' + ok);
    const bad = P.scopeAppliedText('gpu-1', true);
    assert.ok(/gpu-1/.test(bad), 'ошибка не назвала бэкенд: ' + bad);
    assert.ok(/не удалась/.test(bad), 'ошибка не названа ошибкой: ' + bad);
    const all = P.scopeAppliedText('', false);
    assert.ok(!/бэкенде\s/.test(all), 'без скоупа текст стал единственным числом: ' + all);
});

check('R826: разметка окна берёт текст из функции скоупа, а не из литерала', function () {
    assert.ok(/scopeReloadText\(backendID\)/.test(MODULE_SRC),
        'шаг «reload» в окне прогресса не использует scopeReloadText — текст снова разойдётся с фактом');
    // Литерал допустим ровно один раз — как fallback внутри самой
    // scopeReloadText; второй означал бы, что разметка снова рисует своё.
    const literal = MODULE_SRC.split("'Reload модели на бэкендах").length - 1;
    assert.strictEqual(literal, 1,
        'литерал «Reload модели на бэкендах…» встречается ' + literal + ' раз(а) — текст разметки снова отдельный');
});

check('R826: ключи есть в обоих языковых пакетах', function () {
    ['settings.profiles.step_reload_one', 'settings.profiles.applied_one', 'settings.profiles.applied_one_with_errors']
        .forEach(function (key) {
            assert.ok(Object.prototype.hasOwnProperty.call(RU, key), 'нет ключа в ru.js: ' + key);
            assert.ok(Object.prototype.hasOwnProperty.call(EN, key), 'нет ключа в en.js: ' + key);
        });
});

console.log('\nR826: ' + passed + ' проверок пройдено');
if (failures.length) {
    process.exit(1);
}
