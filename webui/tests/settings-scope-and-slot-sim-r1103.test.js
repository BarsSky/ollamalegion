// settings-scope-and-slot-sim-r1103.test.js — R1103: режимы общих настроек,
// поиск и предпросмотр выбора слота.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

global.window = global;
global.I18N = { t: (key, def) => def || key };
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; }
};

// cppworker-params.js не должен выполнять DOM-init при readyState=loading.
require('../js/modules/cppworker-params.js');
require('../js/modules/settings-scope-r1103.js');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

const C = global.CppWorkerParams;
const Scope = global.SettingsScopeR1103;
const plan = {
    version: 1,
    total_ctx: 32768,
    reserve: 0,
    policy: 'best_fit_no_spill',
    classes: [
        { name: 'agent', count: 1, ctx: 16384, priority: 10, allow_spill: false },
        { name: 'chat', count: 2, ctx: 8192, priority: 0, allow_spill: false }
    ]
};

check('R1103: симулятор выбирает минимальный достаточный класс', () => {
    const chat = C.slotPlanSimulate(plan, 1000, 2048, '');
    assert.strictEqual(chat.ok, true);
    assert.strictEqual(chat.className, 'chat');
    assert.strictEqual(chat.need, 3049);
    const agent = C.slotPlanSimulate(plan, 12000, 2000, '');
    assert.strictEqual(agent.ok, true);
    assert.strictEqual(agent.className, 'agent');
    assert.strictEqual(agent.need, 14001);
});

check('R1103: симулятор соблюдает явный класс и отказывает при need > cap', () => {
    const chosen = C.slotPlanSimulate(plan, 1000, 100, 'agent');
    assert.strictEqual(chosen.ok, true);
    assert.strictEqual(chosen.className, 'agent');
    const noFit = C.slotPlanSimulate(plan, 20000, 1000, '');
    assert.strictEqual(noFit.ok, false);
    const tooSmall = C.slotPlanSimulate(plan, 9000, 1000, 'chat');
    assert.strictEqual(tooSmall.ok, false);
    const unknown = C.slotPlanSimulate(plan, 1000, 100, 'nope');
    assert.strictEqual(unknown.ok, false);
});

check('R1103: классификация секций общих Настроек', () => {
    assert.strictEqual(Scope.classify('section-hot-settings'), 'runtime');
    assert.strictEqual(Scope.classify('section-context-optimizer'), 'runtime');
    assert.strictEqual(Scope.classify('section-backend-limits'), 'runtime');
    assert.strictEqual(Scope.classify('section-general'), 'config');
    assert.strictEqual(Scope.classify('section-llama-cpp'), 'config');
    assert.strictEqual(Scope.classify('section-unknown-future'), 'config');
});

check('R1103: runtime/config режимы и поиск скрывают только чужие секции', () => {
    function classList() {
        const set = new Set();
        return {
            toggle(name, on) { if (on) set.add(name); else set.delete(name); },
            contains(name) { return set.has(name); }
        };
    }
    function node(id, text) {
        return { id, textContent: text || '', hidden: false, classList: classList() };
    }
    const sections = [
        node('section-log-language', 'Язык логов'),
        node('section-hot-settings', 'Горячие настройки'),
        node('section-general', 'Основные настройки'),
        node('section-users', 'Пользователи')
    ];
    const restartNotice = node('settingsRestartNotice', '');
    const saveNote = node('settingsSaveNote', '');
    const saveBtn = node('saveSettings', '');
    const formActions = node('form-actions', '');
    saveBtn.closest = () => formActions;
    const empty = node('settingsScopeEmpty', '');
    const toolbar = node('settingsScopeToolbar', '');
    const search = node('settingsSearch', '');
    const buttons = [
        { getAttribute: () => 'runtime', classList: classList(), setAttribute() {} },
        { getAttribute: () => 'config', classList: classList(), setAttribute() {} }
    ];
    const byId = {
        settingsScopeToolbar: toolbar,
        settingsSearch: search,
        settingsScopeEmpty: empty,
        saveSettings: saveBtn
    };
    global.document = {
        readyState: 'complete',
        addEventListener() {},
        getElementById(id) { return byId[id] || null; },
        querySelector(sel) {
            if (sel === '#settingsRestartNotice') return restartNotice;
            if (sel === '#settingsSaveNote') return saveNote;
            return null;
        },
        querySelectorAll(sel) {
            if (sel === '#settingsForm .settings-section') return sections;
            if (sel === '[data-settings-mode]') return buttons;
            return [];
        }
    };
    Scope.init();
    assert.strictEqual(sections[0].classList.contains('settings-mode-hidden'), false, 'runtime секция скрыта');
    assert.strictEqual(sections[2].classList.contains('settings-mode-hidden'), true, 'config секция видна в runtime');
    assert.strictEqual(formActions.classList.contains('settings-mode-hidden'), true, 'кнопка Save видна в runtime');

    Scope.setMode('config');
    assert.strictEqual(sections[2].classList.contains('settings-mode-hidden'), false, 'config секция скрыта');
    assert.strictEqual(sections[0].classList.contains('settings-mode-hidden'), true, 'runtime секция видна в config');
    assert.strictEqual(formActions.classList.contains('settings-mode-hidden'), false, 'Save скрыта в config');

    Scope.setQuery('основные');
    assert.strictEqual(sections[2].classList.contains('settings-mode-hidden'), false, 'поиск не нашёл секцию');
    assert.strictEqual(sections[3].classList.contains('settings-mode-hidden'), true, 'поиск не скрыл чужую секцию');
    Scope.setQuery('нет-такого');
    assert.strictEqual(empty.hidden, false, 'пустой результат не показан');
});

check('R1103: разметка режимов/поиска и i18n добавлены', () => {
    const html = read('webui/index.html');
    assert.ok(html.indexOf('settingsScopeToolbar') >= 0, 'нет toolbar режимов');
    assert.ok(html.indexOf('data-settings-mode="runtime"') >= 0, 'нет runtime-вкладки');
    assert.ok(html.indexOf('data-settings-mode="config"') >= 0, 'нет config-вкладки');
    assert.ok(html.indexOf('id="settingsSearch"') >= 0, 'нет поиска');
    assert.ok(html.indexOf('settings-scope-r1103.js') >= 0, 'скрипт не подключён');
    const css = read('webui/css/pages.css');
    assert.ok(css.indexOf('.settings-mode-hidden') >= 0, 'нет CSS скрытия');
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    ['settings.scope.mode_runtime', 'settings.scope.mode_config',
        'settings.scope.search_placeholder', 'settings.scope.empty',
        'settings.profiles.slot_plan_sim_title', 'settings.profiles.slot_plan_sim_run',
        'settings.profiles.slot_plan_sim_no_fit_auto'].forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
});

console.log('\nsettings scope + slot simulator R1103: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
