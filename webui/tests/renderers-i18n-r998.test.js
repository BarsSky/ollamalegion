// renderers-i18n-r998.test.js - R998 (2026-12-20): подписи и подсказки
// карточки модели в renderers.js идут через i18n.
//
// Запуск: node webui/tests/renderers-i18n-r998.test.js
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
const src = read('webui/js/modules/renderers.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(text) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(text))) set.add(m[1]);
    return set;
}

const KEYS = [
    'renderers.backend_status', 'renderers.no_info_yet', 'renderers.no_data_received',
    'renderers.not_loaded', 'renderers.feasible_n_ctx', 'renderers.gguf_max_n_ctx',
    'renderers.feasible_n_ctx_hint', 'renderers.gguf_max_n_ctx_hint', 'renderers.mode',
    'renderers.partial_offload_warning', 'renderers.client_name', 'renderers.copy_client_id',
    'renderers.runtime', 'renderers.family', 'renderers.format', 'renderers.params',
    'renderers.quant'
];

check('renderers.js: подписи модели переводятся через _t()', function () {
    for (const key of KEYS) {
        assert.ok(src.indexOf("'" + key + "'") >= 0, 'нет _t("' + key + '") в renderers.js');
    }
    assert.ok(src.indexOf("'— (не загружена)'") === -1, 'осталась сырая строка «не загружена»');
    assert.ok(src.indexOf("'Имя для клиента'") === -1, 'осталась сырая строка «Имя для клиента»');
});

check('i18n: ключи карточки модели есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of KEYS) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
