// gguf-loaded-chips-r162.test.js — R162 (2026-10-17): чипы карточки загруженной
// модели показывают ФАКТ инстанса, а не устаревший runtime-документ, и называют
// расхождение с намерением оператора.
//
// ЖИВЫЕ ДЕФЕКТЫ, которые закрывает тест (нашёл инструмент, дошедший до чипов):
//   1. Воркер сообщал инстанс с окном 8192 и 38 слоями на GPU, а чип показывал
//      32768 и 19/42: предпочтение отдавалось runtime-документу (state.runtimeModels),
//      который к тому моменту устарел. Оператор видел числа, которых в инстансе нет.
//   2. R155 («окно больше профиля») не мог сработать ВООБЩЕ: намерение оператора
//      бралось из m.parameters.contextLength.value, а воркер это поле не отдаёт —
//      сравнивать было не с чем. Теперь намерение берётся из state.modelProfiles.
//
// КОНТРФАКТУАЛЬНОСТЬ: первый блок падает на старом коде (чип показал бы 32768);
// второй падает на старом коде (стрелки бы не было при любых данных).
//
// Запуск: node webui/js/modules/gguf-loaded-chips-r162.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

global.window = global;
global.Utils = {
    escapeHtml: function (s) {
        return String(s === null || s === undefined ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
    },
};
global.I18N = { t: function (key) { return key; } };
global.formatFileSize = function (n) { return String(n) + ' B'; };

function freshState(over) {
    return Object.assign({
        selectedBackendId: 'bk-1',
        registeredBackends: [{ id: 'bk-1', backendType: 'llama_cpp' }],
        detailPane: 'loaded',
        detailLoading: false,
        detailError: null,
        localModels: [],
        loadedModels: [],
        runtimeModels: {},
        modelProfiles: {},
        rpcLayout: null,
        workerInfo: null,
        gpuInfo: null,
        diskInventory: {},
        loadingModels: {},
        unloadingModels: {},
    }, over || {});
}

// МОДУЛЬ ГРУЗИМ ОДИН РАЗ и дальше меняем ОДИН И ТОТ ЖЕ объект состояния.
// Рендерер захватывает state при инициализации; подмена объекта (как в первой
// версии этого теста) не доезжает до кода — тесты начинают проверять чужое
// состояние и падают на собственной изоляции, а не на поведении продукта.
let MODULE = null;
const STATE = freshState();

function resetState(over) {
    Object.keys(STATE).forEach(function (k) { delete STATE[k]; });
    Object.assign(STATE, freshState(over));
    return STATE;
}

function loadModule() {
    if (MODULE) return MODULE;
    resetState({});
    global.GgufModule = {
        state: STATE,
        _: function (key, fallback) { return fallback || key; },
    };
    // R692: правило «имя модели → ключ профиля» (window.GgufModelKey) живёт в
    // helpers и грузится раньше потребителей — как в index.html. Без загрузки
    // helpers профиль не находится по имени файла, и R155-стрелки нет.
    require('./gguf-renderer-helpers.js');
    // R656: таб Models вынесен в gguf-detail-models.js — грузим до detail-render.
require('./gguf-detail-models.js');
require('./gguf-detail-params.js');
require('./gguf-detail-settings.js');
require('./gguf-renderer-detail-render.js');
    MODULE = global.GgufModule;
    assert.ok(typeof MODULE.renderLoadedPane === 'function', 'renderLoadedPane не экспортирован');
    return MODULE;
}

const results = [];

function check(name, fn) {
    try {
        fn();
        results.push({ ok: true, name: name });
    } catch (e) {
        results.push({ ok: false, name: name, err: e });
    }
}

function paneFor(over) {
    const M = loadModule();
    resetState(over);
    return M.renderLoadedPane();
}

function chipText(pane, label) {
    const re = new RegExp('>' + label + '=([^<]*)<');
    const m = pane.match(re);
    return m ? m[1] : null;
}

function chipTitle(pane, label) {
    // Подсказка идёт в title у того же span.
    const re = new RegExp('title="([^"]*)"[^>]*>' + label + '=');
    const m = pane.match(re);
    return m ? m[1] : null;
}

// ── 1. ФАКТ главнее устаревшего runtime-документа ───────────────────────────
check('факт инстанса (8192/38) побеждает устаревший runtime (32768/19)', function () {
    const pane = paneFor(freshState({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            path: '/app/models/gemma-4-E4B-it-Q4_K_M.gguf',
            context_size: 8192,
            context_per_seq: 4096,
            gpu_layers: 38,
            n_layers: 42,
            kv_cache_type: 'q4_0',
        }],
        runtimeModels: {
            'gemma-4-E4B-it-Q4_K_M': { context_size: 32768, gpu_layers: 19, n_layers: 42 },
        },
    }));
    const ctx = chipText(pane, 'ctx');
    assert.ok(ctx && ctx.indexOf('8192') === 0, 'ctx должен показывать ФАКТ 8192, получено: ' + ctx);
    assert.ok(ctx.indexOf('runtime 32768') > 0, 'расхождение с runtime-документом должно быть НАЗВАНО, получено: ' + ctx);
    const layers = chipText(pane, 'gpu_layers');
    assert.ok(layers && layers.indexOf('38/42') === 0, 'слои: ожидали 38/42, получено: ' + layers);
});

