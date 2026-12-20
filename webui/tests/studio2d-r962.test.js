// studio2d-r962.test.js - R962 (2026-12-20): клиентский проект 2D-студии.
//
// Проверяет: кнопки/инпут проекта в index.html, проводку модуля, i18n и
// валидацию JSON-проекта (формат, лист, звук).
//
// Запуск: node webui/tests/studio2d-r962.test.js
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

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('index.html: кнопки и инпут проекта', function () {
    for (const id of ['studio2dSaveProjectBtn', 'studio2dProjectInput']) {
        assert.ok(html.indexOf('id="' + id + '"') >= 0, 'нет #' + id);
    }
    assert.ok(html.indexOf('data-i18n="studio2d.project.save"') >= 0, 'кнопка сохранения не переводится');
    assert.ok(html.indexOf('data-i18n="studio2d.project.open"') >= 0, 'кнопка открытия не переводится');
    assert.ok(html.indexOf('accept=".json,application/json"') >= 0, 'инпут проекта не принимает JSON');
});

check('page: проект сохраняет лист/звук/генерацию и валидирует формат', function () {
    assert.ok(page.indexOf('studio2d-project') >= 0, 'нет формата проекта');
    assert.ok(page.indexOf('buildProjectSnapshot') >= 0, 'нет снимка проекта');
    assert.ok(page.indexOf('parseProject') >= 0, 'нет разбора проекта');
    assert.ok(page.indexOf('applyProject') >= 0, 'нет загрузки проекта');
    assert.ok(page.indexOf('sheetSource') >= 0 && page.indexOf('audioSource') >= 0, 'проект не хранит источники');
});

check('i18n: ключи проекта есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const k of [
        'studio2d.project.save', 'studio2d.project.open', 'studio2d.project.saved',
        'studio2d.project.loaded', 'studio2d.project.error.no_sheet',
        'studio2d.project.error.json', 'studio2d.project.error.format',
        'studio2d.project.error.read', 'studio2d.project.error.build',
        'studio2d.project.error.duration', 'studio2d.side.project'
    ]) {
        assert.ok(ruKeys.has(k), 'нет ru перевода: ' + k);
        assert.ok(enKeys.has(k), 'нет en перевода: ' + k);
    }
});

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;
assert.ok(S && typeof S.parseProject === 'function', 'Studio2DPage не экспортирует parseProject');

const VALID = {
    format: 'studio2d-project', version: 1,
    sheet: {
        fileName: 'sheet.png', dataUrl: 'data:image/png;base64,AAAA',
        width: 512, height: 64, cols: 8, rows: 1, fps: 8, name: 'walk'
    },
    audio: {
        fileName: 'step.wav', dataUrl: 'data:audio/wav;base64,AAAA', duration: 0.25,
        eventName: 'footstep', frame: 4, volume: 0.8
    },
    generation: { prompt: 'hero', width: 512, height: 512 }
};

check('parseProject: корректный проект принимается', function () {
    const parsed = S.parseProject(JSON.stringify(VALID));
    assert.strictEqual(parsed.error, undefined);
    assert.strictEqual(parsed.project.sheet.name, 'walk');
    assert.strictEqual(parsed.project.audio.eventName, 'footstep');
});

check('parseProject: отказы для битого JSON и неверного формата', function () {
    assert.strictEqual(S.parseProject('{').error, 'json');
    assert.strictEqual(S.parseProject('[]').error, 'format');
    assert.strictEqual(S.parseProject(JSON.stringify(Object.assign({}, VALID, { format: 'x' }))).error, 'format');
    assert.strictEqual(S.parseProject(JSON.stringify(Object.assign({}, VALID, { version: 2 }))).error, 'format');
    const noSheet = JSON.parse(JSON.stringify(VALID));
    delete noSheet.sheet.dataUrl;
    assert.strictEqual(S.parseProject(JSON.stringify(noSheet)).error, 'format');
    const badSize = JSON.parse(JSON.stringify(VALID));
    badSize.sheet.width = 0;
    assert.strictEqual(S.parseProject(JSON.stringify(badSize)).error, 'format');
    const badAudio = JSON.parse(JSON.stringify(VALID));
    badAudio.audio.dataUrl = '';
    assert.strictEqual(S.parseProject(JSON.stringify(badAudio)).error, 'format');
});

console.log('\nPASS=' + passed);
