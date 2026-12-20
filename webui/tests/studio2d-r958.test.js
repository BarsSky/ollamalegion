// studio2d-r958.test.js - R958 (2026-12-20): сборка OpenBone из PNG-сетки.
//
// Проверяет: проводку формы в index.html, вендоренный core, порядок скриптов,
// i18n-пары и реальную сборку .obonb в Node через вендоренный core-бандл.
//
// Запуск: node webui/tests/studio2d-r958.test.js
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
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');
const coreBundle = read('webui/js/vendor/openbone-core.js');
const css = read('webui/css/studio2d.css');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('index.html: форма сборки из спрайт-листа', function () {
    for (const id of [
        'studio2dSheetFileInput', 'studio2dSheetFileName', 'studio2dSheetCols',
        'studio2dSheetRows', 'studio2dSheetFps', 'studio2dSheetName',
        'studio2dBuildBtn', 'studio2dDownloadBinBtn', 'studio2dDownloadJsonBtn'
    ]) {
        assert.ok(html.indexOf('id="' + id + '"') >= 0, 'нет #' + id);
    }
    assert.ok(html.indexOf('data-i18n="studio2d.sheet.title"') >= 0, 'нет заголовка сборки');
    assert.ok(html.indexOf('data-i18n="studio2d.sheet.build"') >= 0, 'кнопка сборки не переводится');
    assert.ok(html.indexOf('accept="image/png"') >= 0, 'file input не принимает PNG');
});

check('index.html: core и плеер загружены до studio2d-page.js', function () {
    const playerAt = html.indexOf('js/vendor/openbone-player.js');
    const coreAt = html.indexOf('js/vendor/openbone-core.js');
    const pageAt = html.indexOf('js/modules/studio2d-page.js');
    assert.ok(playerAt > 0 && coreAt > 0 && pageAt > 0, 'нет одного из скриптов 2D-студии');
    assert.ok(playerAt < pageAt, 'плеер подключён после studio2d-page.js');
    assert.ok(coreAt < pageAt, 'core подключён после studio2d-page.js');
});

check('vendor: core-бандл, лицензия и описание сборки', function () {
    assert.ok(coreBundle.length > 5000, 'core-бандл подозрительно мал');
    assert.ok(coreBundle.indexOf('OpenBone core lite 0.4.21') >= 0, 'в бандле нет версии 0.4.21');
    assert.ok(coreBundle.indexOf('var OpenBoneCore=') >= 0, 'бандл не выставляет window.OpenBoneCore');
    assert.ok(fs.existsSync(path.join(ROOT, 'webui/js/vendor/OPENBONE-CORE-LICENSE.txt')), 'нет лицензии OpenBone core');
    assert.ok(fs.existsSync(path.join(ROOT, 'webui/js/vendor/OPENBONE_CORE.md')), 'нет описания сборки core');
});

check('css: карточка сборки на всю ширину', function () {
    assert.ok(css.indexOf('.studio2d-sheet-card') >= 0, 'нет стиля карточки сборки');
    assert.ok(css.indexOf('grid-column: 1 / -1') >= 0, 'карточка сборки не на всю ширину');
});

check('page: сборка использует OpenBoneCore, Blob и безопасные имена', function () {
    assert.ok(page.indexOf('window.OpenBoneCore') >= 0, 'модуль не использует OpenBoneCore');
    assert.ok(page.indexOf('buildSheetDocument') >= 0, 'нет сборщика документа');
    assert.ok(page.indexOf('serializeBinary') >= 0, 'нет бинарной сериализации');
    assert.ok(page.indexOf('downloadGenerated') >= 0, 'нет скачивания сгенерированного файла');
    assert.ok(page.indexOf('safeBaseName') >= 0, 'нет нормализации имени/пути');
    assert.ok(page.indexOf('innerHTML') < 0, 'модуль не должен вставлять имена из документа через innerHTML');
});

check('i18n: ключи сборки есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const k of [
        'studio2d.sheet.title', 'studio2d.sheet.hint', 'studio2d.sheet.file',
        'studio2d.sheet.file_none', 'studio2d.sheet.cols', 'studio2d.sheet.rows',
        'studio2d.sheet.frames', 'studio2d.sheet.fps', 'studio2d.sheet.name',
        'studio2d.sheet.name_placeholder', 'studio2d.sheet.build',
        'studio2d.sheet.download_bin', 'studio2d.sheet.download_json',
        'studio2d.sheet.building', 'studio2d.sheet.built',
        'studio2d.sheet.error.file', 'studio2d.sheet.error.cols',
        'studio2d.sheet.error.rows', 'studio2d.sheet.error.frames',
        'studio2d.sheet.error.fps', 'studio2d.sheet.error.core',
        'studio2d.sheet.error.image', 'studio2d.sheet.error.build',
        'studio2d.side.build'
    ]) {
        assert.ok(ruKeys.has(k), 'нет ru перевода: ' + k);
        assert.ok(enKeys.has(k), 'нет en перевода: ' + k);
    }
});

