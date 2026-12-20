// studio2d-r985.test.js - R985 (2026-12-20): подсказка списка image-моделей
// в T2I-форме 2D-студии.
//
// Запуск: node webui/tests/studio2d-r985.test.js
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

check('index.html: datalist и кнопка списка моделей', function () {
    assert.ok(html.indexOf('list="studio2dGenModelList"') >= 0, 'поле модели не связано с datalist');
    assert.ok(html.indexOf('id="studio2dGenModelList"') >= 0, 'нет datalist');
    assert.ok(html.indexOf('id="studio2dGenModelsBtn"') >= 0, 'нет кнопки обновления моделей');
    assert.ok(html.indexOf('data-i18n="studio2d.gen.models_refresh"') >= 0, 'кнопка не переводится');
    assert.ok(css.indexOf('.studio2d-models-btn') >= 0, 'нет стиля кнопки');
});

check('page: загрузка списка image-моделей через штатный API', function () {
    assert.ok(page.indexOf('loadGenModelOptions') >= 0, 'нет загрузчика моделей');
    assert.ok(page.indexOf('/api/v1/image/backends') >= 0, 'не используется список image-бэкендов');
    assert.ok(page.indexOf('/proxy/api/image/models') >= 0, 'не используется список моделей image-бэкенда');
    assert.ok(page.indexOf('normalizeModels') >= 0, 'нет нормализации моделей');
    assert.ok(page.indexOf('loadGenModelOptions();') >= 0, 'список не загружается при init');
});

check('i18n: ключ обновления моделей есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    assert.ok(ruKeys.has('studio2d.gen.models_refresh'), 'нет ru перевода');
    assert.ok(enKeys.has('studio2d.gen.models_refresh'), 'нет en перевода');
});

console.log('\nPASS=' + passed);
