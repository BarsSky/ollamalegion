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

check('R1107: редактор плана слотов живёт в параметрах запуска модели', () => {
    const params = read('webui/js/modules/gguf-slot-plan-editor.js') + '\n' + read('webui/js/modules/gguf-detail-params.js');
    assert.ok(params.indexOf('data-mp-slotplan-enabled') >= 0, 'нет включения плана в карточке модели');
    assert.ok(params.indexOf('data-mp-slotplan-classes') >= 0, 'нет классов плана в карточке модели');
    assert.ok(params.indexOf('mpSlotPlanStats') >= 0, 'нет клиентской проверки плана');
    assert.ok(params.indexOf('mpSlotPlanRead') >= 0, 'план не читается из формы');
    assert.ok(params.indexOf('out.slotPlan') >= 0, 'план не отправляется в профиль');
    assert.ok(params.indexOf('out.contextPerSeq = st.maxCtx') >= 0, 'contextPerSeq не выводится из плана');
    const src = read('webui/js/modules/cppworker-params.js');
    assert.ok(src.indexOf('body.slotPlan') >= 0, 'существующий план не сохраняется мастером профиля');
    assert.ok(src.indexOf('readSlotPlanFromOverlay') >= 0, 'legacy-план мастера не читается');
});

check('план показывает итог в списке профилей и имеет i18n', () => {
    const src = read('webui/js/modules/cppworker-params.js');
    assert.ok(src.indexOf("meta.push('slots='") >= 0, 'список профилей не показывает план');
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    ['gguf.mp_slotplan_title', 'gguf.mp_slotplan_help', 'gguf.mp_slotplan_enable'].forEach(key => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
});

console.log('\nslot plan R1101: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