// ── 2. R158: частичная выгрузка подписана словами ───────────────────────────
check('частичная выгрузка: 38/42 (в RAM 4) и объяснение в подсказке', function () {
    const pane = paneFor(freshState({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            context_size: 8192,
            gpu_layers: 38,
            n_layers: 42,
        }],
    }));
    const v = chipText(pane, 'gpu_layers');
    assert.strictEqual(v, '38/42 (в RAM 4)', 'получено: ' + v);
    const t = chipTitle(pane, 'gpu_layers');
    assert.ok(t && t.indexOf('Частичная выгрузка') === 0, 'подсказка должна объяснять частичную выгрузку');
});

// ── 3. R155: окно больше профиля — стрелка и честная причина ────────────────
check('R155: факт 22016 против профиля 8192 — стрелка и объяснение', function () {
    const pane = paneFor(freshState({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            context_size: 22016,
            context_per_seq: 11008,
            gpu_layers: 42,
            n_layers: 42,
        }],
        modelProfiles: {
            'gemma-4-E4B-it-Q4_K_M': { contextLength: 8192 },
        },
    }));
    const ctx = chipText(pane, 'ctx');
    assert.ok(ctx && ctx.indexOf('22016') === 0, 'ctx: ожидали факт 22016, получено: ' + ctx);
    assert.ok(ctx.indexOf('↑') > 0, 'R155: окно больше профиля — обязана быть стрелка, получено: ' + ctx);
    const t = chipTitle(pane, 'ctx');
    assert.ok(t && t.indexOf('22016') > 0 && t.indexOf('8192') > 0,
        'подсказка обязана называть оба числа (факт и профиль), получено: ' + t);
    assert.ok(t.indexOf('запрос') > 0 || t.indexOf('параметр') > 0,
        'подсказка обязана называть причину, получено: ' + t);
});

// ── 4. Нет расхождения — нет стрелки и нет домыслов ─────────────────────────
check('факт равен профилю: ни стрелки, ни пометки runtime', function () {
    const pane = paneFor(freshState({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            context_size: 8192,
            context_per_seq: 4096,
            gpu_layers: 42,
            n_layers: 42,
        }],
        modelProfiles: { 'gemma-4-E4B-it-Q4_K_M': { contextLength: 8192 } },
    }));
    const ctx = chipText(pane, 'ctx');
    assert.strictEqual(ctx, '8192 (4096/slot)', 'получено: ' + ctx);
});

