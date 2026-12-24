// model-slotplan-params-r1107.test.js — R1107: ручной план слотов перенесён
// в «Параметры запуска этой модели» (карточка модели), а профиль-визард его
// только сохраняет. Проверяем разметку, сборку тела профиля и loaded-значения.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const ROOT = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

global.window = global;
global.Utils = {
    escapeHtml: function (s) {
        return String(s === null || s === undefined ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
    }
};
const DICT = {
    'gguf.mp_table_active': 'Действующие значения',
    'gguf.mp_table_set': 'Задать для загрузки / перезагрузки',
    'gguf.mp_col_param': 'Параметр',
    'gguf.mp_col_value': 'Значение',
    'gguf.mp_col_source': 'Источник',
    'gguf.mp_col_profile': 'В профиле',
    'gguf.mp_col_set': 'Задать',
    'gguf.mp_apply': 'Применить и перезагрузить',
    'gguf.mp_apply_hint': 'Применение сохранит профиль модели и перезагрузит её.',
    'gguf.mp_set_hint': 'Пустое поле = наследуется.',
    'gguf.mp_active_hint_loaded': 'Что реально действует у загруженной модели.',
    'gguf.mp_active_hint_disk': 'Модель не загружена.',
    'gguf.mp_advanced': 'Дополнительно',
    'gguf.mp_inherit': 'наследуется',
    'gguf.mp_on': 'включено',
    'gguf.mp_off': 'выключено',
    'gguf.mp_unknown': '—',
    'gguf.mp_not_in_profile': '— не задано —',
    'gguf.mp_list_placeholder': 'через запятую',
    'gguf.mp_slotplan_title': 'Ручной план слотов',
    'gguf.mp_slotplan_optional': 'необязательно',
    'gguf.mp_slotplan_help': 'Помощь',
    'gguf.mp_slotplan_enable': 'Включить',
    'gguf.mp_slotplan_required': 'Обязательные поля',
    'gguf.mp_slotplan_advanced': 'Дополнительно (необязательно)',
    'gguf.mp_slotplan_advanced_hint': 'Подсказка',
    'gguf.mp_slotplan_invalid': 'План слотов: '
};
global.I18N = { t: function (key) { return Object.prototype.hasOwnProperty.call(DICT, key) ? DICT[key] : key; } };
global.window.I18N = global.I18N;
global.window.GgufModule = {
    _: function (key, fallback) {
        if (Object.prototype.hasOwnProperty.call(DICT, key)) return DICT[key];
        return fallback === undefined ? key : fallback;
    },
    formatFileSize: function (n) { return String(n); },
    stripGGUF: function (n) { return n; },
    currentBackend: function () { return { id: 'bk-1' }; },
    loadBlockedByDonor: function () { return false; },
    formatVramMB: function (n) { return String(n); },
    showToast: function () {}
};
global.document = {
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; },
    getElementById: function () { return null; },
    createElement: function () { return { style: {}, setAttribute() {}, appendChild() {} }; },
    addEventListener: function () {}
};

require('../js/modules/gguf-renderer-state.js');
require('../js/modules/gguf-detail-models.js');
require('../js/modules/gguf-detail-params.js');
require('../js/modules/gguf-detail-settings.js');
require('../js/modules/gguf-renderer-detail-render.js');
const M = global.window.GgufModule;

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('R1107: слот-план рисуется в параметрах запуска модели карточками, не таблицей', () => {
    const html = M.renderModelParamsEditor('m1', {}, { source: 'disk' });
    const start = html.indexOf('data-mp-block="slotplan"');
    const end = html.indexOf('data-mp-block="form"', start);
    assert.ok(start >= 0 && end > start, 'блок плана слотов не найден');
    const block = html.slice(start, end);
    assert.ok(block.indexOf('data-mp-slotplan-enabled') >= 0, 'нет включения плана');
    assert.ok(block.indexOf('data-mp-slotplan-total') >= 0, 'нет общего пула');
    assert.ok(block.indexOf('data-mp-slotplan-classes') >= 0, 'нет контейнера классов');
    assert.ok(block.indexOf('data-mp-slotplan-sim-run') >= 0, 'нет проверки запроса');
    assert.strictEqual(block.indexOf('<table'), -1, 'план слотов снова использует таблицу');
    const src = read('webui/js/modules/gguf-slot-plan-editor.js') + '\n' + read('webui/js/modules/gguf-detail-params.js');
    assert.ok(src.indexOf('data-mp-slot-class') >= 0, 'нет карточки класса');
    assert.ok(src.indexOf('gguf.mp_slotplan_required') >= 0, 'нет пояснения обязательных полей');
    assert.ok(src.indexOf('gguf.mp_slotplan_advanced') >= 0, 'нет необязательного блока');
});

