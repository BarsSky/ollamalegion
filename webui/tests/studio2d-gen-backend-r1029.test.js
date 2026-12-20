// studio2d-gen-backend-r1029.test.js - R1029 (2026-12-20): выбор image-бэкенда
// в T2I-форме 2D-студии; явный выбор пинует запрос через прокси балансера.
//
// Запуск: node webui/tests/studio2d-gen-backend-r1029.test.js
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
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

check('index.html: выбор image-бэкенда в T2I', function () {
    assert.ok(html.indexOf('id="studio2dGenBackend"') >= 0, 'нет select image-бэкенда');
    assert.ok(html.indexOf('data-i18n="studio2d.gen.backend"') >= 0, 'нет подписи поля');
});

check('page: backend select загружается и пинует endpoint', function () {
    assert.ok(page.indexOf("byId('studio2dGenBackend')") >= 0, 'страница не читает select');
    assert.ok(page.indexOf('/proxy/v1/images/generations') >= 0, 'нет pin-пути через прокси');
    assert.ok(page.indexOf('function generationEndpoint') >= 0, 'нет выбора endpoint');
});

check('i18n: ключи бэкенда есть в ru.js и en.js', function () {
    assert.ok(ru.indexOf('"studio2d.gen.backend":') >= 0, 'нет ru studio2d.gen.backend');
    assert.ok(ru.indexOf('"studio2d.gen.backend_auto":') >= 0, 'нет ru studio2d.gen.backend_auto');
    assert.ok(en.indexOf('"studio2d.gen.backend":') >= 0, 'нет en studio2d.gen.backend');
    assert.ok(en.indexOf('"studio2d.gen.backend_auto":') >= 0, 'нет en studio2d.gen.backend_auto');
});

global.window = global;
global.window.location = { origin: 'http://studio.test' };
const fields = { studio2dGenBackend: '' };
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById(id) { return fields[id] !== undefined ? { value: fields[id] } : null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;

check('generationEndpoint: auto идёт штатным путём, выбор — через прокси', function () {
    fields.studio2dGenBackend = '';
    assert.strictEqual(S.generationEndpoint(), 'http://studio.test/v1/images/generations');
    fields.studio2dGenBackend = 'img-1';
    assert.strictEqual(S.generationEndpoint(),
        'http://studio.test/api/v1/image/backends/img-1/proxy/v1/images/generations');
});

console.log('\nPASS=' + passed);