// ── 5. Намерения нет вовсе — стрелки быть не должно (не выдумываем) ─────────
check('нет профиля и нет параметров — стрелки нет', function () {
    const pane = paneFor(freshState({
        loadedModels: [{ name: 'm', context_size: 65536, gpu_layers: 42, n_layers: 42 }],
    }));
    const ctx = chipText(pane, 'ctx');
    assert.ok(ctx && ctx.indexOf('↑') < 0, 'без намерения стрелка была бы домыслом, получено: ' + ctx);
});

// ── 6. Раскладка по устройствам главнее поля gpu_layers ─────────────────────
// ЖИВОЙ СЛУЧАЙ 2026-10-17: чип показывал «0/42 — модель целиком на CPU», хотя
// воркер сообщал device_layers_exact с 42 слоями на CUDA0. Ложное предупреждение
// отправляет оператора искать несуществующую проблему.
check('device_layers_exact главнее gpu_layers=0 (не пугать «целиком на CPU»)', function () {
    const pane = paneFor(freshState({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            context_size: 8192,
            gpu_layers: 0,
            n_layers: 42,
            device_layers_exact: [
                { device: 'CPU', from: 0, to: 0, count: 1 },
                { device: 'CUDA0', from: 1, to: 42, count: 42 },
            ],
        }],
    }));
    const v = chipText(pane, 'gpu_layers');
    assert.strictEqual(v, '42/42', 'ожидали 42/42 из device_layers_exact, получено: ' + v);
    const t = chipTitle(pane, 'gpu_layers');
    assert.ok(t && t.indexOf('CPU') < 0, 'не должно быть предупреждения «целиком на CPU»');
});

check('R182: layout_degraded=true даёт чип «раскладка=НЕ применена»', function () {
    const pane = paneFor({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            state: 'loaded',
            layout_degraded: true,
            layout_degraded_reason: 'узлы 192.0.2.10:50052 переданы в мост, но ни один не стал устройством модели',
            device_layers_exact: [{ device: 'CUDA0', count: 42 }, { device: 'CPU', count: 1 }],
        }],
    });
    const v = chipText(pane, 'раскладка');
    assert.strictEqual(v, 'НЕ применена', 'чип должен назвать деградацию, получено: ' + JSON.stringify(v));
    const title = chipTitle(pane, 'раскладка');
    assert.ok(title && title.indexOf('192.0.2.10') >= 0,
        'в подсказке должна быть ПРИЧИНА с адресом узла, получено: ' + JSON.stringify(title));
});

check('R182: без деградации чипа «раскладка» нет', function () {
    const pane = paneFor({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            state: 'loaded',
            device_layers_exact: [{ device: 'CUDA0', count: 42 }, { device: 'CPU', count: 1 }],
        }],
    });
    assert.strictEqual(chipText(pane, 'раскладка'), null, 'ложное предупреждение о деградации недопустимо');
});

// ── 8. R906.3: слоты модели и допуск балансера — разные числа ───────────────
check('R906.3: профиль parallel изменён, но модель не перезагружена — чип предупреждает', function () {
    const pane = paneFor(freshState({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            parallel: 1,
            maxSlots: 1,
        }],
        modelProfiles: {
            'gemma-4-E4B-it-Q4_K_M': { parallel: 2 },
        },
    }));
    const v = chipText(pane, 'parallel');
    assert.ok(v && v.indexOf('1') === 0, 'parallel должен показывать факт загруженной модели: ' + v);
    assert.ok(v && v.indexOf('нужен reload') >= 0, 'без пометки о reload оператор не знает, почему настройка не применилась: ' + v);
    const t = chipTitle(pane, 'parallel');
    assert.ok(t && t.indexOf('parallel=2') >= 0 && t.indexOf('parallel=1') >= 0,
        'подсказка обязана назвать и профиль, и загруженный факт: ' + t);
});

