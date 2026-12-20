// media-page-i18n-r963.test.js - R963 (2026-12-20): остаточные строки
// media-page.js переведены на ключи media.*; проверяем реальные EN-подписи.
//
// Запуск: node webui/tests/media-page-i18n-r963.test.js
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
const page = read('webui/js/modules/media-page.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('media-page.js: строки бэкенда и HF-источников идут через t()', function () {
    for (const key of [
        'media.backend_summary', 'media.backend_caps_unavailable', 'media.backend_selected',
        'media.units.mb', 'media.units.gb', 'media.hf.state_ready', 'media.hf.state_pulling',
        'media.hf.state_missing', 'media.hf.state_none', 'media.hf.size_of',
        'media.hf.empty', 'media.hf.no_source', 'media.hf.engine_disabled',
        'media.hf.pull', 'media.hf.cancel', 'media.hf.remove', 'media.hf.badge_ready',
        'media.hf.no_sources', 'media.hf.confirm_remove', 'media.hf.pull_started',
        'media.hf.cancel_requested', 'media.hf.removed'
    ]) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет t("' + key + '") в media-page.js');
    }
    assert.ok(page.indexOf("label: 'готово'") < 0, 'hfState всё ещё содержит сырую строку');
    assert.ok(page.indexOf("badge.textContent = withSource ? (ready + ' из '") < 0, 'бейдж HF не переведён');
});

check('i18n: новые ключи media.* есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of [
        'media.backend_summary', 'media.backend_caps_unavailable', 'media.backend_selected',
        'media.units.mb', 'media.units.gb', 'media.hf.state_ready', 'media.hf.state_pulling',
        'media.hf.state_missing', 'media.hf.state_none', 'media.hf.size_of',
        'media.hf.empty', 'media.hf.no_source', 'media.hf.engine_disabled',
        'media.hf.pull', 'media.hf.cancel', 'media.hf.remove', 'media.hf.badge_ready',
        'media.hf.no_sources', 'media.hf.confirm_remove', 'media.hf.pull_started',
        'media.hf.cancel_requested', 'media.hf.removed'
    ]) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

// Загружаем EN-словарь и проверяем, что чистые помощники отдают EN-подписи.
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
require(path.join(__dirname, '..', 'js', 'i18n', 'en.js'));
const table = global.I18N_EN;
global.I18N = {
    t: function (key, params) {
        let s = Object.prototype.hasOwnProperty.call(table, key) ? table[key] : key;
        if (params && typeof params === 'object') {
            s = String(s).replace(/\{(\w+)\}/g, (m, name) => (params[name] !== undefined ? String(params[name]) : m));
        }
        return s;
    }
};
require(path.join(__dirname, '..', 'js', 'modules', 'media-page.js'));
const M = global.window.MediaPage;
assert.ok(M, 'media-page.js обязан выставить window.MediaPage');

check('EN: formatBytes и hfState', function () {
    assert.strictEqual(M.formatBytes(512 * 1024), '0.5 MB');
    assert.strictEqual(M.formatBytes(10 * 1024 * 1024 * 1024), '10.0 GB');
    assert.strictEqual(M.hfState({ ready: true }).label, 'ready');
    assert.strictEqual(M.hfState({ partials: [{ path: 'a' }] }).label, 'downloading');
    assert.strictEqual(M.hfState({ missing: ['x'] }).label, 'files missing');
    assert.strictEqual(M.hfState({}).label, 'no weights');
});

check('EN: hfModelRows stateLabel и sizeText', function () {
    const rows = M.hfModelRows({
        models: [{
            engine: 'eng', model: 'm', ref: 'eng/m', kind: 'audio', enabled: true,
            source: { repo: 'r', revision: 'main', key: 'k' },
            install: { ready: false, missing: ['a'], totalBytes: 10 * 1024 * 1024 * 1024, installedBytes: 0 }
        }]
    });
    assert.strictEqual(rows[0].stateLabel, 'files missing');
    assert.strictEqual(rows[0].sizeText, '— of 10.0 GB');
});

console.log('\nPASS=' + passed);