check('R1107: collectModelParams отправляет slotPlan и выводит из него legacy-поля', () => {
    function field(value, checked) {
        return { value: value, checked: !!checked, type: 'number' };
    }
    function card(fields) {
        return {
            querySelector: function (sel) {
                const m = sel.match(/data-slot-field="([^"]+)"/);
                return m ? fields[m[1]] : null;
            }
        };
    }
    const toggle = { checked: true };
    const cards = [
        card({
            name: field('chat'), count: field('2'), ctx: field('8192'),
            priority: field('0'), allow_spill: field('', false)
        }),
        card({
            name: field('agent'), count: field('1'), ctx: field('16384'),
            priority: field('10'), allow_spill: field('', false)
        })
    ];
    const block = {
        querySelector: function (sel) {
            if (sel === '[data-mp-slotplan-enabled]') return toggle;
            if (sel === '[data-mp-slotplan-total]') return field('49152');
            if (sel === '[data-mp-slotplan-reserve]') return field('0');
            return null;
        },
        querySelectorAll: function (sel) {
            if (sel === '[data-mp-slot-class]') return cards;
            return [];
        }
    };
    const root = {
        querySelectorAll: function (sel) {
            if (sel === '.gguf-mp-field') return [];
            return [];
        },
        querySelector: function (sel) {
            if (sel === '[data-mp-block="slotplan"]') return block;
            return null;
        },
        _ggufMpProfileR1107: { advanced: { n_ubatch: 128 } }
    };
    global.document.querySelector = function (sel) {
        return sel === '.gguf-mp-editor[data-model="m1"]' ? root : null;
    };
    const body = M.collectModelParams('m1');
    assert.ok(body && body.slotPlan, 'slotPlan не попал в тело профиля');
    assert.strictEqual(body.slotPlan.total_ctx, 49152);
    assert.strictEqual(body.slotPlan.classes.length, 2);
    assert.strictEqual(body.contextLength, 49152, 'contextLength не выведен из плана');
    assert.strictEqual(body.parallel, 3, 'parallel не выведен из плана');
    assert.strictEqual(body.contextPerSeq, 16384, 'contextPerSeq не выведен из плана');
    assert.strictEqual(body.contextLengthAuto, false);
    assert.strictEqual(body.contextLengthMax, 0);
    assert.strictEqual(body.advanced.kv_unified, true, 'kv_unified не включён');
    assert.strictEqual(body.advanced.n_ubatch, 128, 'существующий advanced потерян');

    toggle.checked = false;
    const off = M.collectModelParams('m1');
    assert.strictEqual(off.slotPlan, null, 'выключение плана не снимает slotPlan');
});

check('R1107: локальная карточка загруженной модели показывает действующие значения', () => {
    const src = read('webui/js/modules/gguf-detail-models.js');
    assert.ok(src.indexOf("renderModelParamsEditor(name, loadedParamsFor(loadedRow, rt)") >= 0,
        'карточка модели на диске не использует loaded-значения для загруженной модели');
    assert.ok(src.indexOf("source: 'loaded', model: loadedRow") >= 0,
        'карточка модели на диске не передаёт source: loaded');
    // Поведенческая проверка: тот же путь определения loadedRow.
    M.state.selectedBackendId = 'bk-1';
    M.state.localModels = [{ name: 'm1.gguf', path: '/app/models/m1.gguf', size: 1, quantization: 'Q4_K_M' }];
    M.state.loadedModels = [{
        model: 'm1',
        path: '/app/models/m1.gguf',
        contextLength: 32768,
        contextSize: 32768,
        parameters: { contextLength: { value: 32768, source: 'profile' } }
    }];
    M.state.runtimeModels = {};
    M.state.modelProfiles = {};
    M.state.diskInventory = {};
    const pane = M.renderModelsPane();
    assert.ok(pane.indexOf('data-source="loaded"') >= 0,
        'загруженная локальная карточка не стала loaded-редактором');
    assert.ok(pane.indexOf('32768') >= 0,
        'действующее значение contextLength не попало в таблицу');
    assert.ok(pane.indexOf('Модель не загружена') < 0,
        'загруженная карточка всё ещё пишет «модель не загружена»');
});

check('R1107: мастер профиля не редактирует план, но сохраняет существующий', () => {
    const src = read('webui/js/modules/cppworker-params.js');
    assert.ok(src.indexOf('slot_plan_wizard_note') >= 0, 'нет пояснения, где настраивать план');
    assert.ok(src.indexOf('overlay._slotPlanState') >= 0, 'мастер теряет существующий план');
    assert.ok(src.indexOf('slotPlanWizardSummary') >= 0, 'нет сводки плана в мастере');
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    ['gguf.mp_slotplan_title', 'gguf.mp_slotplan_required',
        'gguf.mp_slotplan_advanced', 'settings.profiles.slot_plan_wizard_note'].forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
});

console.log('\nmodel slot plan params R1107: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
