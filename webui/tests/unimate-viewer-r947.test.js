// unimate-viewer-r947.test.js - R947 (2026-12-20): GLB-плеер UniMate.
//
// Проверяет: проводку (модалка, vendor-бандл, порядок скриптов, кнопка
// «Просмотр» у done-задания), i18n-ключи и загрузку модуля без WebGL.
//
// Запуск: node webui/tests/unimate-viewer-r947.test.js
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
const css = read('webui/css/unimate.css');
const page = read('webui/js/modules/unimate-page.js');
const viewer = read('webui/js/modules/unimate-viewer.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');
const bundle = read('webui/js/vendor/unimate-viewer.bundle.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('index.html: модалка GLB-плеера и её контролы', function () {
    for (const id of [
        'unimateViewerModal', 'unimateViewerTitle', 'unimateViewerClose',
        'unimateViewerCanvas', 'unimateViewerStatus', 'unimateViewerPlay',
        'unimateViewerSeek', 'unimateViewerSpeed', 'unimateViewerClip',
        'unimateViewerReplica', 'unimateViewerTime'
    ]) {
        assert.ok(html.indexOf('id="' + id + '"') >= 0, 'нет #' + id);
    }
    assert.ok(html.indexOf('unimate.viewer.title') >= 0, 'модалка не переводится');
});

check('index.html: vendor-бандл и плеер подключены ДО unimate-page.js', function () {
    const bundleAt = html.indexOf('js/vendor/unimate-viewer.bundle.js');
    const viewerAt = html.indexOf('js/modules/unimate-viewer.js');
    const pageAt = html.indexOf('js/modules/unimate-page.js');
    assert.ok(bundleAt > 0 && viewerAt > 0 && pageAt > 0, 'нет одного из скриптов плеера');
    assert.ok(bundleAt < pageAt, 'Three.js-бандл подключён после unimate-page.js');
    assert.ok(viewerAt < pageAt, 'unimate-viewer.js подключён после unimate-page.js');
});

check('unimate-page.js: кнопка «Просмотр» только для done-заданий с GLB', function () {
    assert.ok(page.indexOf("data-unimate-action=\"view-job\"") >= 0, 'нет кнопки view-job');
    assert.ok(page.indexOf("status === 'done'") >= 0, 'кнопка не ограничена done');
    assert.ok(/jobGlbArtifacts\s*:\s*jobGlbArtifacts/.test(page), 'jobGlbArtifacts не экспортирован');
    assert.ok(/openJobViewer\s*:\s*openJobViewer/.test(page), 'openJobViewer не экспортирован');
});

check('unimate-viewer.js: используется только /api/v1 и сессионные заголовки', function () {
    assert.ok(viewer.indexOf('/api/v1/unimate/artifacts/') >= 0, 'плеер не ходит на админ-поверхность');
    assert.ok(viewer.indexOf('/api/unimate/') < 0, 'плеер не должен ходить на воркер напрямую');
    assert.ok(viewer.indexOf('X-API-Token') < 0, 'плеер не должен подставлять токен воркера');
    assert.ok(/Api\.getAuthHeaders/.test(viewer), 'плеер не берёт сессионные заголовки');
    assert.ok(/credentials:\s*'same-origin'/.test(viewer), 'нет credentials: same-origin');
});

check('vendor: локальный Three.js-бандл и лицензия', function () {
    assert.ok(bundle.length > 100000, 'vendor-бандл подозрительно мал');
    assert.ok(bundle.indexOf('UnimateThree') >= 0, 'в бандле нет UnimateThree');
    assert.ok(fs.existsSync(path.join(ROOT, 'webui/js/vendor/THREE-LICENSE.txt')), 'нет лицензии Three.js');
    assert.ok(fs.existsSync(path.join(ROOT, 'webui/js/vendor/UNIMATE_VIEWER.md')), 'нет описания сборки бандла');
});

check('i18n: ключи плеера есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const k of [
        'unimate.viewer.title', 'unimate.viewer.open', 'unimate.viewer.loading',
        'unimate.viewer.load_error', 'unimate.viewer.unavailable',
        'unimate.viewer.no_animation', 'unimate.viewer.play', 'unimate.viewer.pause',
        'unimate.viewer.clip', 'unimate.viewer.clip_n', 'unimate.viewer.replica',
        'unimate.viewer.speed', 'unimate.viewer.seek', 'unimate.viewer.close'
    ]) {
        assert.ok(ruKeys.has(k), 'нет ru перевода: ' + k);
        assert.ok(enKeys.has(k), 'нет en перевода: ' + k);
    }
});

// --- модуль без WebGL: не должен падать при загрузке и уметь безопасно отказать
const modal = {
    className: '',
    attrs: {},
    classList: {
        add: function () {},
        remove: function () {}
    },
    setAttribute: function (k, v) { modal.attrs[k] = String(v); },
    getAttribute: function (k) { return modal.attrs[k]; },
    addEventListener: function () {}
};
global.window = global;
global.document = {
    readyState: 'loading',
    activeElement: null,
    getElementById: function (id) { return id === 'unimateViewerModal' ? modal : null; },
    createElement: function () { return { style: {}, addEventListener: function () {} }; },
    addEventListener: function () {},
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; }
};
global.localStorage = { getItem: function () { return null; }, setItem: function () {} };
global.CustomEvent = function () {};
global.I18N = undefined;
global.UnimatePage = {
    artifactUrl: function (jobId, name) {
        return '/api/v1/unimate/artifacts/' + encodeURIComponent(jobId) + '/' + encodeURIComponent(name);
    }
};

require(path.join(__dirname, '..', 'js', 'modules', 'unimate-viewer.js'));
const V = global.window.UnimateViewer;

check('unimate-viewer.js: экспортирован и не падает без Three.js', function () {
    assert.ok(V, 'модуль не выставил window.UnimateViewer');
    assert.strictEqual(V.available(), false, 'без UnimateThree плеер должен считать себя недоступным');
    assert.strictEqual(V.formatTime(65.5), '1:05.5');
    const ok = V.open({
        jobId: 'job-1',
        artifacts: [{ name: 'walk.glb', format: 'glb' }]
    });
    assert.strictEqual(ok, true, 'открытие модалки без библиотеки не должно падать');
    assert.strictEqual(V._state.open, true);
    V.close();
    assert.strictEqual(V._state.open, false);
});

console.log('\nOK: ' + passed + ' проверок (unimate-viewer-r947)');
