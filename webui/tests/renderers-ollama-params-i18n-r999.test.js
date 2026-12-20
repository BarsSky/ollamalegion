// renderers-ollama-params-i18n-r999.test.js - R999 (2026-12-20): подписи и
// описания OLLAMA_PARAMS в renderers.js идут через i18n.
//
// Запуск: node webui/tests/renderers-ollama-params-i18n-r999.test.js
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

const FIELDS = [
    'numGpuLayers', 'contextLength', 'numParallel', 'numThreads', 'batchSize',
    'gpuSplitMode', 'mainGpu', 'lowVram', 'f16kv', 'kvCacheQuant',
    'flashAttention', 'source'
];

check('renderers.js: OLLAMA_PARAMS использует _t для label и desc', function () {
    for (const f of FIELDS) {
        assert.ok(src.indexOf("'params.ollama." + f + ".label'") >= 0, 'нет label-ключа: ' + f);
        assert.ok(src.indexOf("'params.ollama." + f + ".desc'") >= 0, 'нет desc-ключа: ' + f);
    }
    assert.ok(src.indexOf("desc: 'Кол-во слоёв модели на GPU") === -1, 'осталось сырое описание');
});

check('i18n: подписи/описания params.ollama есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const f of FIELDS) {
        for (const suffix of ['.label', '.desc']) {
            const key = 'params.ollama.' + f + suffix;
            assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
            assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
        }
    }
});

console.log('\nPASS=' + passed);
