// studio2d-r1004.test.js - R1004 (2026-12-20): снимок проекта сохраняет
// audio2 и его кадры события.
//
// Запуск: node webui/tests/studio2d-r1004.test.js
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
const fields = {
    studio2dSheetCols: '8', studio2dSheetRows: '1', studio2dSheetFps: '8',
    studio2dSheetName: 'walk', studio2dSheetAnimName: 'play', studio2dSheetMode: 'loop',
    studio2dSheetEventName: 'footstep', studio2dSheetEventFrame: '1',
    studio2dSheetEventFrames: '3, 5', studio2dSheetEventVolume: '0.8',
    studio2dSheetEventName2: 'impact', studio2dSheetEventFrame2: '4',
    studio2dSheetEventFrames2: '6', studio2dSheetEventVolume2: '0.5'
};

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById(id) { return fields[id] !== undefined ? { value: fields[id] } : null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;

check('buildProjectSnapshot: audio2 сохраняется с кадрами', function () {
    const st = S._state;
    st.sheetSource = {
        fileName: 'walk.png', dataUrl: 'data:image/png;base64,AA==',
        width: 512, height: 64
    };
    st.sheetFrames = null;
    st.audioSource = {
        fileName: 'foot.wav', dataUrl: 'data:audio/wav;base64,AA==', duration: 0.25
    };
    st.audioSource2 = {
        fileName: 'impact.wav', dataUrl: 'data:audio/wav;base64,BB==', duration: 0.5
    };
    const snapshot = S.buildProjectSnapshot();
    assert.ok(!snapshot.error, 'снимок не собрался: ' + snapshot.error);
    const p = snapshot.project;
    assert.strictEqual(p.audio.eventName, 'footstep');
    assert.deepStrictEqual(p.audio.frames, [1, 3, 5]);
    assert.strictEqual(p.audio2.eventName, 'impact');
    assert.deepStrictEqual(p.audio2.frames, [4, 6]);
    assert.strictEqual(p.audio2.duration, 0.5);
    assert.deepStrictEqual(S.parseProject(JSON.stringify(p)).project.audio2.frames, [4, 6]);
});

console.log('\nPASS=' + passed);