check('R906.3: admission показывает effective/слоты и объясняет, что лимит применяется сразу', function () {
    const pane = paneFor(freshState({
        registeredBackends: [{
            id: 'bk-1',
            backendType: 'llama_cpp',
            runtimeModelSlots: 2,
            effectiveMaxConcurrentRequests: 1,
            maxConcurrentReqs: 1,
        }],
        loadedModels: [{ name: 'gemma-4-E4B-it-Q4_K_M', parallel: 2, maxSlots: 2 }],
    }));
    const v = chipText(pane, 'admission');
    assert.strictEqual(v, '1/2', 'admission должен показывать effective/слоты, получено: ' + v);
    const t = chipTitle(pane, 'admission');
    assert.ok(t && t.indexOf('применяется сразу') >= 0 && t.indexOf('reload') >= 0,
        'подсказка должна различать немедленный лимит и reload слотов: ' + t);
});

// ── 9. R927: слоты max_slots и низкое окно на клиента ──────────────────────
check('R927: max_slots < parallel показывает slots и предупреждает о низком окне', function () {
    const pane = paneFor(freshState({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            parallel: 2,
            maxSlots: 1,
            context_per_seq: 512,
            batched_parallel: false,
        }],
    }));
    assert.strictEqual(chipText(pane, 'slots'), '2/1',
        'slots должен показать «по конфигу / обслуживается»');
    const t = chipTitle(pane, 'slots');
    assert.ok(t && t.indexOf('max_slots') >= 0 && t.indexOf('batched') >= 0,
        'подсказка slots обязана назвать max_slots и batched-планировщик: ' + t);
    assert.ok(pane.indexOf('gguf-low-per-slot') >= 0,
        'нет предупреждения о низком окне на одного клиента');
    assert.ok(pane.indexOf('меньше 1024') >= 0,
        'предупреждение не объясняет порог 1024 токенов');
});

check('R927: при max_slots == parallel предупреждения нет', function () {
    const pane = paneFor(freshState({
        loadedModels: [{
            name: 'gemma-4-E4B-it-Q4_K_M',
            parallel: 2,
            maxSlots: 2,
            context_per_seq: 4096,
            batched_parallel: true,
        }],
    }));
    assert.strictEqual(chipText(pane, 'slots'), '2/2');
    assert.strictEqual(pane.indexOf('gguf-low-per-slot'), -1,
        'при нормальном окне на слот предупреждение не нужно');
});

// ── 10. R930: счётчик незавершённых загрузок в шапке ───────────────────────
check('R930: в шапке выбранного бэкенда есть счётчик orphan-загрузок', function () {
    const M = loadModule();
    resetState({
        orphanDownloads: [
            { filename: 'z-image/ae.safetensors.download', size: 2048 },
            { filename: 'cut.gguf', size: 1024 },
        ],
    });
    global.GgufApi = global.GgufApi || {
        buildBackendWorkerUrl: function () { return 'http://worker.test:18092'; },
    };
    const html = M.renderDetailHeader({ id: 'bk-1', host: 'worker.test', status: 'healthy' });
    assert.ok(html.indexOf('id="ggufOrphanSummarySlot"') >= 0, 'нет слота счётчика в шапке');
    assert.ok(html.indexOf('id="ggufOrphanSummary"') >= 0, 'нет кнопки-счётчика незавершённых загрузок');
});

check('R930: без orphan-файлов счётчик в шапке не рисуется', function () {
    const M = loadModule();
    resetState({ orphanDownloads: [] });
    global.GgufApi = global.GgufApi || {
        buildBackendWorkerUrl: function () { return 'http://worker.test:18092'; },
    };
    const html = M.renderDetailHeader({ id: 'bk-1', host: 'worker.test', status: 'healthy' });
    assert.strictEqual(html.indexOf('id="ggufOrphanSummary"'), -1,
        'при отсутствии orphan-файлов кнопка не нужна');
});

