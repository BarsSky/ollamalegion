// training-engines-r845.test.js — R845: витрина движков на странице «Обучение».
//
// ЗАЧЕМ БЕЗ БРАУЗЕРА. Всё, что решает «какие движки показать, как назвать статус
// и что написать в итоге dry-run», — чистые функции над ответом воркера. Их
// ломают данные: планируемый движок без скрипта, отсутствующий Python-пакет,
// dry-run с проблемами и предупреждениями.
//
// ЖИВОЙ ДЕФЕКТ, КОТОРЫЙ ТЕСТ СТЕРЕЖЁТ. Статус `planned` нельзя показывать как
// «готов» и нельзя прятать: оператор должен видеть, что движок объявлен, но
// недоступен, — иначе первый же клик по карточке упирается в 503.
//
// Запуск: node webui/tests/training-engines-r845.test.js
'use strict';

const assert = require('assert');
const path = require('path');

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}

// Окружение модуля: readyState = 'loading' — init() не запускается, экспорт
// чистых помощников остаётся доступным.
global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; }
};
global.localStorage = { getItem() { return null; }, setItem() {} };
global.CustomEvent = function () {};
global.I18N = undefined;

require(path.join(__dirname, '..', 'js', 'modules', 'training-page.js'));
const TrainingPage = global.window.TrainingPage;
assert.ok(TrainingPage, 'training-page.js обязан выставить window.TrainingPage');

// Реальный ответ GET /api/train/engines (R845) — форма из internal/trainrun.
const ENGINES = {
    active: 'sft-qlora',
    total: 3,
    ready: 2,
    engines: [
        {
            id: 'sft-qlora', title: 'SFT-QLoRA (адаптер 4-bit)', kind: 'train',
            teaches: 'Как научить модель стилю, не переучивая её целиком.',
            status: 'ready', statusNote: '', custom: false, active: true,
            dataset: { formats: ['messages', 'prompt', 'text'], minExamples: 1, example: '{"messages":[]}' },
            params: [], command: ['python3', '{{script}}'], artifacts: ['adapter_model.safetensors'],
            requires: { vramMb: 8000, gpu: true, pythonPackages: ['torch', 'peft'], script: '/app/train/sft_qlora.py' },
            docs: 'docs/features/trainer-engines.ru.md#sft-qlora'
        },
        {
            id: 'merge-export', title: 'Слияние адаптера', kind: 'postprocess',
            teaches: 'Как из адаптера получить веса для инференса.',
            status: 'ready', active: false, custom: true, manifestHash: 'abc123def456',
            dataset: { formats: [] },
            requires: { gpu: false, script: '/app/train/merge_lora.py' }
        },
        {
            id: 'dpo', title: 'DPO (предпочтения)', kind: 'train',
            teaches: 'Выравнивание без RL-инфраструктуры.',
            status: 'planned', statusNote: 'скрипт DPO не реализован: нужен /app/train/dpo.py',
            active: false,
            dataset: { formats: ['preference'] }, requires: { vramMb: 9000, gpu: true }
        }
    ]
};

// ============================================================
// Строки витрины
// ============================================================

check('engineRows: активный движок помечен, готовые различаются', () => {
    const rows = TrainingPage.engineRows(ENGINES.engines);
    assert.strictEqual(rows.length, 3);
    const qlora = rows[0];
    assert.strictEqual(qlora.id, 'sft-qlora');
    assert.strictEqual(qlora.active, true, 'активный движок обязан быть так помечен');
    assert.strictEqual(qlora.statusLabel, 'готов');
    assert.strictEqual(qlora.badge, 'badge-success');
    assert.strictEqual(qlora.canValidate, true);
    assert.match(qlora.teaches, /стилю/);
    assert.match(qlora.requiresText, /VRAM ~8000/);
    assert.match(qlora.requiresText, /GPU/);
    assert.match(qlora.requiresText, /python: torch, peft/);
    assert.strictEqual(qlora.formats.length, 3);
});

check('engineRows: planned не выдаётся за готовый', () => {
    const dpo = TrainingPage.engineRows(ENGINES.engines).filter((r) => r.id === 'dpo')[0];
    assert.strictEqual(dpo.status, 'planned');
    assert.strictEqual(dpo.statusLabel, 'не реализован');
    assert.strictEqual(dpo.badge, 'badge-info');
    assert.strictEqual(dpo.canValidate, false, 'у планируемого движка нет кнопки «Проверить»');
    assert.match(dpo.note, /dpo\.py/);
    assert.strictEqual(dpo.active, false);
});

