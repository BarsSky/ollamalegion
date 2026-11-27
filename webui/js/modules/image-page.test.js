// image-page.test.js — R-Image Phase 9 (2026-10-03): юнит-тесты чистых функций
// страницы «Image-модели» (webui/js/modules/image-page.js).
//
// Запуск: node webui/js/modules/image-page.test.js
// (модуль грузится в node: он не трогает DOM на этапе загрузки, экспортирует
//  чистые хелперы через window.ImagePage.pure).
//
// Что проверяем и почему:
//   1. parseOpenAIError — конверт ошибки балансера/воркера {error:{message,code}},
//      плоский {error,message}, сырой текст и пустой ответ: им разбираются ошибки
//      всех запросов страницы (модели, load/unload, HF).
//   2. normalizeModels — список image-моделей из ответа воркера (name/state/
//      размер/семейство/VRAM): по нему строится таблица «Модели на диске».
//   3. normalizeBackends — фильтр image_cpp при чтении /api/v1/backends.
//   4. parseBundleRows — роли/обязательные поля/дубликаты/lora-исключение
//      (контракт pkg/types/image_model.go).
//   5. aggregateDownloadProgress — общий прогресс bundle по файлам (таб HF).
//   6. normalizeLoadProgress — снимок прогресса загрузки модели.
//   7. formatBytes / formatDuration / stateLabelKey / escapeHtml.
//
// ЧЕГО ЗДЕСЬ НЕТ И ПОЧЕМУ: тестов генерации (buildGenerationPayload,
// extractImages, b64ToDataUrl, snapDimension, normalizeCapabilities) — вместе с
// формой генерации, результатом и галереей эти функции из модуля удалены
// (Phase 9: WebUI настраивает и показывает состояние, картинки показывает клиент).

'use strict';

const assert = require('assert');

// Минимальное окружение: модуль пишет window.ImagePage.
global.window = global;
require('./image-load-progress.js');
require('./image-page.js');

const P = global.ImagePage && global.ImagePage.pure;
assert.ok(P, 'window.ImagePage.pure должен быть экспортирован');

let passed = 0;
function check(name, fn) {
    fn();
    passed++;
    console.log('  \u2713 ' + name);
}

console.log('image-page pure helpers');

// --- 1. parseOpenAIError ---------------------------------------------------
check('parseOpenAIError: OpenAI-конверт с message и code', function () {
    const msg = P.parseOpenAIError({ error: { message: 'no healthy backend', type: 'invalid_request_error', code: 'image_backend_unavailable' } }, 503);
    assert.strictEqual(msg, 'no healthy backend (image_backend_unavailable)');
});

check('parseOpenAIError: плоский конверт {error, message}', function () {
    assert.strictEqual(P.parseOpenAIError({ error: 'bad_request', message: 'width must be multiple of 64' }, 400), 'bad_request');
});

check('parseOpenAIError: JSON-строка, сырой текст и пустой ответ', function () {
    assert.strictEqual(P.parseOpenAIError('{"error":{"message":"boom"}}', 500), 'boom');
    assert.strictEqual(P.parseOpenAIError('gateway timeout', 504), 'gateway timeout');
    assert.strictEqual(P.parseOpenAIError('', 500), 'HTTP 500');
    assert.strictEqual(P.parseOpenAIError(null, 502), 'HTTP 502');
});

// --- 2. normalizeModels ----------------------------------------------------
check('normalizeModels: {models:[...]} — имя/состояние/размер/семейство/VRAM', function () {
    const list = P.normalizeModels({ models: [
        { name: 'sd15-q8', state: 'loaded', size_bytes: 1760000000, family: 'sd15', active_queries: 2, vram_estimate_mb: 2100, defaults: { steps: 8 } },
    ] });
    assert.strictEqual(list.length, 1);
    assert.strictEqual(list[0].name, 'sd15-q8');
    assert.strictEqual(list[0].state, 'loaded');
    assert.strictEqual(list[0].size_bytes, 1760000000);
    assert.strictEqual(list[0].family, 'sd15');
    assert.strictEqual(list[0].active_queries, 2);
    assert.strictEqual(list[0].vram_estimate_mb, 2100);
    assert.strictEqual(list[0].defaults.steps, 8);
});