// ── 11. R933: раскладка/блокировка как факт загрузки ───────────────────────
check('R933: split_mode, main_gpu, mlock и tensor_split видны в карточке', function () {
    const pane = paneFor({
        loadedModels: [{
            name: 'qwen-r933',
            split_mode: 1,
            main_gpu: 0,
            use_mlock: true,
        }],
        runtimeModels: {
            'qwen-r933': {
                tensor_split: [0.6, 0.4],
            },
        },
    });
    assert.strictEqual(chipText(pane, 'split_mode'), 'LAYER');
    assert.strictEqual(chipText(pane, 'main_gpu'), '0');
    assert.strictEqual(chipText(pane, 'mlock'), 'on');
    assert.strictEqual(chipText(pane, 'tensor_split'), '0.6, 0.4');
});

// ── 12. R493/R933: один golden-файл проверяет Go- и WebUI-стороны ─────────
const GOLDEN_MODELS = JSON.parse(fs.readFileSync(path.join(
    __dirname, '..', '..', '..',
    'internal', 'balancer', 'contract', 'testdata', 'cppworker_golden', 'models_loaded.json'
), 'utf8'));

check('R493/R933: golden /api/models исполняется UI-парсерами', function () {
    const M = loadModule();
    const model = GOLDEN_MODELS.models[0];
    resetState({ loadedModels: [model] });

    const facts = M.paramFact({ factKeys: ['advanced.n_ubatch'] }, model, {});
    assert.strictEqual(facts, 512, 'вложенный advanced.n_ubatch не прочитан из golden');

    const flags = M.buildLoadedFlags(model, {});
    const byLabel = {};
    flags.forEach(function (f) { byLabel[f.label] = f.value; });
    assert.strictEqual(byLabel.split_mode, 'LAYER');
    assert.strictEqual(byLabel.main_gpu, '0');
    assert.strictEqual(byLabel.mlock, 'on');

    const editor = M.renderModelParamsEditor(model.name, M.loadedParamsFor(model, {}), {
        source: 'loaded', model: model, runtime: {},
    });
    assert.ok(editor.indexOf('512') !== -1,
        'значение advanced.n_ubatch не попало в редактор параметров');
});

// ── 13. R936: процент чтения весов виден в карточке загрузки ───────────────
check('R936: loadingProgressPct доезжает до карточки загрузки', function () {
    const pane = paneFor({
        loadedModels: [],
        loadingModels: {
            'bk-1': [{
                name: 'loading-r936',
                state: 'loading',
                elapsedMs: 1000,
                loadingProgressPct: 42,
            }],
        },
    });
    assert.ok(pane.indexOf('42%') !== -1, 'процент загрузки не отрисован: ' + pane);
});

// ── 14. R937: единая таблица псевдонимов фактов ────────────────────────────
check('R937: paramFact читает gpu_layers_actual и flash_attn_type через таблицу', function () {
    const M = loadModule();
    const fields = global.window.GgufModelFields;
    assert.ok(fields && Array.isArray(fields.fields('gpuLayers')), 'нет GgufModelFields');
    assert.ok(fields.fields('gpuLayers').indexOf('gpu_layers_actual') !== -1);
    const gpuSpec = M.MODEL_PARAM_SPECS.find(function (s) { return s.field === 'numGpuLayers'; });
    const faSpec = M.MODEL_PARAM_SPECS.find(function (s) { return s.field === 'flashAttn'; });
    assert.ok(gpuSpec && faSpec);
    assert.strictEqual(M.paramFact(gpuSpec, { gpu_layers_actual: 20 }, {}), 20);
    assert.strictEqual(M.paramFact(faSpec, { flash_attn_type: 1 }, {}), 1);
});

let failed = 0;
console.log('');
results.forEach(function (r) {
    console.log((r.ok ? '  PASS  ' : '  FAIL  ') + r.name + (r.ok ? '' : '\n        ' + r.err.message));
    if (!r.ok) failed++;
});
console.log('\n' + (failed === 0 ? 'RESULT: PASS' : 'RESULT: FAIL (' + failed + ')'));
process.exit(failed === 0 ? 0 : 1);
