// autotune-settings-i18n-r977.test.js - R977 (2026-12-20): видимые строки
// настроек AutoTune переведены (autotune_settings.js).
//
// Запуск: node webui/tests/autotune-settings-i18n-r977.test.js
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
const page = read('webui/js/modules/autotune_settings.js');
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
    'autotune.settings.load_failed', 'autotune.settings.saved',
    'autotune.settings.save_failed', 'autotune.settings.inherit',
    'autotune.settings.explicit', 'autotune.settings.on', 'autotune.settings.off',
    'autotune.settings.inherit_option', 'autotune.settings.no_models'
];

check('autotune_settings.js: статусы и подписи идут через t()', function () {
    for (const key of KEYS) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет t("' + key + '") в autotune_settings.js');
    }
});

check('i18n: ключи настроек AutoTune есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