check('normalizeModels: альтернативные написания (id/sizeBytes/vramEstimateMB) и мусор', function () {
    const list = P.normalizeModels([
        { id: 'flux-q4', sizeBytes: 7000000000, vramEstimateMB: 8192 },
        { name: '' },
        null,
    ]);
    assert.deepStrictEqual(list.map(m => m.name), ['flux-q4']);
    assert.strictEqual(list[0].size_bytes, 7000000000);
    assert.strictEqual(list[0].vram_estimate_mb, 8192);
    assert.strictEqual(list[0].state, 'not_loaded', 'без state модель считается незагруженной');
    assert.deepStrictEqual(P.normalizeModels(null), []);
    assert.deepStrictEqual(P.normalizeModels({}), []);
});

// R751: files и compat нельзя терять — на них работают вердикт в строке модели,
// кнопки R710 и панель файлов группы (докачать/перекачать/удалить).
check('R751: normalizeModels сохраняет состав файлов с состоянием диска и вердикт', function () {
    const list = P.normalizeModels({
        models: [{
            name: 'qwen-edit-2511', family: 'qwen_image',
            compat: { verdict: 'incomplete', runnable: false, missing: ['VAE'] },
            files: [
                { role: 'diffusion', repo: 'acme/qwen', filename: 'a.gguf', present: true, diskSizeBytes: 100 },
                { role: 'vae', repo: 'acme/qwen', filename: 'vae.safetensors', present: false, partialBytes: 10 },
                { role: '', unregistered: true, filename: 'old.gguf', present: true, diskSizeBytes: 7 },
            ],
        }],
    });
    assert.strictEqual(list.length, 1);
    const m = list[0];
    assert.ok(m.compat && m.compat.verdict === 'incomplete', 'compat потерян');
    assert.strictEqual(m.files.length, 3, 'files потеряны');
    assert.strictEqual(m.files[0].present, true, 'present не сохранён');
    assert.strictEqual(m.files[0].diskSizeBytes, 100, 'diskSizeBytes не сохранён');
    assert.strictEqual(m.files[1].present, false, 'present=false потерян');
    assert.strictEqual(m.files[1].partialBytes, 10, 'partialBytes не сохранён');
    assert.strictEqual(m.files[2].unregistered, true, 'unregistered не сохранён');
    // Старый воркер не присылает present: это «не сообщено», а не «файла нет».
    const legacy = P.normalizeModels([{ name: 'x', files: [{ role: 'vae', filename: 'v.safetensors' }] }]);
    assert.strictEqual(legacy[0].files[0].present, null, 'отсутствие present склеено с false');
});

// --- 3. normalizeBackends --------------------------------------------------
check('normalizeBackends: /api/v1/image/backends — берём все, читаем imagePort', function () {
    const list = P.normalizeBackends({ backends: [{ id: 'img-1', name: 'GPU image', host: '10.0.0.5', imagePort: 18093, status: 'healthy' }] }, false);
    assert.strictEqual(list.length, 1);
    assert.strictEqual(list[0].id, 'img-1');
    assert.strictEqual(list[0].imagePort, 18093);
});

check('normalizeBackends: /api/v1/backends — фильтр по типу image_cpp (смешанный кластер)', function () {
    const list = P.normalizeBackends({ backends: [
        { id: 'llama-1', type: 'llama_cpp' },
        { id: 'ollama-1', type: 'ollama' },
        { id: 'img-1', type: 'image_cpp', imagePort: 18103 },
        { id: 'img-2', engine: 'image_cpp' },
        { id: '', type: 'image_cpp' },
    ] }, true);
    assert.deepStrictEqual(list.map(b => b.id), ['img-1', 'img-2']);
    assert.strictEqual(list[0].imagePort, 18103);
});

