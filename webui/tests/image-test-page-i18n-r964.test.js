// image-test-page-i18n-r964.test.js - R964 (2026-12-20): остаточные строки
// image-test-page.js переведены на imageTest.*; проверяем EN-подписи.
//
// Запуск: node webui/tests/image-test-page-i18n-r964.test.js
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
const page = read('webui/js/modules/image-test-page.js');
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
    'imageTest.surface_a1111', 'imageTest.surface_openai', 'imageTest.surface_native',
    'imageTest.curl_key', 'imageTest.curl_key_from_ui', 'imageTest.curl_key_missing',
    'imageTest.preview_through_balancer', 'imageTest.error.upstream_timeout',
    'imageTest.error.upstream_unavailable', 'imageTest.error.family_mismatch',
    'imageTest.error.unsupported_arch', 'imageTest.error.model_not_loaded',
    'imageTest.error.vram', 'imageTest.error.port_busy', 'imageTest.fmt_sec',
    'imageTest.fmt_min_sec', 'imageTest.job_no_id'
];

check('image-test-page.js: строки идут через t()', function () {
    for (const key of KEYS) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет t("' + key + '") в image-test-page.js');
    }
    assert.ok(page.indexOf('label: \'Нативный') < 0, 'подпись native всё ещё сырая');
    assert.ok(page.indexOf('return s + \' с\'') < 0, 'fmtMs всё ещё сырой');
});

check('i18n: новые ключи imageTest.* есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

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
require(path.join(__dirname, '..', 'js', 'modules', 'image-test-page.js'));
const P = global.window.ImageTestPage.pure;
assert.ok(P, 'image-test-page.js обязан выставить ImageTestPage.pure');

check('EN: surfaceInfo, curlFor, errorHint и fmtMs', function () {
    assert.strictEqual(P.surfaceInfo('native', '', 'host', 18079, 18080).label, 'Native /api/image/generate');
    const curl = P.curlFor(P.surfaceInfo('native', '', 'host', 18079, 18080), { prompt: 'x' }, '');
    assert.ok(curl.indexOf('<key>') >= 0, 'curl без ключа не использует EN-плейсхолдер');
    assert.ok(P.errorHint('cuda out of memory').indexOf('Not enough VRAM') >= 0, 'OOM-подсказка не EN');
    assert.ok(P.errorHint('no image model is loaded').indexOf('No model is loaded') >= 0, 'подсказка загрузки не EN');
    assert.strictEqual(P.fmtMs(0), '0 s');
    assert.strictEqual(P.fmtMs(65000), '1 min 05 s');
});

console.log('\nPASS=' + passed);
