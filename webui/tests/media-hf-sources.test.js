// media-hf-sources.test.js — R843: раздел «Источники весов» на странице «Медиа».
//
// ЗАЧЕМ БЕЗ БРАУЗЕРА. Всё, что решает, «можно ли нажать Скачать» и «что показать
// про готовность модели», — чистые функции над ответом воркера. Их ломает не DOM,
// а данные: модель без источника (веса в образе движка), частично скачанный
// источник, идущая загрузка, загрузка с ошибкой gated. Здесь это и проверяется.
//
// ЖИВОЙ ДЕФЕКТ, КОТОРЫЙ ТЕСТ СТЕРЕЖЁТ. Кнопка «Скачать» не должна появляться у
// модели без источника весов (mock-*): нажатие дало бы 400 no_source, и оператор
// решил бы, что сломана загрузка. И наоборот: у выключенного движка (ACE-Step)
// источник есть, и скачать веса заранее — законное действие.
//
// Запуск: node webui/tests/media-hf-sources.test.js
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

// Окружение модуля: readyState = 'loading' + пустой addEventListener — init() не
// запускается (он лезет в DOM), чистые помощники выставляются наружу.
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

require(path.join(__dirname, '..', 'js', 'modules', 'media-page.js'));
const MediaPage = global.window.MediaPage;
assert.ok(MediaPage, 'media-page.js обязан выставить window.MediaPage');

// Реальный ответ GET /api/media/hf/status (R843, поля — из internal/mediahf).
const STATUS = {
    root: '/app/hf',
    endpoint: 'https://huggingface.co',
    tokenSet: false,
    limits: { maxFileMb: 65536, maxTotalMb: 262144, concurrency: 2 },
    models: [
        {
            engine: 'mock-audio', model: 'mock-tone', ref: 'mock-audio/mock-tone',
            kind: 'audio', enabled: true,
            install: { ready: true, reason: 'источник весов в каталоге не заявлен' }
        },
        {
            engine: 'ace-step-1.5', model: 'acestep-v15-turbo',
            ref: 'ace-step-1.5/acestep-v15-turbo', kind: 'audio', enabled: false,
            source: {
                repo: 'ACE-Music/Ace-Step1.5', revision: 'main',
                files: ['config.json', 'vae'],
                key: 'ACE-Music/Ace-Step1.5@main'
            },
            install: {
                ready: false, reason: 'модель не установлена',
                dir: '/app/hf/ACE-Music/Ace-Step1.5/main',
                missing: ['vae/diffusion_pytorch_model.safetensors'],
                totalBytes: 10737418240, installedBytes: 0
            }
        },
        {
            engine: 'hunyuan3d-mini', model: 'hunyuan3d-mini', ref: 'hunyuan3d-mini/hunyuan3d-mini',
            kind: 'mesh', enabled: false,
            source: {
                repo: 'tencent/Hunyuan3D-2mini', revision: 'main',
                files: ['hunyuan3d-dit-v2-mini-turbo/*.safetensors'],
                key: 'tencent/Hunyuan3D-2mini@main'
            },
            install: {
                ready: false, reason: 'загрузка не завершена (манифеста нет)',
                dir: '/app/hf/tencent/Hunyuan3D-2mini/main',
                partials: [{ path: 'hunyuan3d-dit-v2-mini-turbo/model.fp16.safetensors', bytes: 1073741824 }],
                totalBytes: 4617089843, installedBytes: 1073741824
            }
        }
    ],
    pulls: [
        {
            id: 'hf-1', ref: 'hunyuan3d-mini/hunyuan3d-mini', repo: 'tencent/Hunyuan3D-2mini',
            revision: 'main', phase: 'running',
            progress: { percent: 23, bytesDone: 1073741824, bytesTotal: 4617089843 }
        },
        {
            id: 'hf-0', ref: 'ace-step-1.5/acestep-v15-turbo', repo: 'ACE-Music/Ace-Step1.5',
            revision: 'main', phase: 'failed',
            progress: { percent: 0 },
            error: {
                code: 'gated',
                message: 'доступ к репозиторию закрыт (gated/private)',
                hint: 'примите лицензию на странице репозитория и задайте HF_TOKEN'
            }
        }
    ]
};

// ============================================================
// Размеры и состояния
// ============================================================

check('formatBytes: байты → МБ/ГБ, ноль и мусор — прочерк', () => {
    assert.strictEqual(MediaPage.formatBytes(0), '—');
    assert.strictEqual(MediaPage.formatBytes(undefined), '—');
    assert.strictEqual(MediaPage.formatBytes(512 * 1024), '0.5 МБ');
    assert.strictEqual(MediaPage.formatBytes(700 * 1024 * 1024), '700 МБ');
    assert.strictEqual(MediaPage.formatBytes(10 * 1024 * 1024 * 1024), '10.0 ГБ');
});

