// studio2d-r959.test.js - R959 (2026-12-20): минимальная T2I-форма 2D-студии.
//
// Проверяет: разметку формы, использование штатного /v1/images/generations,
// i18n-пары и чистый сборщик тела запроса.
//
// Запуск: node webui/tests/studio2d-r959.test.js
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
const page = read('webui/js/modules/studio2d-page.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('index.html: форма генерации T2I', function () {
    for (const id of [
        'studio2dGenPrompt', 'studio2dGenNegative', 'studio2dGenWidth', 'studio2dGenHeight',
        'studio2dGenSteps', 'studio2dGenCfg', 'studio2dGenSeed', 'studio2dGenCount',
        'studio2dGenModel', 'studio2dGenerateBtn', 'studio2dGenMessage', 'studio2dGenResults'
    ]) {
        assert.ok(html.indexOf('id="' + id + '"') >= 0, 'нет #' + id);
    }
    assert.ok(html.indexOf('data-i18n="studio2d.gen.title"') >= 0, 'нет заголовка генерации');
    assert.ok(html.indexOf('data-i18n="studio2d.gen.generate"') >= 0, 'кнопка генерации не переводится');
});

check('page: штатный /v1/images/generations и сессионные заголовки', function () {
    assert.ok(page.indexOf('/v1/images/generations') >= 0, 'нет клиентского пути генерации');
    assert.ok(page.indexOf('authHeaders') >= 0, 'нет сессионных заголовков');
    assert.ok(page.indexOf('window.Api.getAuthHeaders') >= 0, 'не используется Api.getAuthHeaders');
    assert.ok(page.indexOf('credentials: \'same-origin\'') >= 0, 'нет credentials: same-origin');
    assert.ok(page.indexOf('buildImageRequest') >= 0, 'нет чистого сборщика запроса');
    assert.ok(page.indexOf('imageworker') >= 0, 'форма не ссылается на штатный imageworker');
});

check('i18n: ключи генерации есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const k of [
        'studio2d.gen.title', 'studio2d.gen.hint', 'studio2d.gen.prompt',
        'studio2d.gen.prompt_placeholder', 'studio2d.gen.negative',
        'studio2d.gen.negative_placeholder', 'studio2d.gen.width', 'studio2d.gen.height',
        'studio2d.gen.steps', 'studio2d.gen.cfg', 'studio2d.gen.seed', 'studio2d.gen.count',
        'studio2d.gen.model', 'studio2d.gen.model_placeholder', 'studio2d.gen.generate',
        'studio2d.gen.running', 'studio2d.gen.done', 'studio2d.gen.error',
        'studio2d.gen.error.prompt', 'studio2d.gen.image_alt', 'studio2d.side.generate'
    ]) {
        assert.ok(ruKeys.has(k), 'нет ru перевода: ' + k);
        assert.ok(enKeys.has(k), 'нет en перевода: ' + k);
    }
});

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;
assert.ok(S && typeof S.buildImageRequest === 'function', 'Studio2DPage не экспортирует buildImageRequest');

check('buildImageRequest: нормализация полей и лимитов', function () {
    const r = S.buildImageRequest({
        prompt: ' cat ', negative: ' blur ', width: 500, height: 1000,
        steps: 500, cfg: 99, seed: '', n: 99, model: ' sd:foo '
    });
    assert.strictEqual(r.error, undefined);
    assert.strictEqual(r.prompt, 'cat');
    assert.strictEqual(r.width, 512);
    assert.strictEqual(r.height, 1024);
    assert.strictEqual(r.steps, 100);
    assert.strictEqual(r.cfg, 30);
    assert.strictEqual(r.seed, -1);
    assert.strictEqual(r.n, 8);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(r.body)), {
        prompt: 'cat', size: '512x1024', n: 8, steps: 100,
        cfg_scale: 30, seed: -1, negative_prompt: 'blur', model: 'sd:foo'
    });
});

check('buildImageRequest: границы, пустой промпт и отсутствие лишних полей', function () {
    assert.deepStrictEqual(S.buildImageRequest({ prompt: '  ' }), { error: 'prompt' });
    const small = S.buildImageRequest({ prompt: 'x', width: 10, height: 99999, seed: 42, n: 2 });
    assert.strictEqual(small.width, 64);
    assert.strictEqual(small.height, 4096);
    assert.strictEqual(small.seed, 42);
    assert.strictEqual(small.n, 2);
    assert.strictEqual(small.body.size, '64x4096');
    assert.strictEqual(small.body.negative_prompt, undefined);
    assert.strictEqual(small.body.model, undefined);
    const badSeed = S.buildImageRequest({ prompt: 'x', seed: 'abc', steps: 0, cfg: -5, n: 0 });
    assert.strictEqual(badSeed.seed, -1);
    assert.strictEqual(badSeed.steps, 1);
    assert.strictEqual(badSeed.cfg, 0);
    assert.strictEqual(badSeed.n, 1);
});

console.log('\nPASS=' + passed);
