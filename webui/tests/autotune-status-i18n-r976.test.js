// autotune-status-i18n-r976.test.js - R976 (2026-12-20): статусы AutoTune-
// бейджей переведены (autotune.js).
//
// Запуск: node webui/tests/autotune-status-i18n-r976.test.js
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
const page = read('webui/js/modules/autotune.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

const KEYS = ['autotune.status.on', 'autotune.status.off_manual', 'autotune.rec_count', 'autotune.manual'];

check('autotune.js: статусы и счётчик идут через t()', function () {
    for (const key of KEYS) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет t("' + key + '") в autotune.js');
    }
    assert.ok(page.indexOf('>AutoTune: ON</span>') < 0, 'статус ON всё ещё сырой');
    assert.ok(page.indexOf('>manual</span>') < 0, 'плашка manual всё ещё сырая');
});

check('i18n: ключи статусов есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

global.window = global;
global.Utils = { escapeHtml: function (s) { return String(s === null || s === undefined ? '' : s); } };
global.AutoTuneHistory = { renderHistoryButton: function (id) { return '<button data-backend="' + id + '">h</button>'; } };
require(path.join(__dirname, '..', 'js', 'i18n', 'en.js'));
const table = global.I18N_EN;
global.I18N = { t: function (key) { return Object.prototype.hasOwnProperty.call(table, key) ? table[key] : key; } };
require(path.join(__dirname, '..', 'js', 'modules', 'autotune.js'));
const A = global.window.AutoTuneUI;

check('EN: статусы ON/OFF/rec/manual рендерятся', function () {
    const off = A.renderBackendAutoTune({
        id: 'b1',
        llamaCpp: { autoTune: {
            autoTuneEnabled: false, overallSeverity: 'warning',
            models: [{ modelName: 'm1', isSubOptimal: true,
                recommendations: [{ severity: 'warning', category: 'kv_cache', message: 'x', suggestion: 'y' }] }]
        } }
    });
    assert.ok(off.indexOf('AutoTune: OFF (manual)') >= 0, 'нет статуса OFF: ' + off.slice(0, 200));
    assert.ok(off.indexOf('1 rec') >= 0, 'нет счётчика rec');

    const on = A.renderBackendAutoTune({
        id: 'b1',
        llamaCpp: { autoTune: { autoTuneEnabled: true, overallSeverity: 'ok', models: [] } }
    });
    assert.ok(on.indexOf('AutoTune: ON') >= 0, 'нет статуса ON');

    const badge = A.renderModelAutoTuneBadge({
        isSubOptimal: true, autoTuneEnabled: false,
        recommendations: [{ severity: 'info', message: 'm', suggestion: 's' }]
    });
    assert.ok(badge.indexOf('>manual</span>') >= 0, 'нет manual-плашки');
});

console.log('\nPASS=' + passed);
