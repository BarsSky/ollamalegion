// studio2d-r1003.test.js - R1003 (2026-12-20): второй необязательный звук
// в сборке спрайт-листа (два аудиоассета/события в одном документе).
//
// Запуск: node webui/tests/studio2d-r1003.test.js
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

check('index.html/page: второй звук присутствует', function () {
    assert.ok(html.indexOf('id="studio2dSheetAudioInput2"') >= 0, 'нет второго аудиовхода');
    assert.ok(html.indexOf('data-i18n="studio2d.sheet.audio2"') >= 0, 'нет подписи второго звука');
    assert.ok(page.indexOf('audioSource2') >= 0, 'нет состояния второго звука');
    assert.ok(page.indexOf('readAudioEventForm(true)') >= 0, 'форма второго события не читается');
});

check('i18n: ключ второго звука есть в ru.js и en.js', function () {
    for (const key of ['studio2d.sheet.audio2']) {
        assert.ok(keysOf(ru).has(key), 'нет ru: ' + key);
        assert.ok(keysOf(en).has(key), 'нет en: ' + key);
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

check('buildSheetDocument: два звука → два ассета/события', function () {
    const p = S.normalizeSheetParams({ cols: 8, rows: 1, fps: 8, name: 'walk' });
    const dataUrl = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=';
    const built = S.buildSheetDocument(core, { width: 512, height: 64, dataUrl: dataUrl }, dataUrl, p,
        { dataUrl: 'data:audio/wav;base64,UklGRg==', duration: 0.25, name: 'footstep', frame: 1, volume: 0.8 },
        null,
        { dataUrl: 'data:audio/wav;base64,UklGRg==', duration: 0.5, name: 'impact', frame: 4, volume: 0.5 });
    const parsed = core.parseDocument(built.bytes);
    assert.strictEqual(parsed.audio.assets.length, 2, 'нужны два аудиоассета');
    assert.strictEqual(parsed.audio.sounds.length, 2, 'нужны два sound');
    assert.strictEqual(parsed.events.length, 2, 'нужны два события');
    assert.deepStrictEqual(JSON.parse(JSON.stringify(parsed.audio.assets.map(function (a) { return a.name; }))),
        ['footstep', 'impact']);
    assert.notStrictEqual(parsed.events[0].audio, parsed.events[1].audio, 'события должны ссылаться на разные sound');
    assert.strictEqual(parsed.animations[0].events.length, 2);
});

check('parseProject: audio2 проверяется и принимается', function () {
    const ok = S.parseProject(JSON.stringify({
        format: 'studio2d-project', version: 1,
        sheet: { dataUrl: 'data:image/png;base64,AA==', width: 16, height: 16 },
        audio2: { dataUrl: 'data:audio/wav;base64,AA==' }
    }));
    assert.ok(!ok.error, 'audio2 не принят: ' + ok.error);
    const bad = S.parseProject(JSON.stringify({
        format: 'studio2d-project', version: 1,
        sheet: { dataUrl: 'data:image/png;base64,AA==', width: 16, height: 16 },
        audio2: { dataUrl: '' }
    }));
    assert.strictEqual(bad.error, 'format');
});

console.log('\nPASS=' + passed);
