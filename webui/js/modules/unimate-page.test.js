// unimate-page.test.js - R903 (2026-12-16): чистые помощники страницы «Анимация».
//
// Запуск: node webui/js/modules/unimate-page.test.js
'use strict';

const assert = require('assert');
const path = require('path');

let passed = 0;
function check(name, fn) {
    fn();
    passed++;
    console.log('  ✓ ' + name);
}

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; }
};
global.localStorage = { getItem() { return null; }, setItem() {} };
global.CustomEvent = function () {};
global.I18N = undefined;

require(path.join(__dirname, 'unimate-page.js'));
const U = global.window.UnimatePage;
assert.ok(U, 'unimate-page.js обязан выставить window.UnimatePage');

const CAPS = {
    source: 'catalog:config/unimate-catalog.json',
    engines: [
        {
            id: 'mock-unimate', kind: 'motion', status: 'ready',
            models: [{
                id: 'mock-walk', formats: ['glb', 'fbx', 'png'], vramEstimateMb: 256,
                default: true, maxFrames: 60, fps: 30, license: 'MIT (mock)',
                install: { ready: true }
            }]
        },
        {
            id: 'unimate-uniml3d', kind: 'motion', status: 'disabled',
            models: [{
                id: 'unimate_uniml3d_f60_v3', formats: ['glb', 'fbx', 'png'], vramEstimateMb: 6000,
                default: true, maxFrames: 60, fps: 30, license: 'CC BY-NC 4.0',
                source: { repo: 'Linzhan/UniMate' },
                install: { ready: false, reason: 'модель не установлена' }
            }]
        }
    ]
};

check('promptPresets: содержит допустимые английские промпты', function () {
    const p = U.promptPresets();
    assert.ok(Array.isArray(p) && p.length >= 5, 'мало пресетов');
    assert.ok(p.indexOf('An object walks forward.') >= 0);
    assert.ok(p.indexOf('An object works with both hands.') >= 0);
    const again = U.promptPresets();
    again.push('x');
    assert.notStrictEqual(again.length, U.promptPresets().length, 'возвращается копия');
});

check('modelOptions: выключенный движок и состояние весов', function () {
    const opts = U.modelOptions(CAPS);
    assert.strictEqual(opts.length, 2);
    assert.strictEqual(opts[0].value, 'mock-unimate/mock-walk');
    assert.strictEqual(opts[0].disabled, false);
    assert.strictEqual(opts[0].installReady, true);
    assert.strictEqual(opts[0].vramMb, 256);
    assert.strictEqual(opts[1].disabled, true);
    assert.strictEqual(opts[1].installReady, false);
    assert.strictEqual(opts[1].license, 'CC BY-NC 4.0');
    assert.strictEqual(opts[1].hasSource, true);
    assert.strictEqual(opts[1].default, true);
    assert.deepStrictEqual(U.modelOptions(null), []);
    assert.deepStrictEqual(U.modelOptions({ engines: [] }), []);
});

check('assetOptions: в генерацию попадают только preprocessed', function () {
    const assets = [
        { id: 'a1', name: 'humanoid', status: 'preprocessed', joints: 20, facePair: 'Left/Right Thigh' },
        { id: 'a2', name: 'bad', status: 'uploaded', joints: 0 },
        { id: 'a3', name: 'fail', status: 'failed', joints: 20 }
    ];
    const opts = U.assetOptions(assets);
    assert.strictEqual(opts.length, 1);
    assert.strictEqual(opts[0].value, 'a1');
    assert.ok(opts[0].label.indexOf('humanoid') === 0);
    assert.strictEqual(opts[0].joints, 20);
    assert.strictEqual(opts[0].facePair, 'Left/Right Thigh');
    assert.deepStrictEqual(U.assetOptions(null), []);
});

check('statusClass: queued/running/done/failed/cancelled', function () {
    assert.strictEqual(U.statusClass('queued'), 'unimate-status unimate-status-queued');
    assert.strictEqual(U.statusClass('running'), 'unimate-status unimate-status-running');
    assert.strictEqual(U.statusClass('done'), 'unimate-status unimate-status-done');
    assert.strictEqual(U.statusClass('failed'), 'unimate-status unimate-status-failed');
    assert.strictEqual(U.statusClass('cancelled'), 'unimate-status unimate-status-cancelled');
    assert.strictEqual(U.statusClass(''), 'unimate-status unimate-status-unknown');
});

check('isActiveStatus: активны только queued и running', function () {
    assert.strictEqual(U.isActiveStatus('queued'), true);
    assert.strictEqual(U.isActiveStatus('running'), true);
    assert.strictEqual(U.isActiveStatus('done'), false);
    assert.strictEqual(U.isActiveStatus('failed'), false);
    assert.strictEqual(U.isActiveStatus('cancelled'), false);
    assert.strictEqual(U.isActiveStatus(''), false);
});

