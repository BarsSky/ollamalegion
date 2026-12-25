// gguf-caps-moe-r1134.test.js — R1134: MoE/MTP capability в строке возможностей
// модели на диске. Никаких догадок по имени: только поля capabilities из API.
'use strict';
const assert = require('assert');
const path = require('path');

global.window = global;
global.Utils = { escapeHtml: function (s) { return String(s == null ? '' : s); } };
global.I18N = { t: function (key) { return key; } };
global.GgufModule = { _: function (key, fallback) { return fallback || key; } };

require('./gguf-detail-models.js');

const ctx = {
    M: global.GgufModule,
    state: {},
    Utils: global.Utils,
    _: global.GgufModule._,
    loadedHandleFor: function () { return null; },
    renderInventoryNote: function () { return ''; },
    formatElapsedShort: function () { return ''; },
    isUnloadingHandle: function () { return false; },
    unloadingElapsedMs: function () { return 0; },
    unloadingItemFor: function () { return null; },
    renderModelParamsEditor: function () { return ''; },
    lookupRuntimeModel: function () { return null; },
    renderUnloadingCard: function () { return ''; },
    donorContributionHtml: function () { return ''; },
    loadedParamsFor: function () { return null; },
    stripGGUF: function (s) { return s; },
    formatFileSize: function (s) { return String(s); },
    renderParamsEditor: function () { return ''; },
    renderSlotPlanEditor: function () { return ''; },
};
const mod = window.GgufDetailModels(ctx);

const html = mod.renderModelCapsLine({
    capabilities: {
        maxContext: 1048576,
        architecture: 'nemotron_h_moe',
        nLayers: 52,
        kvLayers: 6,
        reasoning: false,
        moe: true,
        expertCount: 128,
        expertUsedCount: 6,
        mtpModel: false,
    },
});
assert.ok(html.indexOf('MoE') !== -1, 'нет MoE в строке возможностей: ' + html);
assert.ok(html.indexOf('128') !== -1, 'не показано число экспертов: ' + html);
assert.ok(html.indexOf('MTP') !== -1, 'нет MTP в строке возможностей: ' + html);
assert.ok(html.indexOf('MTP —') !== -1, 'MTP без слоя должен быть явно —');

const html2 = mod.renderModelCapsLine({
    capabilities: {
        moe: true,
        expertCount: 128,
        mtpModel: true,
        nextnPredictLayers: 1,
    },
});
assert.ok(html2.indexOf('MoE ✓') !== -1, 'MoE должен быть ✓: ' + html2);
assert.ok(html2.indexOf('MTP ✓') !== -1, 'MTP-слой должен быть ✓: ' + html2);

console.log('gguf-caps-moe-r1134: OK');
