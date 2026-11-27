// image-load-progress-r800.test.js — R800 (2026-11-27): видимый прогресс
// загрузки image-модели и прогресс/ошибки генерации на вкладке «Тест».
//
// ЖИВЫЕ ЖАЛОБЫ, которые закрывает правка:
//   1) «в загрузке модели не видно, идёт она или нет» — после F5 (или если
//      загрузку запустил другой оператор/балансер) строка показывала только
//      state=loading, без времени и стадии, а панель прогресса не поднималась
//      вовсе: её опрос начинался ТОЛЬКО по кнопке «Загрузить» в этой сессии.
//   2) «в тесте видно ли, что генерация идёт; если в бэкенде ошибки — получать
//      о них информацию» — на время генерации UI показывал одну строку и молчал,
//      а ошибка движка жила только в тосте в момент падения.
//
// Тест статический: проверяет швы (разметка, вызовы, поля API, ключи i18n),
// потому что именно их отсутствие и дало «панель пустая/индикатора нет».
// Поведение чистых функций — в image-test-page.test.js, живая проверка — в
// _diag/rc/verify-r800.ps1.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const repo = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(repo, rel), 'utf8');

let passed = 0;
const failures = [];
function check(name, fn) {
    try { fn(); passed++; console.log('  \u2713 ' + name); }
    catch (e) { failures.push(name + ': ' + e.message); console.log('  \u2717 ' + name + ' — ' + e.message); }
}

const indexHtml = read('webui/index.html');
const imagePage = read('webui/js/modules/image-page.js');
const loadModule = read('webui/js/modules/image-load-progress.js');
const testPage = read('webui/js/modules/image-test-page.js');
const sdModels = read('cmd/sdworker/handlers_model.go');
const sdHealth = read('cmd/sdworker/handlers_health.go');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

check('R800: разметка прогресса загрузки и генерации на месте', function () {
    ['imgLoadError', 'imgTestProgress', 'imgTestProgressText', 'imgTestProgressDetail',
        'imgTestProgressError', 'imgTestBackendInfo'].forEach((id) => {
        assert.ok(indexHtml.indexOf('id="' + id + '"') > 0, 'нет #' + id + ' в index.html');
    });
});

check('R800: загрузка наблюдается и после F5 (снимок из списка моделей)', function () {
    assert.ok(imagePage.indexOf('data.load_progress') > 0,
        'loadModels не читает load_progress из /api/image/models — после F5 прогресса не будет');
    assert.ok(imagePage.indexOf('data.load_error') > 0,
        'loadModels не читает load_error — ошибка движка не видна без тоста');
    assert.ok(imagePage.indexOf('syncLoadObserver') > 0 && imagePage.indexOf('isLoadInProgress') > 0,
        'нет авто-наблюдения за state=loading (панель не поднимется сама)');
});

check('R800: строка модели показывает время и стадию загрузки', function () {
    assert.ok(imagePage.indexOf('data-load-elapsed') > 0,
        'в строке загрузки нет живого счётчика времени');
    assert.ok(imagePage.indexOf('loadElapsedMs') > 0 && imagePage.indexOf('loadElapsedLabel') > 0,
        'нет общего расчёта времени загрузки (панель и строка должны считать одинаково)');
    assert.ok(loadModule.indexOf('imgLoadError') > 0 || imagePage.indexOf('imgLoadError') > 0, 'ошибка загрузки не выводится в панели');
});

check('R800: воркер отдаёт снимок прогресса и ошибку в списке моделей', function () {
    assert.ok(sdModels.indexOf('"load_progress"') > 0, '/api/image/models не отдаёт load_progress');
    assert.ok(sdModels.indexOf('"load_error"') > 0, '/api/image/models не отдаёт load_error');
    assert.ok(sdHealth.indexOf('load_stage') > 0 && sdHealth.indexOf('load_elapsed_ms') > 0,
        '/health не отдаёт стадию/время загрузки');
});

check('R800: тест показывает прогресс генерации и состояние бэкенда', function () {
    assert.ok(testPage.indexOf('imgTestProgressText') > 0, 'панель прогресса не заполняется');
    assert.ok(testPage.indexOf('estimateMsFor') > 0, 'нет оценки по прошлым прогонам');
    assert.ok(testPage.indexOf('refreshBackendInfo') > 0 && testPage.indexOf('proxy/health') > 0,
        'нет опроса /health через прокси (ошибка движка не видна)');
    assert.ok(testPage.indexOf('engineError') > 0, 'ошибка движка не выводится');
    assert.ok(testPage.indexOf('sync: false') > 0 && testPage.indexOf('pollJobUntilDone') > 0,
        'нативная поверхность не использует асинхронную джобу — реального прогресса не будет');
});

check('R800: ключи i18n есть в обоих словарях', function () {
    ['imageTest.progress_running', 'imageTest.progress_queued', 'imageTest.progress_done',
        'imageTest.progress_failed', 'imageTest.progress_estimate', 'imageTest.progress_position',
        'imageTest.progress_job', 'imageTest.job_failed', 'imageTest.backend_state',
        'imageTest.backend_model', 'imageTest.backend_queue', 'imageTest.backend_load',
        'imageTest.backend_engine_error', 'imageTest.backend_error', 'imageModels.load_error_short'].forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') > 0, 'нет ' + key + ' в ru.js');
        assert.ok(en.indexOf('"' + key + '"') > 0, 'нет ' + key + ' в en.js');
    });
});

console.log('');
if (failures.length) {
    console.log('FAILED ' + failures.length + ' of ' + (passed + failures.length));
    failures.forEach((f) => console.log('  - ' + f));
    process.exit(1);
}
console.log('OK: ' + passed + ' проверок');