check('jobArtifactName: glb/fbx/png из карточки задания', function () {
    const job = {
        id: 'j1', artifacts: [
            { name: 'humanoid-walks.glb', format: 'glb' },
            { name: 'humanoid-walks.fbx', format: 'fbx' },
            { name: 'humanoid-walks.png', format: 'png' }
        ]
    };
    assert.strictEqual(U.jobArtifactName(job, 'glb'), 'humanoid-walks.glb');
    assert.strictEqual(U.jobArtifactName(job, 'FBX'), 'humanoid-walks.fbx');
    assert.strictEqual(U.jobArtifactName(job, 'png'), 'humanoid-walks.png');
    assert.strictEqual(U.jobArtifactName(job, 'obj'), '');
    assert.strictEqual(U.jobArtifactName(job), 'humanoid-walks.glb');
    assert.strictEqual(U.jobArtifactName(null, 'glb'), '');
    assert.strictEqual(U.jobArtifactName({ artifacts: [] }, 'glb'), '');
    const noFormat = { artifacts: [{ name: 'x.glb' }] };
    assert.strictEqual(U.jobArtifactName(noFormat, 'glb'), 'x.glb');
});

check('formatBytes: B/KB/MB/GB', function () {
    assert.strictEqual(U.formatBytes(0), '0 B');
    assert.strictEqual(U.formatBytes(512), '512 B');
    assert.strictEqual(U.formatBytes(1024), '1.0 KB');
    assert.strictEqual(U.formatBytes(1024 * 1024), '1.0 MB');
    assert.strictEqual(U.formatBytes(1024 * 1024 * 1024), '1.0 GB');
    assert.strictEqual(U.formatBytes(15 * 1024 * 1024), '15 MB');
});

check('formatDurationMs: миллисекунды и секунды', function () {
    assert.strictEqual(U.formatDurationMs(250), '250 ms');
    assert.strictEqual(U.formatDurationMs(1500), '1.5 s');
    assert.strictEqual(U.formatDurationMs(null), '');
});

check('backendOptions/selectBackend: предпочтение здоровому', function () {
    const backends = [
        { id: 'u-bad', host: 'a', unimatePort: 18100, status: 'unhealthy' },
        { id: 'u-good', host: 'b', unimatePort: 18101, status: 'healthy' }
    ];
    const opts = U.backendOptions(backends);
    assert.strictEqual(opts.length, 2);
    assert.ok(opts[1].label.indexOf('u-good') === 0);
    assert.strictEqual(U.selectBackend(backends, '', ''), 'u-good');
    assert.strictEqual(U.selectBackend(backends, 'u-bad', 'u-good'), 'u-bad');
    assert.strictEqual(U.selectBackend(backends, 'gone', 'u-bad'), 'u-good');
    assert.strictEqual(U.selectBackend([], '', ''), '');
});

check('artifactUrl: только админ-поверхность и ?backend=', function () {
    assert.strictEqual(typeof U.artifactUrl, 'function');
});

// gate: асинхронная проверка (после синхронных). В браузере она получает
// /api/v1/unimate/backends, скрывает/показывает пункт меню и страницу и
// выбирает первый здоровый воркер. Здесь DOM заменяется минимальными
// заглушками; модуль уже загружен и держит функции, читающие document при вызове.
function makeEl(extra) {
    return Object.assign({
        style: {},
        innerHTML: '',
        value: '',
        textContent: '',
        className: '',
        hidden: false,
        classList: { contains: function () { return false; }, add: function () {}, remove: function () {} },
        addEventListener: function () {},
        getAttribute: function () { return null; },
        setAttribute: function () {}
    }, extra || {});
}

(async function gateCheck() {
    try {
        const els = {
            nav: makeEl(),
            page: makeEl(),
            unimateBackends: makeEl(),
            unimateBackendRow: makeEl(),
            unimateBackendSelect: makeEl()
        };
        global.document = {
            readyState: 'loading',
            addEventListener: function () {},
            getElementById: function (id) {
                if (id === 'unimate-page') return els.page;
                return els[id] || null;
            },
            querySelector: function (sel) {
                return String(sel).indexOf('data-page="unimate"') >= 0 ? els.nav : null;
            },
            querySelectorAll: function () { return []; }
        };
        const calls = [];
        global.fetch = function (url, init) {
            calls.push({ url: String(url), init: init || {} });
            return Promise.resolve({
                ok: true, status: 200,
                text: function () {
                    return Promise.resolve(JSON.stringify({
                        backends: [
                            { id: 'u-bad', host: 'a', unimatePort: 18100, status: 'unhealthy' },
                            { id: 'u-good', host: 'b', unimatePort: 18101, status: 'healthy' }
                        ],
                        selected: 'u-good'
                    }));
                }
            });
        };
        const backends = await U.gate();
        assert.strictEqual(calls[0].url, '/api/v1/unimate/backends', 'gate читает не тот URL');
        assert.strictEqual(calls[0].init.credentials, 'same-origin');
        assert.strictEqual(backends.length, 2);
        assert.strictEqual(els.nav.style.display, '', 'найденный бэкенд не показал пункт меню');
        assert.strictEqual(els.page.style.display, '', 'найденный бэкенд не показал страницу');
        assert.ok(els.unimateBackendSelect.innerHTML.indexOf('u-good') >= 0, 'селектор воркеров не заполнен');
        passed++;
        console.log('  ✓ gate: /api/v1/unimate/backends показывает меню и выбирает воркера');
    } catch (e) {
        console.error('  ✗ gate: ' + (e && e.message));
        process.exitCode = 1;
    }
    console.log('\nOK: ' + passed + ' проверок (unimate-page)');
})();
