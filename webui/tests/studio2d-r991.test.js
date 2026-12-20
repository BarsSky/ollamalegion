// studio2d-r991.test.js - R991 (2026-12-20): несколько кадров события для
// одного звука в сборке спрайт-листа.
//
// Запуск: node webui/tests/studio2d-r991.test.js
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

check('index.html: поле дополнительных кадров события', function () {
    assert.ok(html.indexOf('id="studio2dSheetEventFrames"') >= 0, 'нет поля extra frames');
    assert.ok(html.indexOf('data-i18n="studio2d.sheet.event_frames"') >= 0, 'нет подписи extra frames');
    assert.ok(page.indexOf('normalizeExtraEventFrames') >= 0, 'нет валидации extra frames');
});

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('i18n: ключи extra frames есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of ['studio2d.sheet.event_frames', 'studio2d.sheet.event_frames_placeholder']) {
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

check('normalizeExtraEventFrames: список, дубли и границы', function () {
    assert.deepStrictEqual(S.normalizeExtraEventFrames('4, 8', 16).frames, [4, 8]);
    assert.deepStrictEqual(S.normalizeExtraEventFrames('4, 4, 8', 16).frames, [4, 8]);
    assert.deepStrictEqual(S.normalizeExtraEventFrames('', 16).frames, []);
    assert.strictEqual(S.normalizeExtraEventFrames('16', 16).error, 'event_frame');
    assert.strictEqual(S.normalizeExtraEventFrames('x', 16).error, 'event_frame');
});

check('buildSheetDocument: два кадра события на одном звуке', function () {
    const p = S.normalizeSheetParams({ cols: 8, rows: 1, fps: 8, name: 'walk' });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    const audioUrl = 'data:audio/wav;base64,UklGRg==';
    const built = S.buildSheetDocument(core, { width: 512, height: 64, dataUrl: dataUrl }, dataUrl, p, {
        dataUrl: audioUrl, duration: 0.25, name: 'footstep', frame: 4, volume: 0.8,
        frames: [4, 7]
    });
    const parsed = core.parseDocument(built.bytes);
    assert.strictEqual(parsed.audio.assets.length, 1, 'нужен один аудиоассет');
    assert.strictEqual(parsed.audio.sounds.length, 1, 'нужен один sound');
    assert.strictEqual(parsed.events.length, 2, 'должно быть два события');
    assert.deepStrictEqual(JSON.parse(JSON.stringify(parsed.events)).map(function (e) { return e.string; }),
        ['frame:4', 'frame:7']);
    assert.strictEqual(parsed.events[0].audio, parsed.audio.sounds[0].id);
    assert.strictEqual(parsed.events[1].audio, parsed.audio.sounds[0].id);
    assert.strictEqual(parsed.animations[0].events.length, 2);
    assert.strictEqual(parsed.animations[0].events[0].time, 0.5);
    assert.strictEqual(parsed.animations[0].events[1].time, 0.875);
});

console.log('\nPASS=' + passed);
