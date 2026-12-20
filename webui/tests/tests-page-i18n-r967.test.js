// tests-page-i18n-r967.test.js - R967 (2026-12-20): остаточные строки
// tests-page.js переведены на tests.*; проверяем EN-подписи и ключи.
//
// Запуск: node webui/tests/tests-page-i18n-r967.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

let passed = 0;
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  ✓ ' + name);
    } catch (e) {
        console.error('  ✗ ' + name + ' — ' + (e && e.message));
        throw e;
    }
}

const ROOT = path.join(__dirname, '..', '..');
const read = function (p) { return fs.readFileSync(path.join(ROOT, p), 'utf8'); };
const page = read('webui/js/modules/tests-page.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

const KEYS = [
    'tests.card_model_meta', 'tests.ms_value', 'tests.generation_stats',
    'tests.tokens_ms', 'tests.fmt_hours', 'tests.fmt_minutes', 'tests.fmt_seconds'
];

check('tests-page.js: остаточные строки идут через t()', function () {
    for (const key of KEYS) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет t("' + key + '") в tests-page.js');
    }
});

check('i18n: новые ключи tests.* есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; }
};
global.localStorage = { getItem() { return null; }, setItem() {} };
require(path.join(__dirname, '..', 'js', 'i18n', 'en.js'));
const table = global.I18N_EN;
global.I18N = {
    t: function (key) {
        return Object.prototype.hasOwnProperty.call(table, key) ? table[key] : key;
    }
};
const T = require(path.join(__dirname, '..', 'js', 'modules', 'tests-page.js'));

check('EN: mbpsText и fmtDuration', function () {
    assert.strictEqual(T.mbpsText(48), '48 Mbps');
    assert.strictEqual(T.fmtDuration(65000), '1 min 5 s');
    assert.strictEqual(T.fmtDuration(3600000), '1 h 0 min');
    assert.strictEqual(T.fmtDuration(5000), '5 s');
    assert.strictEqual(T.fmtDuration(-1), '—');
});

console.log('\nPASS=' + passed);
