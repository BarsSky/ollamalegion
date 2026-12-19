// gguf-load-progress-r936.test.js — R936 (2026-12-20).
//
// План WebUI-долга #20: у gguf-load-progress.js (экран прогресса загрузки
// модели) не было ни одного теста. Минимум — разбор ответа
// /api/models/load/progress, переходы «загрузка → готово/ошибка», отмена и
// форматирование времени.
//
// Запуск: node webui/js/modules/gguf-load-progress-r936.test.js
'use strict';

const assert = require('assert');

global.window = global;
require('./gguf-load-progress.js');
const P = global.GgufLoadProgress;

let checks = 0;
function check(name, fn) {
    fn();
    checks++;
    console.log('  ✓ ' + name);
}

check('R936: массив моделей разбирается с временем, размером и процентом', function () {
    const rows = P._parseProgressResponse({
        backend: 'bk-1',
        models: [{
            name: 'gemma-4',
            path: '/app/models/gemma-4.gguf',
            state: 'loading',
            loadingStartedAt: '2026-12-20T00:00:00Z',
            loadingSizeBytes: 1024,
            elapsedMs: 42000,
            loadingProgressPct: 42,
        }],
    });
    assert.strictEqual(rows.length, 1);
    assert.strictEqual(rows[0].name, 'gemma-4');
    assert.strictEqual(rows[0].path, '/app/models/gemma-4.gguf');
    assert.strictEqual(rows[0].state, 'loading');
    assert.strictEqual(rows[0].loadingSizeBytes, 1024);
    assert.strictEqual(rows[0].elapsedMs, 42000);
    assert.strictEqual(rows[0].loadingProgressPct, 42);
});

check('R936: 0% → 42% → 100% не теряется парсером', function () {
    const pcts = [0, 42, 100].map(function (pct) {
        return P._parseProgressResponse({
            models: [{ name: 'gemma-4', state: 'loading', loadingProgressPct: pct }],
        })[0].loadingProgressPct;
    });
    assert.deepStrictEqual(pcts, [0, 42, 100]);
});

check('R936: одиночная модель и состояние loading по умолчанию', function () {
    const rows = P._parseProgressResponse({ name: 'solo', elapsedMs: 0 });
    assert.strictEqual(rows.length, 1);
    assert.strictEqual(rows[0].state, 'loading');
    assert.strictEqual(rows[0].error, '');
});

check('R936: ошибка без state распознаётся как error и сохраняет текст', function () {
    const rows = P._parseProgressResponse({
        models: [{ name: 'broken', error: 'out of VRAM' }],
    });
    assert.strictEqual(rows[0].state, 'error');
    assert.strictEqual(rows[0].error, 'out of VRAM');
});

check('R936: отмена и финальное loaded не теряют состояние', function () {
    const cancelled = P._parseProgressResponse({
        models: [{ name: 'cancelled-one', state: 'cancelled' }],
    });
    const loaded = P._parseProgressResponse({
        models: [{ name: 'done', state: 'loaded', elapsedMs: 100000 }],
    });
    assert.strictEqual(cancelled[0].state, 'cancelled');
    assert.strictEqual(loaded[0].state, 'loaded');
    assert.strictEqual(loaded[0].elapsedMs, 100000);
});

check('R936: массив верхнего уровня и форматирование времени', function () {
    const rows = P._parseProgressResponse([{ name: 'arr', state: 'loading' }]);
    assert.strictEqual(rows.length, 1);
    assert.strictEqual(P._formatElapsed(0), '0s');
    assert.strictEqual(P._formatElapsed(42000), '42s');
    assert.strictEqual(P._formatElapsed(65000), '1m 5s');
});

console.log('\ngguf-load-progress-r936: ' + checks + ' проверок пройдено');
