// demo-mode-i18n-r989.test.js - R989 (2026-12-20): демо-подписи бэкендов и
// read-only сообщение переведены.
//
// Запуск: node webui/tests/demo-mode-i18n-r989.test.js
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
const page = read('webui/js/modules/demo-mode.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('demo-mode.js: подписи идут через tr()', function () {
    for (const key of ['demo.backend.master', 'demo.backend.donor', 'demo.readonly']) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет tr("' + key + '") в demo-mode.js');
    }
});

check('i18n: ключи демо есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of ['demo.backend.master', 'demo.backend.donor', 'demo.readonly']) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
