// renderers-cluster-i18n-r1005.test.js - R1005 (2026-12-20): единица времени
// прогноза в кластере идёт через i18n.
//
// Запуск: node webui/tests/renderers-cluster-i18n-r1005.test.js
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
const src = read('webui/js/modules/renderers-cluster.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

check('renderers-cluster: прогноз использует renderers.seconds', function () {
    assert.ok(src.indexOf("_t('renderers.seconds')") >= 0, 'нет _t(renderers.seconds)');
    assert.ok(src.indexOf('${Math.round(secondsToCrit)}с') === -1, 'осталась сырая «с»');
});

check('i18n: renderers.seconds есть в ru.js и en.js', function () {
    assert.ok(/"renderers\.seconds"\s*:/.test(ru), 'нет ru renderers.seconds');
    assert.ok(/"renderers\.seconds"\s*:/.test(en), 'нет en renderers.seconds');
});

console.log('\nPASS=' + passed);
