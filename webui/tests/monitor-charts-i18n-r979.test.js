// monitor-charts-i18n-r979.test.js - R979 (2026-12-20): подписи графиков
// монитора переведены (monitor-charts.js).
//
// Запуск: node webui/tests/monitor-charts-i18n-r979.test.js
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
const page = read('webui/js/modules/monitor-charts.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

const KEYS = ['monitor.charts.rps', 'monitor.charts.latency', 'monitor.charts.gpu', 'monitor.charts.vram'];

check('monitor-charts.js: подписи графиков через t()', function () {
    for (const key of KEYS) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет labelKey ' + key);
    }
    assert.ok(page.indexOf('t(data.labelKey, data.label)') >= 0, 'drawSeries не переводит label');
});

check('i18n: ключи графиков есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
