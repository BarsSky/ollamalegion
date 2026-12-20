// autotune-history-r968.test.js - R968 (2026-12-20): история AutoTune —
// перевод видимых строк и исполняющая проверка рендера/кнопки.
//
// Запуск: node webui/tests/autotune-history-r968.test.js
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
const page = read('webui/js/modules/autotune_history.js');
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
    'autotune.history.type.triggered', 'autotune.history.type.succeeded',
    'autotune.history.type.failed', 'autotune.history.type.circuit',
    'autotune.history.loading', 'autotune.history.failed', 'autotune.history.empty',
    'autotune.history.stats', 'autotune.history.refresh', 'autotune.history.view',
    'autotune.history.title'
];

check('autotune_history.js: видимые строки идут через t()', function () {
    for (const key of KEYS) {
        assert.ok(page.indexOf("'" + key + "'") >= 0, 'нет t("' + key + '") в autotune_history.js');
    }
    assert.ok(page.indexOf('>📜 View History</button>') < 0, 'кнопка истории всё ещё сырая');
    assert.ok(page.indexOf('Loading history…') < 0 ||
        page.indexOf("t('autotune.history.loading'") >= 0, 'загрузка истории не переведена');
});

check('i18n: ключи autotune.history.* есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

global.window = global;
global.document = {
    addEventListener() {},
    getElementById() { return null; },
    createElement() { return { style: {}, addEventListener() {} }; }
};
global.Utils = undefined;
require(path.join(__dirname, '..', 'js', 'i18n', 'en.js'));
const table = global.I18N_EN;
global.I18N = {
    t: function (key) {
        return Object.prototype.hasOwnProperty.call(table, key) ? table[key] : key;
    }
};
require(path.join(__dirname, '..', 'js', 'modules', 'autotune_history.js'));
const A = global.window.AutoTuneHistory;
assert.ok(A, 'autotune_history.js обязан выставить window.AutoTuneHistory');

check('EN: кнопка истории и запись таймлайна', function () {
    const btn = A.renderHistoryButton('b1', 'c1');
    assert.ok(btn.indexOf('View History') >= 0, 'кнопка истории не EN: ' + btn);
    assert.ok(btn.indexOf('data-backend="b1"') >= 0 && btn.indexOf('data-container="c1"') >= 0, 'атрибуты кнопки потеряны');

    const html = A.renderEntry({
        type: 'autotune_reload_succeeded', severity: 'ok',
        timestamp: '2026-12-20T00:00:00Z', model: 'm1', message: 'done <ok>'
    });
    assert.ok(html.indexOf('Reload succeeded') >= 0, 'тип события не EN: ' + html);
    assert.ok(html.indexOf('done &lt;ok&gt;') >= 0, 'сообщение не экранировано: ' + html);
    assert.strictEqual(A.fetchHistory.length, 2, 'fetchHistory API изменился');
});

console.log('\nPASS=' + passed);