// --- 3b. backendHostCounts / backendOptionLabel (R-MultiHost) --------------
//
// Имя хоста — не идентичность. На стенде из двух машин с одинаковым compose
// image-воркер второй машины зарегистрировался как host=imageworker — то же имя,
// что у контейнера первой. В WebUI подпись выглядела как
// «IMAGEWORKER-34 (imageworker:18093)», а список моделей и скачивание уходили на
// первую машину: «модели на диске есть», хотя у этого воркера их нет.
// Такие варианты помечаем ⚠, чтобы оператор не гадал, чей это список.

check('backendHostCounts: считает бэкенды по host', function () {
    const counts = P.backendHostCounts([
        { id: 'imageworker', host: 'imageworker' },
        { id: 'IMAGEWORKER-34', host: 'imageworker' },
        { id: 'CPPWORKER-34', host: '192.0.2.11' },
        { id: 'no-host' },
    ]);
    assert.strictEqual(counts['imageworker'], 2);
    assert.strictEqual(counts['192.0.2.11'], 1);
    assert.strictEqual(counts[''], undefined, 'бэкенд без host не должен попадать в карту');
});

check('backendOptionLabel: уникальный host — обычная подпись без пометки', function () {
    const counts = P.backendHostCounts([{ id: 'CPPWORKER-34', host: '192.0.2.11' }]);
    const info = P.backendOptionLabel({ id: 'CPPWORKER-34', host: '192.0.2.11', imagePort: 18093 }, counts);
    assert.strictEqual(info.ambiguous, false);
    assert.strictEqual(info.label, 'CPPWORKER-34 (192.0.2.11:18093)');
    assert.ok(info.label.indexOf('\u26a0') === -1, 'пометки быть не должно');
});

check('backendOptionLabel: одинаковый host у двух бэкендов — пометка ⚠', function () {
    const list = [
        { id: 'imageworker', host: 'imageworker', imagePort: 18093 },
        { id: 'IMAGEWORKER-34', host: 'imageworker', imagePort: 18093 },
    ];
    const counts = P.backendHostCounts(list);
    const info = P.backendOptionLabel(list[1], counts);
    assert.strictEqual(info.ambiguous, true);
    assert.ok(info.label.indexOf('\u26a0') === 0, 'подпись должна начинаться с пометки: ' + info.label);
    assert.ok(info.label.indexOf('IMAGEWORKER-34') !== -1);
    assert.ok(info.label.indexOf('imageworker:18093') !== -1);
});

check('backendOptionLabel: имя и порт необязательны', function () {
    const counts = P.backendHostCounts([{ id: 'a', host: 'h' }, { id: 'b', host: 'h' }]);
    const info = P.backendOptionLabel({ id: 'a', host: 'h' }, counts);
    assert.strictEqual(info.label, '\u26a0 a (h)');
    assert.strictEqual(P.backendOptionLabel({ id: 'x' }, {}).label, 'x');
});

// --- 4. normalizeLoadProgress ---------------------------------------------
check('normalizeLoadProgress: формат image-воркера {progress:{state,stage,elapsed_ms}}', function () {
    const snap = P.normalizeLoadProgress({
        progress: { state: 'loading', model: 'sd15-q8', stage: 'spawning sd-server', elapsed_ms: 4200, events: [] },
        state: 'loading', model: 'sd15-q8', pid: 123,
    }, 'sd15-q8');
    assert.strictEqual(snap.state, 'loading');
    assert.strictEqual(snap.stage, 'spawning sd-server');
    assert.strictEqual(snap.elapsedMs, 4200);
    assert.strictEqual(snap.model, 'sd15-q8');
    assert.ok(isNaN(snap.progressPct), 'процента нет - UI не должен рисовать полосу');
});