check('engineRows: missing_script — красный бейдж (поломка образа)', () => {
    const rows = TrainingPage.engineRows([
        { id: 'x', status: 'missing_script', statusNote: 'скрипт не найден', requires: {}, dataset: {} }
    ]);
    assert.strictEqual(rows[0].badge, 'badge-error');
    assert.strictEqual(rows[0].statusLabel, 'нет скрипта в образе');
    assert.strictEqual(rows[0].canValidate, false);
});

check('engineRows: пост-обработка без GPU и без данных', () => {
    const merge = TrainingPage.engineRows(ENGINES.engines).filter((r) => r.id === 'merge-export')[0];
    assert.strictEqual(merge.requiresText, 'скрипт /app/train/merge_lora.py');
    assert.strictEqual(merge.formats.length, 0);
    assert.strictEqual(merge.methods.length, 0);
});

// R846: свой движок помечен «свой» и показывает хеш манифеста — по нему оператор
// отличает версии одного и того же своего движка.
check('engineRows: свой движок помечен и несёт хеш манифеста', () => {
    const custom = TrainingPage.engineRows(ENGINES.engines).filter((r) => r.id === 'merge-export')[0];
    assert.strictEqual(custom.custom, true);
    assert.strictEqual(custom.manifestHash, 'abc123def456');
    const builtin = TrainingPage.engineRows(ENGINES.engines).filter((r) => r.id === 'sft-qlora')[0];
    assert.strictEqual(builtin.custom, false);
});

check('engineRows: пустой ответ не роняет страницу', () => {
    assert.deepStrictEqual(TrainingPage.engineRows(null), []);
    assert.deepStrictEqual(TrainingPage.engineRows([]), []);
    const rows = TrainingPage.engineRows([{ id: 'bare' }]);
    assert.strictEqual(rows[0].title, 'bare');
    assert.strictEqual(rows[0].statusLabel, 'не реализован');
});

// ============================================================
// Итог dry-run
// ============================================================

check('dryRunText: успешный dry-run показывает argv', () => {
    const text = TrainingPage.dryRunText({
        engine: 'sft-qlora', ok: true, status: 'ready',
        plan: { argv: ['python3', '/app/train/sft_qlora.py', '--dataset', '/data/demo.jsonl'] },
        dataset: { file: 'demo.jsonl', format: 'messages', valid: 12 }
    });
    assert.match(text, /можно запускать/);
    assert.match(text, /argv: python3 \/app\/train\/sft_qlora\.py/);
    assert.match(text, /датасет: demo\.jsonl · messages · строк 12/);
    assert.doesNotMatch(text, /причина/);
});

check('dryRunText: проблемы и предупреждения — отдельными строками', () => {
    const text = TrainingPage.dryRunText({
        engine: 'merge-export', ok: false,
        problems: ['не задано задание с адаптером'],
        warnings: ['движок "merge-export" не активен: задание запустится движком "sft-qlora"']
    });
    assert.match(text, /не поедет/);
    assert.match(text, /причина: не задано задание с адаптером/);
    assert.match(text, /внимание: .*не активен/);
});

check('dryRunText: пустой ответ — пустая строка (не «undefined»)', () => {
    assert.strictEqual(TrainingPage.dryRunText(null), '');
    assert.strictEqual(TrainingPage.dryRunText(undefined), '');
});

// ============================================================
// Согласованность с контрактом воркера
// ============================================================

check('поля, которые читает страница, объявлены в контракте /api/train/engines', () => {
    const engine = ENGINES.engines[0];
    for (const key of ['id', 'title', 'kind', 'status', 'teaches', 'dataset', 'params', 'requires', 'artifacts']) {
        assert.ok(key in engine, 'движок без поля ' + key);
    }
    for (const key of ['vramMb', 'gpu', 'script']) {
        assert.ok(key in engine.requires, 'requires без поля ' + key);
    }
    assert.ok('formats' in engine.dataset, 'dataset без formats');
});

