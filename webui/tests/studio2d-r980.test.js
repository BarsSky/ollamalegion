// studio2d-r980.test.js - R980 (2026-12-20): клиентская история T2I-генераций.
//
// Запуск: node webui/tests/studio2d-r980.test.js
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
const html = read('webui/index.html');
const page = read('webui/js/modules/studio2d-page.js');
const css = read('webui/css/studio2d.css');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('page: история генерации и переключение результатов', function () {
    assert.ok(html.indexOf('id="studio2dGenHistory"') >= 0, 'нет контейнера истории');
    assert.ok(html.indexOf('data-i18n="studio2d.gen.history"') >= 0, 'нет подписи истории');
    assert.ok(page.indexOf('renderGenHistory') >= 0, 'нет рендера истории');
    assert.ok(page.indexOf('showGenHistory') >= 0, 'нет переключения истории');
    assert.ok(page.indexOf('data-studio2d-history') >= 0, 'нет кнопок истории');
    assert.ok(css.indexOf('.studio2d-history-item') >= 0, 'нет стиля кнопки истории');
});

check('i18n: ключи истории есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of ['studio2d.gen.history', 'studio2d.gen.history_shown']) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
