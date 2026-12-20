// studio2d-r965.test.js - R965 (2026-12-20): сгенерированное изображение можно
// использовать как PNG-лист (связка T2I → сборка OpenBone).
//
// Запуск: node webui/tests/studio2d-r965.test.js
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

check('page: кнопка «как лист» и связка с applyProject', function () {
    assert.ok(page.indexOf('data-studio2d-use-gen') >= 0, 'нет кнопки use-sheet');
    assert.ok(page.indexOf('useGeneratedImageAsSheet') >= 0, 'нет функции useGeneratedImageAsSheet');
    assert.ok(page.indexOf("fileName: 'generated.png'") >= 0, 'лист из генерации не помечается');
    assert.ok(page.indexOf('applyProject(project)') >= 0, 'лист из генерации не пересобирается');
    assert.ok(css.indexOf('.studio2d-gen-item') >= 0, 'нет стиля плитки результата');
});

check('i18n: ключи use_as_sheet есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of [
        'studio2d.gen.use_as_sheet', 'studio2d.gen.use_as_sheet_done',
        'studio2d.gen.use_as_sheet_error'
    ]) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
