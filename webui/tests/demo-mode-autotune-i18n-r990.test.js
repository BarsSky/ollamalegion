// demo-mode-autotune-i18n-r990.test.js - R990 (2026-12-20): демо-сообщения
// AutoTune/placement переведены.
//
// Запуск: node webui/tests/demo-mode-autotune-i18n-r990.test.js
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

const KEYS = [
    'demo.autotune.summary_none', 'demo.autotune.summary_optimal',
    'demo.autotune.summary_suboptimal', 'demo.autotune.reasoning',
    'demo.autotune.kv_message', 'demo.autotune.kv_suggestion',
    'demo.autotune.layers_message', 'demo.autotune.layers_suggestion',
    'demo.placement.reason_sharded', 'demo.placement.reason_single',
    'demo.autotune.history_recommendation', 'demo.autotune.history_reload',
    'demo.autotune.history_applied'
];

check('demo-mode.js: autoTune/placement-сообщения идут через tr()', function () {
    for (const key of KEYS) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет tr("' + key + '") в demo-mode.js');
    }
});

check('i18n: ключи demo.autotune/placement есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
