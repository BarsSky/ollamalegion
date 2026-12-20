// gguf-renderer-list-i18n-r1001.test.js - R1001 (2026-12-20): строки
// GGUF-списка бэкендов и инвентаря переведены через M._.
//
// Запуск: node webui/tests/gguf-renderer-list-i18n-r1001.test.js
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
const list = read('webui/js/modules/gguf-renderer-list.js');
const refresh = read('webui/js/modules/gguf-renderer-refresh.js');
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
    'gguf.backend_vram_title', 'gguf.backend_vram_line', 'gguf.donor_busy',
    'gguf.donor_free', 'gguf.inventory_found', 'gguf.inventory_removed',
    'gguf.inventory_added', 'gguf.inventory_dir_error', 'gguf.inventory_check_failed'
];

check('gguf-renderer-list/refresh: строки идут через M._', function () {
    for (const key of ['gguf.backend_vram_title', 'gguf.backend_vram_line',
        'gguf.donor_busy', 'gguf.donor_free', 'backends.donor_badge',
        'backends.donor_badge_no_master']) {
        assert.ok(list.indexOf("'" + key + "'") >= 0, 'нет ключа в list: ' + key);
    }
    for (const key of ['gguf.inventory_found', 'gguf.inventory_removed',
        'gguf.inventory_added', 'gguf.inventory_dir_error', 'gguf.inventory_check_failed']) {
        assert.ok(refresh.indexOf("'" + key + "'") >= 0, 'нет ключа в refresh: ' + key);
    }
    assert.ok(list.indexOf("title=\"' + Utils.escapeHtml(M._('gguf.backend_vram_title'") >= 0,
        'title не идёт через M._');
    assert.ok(refresh.indexOf("'На диске найдено файлов: '") === -1, 'осталась сырая строка инвентаря');
});

check('i18n: ключи GGUF-списка/инвентаря есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