// Загружаем вендоренный core в изолированный контекст Node, без DOM.
const sandbox = {
    atob: global.atob,
    btoa: global.btoa,
    TextEncoder: global.TextEncoder,
    TextDecoder: global.TextDecoder,
    Uint8Array: global.Uint8Array,
    DataView: global.DataView,
    ArrayBuffer: global.ArrayBuffer,
    console: console
};
vm.createContext(sandbox);
const core = vm.runInContext(coreBundle + '\nOpenBoneCore;', sandbox);
assert.ok(core && typeof core.createDocument === 'function', 'core-бандл не загрузился в Node');

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;
assert.ok(S && typeof S.buildSheetDocument === 'function', 'Studio2DPage не экспортирует сборщик');

check('normalizeSheetParams: границы и значения по умолчанию', function () {
    assert.deepStrictEqual(S.normalizeSheetParams({ cols: '8', rows: '1', fps: '8', name: 'walk' }),
        { cols: 8, rows: 1, fps: 8, name: 'walk', animation: 'play', mode: 'loop' });
    assert.deepStrictEqual(S.normalizeSheetParams({ cols: 1, rows: 1, fps: 1, name: '' }),
        { cols: 1, rows: 1, fps: 1, name: 'sprite', animation: 'play', mode: 'loop' });
    assert.strictEqual(S.normalizeSheetParams({ cols: 0, rows: 1, fps: 8 }).error, 'cols');
    assert.strictEqual(S.normalizeSheetParams({ cols: 1, rows: 65, fps: 8 }).error, 'rows');
    assert.strictEqual(S.normalizeSheetParams({ cols: 64, rows: 5, fps: 8 }).error, 'frames');
    assert.strictEqual(S.normalizeSheetParams({ cols: 1, rows: 1, fps: 0 }).error, 'fps');
    assert.strictEqual(S.normalizeSheetParams({ cols: 1, rows: 1, fps: 61 }).error, 'fps');
});

check('buildSheetDocument: реальный .obonb из сетки 2×1', function () {
    const p = S.normalizeSheetParams({ cols: 2, rows: 1, fps: 8, name: 'walk' });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    const built = S.buildSheetDocument(core, { width: 128, height: 64, dataUrl: dataUrl }, dataUrl, p);
    assert.strictEqual(built.frames, 2);
    assert.strictEqual(Buffer.from(built.bytes.subarray(0, 4)).toString('ascii'), 'OBNB');
    const parsed = core.parseDocument(built.bytes);
    const summary = S.summaryFromDoc(parsed);
    assert.strictEqual(summary.name, 'walk');
    assert.strictEqual(summary.canvas, '64×64');
    assert.strictEqual(summary.fps, 8);
    assert.strictEqual(summary.images, 1);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(summary.animations)), ['play']);
    assert.strictEqual(parsed.skeleton.slots.length, 1);
    const skin = parsed.skeleton.skins[0];
    const slot = parsed.skeleton.slots[0];
    const att = skin.attachments[slot.id][slot.attachment];
    assert.strictEqual(att.type, 'sequence');
    assert.strictEqual(att.fps, 8);
    assert.strictEqual(att.frames.length, 2);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(att.frames[0].rect)), { x: 0, y: 0, width: 64, height: 64 });
    assert.deepStrictEqual(JSON.parse(JSON.stringify(att.frames[1].rect)), { x: 64, y: 0, width: 64, height: 64 });
});

check('buildSheetDocument: отказ для неделимой сетки и без core', function () {
    const p = S.normalizeSheetParams({ cols: 3, rows: 1, fps: 8, name: 'bad' });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    assert.throws(function () {
        S.buildSheetDocument(core, { width: 128, height: 64, dataUrl: dataUrl }, dataUrl, p);
    }, /not divisible/);
    assert.throws(function () {
        S.buildSheetDocument(null, { width: 128, height: 64, dataUrl: dataUrl }, dataUrl, p);
    }, /core is not loaded/);
});

console.log('\nPASS=' + passed);