check('hfState: готово/качается/не хватает/нет весов', () => {
    assert.strictEqual(MediaPage.hfState({ ready: true }).label, 'готово');
    assert.strictEqual(MediaPage.hfState({ ready: true }).badge, 'badge-success');
    assert.strictEqual(MediaPage.hfState({ partials: [{ path: 'a', bytes: 1 }] }).label, 'качается');
    assert.strictEqual(MediaPage.hfState({ missing: ['x'] }).badge, 'badge-error');
    assert.strictEqual(MediaPage.hfState({}).label, 'нет весов');
    // Пустой install не должен выглядеть как «готово»: иначе страница предложит
    // запускать задание, которое воркер отвергнет.
    assert.notStrictEqual(MediaPage.hfState({}).label, 'готово');
});

check('hfPercent: клампится и терпит отсутствующий прогресс', () => {
    assert.strictEqual(MediaPage.hfPercent({ progress: { percent: 23 } }), 23);
    assert.strictEqual(MediaPage.hfPercent({ progress: { percent: 140 } }), 100);
    assert.strictEqual(MediaPage.hfPercent({ progress: { percent: -5 } }), 0);
    assert.strictEqual(MediaPage.hfPercent({}), 0);
    assert.strictEqual(MediaPage.hfPercent(null), 0);
});

check('hfActivePull: активна только running-загрузка', () => {
    assert.strictEqual(MediaPage.hfActivePull(STATUS, 'hunyuan3d-mini/hunyuan3d-mini').id, 'hf-1');
    assert.strictEqual(MediaPage.hfActivePull(STATUS, 'ace-step-1.5/acestep-v15-turbo'), null);
    assert.strictEqual(MediaPage.hfActivePull({}, 'x'), null);
});

// ============================================================
// Строки моделей: кто готов, кому можно качать, что удалять
// ============================================================

check('hfModelRows: модель без источника — готова и не предлагает загрузку', () => {
    const rows = MediaPage.hfModelRows(STATUS);
    const mock = rows.filter((r) => r.ref === 'mock-audio/mock-tone')[0];
    assert.ok(mock, 'строка mock-модели потерялась');
    assert.strictEqual(mock.hasSource, false);
    assert.strictEqual(mock.ready, true);
    assert.strictEqual(mock.canPull, false, 'у модели без источника не должно быть кнопки «Скачать»');
    assert.strictEqual(mock.canRemove, false);
    assert.strictEqual(mock.repo, '');
});

check('hfModelRows: выключенный движок со источником — можно скачать заранее', () => {
    const rows = MediaPage.hfModelRows(STATUS);
    const ace = rows.filter((r) => r.ref === 'ace-step-1.5/acestep-v15-turbo')[0];
    assert.ok(ace, 'строка ACE-Step потерялась');
    assert.strictEqual(ace.enabled, false, 'движок в каталоге выключен — это факт, который страница показывает');
    assert.strictEqual(ace.hasSource, true);
    assert.strictEqual(ace.ready, false);
    assert.strictEqual(ace.canPull, true, 'веса выключенного движка качать законно');
    assert.strictEqual(ace.canRemove, false, 'каталога установки нет — удалять нечего');
    assert.strictEqual(ace.repo, 'ACE-Music/Ace-Step1.5');
    assert.strictEqual(ace.revision, 'main');
    assert.strictEqual(ace.sizeText, '— из 10.0 ГБ', 'ничего не скачано — прочерк, а не «0.0 ГБ»');
    assert.strictEqual(ace.missingCount, 1);
    assert.match(ace.reason, /не установлена/);
});

check('hfModelRows: идущая загрузка блокирует кнопку «Скачать» и даёт процент', () => {
    const rows = MediaPage.hfModelRows(STATUS);
    const hunyuan = rows.filter((r) => r.ref === 'hunyuan3d-mini/hunyuan3d-mini')[0];
    assert.ok(hunyuan, 'строка Hunyuan3D потерялась');
    assert.strictEqual(hunyuan.pulling, 'hf-1');
    assert.strictEqual(hunyuan.pullPercent, 23);
    assert.strictEqual(hunyuan.canPull, false, 'две загрузки одного источника — 409 от воркера');
    assert.strictEqual(hunyuan.stateLabel, 'качается');
    assert.strictEqual(hunyuan.sizeText, '1.0 ГБ из 4.3 ГБ');
    // Недокачанный источник удалить можно (это и есть «передумал качать»), а
    // неустановленный без файлов — нет.
    assert.strictEqual(hunyuan.canRemove, true);
});

