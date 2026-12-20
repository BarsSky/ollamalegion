// diagnostics-load-plan-r982.test.js - R982 (2026-12-20): секция диагностики
// «Последний план загрузки» R900.
//
// Запуск: node webui/tests/diagnostics-load-plan-r982.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

let passed = 0;
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  ✓ ' + name);
    } catch (e) {
        console.error('  ✗ ' + name + ' — ' + (e && e.message));
        throw e;
    }
}

const ROOT = path.join(__dirname, '..', '..');
const read = function (p) { return fs.readFileSync(path.join(ROOT, p), 'utf8'); };
const html = read('webui/index.html');
const diag = read('webui/js/modules/diagnostics.js');
const apiDiag = read('internal/api/diag_summary.go');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('index.html: карточка последнего плана загрузки', function () {
    assert.ok(html.indexOf('id="diagLastLoadPlan"') >= 0, 'нет контейнера #diagLastLoadPlan');
    assert.ok(html.indexOf('data-i18n="diag.section_load_plan"') >= 0, 'нет заголовка секции');
    assert.ok(html.indexOf('data-diag-copy="load_plan"') >= 0, 'нет кнопки копирования');
});

check('diagnostics.js: рендер и копирование плана', function () {
    assert.ok(diag.indexOf('renderLastLoadPlan') >= 0, 'нет рендера');
    assert.ok(diag.indexOf("getElementById('diagLastLoadPlan')") >= 0, 'render() не заполняет секцию');
    assert.ok(diag.indexOf("name === 'load_plan'") >= 0, 'sectionText не умеет load_plan');
    assert.ok(diag.indexOf('last_load_plan') >= 0, 'нет чтения last_load_plan');
});

check('api: сводка отдаёт last_load_plan', function () {
    assert.ok(apiDiag.indexOf('"last_load_plan": balancer.LastLoadPlanDiagnosticsR982()') >= 0,
        'diagSummaryPayload не кладёт last_load_plan');
});

check('i18n: ключи секции есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const key of ['diag.section_load_plan', 'diag.load_plan_none']) {
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
});

console.log('\nPASS=' + passed);
