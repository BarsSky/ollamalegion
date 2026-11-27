// diagnostics-backend-flags-r786.test.js — R786/R790 (2026-11-27): секции
// «Флаги бэкендов» и «Обрезанные ответы» на странице диагностики.
//
// ЗАЧЕМ ТЕСТ. Владелец просил «вывести ВСЕ флаги окружения бэкенда в диагностику
// WebUI и в диагностические файлы» (R786) и «чтобы было видно, что ответа не
// хватило» (R790). Такая секция ломается тихо и уже сломалась в этой же правке:
// рендерер `renderBackendFlags` был объявлен, карточка и id — в разметке, а
// `render()` его НЕ вызывал. Статическая проверка «есть ли id в index.html»
// такую поломку пропускает: страница выглядит присутствующей, но всегда пустая.
// Поэтому тест проверяет ровно ШОВ: `render()` обязан звать рендерер, а данные
// обязаны приходить из /api/v1/diag/summary.
//
// Запуск: node webui/js/modules/diagnostics-backend-flags-r786.test.js

'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const repo = path.resolve(__dirname, '..', '..', '..');
const read = function (rel) {
    return fs.readFileSync(path.join(repo, rel), 'utf8');
};

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.log('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}

const indexHtml = read('webui/index.html');
const diagJs = read('webui/js/modules/diagnostics.js');
const ruI18n = read('webui/js/i18n/ru.js');
const enI18n = read('webui/js/i18n/en.js');
const summaryGo = read('internal/api/diag_summary.go');
const routesGo = read('internal/api/routes.go');
const workerRouter = read('cmd/cppworker/router.go');
const workerBundle = read('cmd/cppworker/debug_bundle.go');

check('R786: карточка «Флаги бэкендов» есть в разметке и копируется блоком', function () {
    assert.ok(indexHtml.indexOf('id="diagBackendFlags"') > 0,
        'нет div#diagBackendFlags — секция не отрисуется');
    assert.ok(/data-diag-copy="backend_flags"/.test(indexHtml),
        'нет кнопки «копировать блок» для флагов бэкендов');
    assert.ok(indexHtml.indexOf('diag.section_backend_flags') > 0,
        'заголовок карточки не помечен ключом i18n');
});

check('R786: render() ВЫЗЫВАЕТ рендерер флагов бэкендов', function () {
    // Живой дефект: функция объявлена, а вызова нет — карточка навсегда пустая.
    assert.ok(diagJs.indexOf('function renderBackendFlags') > 0,
        'нет рендерера renderBackendFlags');
    assert.ok(/getElementById\('diagBackendFlags'\)/.test(diagJs),
        'render() не ищет #diagBackendFlags — данные не попадут на страницу');
    assert.ok(/renderBackendFlags\(lastSummary\)/.test(diagJs),
        'render() не вызывает renderBackendFlags(lastSummary)');
});

check('R786: рендерер флагов читает тот же контракт, что отдаёт балансер', function () {
    // Секции summary.backend_flags: effective/env/models (+ error у неудачного воркера).
    ['summary.backend_flags', 'backend_flags_error', 'backend_flags_env',
        'backend_flags_effective', 'backend_flags_models'].forEach(function (needle) {
        assert.ok(diagJs.indexOf(needle) > 0, 'рендерер не использует ' + needle);
    });
});

check('R786: «копировать блок» отдаёт данные флагов, а не всю сводку', function () {
    assert.ok(/name === 'backend_flags'/.test(diagJs),
        'sectionText не знает backend_flags — кнопка скопирует не ту секцию');
    assert.ok(/summary\.backend_flags/.test(diagJs),
        'sectionText не берёт summary.backend_flags');
});

check('R786: балансер добавляет backend_flags и truncations в сводку', function () {
    assert.ok(summaryGo.indexOf('"backend_flags"') > 0,
        'диагностическая сводка не содержит backend_flags');
    assert.ok(summaryGo.indexOf('"truncations"') > 0,
        'диагностическая сводка не содержит truncations');
    assert.ok(fs.existsSync(path.join(repo, 'internal/api/diag_backend_flags.go')),
        'нет diag_backend_flags.go — собирать флаги воркеров нечем');
    assert.ok(routesGo.indexOf('/api/v1/diag/summary') > 0,
        'маршрут сводки диагностики пропал');
});

check('R786: у воркера есть эндпоинт флагов и они попадают в архив', function () {
    assert.ok(workerRouter.indexOf('/api/v1/cppworker/flags') > 0,
        'воркер не отдаёт /api/v1/cppworker/flags');
    assert.ok(fs.existsSync(path.join(repo, 'cmd/cppworker/flags_dump.go')),
        'нет flags_dump.go — снимок окружения не соберётся');
    assert.ok(workerBundle.indexOf('flags.json') > 0,
        'в архиве воркера нет flags.json');
    const flagsGo = read('cmd/cppworker/flags_dump.go');
    assert.ok(flagsGo.indexOf('<redacted') >= 0,
        'значения секретов не вырезаются из снимка окружения');
});

check('R790: секция «Обрезанные ответы» отрисовывается, а не только объявлена', function () {
    assert.ok(indexHtml.indexOf('id="diagTruncations"') > 0,
        'нет div#diagTruncations');
    assert.ok(/data-diag-copy="truncations"/.test(indexHtml),
        'нет кнопки «копировать блок» для обрезанных ответов');
    assert.ok(diagJs.indexOf('function renderTruncations') > 0,
        'нет рендерера renderTruncations');
    assert.ok(/getElementById\('diagTruncations'\)/.test(diagJs),
        'render() не ищет #diagTruncations');
    assert.ok(/renderTruncations\(lastSummary\)/.test(diagJs),
        'render() не вызывает renderTruncations(lastSummary)');
    assert.ok(/name === 'truncations'/.test(diagJs),
        'sectionText не знает truncations');
});

check('R792: секция «Повторы ходов» отрисовывается и связана с трекером R758', function () {
    assert.ok(indexHtml.indexOf('id="diagRepeats"') > 0, 'нет div#diagRepeats');
    assert.ok(/data-diag-copy="repeats"/.test(indexHtml), 'нет кнопки «копировать блок» для повторов');
    assert.ok(diagJs.indexOf('function renderRepeats') > 0, 'нет рендерера renderRepeats');
    assert.ok(/getElementById\('diagRepeats'\)/.test(diagJs), 'render() не ищет #diagRepeats');
    assert.ok(/renderRepeats\(lastSummary\)/.test(diagJs), 'render() не вызывает renderRepeats(lastSummary)');
    assert.ok(/name === 'repeats'/.test(diagJs), 'sectionText не знает repeats');
    assert.ok(summaryGo.indexOf('"repeats"') > 0, 'сводка балансера не содержит секцию repeats');
    const repeatGo = read('internal/balancer/repeat_snapshot.go');
    assert.ok(repeatGo.indexOf('RepeatFieldsR792') > 0, 'нет среза трекера повторов');
    const repeatGuard = read('internal/balancer/request_repeat_guard.go');
    assert.ok(repeatGuard.indexOf('repeatTrackerR758') > 0,
        'секция повторов не связана с трекером R758 — числа разойдутся с логом');
});

check('R786/R790: ключи i18n есть в обоих словарях', function () {
    ['diag.section_backend_flags', 'diag.section_truncations', 'diag.truncations_none',
        'diag.truncations_hint', 'diag.truncations_total', 'diag.truncations_events',
        'diag.col_prompt', 'diag.col_eval', 'diag.col_hint',
        'diag.section_repeats', 'diag.repeats_none', 'diag.repeats_hint',
        'diag.repeats_total', 'diag.repeats_extra',
        'diag.col_count', 'diag.col_path', 'diag.col_elapsed'].forEach(function (key) {
        assert.ok(ruI18n.indexOf('"' + key + '"') > 0, 'нет ' + key + ' в ru.js');
        assert.ok(enI18n.indexOf('"' + key + '"') > 0, 'нет ' + key + ' в en.js');
    });
});

console.log('');
if (failures.length) {
    console.log('FAILED ' + failures.length + ' of ' + (passed + failures.length));
    failures.forEach(function (f) { console.log('  - ' + f); });
    process.exit(1);
}
console.log('OK: ' + passed + ' проверок');