if (failures.length) {
    console.error('\nFAIL: ' + failures.length + ' из ' + (passed + failures.length) + ' (training-engines-r845)');
    failures.forEach((f) => console.error('  — ' + f));
    process.exit(1);
}
console.log('\nOK: ' + passed + ' проверок (training-engines-r845)');
// ============================================================
// R847: выбор движка на задание
// ============================================================

check('engineOptions: готовые выбираемы, планируемые видны но disabled', () => {
    const opts = TrainingPage.engineOptions(ENGINES.engines);
    assert.strictEqual(opts.length, 3);
    const qlora = opts.filter((o) => o.id === 'sft-qlora')[0];
    assert.strictEqual(qlora.disabled, false);
    assert.match(qlora.label, /\(активен\)/);
    assert.match(qlora.requiresText, /VRAM ~8000/);
    const dpo = opts.filter((o) => o.id === 'dpo')[0];
    assert.strictEqual(dpo.disabled, true, 'планируемый движок нельзя выбрать');
    assert.match(dpo.label, /не реализован/);
    const merge = opts.filter((o) => o.id === 'merge-export')[0];
    assert.strictEqual(merge.disabled, false);
    assert.doesNotMatch(merge.label, /активен/);
});

check('engineOptions: пустой ответ — пустой список (форма не падает)', () => {
    assert.deepStrictEqual(TrainingPage.engineOptions(null), []);
    assert.deepStrictEqual(TrainingPage.engineOptions([]), []);
});
// ============================================================
// R848: карточка движка и движок в списке прогонов
// ============================================================

check('engineDetail: данные, параметры, артефакты и документация', () => {
    const qlora = ENGINE_FOR_DETAIL();
    const detail = TrainingPage.engineDetail(qlora);
    assert.strictEqual(detail.formatsText, 'messages, prompt, text');
    assert.strictEqual(detail.artifactsText, 'adapter_model.safetensors');
    assert.match(detail.commandText, /python3/);
    assert.match(detail.docs, /trainer-engines/);
    assert.strictEqual(detail.params.length, 2);
    assert.match(detail.params[0], /Learning rate/);
    assert.match(detail.params[0], /number/);
    assert.match(detail.params[0], /min 0/);
});

check('engineDetail: пост-обработка без данных и без параметров', () => {
    const merge = TrainingPage.engineRows(ENGINES.engines).filter((r) => r.id === 'merge-export')[0];
    const detail = TrainingPage.engineDetail(ENGINES.engines.filter((e) => e.id === 'merge-export')[0]);
    assert.strictEqual(detail.formatsText, 'данные не нужны');
    assert.deepStrictEqual(detail.params, []);
    assert.strictEqual(merge.detail.formatsText, 'данные не нужны');
});

check('jobEngineLabel: движок из params, без догадок', () => {
    assert.strictEqual(TrainingPage.jobEngineLabel({ params: { engine: 'merge-export' } }), 'merge-export');
    assert.strictEqual(TrainingPage.jobEngineLabel({ params: {} }), '');
    assert.strictEqual(TrainingPage.jobEngineLabel({}), '');
    assert.strictEqual(TrainingPage.jobEngineLabel(null), '');
});

check('jobHasEngineManifest: бейдж «манифест движка» только при копии в артефактах', () => {
    assert.strictEqual(TrainingPage.jobHasEngineManifest({ artifacts: [{ name: 'engine-manifest.json' }] }), true);
    assert.strictEqual(TrainingPage.jobHasEngineManifest({ artifacts: [{ name: 'run.json' }] }), false);
    assert.strictEqual(TrainingPage.jobHasEngineManifest({}), false);
});

// Дескриптор для проверки карточки: те же поля, что отдаёт /api/train/engines.
function ENGINE_FOR_DETAIL() {
    return {
        id: 'sft-qlora', title: 'SFT-QLoRA', teaches: '...', kind: 'train', status: 'ready',
        dataset: { formats: ['messages', 'prompt', 'text'], example: '{"messages":[]}' },
        params: [
            { name: 'lr', title: 'Learning rate', type: 'number', default: 0.0002, min: 0, max: 0.01 },
            { name: 'steps', title: 'Шаги', type: 'int', default: 50 }
        ],
        artifacts: ['adapter_model.safetensors'],
        command: ['python3', '{{script}}', '--lr', '{{param:lr}}'],
        docs: 'docs/features/trainer-engines.ru.md#sft-qlora'
    };
}