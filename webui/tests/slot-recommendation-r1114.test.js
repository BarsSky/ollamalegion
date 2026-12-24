// slot-recommendation-r1114.test.js — R1114: рекомендация окон с headroom,
// p50/p95/p99/max и честным расчётом вместимости пула.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

global.window = global;
require(path.join(__dirname, '..', 'js', 'modules', 'gguf-slot-plan-editor.js'));
function makeEditor() {
    return global.GgufSlotPlanEditor.create({
        _: function (k, f) { return f || k; },
        tx: function (k, f, vars) {
            if (!f) return k;
            return String(f).replace(/\{(\w+)\}/g, function (m, n) {
                return vars && vars[n] !== undefined ? String(vars[n]) : m;
            });
        },
        Utils: { escapeHtml: function (s) { return String(s); } }
    });
}
const E = makeEditor();
const demand = {
    samples: 35,
    promptTokens: { p50: 38180, p95: 50966, p99: 52400, max: 52496 },
    outputBudget: { p50: 16384, p95: 16384, p99: 16384, max: 16384 },
    need: { p50: 54565, p95: 67351, p99: 68582, max: 68881 }
};
const plan = {
    total_ctx: 262144,
    reserve: 0,
    classes: [
        { name: 'agent1', count: 1, ctx: 131072 },
        { name: 'agent2', count: 1, ctx: 98304 },
        { name: 'chat1', count: 1, ctx: 8192 },
        { name: 'chat2', count: 1, ctx: 8192 },
        { name: 'chat3', count: 1, ctx: 8192 },
        { name: 'chat4', count: 1, ctx: 8192 }
    ]
};

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('R1114: p95 + 2% headroom для архива даёт 68864 и 3 слота', () => {
    const r = E.mpSlotPlanRecommendR1114(plan, demand, {
        targetChannels: 3, percentile: 'p95', headroomPercent: 2
    });
    assert.ok(r.ok, JSON.stringify(r));
    assert.strictEqual(r.need, 67351);
    assert.strictEqual(r.headroom, 1348);
    assert.strictEqual(r.classCtx, 68864);
    assert.strictEqual(r.fit, 3);
    assert.strictEqual(r.fits, true);
    assert.strictEqual(r.applyCount, 3);
    assert.strictEqual(r.currentCovered, 2);
});

check('R1114: цель 4 канала не влезает и явно сообщает предел', () => {
    const r = E.mpSlotPlanRecommendR1114(plan, demand, {
        targetChannels: 4, percentile: 'p95', headroomPercent: 2
    });
    assert.ok(r.ok);
    assert.strictEqual(r.fit, 3);
    assert.strictEqual(r.fits, false);
    assert.strictEqual(r.applyCount, 3);
    assert.ok(r.warnings.some(function (w) { return w.indexOf('3') !== -1 && w.indexOf('4') !== -1; }), r.warnings.join('|'));
});

check('R1114: p50 и округление вверх до 256', () => {
    const r = E.mpSlotPlanRecommendR1114(plan, demand, {
        targetChannels: 4, percentile: 'p50', headroomPercent: 2
    });
    assert.ok(r.ok);
    assert.strictEqual(r.need, 54565);
    assert.strictEqual(r.headroom, 1092);
    assert.strictEqual(r.classCtx, 55808);
    assert.strictEqual(r.fit, 4);
    assert.strictEqual(r.applyCount, 4);
});

check('R1114: manual fallback без наблюдений и минимальный headroom 256', () => {
    const r = E.mpSlotPlanRecommendR1114(plan, null, {
        targetChannels: 1, manualPrompt: 1000, manualOutput: 2048
    });
    assert.ok(r.ok);
    assert.strictEqual(r.source, 'manual');
    assert.strictEqual(r.need, 3049);
    assert.strictEqual(r.headroom, 256);
    assert.strictEqual(r.classCtx, 3328);
    assert.ok(r.warnings.some(function (w) { return w.indexOf('ручн') !== -1 || w.indexOf('manual') !== -1; }), r.warnings.join('|'));
});

check('R1114: без demand и без ручных данных — понятная ошибка', () => {
    const r = E.mpSlotPlanRecommendR1114(plan, null, { manualPrompt: 0, manualOutput: 0 });
    assert.strictEqual(r.ok, false);
    assert.strictEqual(r.noData, true);
});

check('R1114: HTML-блок отдельный и содержит demand/управление', () => {
    const html = E.mpSlotPlanBlockHtml(16384, null, demand);
    assert.ok(html.indexOf('data-mp-slotplan-recommend') !== -1);
    assert.ok(html.indexOf('data-mp-slotplan-demand=') !== -1);
    assert.ok(html.indexOf('data-mp-slotplan-rec-percentile') !== -1);
    assert.ok(html.indexOf('data-mp-slotplan-rec-headroom') !== -1);
    assert.ok(html.indexOf('data-mp-slotplan-rec-apply') !== -1);
    assert.ok(html.indexOf('Рекомендация по окнам') !== -1);
});

check('R1114: i18n-ключи есть в обеих локалях', () => {
    const root = path.resolve(__dirname, '..');
    const ru = fs.readFileSync(path.join(root, 'js', 'i18n', 'ru.js'), 'utf8');
    const en = fs.readFileSync(path.join(root, 'js', 'i18n', 'en.js'), 'utf8');
    ['gguf.mp_slot_rec_title', 'gguf.mp_slot_rec_headroom', 'gguf.mp_slot_rec_no_fit',
     'gguf.mp_slot_rec_apply', 'gguf.mp_slot_rec_no_data'].forEach(function (key) {
        assert.ok(ru.indexOf('"' + key + '"') !== -1, 'нет ru ' + key);
        assert.ok(en.indexOf('"' + key + '"') !== -1, 'нет en ' + key);
    });
});

console.log('\nslot recommendation R1114: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
