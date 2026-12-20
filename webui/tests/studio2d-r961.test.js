// studio2d-r961.test.js - R961 (2026-12-20): звук и событие кадра в 2D-студии.
//
// Проверяет: поля аудио/события в форме, i18n, нормализацию события и реальную
// сборку .obonb со встроенным звуком (через вендоренный core в Node).
//
// Запуск: node webui/tests/studio2d-r961.test.js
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

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('index.html: поля звука и события кадра', function () {
    for (const id of [
        'studio2dSheetAudioInput', 'studio2dSheetEventName',
        'studio2dSheetEventFrame', 'studio2dSheetEventVolume'
    ]) {
        assert.ok(html.indexOf('id="' + id + '"') >= 0, 'нет #' + id);
    }
    assert.ok(html.indexOf('data-i18n="studio2d.sheet.audio"') >= 0, 'нет подписи аудио');
    assert.ok(html.indexOf('data-i18n="studio2d.sheet.event_name"') >= 0, 'нет подписи события');
    assert.ok(html.indexOf('data-i18n="studio2d.sheet.audio_hint"') >= 0, 'нет подсказки аудио');
});

check('page: сборка принимает необязательный звук и событие', function () {
    assert.ok(page.indexOf('readAudioFile') >= 0, 'нет чтения аудио');
    assert.ok(page.indexOf('normalizeAudioEvent') >= 0, 'нет валидации события');
    assert.ok(page.indexOf('doc.audio =') >= 0, 'документ не получает audio');
    assert.ok(page.indexOf('doc.events = [') >= 0, 'документ не получает events');
    assert.ok(page.indexOf('doc.animations[0].events') >= 0, 'анимация не получает событие');
    assert.ok(page.indexOf('time: eventFrame / params.fps') >= 0, 'время события не привязано к кадру/fps');
});

check('i18n: ключи звука/события есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const k of [
        'studio2d.sheet.audio', 'studio2d.sheet.event_name',
        'studio2d.sheet.event_name_placeholder', 'studio2d.sheet.event_frame',
        'studio2d.sheet.event_volume', 'studio2d.sheet.audio_hint',
        'studio2d.sheet.error.event_name', 'studio2d.sheet.error.event_frame',
        'studio2d.sheet.error.audio'
    ]) {
        assert.ok(ruKeys.has(k), 'нет ru перевода: ' + k);
        assert.ok(enKeys.has(k), 'нет en перевода: ' + k);
    }
});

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

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;
assert.ok(S && typeof S.normalizeAudioEvent === 'function', 'Studio2DPage не экспортирует normalizeAudioEvent');

check('normalizeAudioEvent: имя, кадр и громкость', function () {
    assert.deepStrictEqual(S.normalizeAudioEvent({ name: ' footstep ', frame: '4', volume: '0.8' }, 8),
        { name: 'footstep', frame: 4, volume: 0.8 });
    assert.deepStrictEqual(S.normalizeAudioEvent({ name: 'x', frame: 0, volume: '' }, 8),
        { name: 'x', frame: 0, volume: 0.8 });
    assert.strictEqual(S.normalizeAudioEvent({ name: 'x', frame: 2, volume: '9' }, 8).volume, 1);
    assert.strictEqual(S.normalizeAudioEvent({ name: '', frame: 0, volume: 0.8 }, 8).error, 'event_name');
    assert.strictEqual(S.normalizeAudioEvent({ name: 'x', frame: 8, volume: 0.8 }, 8).error, 'event_frame');
    assert.strictEqual(S.normalizeAudioEvent({ name: 'x', frame: -1, volume: 0.8 }, 8).error, 'event_frame');
});

check('buildSheetDocument: звук и событие на кадре 4 при 8 fps', function () {
    const p = S.normalizeSheetParams({ cols: 8, rows: 1, fps: 8, name: 'walk' });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    const audioUrl = 'data:audio/wav;base64,UklGRg==';
    const built = S.buildSheetDocument(core, { width: 512, height: 64, dataUrl: dataUrl }, dataUrl, p, {
        dataUrl: audioUrl, duration: 0.25, name: 'footstep', frame: 4, volume: 0.8
    });
    const parsed = core.parseDocument(built.bytes);
    const summary = S.summaryFromDoc(parsed);
    assert.strictEqual(JSON.parse(JSON.stringify(summary.audioAssets)), 1);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(summary.events)), ['footstep']);
    assert.strictEqual(parsed.audio.assets.length, 1);
    assert.strictEqual(parsed.audio.assets[0].duration, 0.25);
    assert.strictEqual(parsed.audio.assets[0].src, audioUrl);
    assert.strictEqual(parsed.audio.sounds.length, 1);
    assert.strictEqual(parsed.audio.sounds[0].asset, parsed.audio.assets[0].id);
    assert.strictEqual(parsed.events.length, 1);
    assert.strictEqual(parsed.events[0].name, 'footstep');
    assert.strictEqual(parsed.events[0].audio, parsed.audio.sounds[0].id);
    assert.strictEqual(parsed.events[0].string, 'frame:4');
    assert.strictEqual(parsed.events[0].volume, 0.8);
    assert.strictEqual(parsed.animations[0].events.length, 1);
    assert.strictEqual(parsed.animations[0].events[0].time, 0.5);
    assert.strictEqual(parsed.animations[0].events[0].event, parsed.events[0].id);
});

check('buildSheetDocument: без звука событий нет; плохие данные отклоняются', function () {
    const p = S.normalizeSheetParams({ cols: 2, rows: 1, fps: 8, name: 'walk' });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    const plain = S.buildSheetDocument(core, { width: 128, height: 64, dataUrl: dataUrl }, dataUrl, p);
    assert.strictEqual(plain.doc.audio, undefined);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(plain.doc.events)), []);
    const audioUrl = 'data:audio/wav;base64,UklGRg==';
    assert.throws(function () {
        S.buildSheetDocument(core, { width: 128, height: 64, dataUrl: dataUrl }, dataUrl, p, {
            dataUrl: audioUrl, duration: 0.25, name: 'footstep', frame: 2, volume: 0.8
        });
    }, /outside the clip/);
    assert.throws(function () {
        S.buildSheetDocument(core, { width: 128, height: 64, dataUrl: dataUrl }, dataUrl, p, {
            dataUrl: audioUrl, duration: 0, name: 'footstep', frame: 0, volume: 0.8
        });
    }, /duration is unknown/);
});

console.log('\nPASS=' + passed);