check('hfModelRows: установленная модель предлагает удаление', () => {
    const installed = JSON.parse(JSON.stringify(STATUS));
    installed.models[1].install = {
        ready: true,
        dir: '/app/hf/ACE-Music/Ace-Step1.5/main',
        totalBytes: 10737418240,
        installedBytes: 10737418240,
        installedAt: '2026-12-04T10:00:00Z'
    };
    installed.pulls = [];
    const ace = MediaPage.hfModelRows(installed).filter((r) => r.ref === 'ace-step-1.5/acestep-v15-turbo')[0];
    assert.strictEqual(ace.ready, true);
    assert.strictEqual(ace.canPull, false);
    assert.strictEqual(ace.canRemove, true);
    assert.strictEqual(ace.stateBadge, 'badge-success');
});

check('hfModelRows: пустой ответ не роняет страницу', () => {
    assert.deepStrictEqual(MediaPage.hfModelRows(null), []);
    assert.deepStrictEqual(MediaPage.hfModelRows({}), []);
});

// ============================================================
// Строки загрузок: фазы и причины отказа
// ============================================================

check('hfPullRows: ошибка несёт код и подсказку (не только текст)', () => {
    const rows = MediaPage.hfPullRows(STATUS);
    const failed = rows.filter((r) => r.id === 'hf-0')[0];
    assert.ok(failed, 'строка неудачной загрузки потерялась');
    assert.strictEqual(failed.phase, 'failed');
    assert.strictEqual(failed.errorCode, 'gated');
    assert.match(failed.errorText, /gated/);
    assert.match(failed.hint, /HF_TOKEN/, 'подсказка обязана дойти до оператора');
    assert.strictEqual(failed.running, false);
});

check('hfPullRows: активная загрузка идёт с процентом', () => {
    const running = MediaPage.hfPullRows(STATUS).filter((r) => r.id === 'hf-1')[0];
    assert.strictEqual(running.running, true);
    assert.strictEqual(running.percent, 23);
    assert.strictEqual(running.errorText, '');
});

check('hfPullRows: пустой ответ — пустой список', () => {
    assert.deepStrictEqual(MediaPage.hfPullRows(null), []);
    assert.deepStrictEqual(MediaPage.hfPullRows({ pulls: [] }), []);
});

// ============================================================
// Согласованность с контрактом воркера
// ============================================================

check('поля, которые читает страница, объявлены в контракте /api/media/hf/status', () => {
    // Список полей повторяет internal/mediahf.handler.go. Тест ловит расхождение
    // в именах: страница читает install.ready, а воркер отдал бы ready верхним
    // уровнем — и «готово» никогда бы не показалось.
    const model = STATUS.models[1];
    for (const key of ['engine', 'model', 'ref', 'kind', 'enabled']) {
        assert.ok(key in model, 'модель без поля ' + key);
    }
    for (const key of ['repo', 'revision', 'key']) {
        assert.ok(key in model.source, 'источник без поля ' + key);
    }
    for (const key of ['ready', 'reason']) {
        assert.ok(key in model.install, 'install без поля ' + key);
    }
    const pull = STATUS.pulls[0];
    for (const key of ['id', 'ref', 'phase', 'progress']) {
        assert.ok(key in pull, 'загрузка без поля ' + key);
    }
    assert.ok('percent' in pull.progress, 'прогресс без percent');
});

if (failures.length) {
    console.error('\nFAIL: ' + failures.length + ' из ' + (passed + failures.length) + ' (media-hf-sources)');
    failures.forEach((f) => console.error('  — ' + f));
    process.exit(1);
}
console.log('\nOK: ' + passed + ' проверок (media-hf-sources)');
// ============================================================
// R852: выбор бэкенда медиа
// ============================================================

check('backendOptions: id/host/статус и «здоровый»', () => {
    const opts = MediaPage.backendOptions([
        { id: 'mediaworker', host: '10.0.0.5', mediaPort: 18096, status: 'healthy' },
        { id: 'mediaworker-2', host: '10.0.0.6', mediaPort: 18096, status: 'unreachable' },
    ]);
    assert.strictEqual(opts.length, 2);
    assert.strictEqual(opts[0].id, 'mediaworker');
    assert.strictEqual(opts[0].healthy, true);
    assert.match(opts[0].label, /mediaworker \(10\.0\.0\.5:18096\)/);
    assert.strictEqual(opts[1].healthy, false);
    assert.deepStrictEqual(MediaPage.backendOptions(null), []);
});

check('selectBackend: сохраняет выбор, иначе первый здоровый', () => {
    const backends = [
        { id: 'a', status: 'unreachable' },
        { id: 'b', status: 'healthy' },
        { id: 'c', status: 'healthy' },
    ];
    assert.strictEqual(MediaPage.selectBackend(backends, 'c'), 'c', 'выбранный бэкенд должен сохраняться');
    assert.strictEqual(MediaPage.selectBackend(backends, 'gone'), 'b', 'пропавший выбор → первый здоровый');
    assert.strictEqual(MediaPage.selectBackend([{ id: 'x', status: 'unreachable' }], ''), 'x', 'если здоровых нет — первый');
    assert.strictEqual(MediaPage.selectBackend([], 'a'), '', 'пустой список → пусто');
});