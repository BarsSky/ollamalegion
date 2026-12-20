// studio2d-r969.test.js - R969 (2026-12-20): имя анимации и режим
// проигрывания спрайт-листа (loop / once / pingPong / holdLast).
//
// Запуск: node webui/tests/studio2d-r969.test.js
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

check('index.html: поля имени анимации и режима', function () {
    assert.ok(html.indexOf('id="studio2dSheetAnimName"') >= 0, 'нет поля имени анимации');
    assert.ok(html.indexOf('id="studio2dSheetMode"') >= 0, 'нет селектора режима');
    for (const mode of ['loop', 'once', 'pingPong', 'holdLast']) {
        assert.ok(html.indexOf('value="' + mode + '"') >= 0, 'нет режима ' + mode);
    }
    assert.ok(page.indexOf('animation: params.animation') >= 0, 'имя анимации не попадает в документ');
    assert.ok(page.indexOf('mode: params.mode') >= 0, 'режим не попадает в sequence');
});

check('i18n: ключи имени/режима есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of [
        'studio2d.sheet.anim_name', 'studio2d.sheet.anim_name_placeholder',
        'studio2d.sheet.mode', 'studio2d.sheet.mode_loop', 'studio2d.sheet.mode_once',
        'studio2d.sheet.mode_pingpong', 'studio2d.sheet.mode_hold',
        'studio2d.sheet.error.mode'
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

check('normalizeSheetParams: имя анимации и режим', function () {
    const p = S.normalizeSheetParams({
        cols: 2, rows: 1, fps: 8, name: 'walk', animation: ' run ', mode: 'once'
    });
    assert.strictEqual(p.animation, 'run');
    assert.strictEqual(p.mode, 'once');
    assert.strictEqual(S.normalizeSheetParams({ cols: 2, rows: 1, fps: 8, mode: 'nope' }).error, 'mode');
    assert.strictEqual(S.normalizeSheetParams({ cols: 2, rows: 1, fps: 8 }).mode, 'loop');
});

check('buildSheetDocument: режим once и имя анимации run', function () {
    const p = S.normalizeSheetParams({
        cols: 2, rows: 1, fps: 8, name: 'walk', animation: 'run', mode: 'once'
    });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    const built = S.buildSheetDocument(core, { width: 128, height: 64, dataUrl: dataUrl }, dataUrl, p);
    const parsed = core.parseDocument(built.bytes);
    const summary = S.summaryFromDoc(parsed);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(summary.animations)), ['run']);
    const skin = parsed.skeleton.skins[0];
    const slot = parsed.skeleton.slots[0];
    const att = skin.attachments[slot.id][slot.attachment];
    assert.strictEqual(att.mode, 'once');
    assert.strictEqual(parsed.animations[0].name, 'run');
});

console.log('\nPASS=' + passed);
