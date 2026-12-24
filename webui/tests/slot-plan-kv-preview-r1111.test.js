// slot-plan-kv-preview-r1111.test.js — R1101/R1111: точный KV-preview по
// раскладке KV (f16/q8_0), а не «процент». Проверяет и SWA-окно: оконные слои
// не растут сверх window.
'use strict';

const assert = require('assert');
const path = require('path');

global.window = global;
require(path.join(__dirname, '..', 'js', 'modules', 'gguf-slot-plan-editor.js'));
const E = global.GgufSlotPlanEditor.create({
    _: function (k, f) { return f || k; },
    tx: function (k, f, vars) {
        if (!f) return k;
        return String(f).replace(/\{(\w+)\}/g, function (m, n) { return vars && vars[n] !== undefined ? String(vars[n]) : m; });
    },
    Utils: { escapeHtml: function (s) { return String(s); } }
});

const shape = { globalPerTokenBytes: 1024, swaPerTokenBytes: 512, window: 4096, exact: true };
const plan = { classes: [
    { name: 'chat', count: 2, ctx: 16384 },
    { name: 'agent', count: 1, ctx: 131072 }
] };
const kv = E.mpSlotPlanKVPreview(plan, shape);
const wantF16 = 2 * (1024 * 16384 + 512 * 4096) + (1024 * 131072 + 512 * 4096);
assert.strictEqual(kv.f16, wantF16, 'f16 KV не совпал с точным расчётом классов');
assert.strictEqual(kv.q8_0, Math.round(wantF16 * 17 / 32), 'q8_0 KV не совпал с отношением 17/32');
assert.strictEqual(kv.exact, true);
assert.strictEqual(E.mpSlotPlanKVPreview(plan, null), null);

const html = E.mpSlotPlanBlockHtml(16384, shape);
assert.ok(/data-kv-global="1024"/.test(html), 'нет data-kv-global');
assert.ok(/data-kv-swa="512"/.test(html), 'нет data-kv-swa');
assert.ok(/data-kv-window="4096"/.test(html), 'нет data-kv-window');

console.log('slot plan KV preview R1111: PASS');
