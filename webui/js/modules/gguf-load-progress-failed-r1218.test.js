// gguf-load-progress-failed-r1218.test.js — R1218.
//
// cppworker reports /api/models/load/progress terminal failures as
// state="failed", but the WebUI renderer only knew state="error". A real load
// failure therefore kept the spinner and "Загружается" row forever.
'use strict';

const assert = require('assert');
global.window = global;
require('./gguf-load-progress.js');

const rows = global.GgufLoadProgress._parseProgressResponse({
    backend: 'cppworker-gpu',
    models: [{
        name: 'Qwen4',
        state: 'failed',
        error: 'operator load: nCpuMoe feature is disabled',
        elapsedMs: 1200,
    }],
});
assert.strictEqual(rows.length, 1);
assert.strictEqual(rows[0].state, 'error',
    'failed progress state must become a terminal error: ' + JSON.stringify(rows[0]));
assert.strictEqual(rows[0].error, 'operator load: nCpuMoe feature is disabled');
console.log('gguf-load-progress-failed-r1218.test.js: OK');
