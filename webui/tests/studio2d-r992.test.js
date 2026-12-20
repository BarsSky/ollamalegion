// studio2d-r992.test.js - R992 (2026-12-20): импорт кадров из JSON-листа
// TexturePacker/Aseprite через вендоренный OpenBone core.
//
// Запуск: node webui/tests/studio2d-r992.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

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
const coreBundle = read('webui/js/vendor/openbone-core.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('index.html: JSON-лист и тексты', function () {
    assert.ok(html.indexOf('id="studio2dSheetJsonInput"') >= 0, 'нет поля JSON-листа');
    assert.ok(html.indexOf('data-i18n="studio2d.sheet.json_file"') >= 0, 'нет подписи JSON-листа');
    assert.ok(page.indexOf('readSheetJsonFile') >= 0, 'нет чтения JSON-листа');
    assert.ok(page.indexOf('parseSheetJson') >= 0, 'страница не использует парсер core');
    assert.ok(page.indexOf('framesOverride') >= 0, 'buildSheetDocument не получает framesOverride');
    assert.ok(page.indexOf('json_loaded_fps') >= 0, 'нет подсказки FPS из JSON-листа');
});

check('i18n: ключи JSON-листа есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of [
        'studio2d.sheet.json_file', 'studio2d.sheet.json_hint',
        'studio2d.sheet.json_loaded', 'studio2d.sheet.json_loaded_fps',
        'studio2d.sheet.error.json'
    ]) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

const sandbox = {
    atob: global.atob, btoa: global.btoa,
    TextEncoder: global.TextEncoder, TextDecoder: global.TextDecoder,
    Uint8Array: global.Uint8Array, DataView: global.DataView,
    ArrayBuffer: global.ArrayBuffer, console: console
};
vm.createContext(sandbox);
const core = vm.runInContext(coreBundle + '\nOpenBoneCore;', sandbox);

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;

check('core: parseSheetJson и сборка по JSON-кадрам', function () {
    assert.ok(core.parseSheetJson, 'в core нет parseSheetJson');
    const parsedSheet = core.parseSheetJson(JSON.stringify({
        frames: [
            { filename: 'a.png', frame: { x: 0, y: 0, w: 64, h: 64 } },
            { filename: 'b.png', frame: { x: 64, y: 0, w: 64, h: 64 } }
        ]
    }));
    assert.strictEqual(parsedSheet.frames.length, 2, 'JSON-кадры не разобраны');
    const p = S.normalizeSheetParams({ cols: 3, rows: 1, fps: 8, name: 'jsonwalk', animation: 'jsonwalk' });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    const built = S.buildSheetDocument(core, { width: 128, height: 64, dataUrl: dataUrl },
        dataUrl, p, null, parsedSheet.frames);
    const parsed = core.parseDocument(built.bytes);
    const summary = S.summaryFromDoc(parsed);
    assert.strictEqual(built.frames, 2, 'ожидалось 2 кадра из JSON');
    assert.deepStrictEqual(JSON.parse(JSON.stringify(summary.animations)), ['jsonwalk']);
    const att = parsed.skeleton.skins[0].attachments[parsed.skeleton.slots[0].id][parsed.skeleton.slots[0].attachment];
    assert.strictEqual(att.frames.length, 2);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(att.frames[1].rect)),
        { x: 64, y: 0, width: 64, height: 64 });
});

check('buildSheetDocument: JSON-кадры проверяют выход за изображение', function () {
    const p = S.normalizeSheetParams({ cols: 1, rows: 1, fps: 8, name: 'bad' });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    assert.throws(function () {
        S.buildSheetDocument(core, { width: 64, height: 64, dataUrl: dataUrl }, dataUrl, p, null,
            [{ name: 'bad', rect: { x: 32, y: 0, width: 64, height: 64 } }]);
    }, /outside the image/);
});

console.log('\nPASS=' + passed);
