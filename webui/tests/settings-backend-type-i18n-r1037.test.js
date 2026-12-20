// settings-backend-type-i18n-r1037.test.js - R1037 (2026-12-20): raw engine-type
// target labels in settings-ui.js moved to i18n keys.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.join(__dirname, '..', '..');
const read = function (p) { return fs.readFileSync(path.join(ROOT, p), 'utf8'); };
const page = read('webui/js/modules/settings-ui.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');
const keys = ['wizard.backend_type_target_auto', 'wizard.backend_type_target_llama',
    'wizard.backend_type_target_ollama'];

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); throw e; }
}

check('settings-ui uses translated target labels', function () {
    for (const key of keys) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'settings-ui не использует ' + key);
    }
});

check('target label keys exist in ru/en', function () {
    for (const key of keys) {
        assert.ok(ru.indexOf('"' + key + '":') >= 0, 'нет ru ключа ' + key);
        assert.ok(en.indexOf('"' + key + '":') >= 0, 'нет en ключа ' + key);
    }
});

console.log('\nPASS=' + passed);