check('normalizeLoadProgress: зеркало cppworker {models:[...]} и чужое имя → null', function () {
    const snap = P.normalizeLoadProgress({ models: [{ name: 'sd15-q8', state: 'loaded', elapsedMs: 900 }] }, 'sd15-q8');
    assert.strictEqual(snap.state, 'loaded');
    assert.strictEqual(snap.elapsedMs, 900);
    assert.strictEqual(P.normalizeLoadProgress({ models: [{ name: 'other', state: 'loading' }] }, 'sd15-q8'), null);
    assert.strictEqual(P.normalizeLoadProgress({}, 'sd15-q8'), null);
    const withPct = P.normalizeLoadProgress({ name: 'x', state: 'loading', progressPct: 42 }, 'x');
    assert.strictEqual(withPct.progressPct, 42);
});

// --- 5. роли bundle -------------------------------------------------------
check('rolesSummary: уникальные роли файлов (в порядке появления), мусор игнорируется', function () {
    const roles = P.rolesSummary([
        { role: 'diffusion', path: 'd.gguf' },
        { role: 'vae', path: 'v.safetensors' },
        { role: 'diffusion', path: 'd2.gguf' },
        { path: 'no-role.bin' },
        null,
    ]);
    assert.deepStrictEqual(roles, ['diffusion', 'vae']);
    assert.deepStrictEqual(P.rolesSummary(undefined), []);
});

// --- 6. форматтеры и константы --------------------------------------------
check('formatBytes: B/KB/MB/GB, мусор → дефис', function () {
    assert.strictEqual(P.formatBytes(0), '0 B');
    assert.strictEqual(P.formatBytes(512), '512 B');
    assert.strictEqual(P.formatBytes(1024), '1.0 KB');
    assert.strictEqual(P.formatBytes(1024 * 1024 * 4.1), '4.1 MB');
    assert.strictEqual(P.formatBytes(1024 * 1024 * 1024 * 4.1), '4.1 GB');
    assert.strictEqual(P.formatBytes(null), '-');
    assert.strictEqual(P.formatBytes('abc'), '-');
});

check('formatDuration: секунды/минуты/часы', function () {
    assert.strictEqual(P.formatDuration(0), '0s');
    assert.strictEqual(P.formatDuration(9500), '9s');
    assert.strictEqual(P.formatDuration(65000), '1m 05s');
    assert.strictEqual(P.formatDuration(3720000), '1h 02m');
});

check('stateLabelKey: состояние модели → ключ i18n', function () {
    assert.strictEqual(P.stateLabelKey('loaded'), 'gguf.model_state_loaded');
    assert.strictEqual(P.stateLabelKey('loading'), 'gguf.model_state_loading');
    assert.strictEqual(P.stateLabelKey('error'), 'gguf.model_state_error');
    assert.strictEqual(P.stateLabelKey('not_loaded'), 'gguf.model_state_unloaded');
    assert.strictEqual(P.stateLabelKey(''), 'gguf.model_state_unloaded');
});

check('escapeHtml: экранирует имена моделей и файлов', function () {
    assert.strictEqual(P.escapeHtml('<img src=x onerror="alert(1)">'), '&lt;img src=x onerror=&quot;alert(1)&quot;&gt;');
    assert.strictEqual(P.escapeHtml(null), '');
});

// Роли и семейства bundle (замороженный контракт pkg/types/image_model.go)
// проверяются в image-models-hf.test.js: после Phase 9 HF-часть принадлежит
// таб-модулю, и держать две копии контракта в тестах незачем.

check('pure-слой не содержит генерации/галереи (удалено в Phase 9)', function () {
    ['buildGenerationPayload', 'validateGenerationForm', 'extractImages', 'b64ToDataUrl', 'snapDimension', 'clampInt', 'normalizeCapabilities', 'LIMITS', 'STATIC_SAMPLERS', 'STATIC_SCHEDULERS']
        .forEach(function (name) {
            assert.strictEqual(P[name], undefined, 'в pure не должно остаться ' + name);
        });
});

console.log('\nOK: ' + passed + ' checks passed');
