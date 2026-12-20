// gguf-renderer-detail-i18n-r1002.test.js - R1002 (2026-12-20): карточка
// донора и подпись split-режима в GGUF-деталях переведены.
//
// Запуск: node webui/tests/gguf-renderer-detail-i18n-r1002.test.js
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
const detail = read('webui/js/modules/gguf-renderer-detail-render.js');
const settings = read('webui/js/modules/gguf-detail-settings.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(text) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(text))) set.add(m[1]);
    return set;
}

const KEYS = [
    'gguf.split_layer_label', 'gguf.donor_free_for_master', 'gguf.donor_used_of_total',
    'gguf.donor_holds_models', 'gguf.donor_layout_title'
];

check('gguf detail/settings: строки донора и LAYER идут через i18n', function () {
    for (const key of ['gguf.donor_free_for_master', 'gguf.donor_used_of_total',
        'gguf.donor_holds_models', 'gguf.donor_layout_title']) {
        assert.ok(detail.indexOf("'" + key + "'") >= 0, 'нет ключа: ' + key);
    }
    assert.ok(settings.indexOf("'gguf.split_layer_label'") >= 0, 'нет ключа split_layer_label');
});

check('i18n: ключи донора/split есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
