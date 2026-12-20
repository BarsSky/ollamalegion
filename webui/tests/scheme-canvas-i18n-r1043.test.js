// scheme-canvas-i18n-r1043.test.js - R1043 (2026-12-20): close/error labels of
// the request-lifecycle scheme use i18n keys.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const ROOT = path.join(__dirname, '..', '..');
const read = function (p) { return fs.readFileSync(path.join(ROOT, p), 'utf8'); };
const page = read('webui/js/modules/scheme-canvas.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); throw e; }
}

check('scheme-canvas uses scheme.close/node_errors keys', function () {
    assert.ok(page.indexOf("'scheme.close'") >= 0);
    assert.ok(page.indexOf("'scheme.node_errors'") >= 0);
});

check('both keys exist in ru/en', function () {
    for (const key of ['scheme.close', 'scheme.node_errors']) {
        assert.ok(ru.indexOf('"' + key + '":') >= 0, 'нет ru ' + key);
        assert.ok(en.indexOf('"' + key + '":') >= 0, 'нет en ' + key);
    }
});

console.log('\nPASS=' + passed);
