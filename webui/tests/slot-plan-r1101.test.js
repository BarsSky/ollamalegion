// slot-plan-r1101.test.js — R1101: WebUI-редактор ручного плана слотов.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('профиль-визард содержит редактор плана слотов', () => {
    const src = read('webui/js/modules/cppworker-params.js');
    assert.ok(src.indexOf('wizSlotPlanEnabled') >= 0, 'нет включения плана');
    assert.ok(src.indexOf('wizSlotPlanRows') >= 0, 'нет таблицы классов');
    assert.ok(src.indexOf('slotPlanStats') >= 0, 'нет клиентской проверки плана');
    assert.ok(src.indexOf('readSlotPlanFromOverlay') >= 0, 'план не читается из формы');
    assert.ok(src.indexOf('body.slotPlan') >= 0, 'план не отправляется в профиль');
    assert.ok(src.indexOf('body.contextPerSeq = st.maxCtx') >= 0, 'contextPerSeq не выводится из плана');
});

check('план показывает итог в списке профилей и имеет i18n', () => {
    const src = read('webui/js/modules/cppworker-params.js');
    assert.ok(src.indexOf("meta.push('slots='") >= 0, 'список профилей не показывает план');
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    ['settings.profiles.slot_plan', 'settings.profiles.slot_plan_help'].forEach(key => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
});

console.log('\nslot plan R1101: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
