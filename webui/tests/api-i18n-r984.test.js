// api-i18n-r984.test.js - R984 (2026-12-20): сообщения API-слоя переведены.
//
// Запуск: node webui/tests/api-i18n-r984.test.js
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
const api = read('webui/js/modules/api.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('api.js: таймаут и ошибка reference идут через apiT()', function () {
    assert.ok(api.indexOf("apiT('api.timeout'") >= 0, 'таймаут не переведён');
    assert.ok(api.indexOf("apiT('api.reference_unknown_kind'") >= 0, 'ошибка вида reference не переведена');
    assert.ok(api.indexOf('function apiT') >= 0, 'нет apiT helper');
});

check('i18n: ключи api.* есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of ['api.timeout', 'api.reference_unknown_kind']) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
