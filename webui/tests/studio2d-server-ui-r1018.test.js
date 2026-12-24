// studio2d-server-ui-r1018.test.js - R1018 (2026-12-20): WebUI-интеграция
// серверных проектов/экспорта 2D-студии.
//
// Запуск: node webui/tests/studio2d-server-ui-r1018.test.js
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
const page = read('webui/js/modules/studio2d-server.js') + '\n' + read('webui/js/modules/studio2d-page.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

const KEYS = [
    'studio2d.server.project', 'studio2d.server.select', 'studio2d.server.refresh',
    'studio2d.server.load', 'studio2d.server.save', 'studio2d.server.export_engine',
    'studio2d.server.delete', 'studio2d.server.delete_confirm', 'studio2d.server.deleted',
    'studio2d.server.jobs', 'studio2d.server.jobs_none', 'studio2d.server.job_line',
    'studio2d.server.export', 'studio2d.server.saved', 'studio2d.server.loaded',
    'studio2d.server.list_loaded', 'studio2d.server.exporting',
    'studio2d.server.export_queued', 'studio2d.server.export_done',
    'studio2d.server.export_timeout', 'studio2d.server.unavailable',
    'studio2d.server.error', 'studio2d.server.bad_project'
];

check('index.html: серверные проекты и экспорт присутствуют', function () {
    for (const id of ['studio2dServerProject', 'studio2dServerListBtn', 'studio2dServerLoadBtn',
        'studio2dServerSaveBtn', 'studio2dServerDeleteBtn', 'studio2dExportEngine',
        'studio2dServerExportBtn', 'studio2dServerJobsBtn', 'studio2dServerJobs']) {
        assert.ok(html.indexOf('id="' + id + '"') >= 0, 'нет элемента ' + id);
    }
    assert.ok(page.indexOf('/api/v1/studio2d') >= 0, 'страница не знает серверный API');
    assert.ok(page.indexOf('saveProjectToServer') >= 0, 'нет сохранения на сервер');
    assert.ok(page.indexOf('exportProjectOnServer') >= 0, 'нет экспорта на сервере');
});

check('i18n: серверные ключи есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

// Исполняющая проверка: saveProjectToServer шлёт POST на проектный API.
const fields = {
    studio2dSheetCols: '2', studio2dSheetRows: '1', studio2dSheetFps: '8',
    studio2dSheetName: 'walk', studio2dSheetAnimName: 'play', studio2dSheetMode: 'loop',
    studio2dSheetEventName: 'step', studio2dSheetEventFrame: '0',
    studio2dSheetEventFrames: '', studio2dSheetEventVolume: '0.8'
};
global.window = global;
global.window.location = { origin: 'http://studio.test' };
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById(id) { return fields[id] !== undefined ? { value: fields[id] } : null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;
const calls = [];
global.fetch = function (url, opts) {
    opts = opts || {};
    calls.push({ url: String(url), opts: opts });
    if (opts.method === 'DELETE') {
        return Promise.resolve({ ok: true, status: 204, json() { return Promise.resolve(null); } });
    }
    if (opts.method === 'GET' && String(url).indexOf('/projects') >= 0) {
        return Promise.resolve({
            ok: true, status: 200,
            json() { return Promise.resolve({ projects: [] }); }
        });
    }
    return Promise.resolve({
        ok: true, status: 200,
        json() { return Promise.resolve({ project: { id: 'p_server_1', name: 'walk' } }); }
    });
};
global.window.confirm = function () { return true; };

(async function () {
    S._state.sheetSource = {
        fileName: 'walk.png', dataUrl: 'data:image/png;base64,AA==', width: 128, height: 64
    };
    S._state.serverProjectId = null;
    const meta = await S.saveProjectToServer(true);
    assert.ok(meta && meta.id === 'p_server_1', 'saveProjectToServer не вернул meta');
    assert.ok(calls.length === 1 && calls[0].url.indexOf('/api/v1/studio2d/projects') >= 0,
        'POST ушёл не на проектный API: ' + (calls[0] && calls[0].url));
    assert.strictEqual(calls[0].opts.method, 'POST');
    assert.strictEqual(S._state.serverProjectId, 'p_server_1');
    console.log('  ✓ saveProjectToServer шлёт POST на /api/v1/studio2d/projects');

    fields.studio2dServerProject = 'p_server_1';
    const deleted = await S.deleteServerProject();
    assert.strictEqual(deleted, true, 'deleteServerProject не завершился');
    const delCall = calls.filter(function (c) { return c.opts.method === 'DELETE'; })[0];
    assert.ok(delCall && delCall.url.indexOf('/api/v1/studio2d/projects/p_server_1') >= 0,
        'DELETE ушёл не на проектный API');
    assert.strictEqual(S._state.serverProjectId, null);
    console.log('  ✓ deleteServerProject шлёт DELETE и сбрасывает выбранный проект');
    console.log('\nPASS=' + (passed + 2));
})();
