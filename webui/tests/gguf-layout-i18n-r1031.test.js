// gguf-layout-i18n-r1031.test.js - R1031 (2026-12-20): raw layout strings of
// gguf-detail-models.js moved to i18n keys with fallback-preserving tx().
//
// Run: node webui/tests/gguf-layout-i18n-r1031.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.join(__dirname, '..', '..');
const read = function (p) { return fs.readFileSync(path.join(ROOT, p), 'utf8'); };
const page = read('webui/js/modules/gguf-detail-models.js');
const params = read('webui/js/modules/gguf-detail-params.js');
// R1252: pure layout helpers moved to their own module.
const layout = read('webui/js/modules/gguf-model-layout-helpers.js');
const all = page + '\n' + params + '\n' + layout;
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

const keys = [
    'gguf.layout.enabled', 'gguf.layout.disabled', 'gguf.layout.layers_summary',
    'gguf.layout.label', 'gguf.layout.value_donor', 'gguf.layout.value_local',
    'gguf.layout.degraded_value', 'gguf.layout.degraded_reason',
    'gguf.layout.degraded_title', 'gguf.layout.measured_at',
    'gguf.layout.channel', 'gguf.layout.link_value', 'gguf.layout.link_title',
    'gguf.layout.auto_node', 'gguf.layout.auto_link_value',
    'gguf.layout.auto_link_title', 'gguf.source.request', 'gguf.source.profile',
    'gguf.source.default_profile', 'gguf.source.backend', 'gguf.source_hint.request',
    'gguf.source_hint.profile', 'gguf.source_hint.default_profile',
    'gguf.source_hint.backend', 'gguf.source.effective_default',
    'gguf.ctx.grew_title', 'gguf.ctx.runtime_mismatch_title', 'gguf.ctx.title',
    'gguf.ctx.per_slot_suffix', 'gguf.parallel.title', 'gguf.parallel.value_profile',
    'gguf.parallel.profile_title', 'gguf.slots.title', 'gguf.slots.warn_suffix',
    'gguf.admission.title_limited', 'gguf.admission.title',
    'gguf.admission.title_suffix', 'gguf.kv.unknown_title', 'gguf.kv.fact_title',
    'gguf.kv.profile_value', 'gguf.kv.profile_title',
    'gguf.note.exact_layers', 'gguf.note.estimated_layers',
    'gguf.gpu_layers.ram_suffix', 'gguf.gpu_layers.cpu_title',
    'gguf.gpu_layers.partial_title', 'gguf.gpu_layers.title',
    'gguf.flash_attn.title', 'gguf.mmap.title', 'gguf.split_mode.title',
    'gguf.main_gpu.title', 'gguf.mlock.title', 'gguf.tensor_split.title',
    'gguf.reasoning.on_title', 'gguf.reasoning.off_title', 'gguf.batched.title',
    'gguf.num_predict.ceiling_suffix', 'gguf.num_predict.title',
    'gguf.num_predict.default_known', 'gguf.num_predict.default_unknown',
    'gguf.num_predict.ceiling_clause', 'gguf.quant.title',
    'gguf.window_limit.by_env', 'gguf.window_limit.by_profile',
    'gguf.window_limit.text', 'gguf.window_limit.env_text',
    'gguf.window_limit.env_reason', 'gguf.window_limit.no_limit'
];

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); throw e; }
}

check('layout strings use i18n keys and tile fallback', function () {
    assert.ok(page.indexOf('function tx(key, fallback, vars)') >= 0, 'нет helper tx()');
    for (const key of keys) {
        assert.ok(all.indexOf("'" + key + "'") >= 0, 'модуль не использует ' + key);
    }
});

check('every layout key exists in ru.js and en.js', function () {
    for (const key of keys) {
        assert.ok(ru.indexOf('"' + key + '":') >= 0, 'нет ru ключа ' + key);
        assert.ok(en.indexOf('"' + key + '":') >= 0, 'нет en ключа ' + key);
    }
});

check('English layout strings are not left Russian', function () {
    for (const key of ['gguf.layout.enabled', 'gguf.layout.disabled', 'gguf.layout.channel']) {
        const m = en.match(new RegExp('"' + key.replace(/\./g, '\\.') + '"\\s*:\\s*"([^"]*)"'));
        assert.ok(m && !/[А-Яа-яЁё]/.test(m[1]), key + ' содержит русский текст: ' + (m && m[1]));
    }
});

console.log('\nPASS=' + passed);
