// studio2d-r978.test.js - R978 (2026-12-20): скачивание сгенерированного PNG.
//
// Запуск: node webui/tests/studio2d-r978.test.js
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
const page = read('webui/js/modules/studio2d-page.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('page: кнопка скачивания PNG и обработчик', function () {
    assert.ok(page.indexOf('data-studio2d-download-gen') >= 0, 'нет кнопки скачивания');
    assert.ok(page.indexOf('downloadGeneratedImage') >= 0, 'нет функции скачивания');
    assert.ok(page.indexOf("studio2d-generated-") >= 0, 'нет имени файла');
    assert.ok(page.indexOf("link.download") >= 0, 'не выставляется download');
});

check('i18n: ключ download есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    assert.ok(ruKeys.has('studio2d.gen.download'), 'нет ru перевода');
    assert.ok(enKeys.has('studio2d.gen.download'), 'нет en перевода');
});

console.log('\nPASS=' + passed);
