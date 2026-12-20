// gguf-renderer-actions-i18n-r1006.test.js - R1006 (2026-12-20): подтверждение
// force-выгрузки не содержит сырого русского fallback.
//
// Запуск: node webui/tests/gguf-renderer-actions-i18n-r1006.test.js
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
const src = read('webui/js/modules/gguf-renderer-actions.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

check('gguf-renderer-actions: force-выгрузка использует i18n', function () {
    assert.ok(src.indexOf("'gguf.confirm_unload_force'") >= 0, 'нет ключа gguf.confirm_unload_force');
    assert.ok(src.indexOf("'Модель занята активными запросами") === -1, 'осталась сырая строка');
});

check('i18n: gguf.confirm_unload_force есть в ru.js и en.js', function () {
    assert.ok(/"gguf\.confirm_unload_force"\s*:/.test(ru), 'нет ru ключа');
    assert.ok(/"gguf\.confirm_unload_force"\s*:/.test(en), 'нет en ключа');
});

console.log('\nPASS=' + passed);
