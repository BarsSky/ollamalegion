// gguf-model-sampling-r1092.test.js — R1092 sampling recommendation UI contract.
'use strict';

const assert = require('assert');
global.window = global;
global.Utils = {
    escapeHtml: function (s) {
        return String(s === null || s === undefined ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
    },
    updateGpuLayersBadge: function () {},
    setGpuLayers: function () {},
};
global.I18N = { t: function (key, fallback) { return fallback || key; } };
global.showToast = function (msg, kind) { toasts.push({ msg: msg, kind: kind }); };
const toasts = [];
const apiCalls = [];
global.GgufModule = {
    state: {
        selectedBackendId: 'bk-1',
        registeredBackends: [{ id: 'bk-1', backendType: 'llama_cpp' }],
        detailPane: 'models',
        localModels: [],
        loadedModels: [],
        runtimeModels: {},
        rpcLayout: null,
        workerInfo: null,
        gpuInfo: null,
        diskInventory: {},
        modelProfiles: {},
    },
    _: function (key, fallback) { return fallback || key; },
    stripGGUF: function (n) { return n; },
    formatFileSize: function () { return '-'; },
    formatVramMB: function (n) { return String(n); },
    showToast: function (msg, kind) { toasts.push({ msg: msg, kind: kind }); },
    refreshDetailPane: function () {},
    refreshDetailPanel: function () {},
    currentBackend: function () { return { id: 'bk-1' }; },
};
global.GgufApi = {
    getRuntimeConfigViaBackend: function () { return Promise.resolve({ loaded_models: [] }); },
    listLocalModelsViaBackend: function () { return Promise.resolve({ files: [] }); },
    requestViaBackend: function (backendId, path, opts) {
        apiCalls.push({ backendId: backendId, path: path, method: (opts && opts.method) || 'GET', body: opts && opts.body });
        return Promise.resolve({ status: 'saved' });
    },
};
require('./gguf-detail-models.js');
require('./gguf-detail-params.js');
require('./gguf-detail-settings.js');
require('./gguf-renderer-detail-render.js');
const M = global.GgufModule;
const MODEL = 'gemma-4-E4B-it-Q4_K_M';

function makeEditorDom(samplingValues) {
    const fields = Object.keys(samplingValues || {}).map(function (field) {
        return { getAttribute: function (k) { return k === 'data-sampling-field' ? field : null; }, value: String(samplingValues[field]) };
    });
    const root = {
        querySelectorAll: function (sel) {
            if (sel === '.gguf-mp-field') return [];
            if (sel === '.gguf-mp-sampling-field') return fields;
            return [];
        },
        querySelector: function () { return null; },
        getAttribute: function () { return null; },
        innerHTML: '',
        classList: { add: function () {}, remove: function () {} },
    };
    const selector = '.gguf-mp-editor[data-model="' + MODEL + '"]';
    global.document = {
        querySelector: function (sel) { return sel === selector ? root : null; },
        querySelectorAll: function () { return []; },
        getElementById: function () { return null; },
    };
    return root;
}

const failures = [];
function check(name, cond, detail) {
    if (cond) console.log('  PASS ' + name);
    else { failures.push(name); console.log('  FAIL ' + name + (detail ? ' — ' + detail : '')); }
}
(async function () {
    console.log('=== R1092: sampling recommendations UI ===\n');
    const html = M.renderModelParamsEditor(MODEL, {});
    check('editor has sampling recommendation save button', html.indexOf('data-model-sampling-save="' + MODEL + '"') !== -1);
    check('editor has sampling fields', html.indexOf('data-sampling-field="temperature"') !== -1 &&
        html.indexOf('data-sampling-field="topP"') !== -1 &&
        html.indexOf('data-sampling-field="topK"') !== -1);
    check('editor states no reload for sampling recommendations', html.indexOf('без перезагрузки') !== -1);
    check('editor shows sampling ranges and effects', html.indexOf('0…2') !== -1 &&
        html.indexOf('Nucleus-фильтр') !== -1 && html.indexOf('0…200') !== -1);
    check('editor constrains sampling inputs', html.indexOf('min="0" max="2"') !== -1 &&
        html.indexOf('min="0" max="1"') !== -1 && html.indexOf('min="0" max="200"') !== -1);

    M.state.modelProfiles = {
        gemma: {
            contextLength: 8192,
            recommendedSampling: { temperature: 0.6, topP: 0.95, topK: 20 }
        }
    };
    const fakeModelKey = {
        find: function (profs, name) { return profs[name] || null; },
        profile: function (profs, name) { return profs[name] || null; }
    };
    window.GgufModelKey = fakeModelKey;
    M.state.modelProfiles[MODEL] = { contextLength: 8192, recommendedSampling: { temperature: 0.6, topP: 0.95, topK: 20 } };
    const filled = M.renderModelParamsEditor(MODEL, {});
    check('sampling recommendations survive re-render from profile cache', filled.indexOf('value="0.6"') !== -1 &&
        filled.indexOf('value="0.95"') !== -1 && filled.indexOf('value="20"') !== -1, filled.slice(0, 500));
    const line = M.samplingRecommendationsLineR1092('gemma', null);
    check('model card line shows recommendations', line.indexOf('temperature=0.6') !== -1 && line.indexOf('top_p=0.95') !== -1 && line.indexOf('top_k=20') !== -1, line);
    window.GgufModelKey = { find: function () { return null; }, profile: function () { return null; } };
    const emptyLine = M.samplingRecommendationsLineR1092('unknown', null);
    check('model card line shows not-set state', emptyLine.indexOf('не заданы') !== -1, emptyLine);
    window.GgufModelKey = fakeModelKey;

    const upserts = [];
    global.Api = {
        cppworkerModelProfiles: {
            upsert: async function (model, body) {
                upserts.push({ model: model, body: body });
                return { status: 'ok', model: model, profile: { contextLength: 8192, recommendedSampling: body.recommendedSampling } };
            }
        }
    };
    makeEditorDom({ temperature: 0, topP: 0.95, topK: 20 });
    const ok = await M.saveSamplingRecommendationsR1092(MODEL);
    check('saveSamplingRecommendations returns true', ok === true);
    check('save uses PUT only (one upsert, no apply)', upserts.length === 1 && upserts[0].body.recommendedSampling.temperature === 0 &&
        upserts[0].body.recommendedSampling.topP === 0.95 && upserts[0].body.recommendedSampling.topK === 20);
    makeEditorDom({ temperature: '', topP: '', topK: '' });
    await M.saveSamplingRecommendationsR1092(MODEL);
    check('empty recommendation inputs clear with null', upserts.length === 2 && upserts[1].body.recommendedSampling === null);

    makeEditorDom({ temperature: 2.5, topP: 0.9, topK: 20 });
    const badRange = M.collectSamplingRecommendationsR1092(MODEL);
    check('out-of-range temperature is rejected before save', badRange && !!badRange.error &&
        badRange.error.indexOf('0…2') !== -1 && badRange.error.indexOf('2.5') !== -1, badRange && badRange.error);
    const badSave = await M.saveSamplingRecommendationsR1092(MODEL);
    check('invalid recommendation is not sent', badSave === false && upserts.length === 2);

    makeEditorDom({ temperature: 0.7, topP: 0.9, topK: 20.5 });
    const badInt = M.collectSamplingRecommendationsR1092(MODEL);
    check('fractional top_k is rejected', badInt && !!badInt.error && badInt.error.indexOf('целым') !== -1, badInt && badInt.error);

    console.log('\nRESULT: ' + (failures.length ? 'FAIL (' + failures.length + ')' : 'PASS'));
    process.exit(failures.length ? 1 : 0);
})().catch(function (e) {
    console.error(e && e.stack ? e.stack : e);
    process.exit(1);
});
