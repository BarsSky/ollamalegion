// monitor-rpc-last-known-r883.test.js — R883 (2026-12-12).
//
// Запуск: node webui/js/modules/monitor-rpc-last-known-r883.test.js
// (в наборе: node scripts/run-webui-tests.js --filter=rpc-last-known-r883)
//
// ЖИВОЙ СИМПТОМ ПОСЛЕ R881g. Monitor показывал remote_free=0 у загруженной
// модели, и это читалось как «у донора 0 памяти». Ноль ОЖИДАЕМ: пока
// rpc-server донора занят генерацией, живой замер его VRAM невозможен. Но
// последний ИЗМЕРЕННЫЙ снимок у балансера есть (R348 → rpcRemoteLastKnown в
// /api/v1/cluster), и панель обязана показать его отдельной строкой с
// возрастом, а не выдавать за живое число и не молчать, оставляя один ноль.
//
// Проверяется:
//   1. живой замер 0 + снимок есть → строка «rpc-last-known: 7.0 / 7.9 GB ·
//      12 min ago» (возраст — снимка, а не «сейчас»);
//   2. живой замер есть → историю не рисуем (не сравниваем число с самим собой);
//   3. снимка нет, раскладка включена → явное «нет данных», а не 0;
//   4. полей раскладки нет вовсе → строку не выдумываем (старый балансер);
//   5. донор: «слоёв у донора: 27» + разбивка по модели/мастеру, 0 — как факт,
//      Known=false — как «нет данных» (0 нельзя читать как «ничего не считает»);
//   6. renderRow и ЖИВАЯ строка Monitor (layout-panel.rowLayoutCell, которую
//      рисует ui-renderer.js) содержат обе подписи;
//   7. новые ключи есть И в ru, И в en (иначе в ячейке виден сам ключ).

'use strict';

const assert = require('assert');

global.window = global;
global.MonitorApp = {
    esc: function (s) { return String(s === null || s === undefined ? '' : s); },
    fmtDur: function () { return '-'; },
    T: function (k) { return k; }
};

const RU_T = {
    'renderers.age_just_now': 'только что',
    'renderers.age_sec': 'с',
    'renderers.age_min': 'мин',
    'renderers.age_hour': 'ч',
    'renderers.ago': 'назад',
    'monitor.rpc.lastKnown': 'rpc-last-known',
    'monitor.rpc.lastKnownHint': 'Последний ИЗМЕРЕННЫЙ вклад узлов раскладки (снимок).',
    'monitor.rpc.noData': 'rpc: нет данных о доноре',
    'monitor.rpc.nodes': 'узл.',
    'monitor.donor.layers': 'слоёв у донора',
    'monitor.donor.layersNone': 'слоёв у донора: нет данных',
    'monitor.donor.layersHint': 'Сколько слоёв этот донор реально исполняет для мастеров раскладки.',
    'monitor.role.none': '— не задана —',
    'monitor.role.standalone': 'самодостаточный',
    'monitor.role.main': 'главный (раскладка)',
    'monitor.role.donor': 'донор (узел)',
    'monitor.role.title': 'Роль бэкенда в раскладке слоёв',
    'monitor.layout.on': 'раскладка включена',
    'monitor.layout.off': 'раскладка выключена',
    'monitor.layout.nodesShort': 'узл.',
    'monitor.layout.donorShort': 'узел раскладки',
    'monitor.layout.localShort': 'локально'
};
global.I18N = {
    t: function (key) {
        return Object.prototype.hasOwnProperty.call(RU_T, key) ? RU_T[key] : key;
    }
};

// DOM-заглушка: таблица бэкендов и панель раскладки (layout-panel.js при
// загрузке вешает обработчики и делает первый опрос).
const stubTbody = { innerHTML: '', querySelectorAll: function () { return []; } };
function makeEl(id) {
    return {
        id: id, innerHTML: '', textContent: '', value: '', style: {}, dataset: {},
        checked: false,
        classList: { add() {}, remove() {}, contains() { return false; } },
        addEventListener() {}, querySelectorAll() { return []; },
        setAttribute() {}, getAttribute() { return null; }, appendChild() {}
    };
}
const elements = {
    layoutMainSelect: makeEl('layoutMainSelect'),
    layoutDonorList: makeEl('layoutDonorList'),
    layoutStatus: makeEl('layoutStatus'),
    layoutStateBadge: makeEl('layoutStateBadge'),
    layoutApplyBtn: makeEl('layoutApplyBtn'),
    layoutLocalBtn: makeEl('layoutLocalBtn')
};
global.document = {
    readyState: 'complete',
    documentElement: { setAttribute() {} },
    querySelector: function (sel) { return sel === '#backendsTable tbody' ? stubTbody : null; },
    getElementById: function (id) { return elements[id] || null; },
    querySelectorAll: function () { return []; },
    createElement: function () { return makeEl(''); },
    addEventListener: function () {}
};
global.Utils = { showToast: function () {}, escapeHtml: function (s) { return String(s); } };
global.MonitorApiXhr = {
    fetchBackends: function () { return Promise.resolve({ backends: [] }); },
    setBackendRole: function () { return Promise.resolve(true); }
};

const fs = require('fs');
const path = require('path');
const NodeModule = require('module');

// Словари: проверяем, что новые ключи есть в ОБОИХ языках.
require('../../js/i18n/ru.js');
require('../../js/i18n/en.js');
const RU = global.I18N_RU;
const EN = global.I18N_EN;
const NEW_KEYS = [
    'monitor.rpc.lastKnown',
    'monitor.rpc.lastKnownHint',
    'monitor.rpc.noData',
    'monitor.rpc.nodes',
    'monitor.donor.layers',
    'monitor.donor.layersNone',
    'monitor.donor.layersHint'
];

// Модуль объявляет `const MonitorBackends = ...` и в браузере живёт как
// лексическая привязка; для Node кладём его в window (как остальные тесты).
const SRC = path.join(__dirname, 'monitor-backends.js');
const m = new NodeModule(SRC, module);
m._compile(fs.readFileSync(SRC, 'utf8') + '\nmodule.exports = MonitorBackends;', SRC);
const MB = m.exports;
global.window.MonitorBackends = MB;

// Живой путь Monitor: ui-renderer.js рисует строку таблицы и берёт ячейку
// раскладки из layout-panel.js — проверяем именно её, а не только модуль.
require('../monitor/layout-panel.js');
const ML = global.MonitorLayout;
assert.ok(ML && typeof ML.rowLayoutCell === 'function', 'MonitorLayout должен быть опубликован');

let checks = 0;
function check(name, fn) { fn(); checks++; console.log('  ✓ ' + name); }

// backendR883 — бэкенд в форме cluster state (llamaCpp + новые поля R883).
function backendR883(over) {
    return Object.assign({
        id: 'cppworker-gpu-bundled',
        backendType: 'llama_cpp',
        type: 'llama_cpp',
        role: 'main',
        llamaCpp: { rpcEnabled: true, vramRemoteFreeMb: 0, vramRemoteNodes: 0, vramRemoteSource: 'none' },
        rpcRemoteLastKnown: {
            freeMb: 7019, totalMb: 8123, nodes: 1, ageSec: 720, known: true
        }
    }, over || {});
}

check('R883: живой 0 + снимок → rpc-last-known с возрастом, а не 0', function () {
    const html = MB.rpcLastKnownNote(backendR883({}));
    assert.ok(/rpc-last-known/.test(html), 'нет подписи rpc-last-known: ' + html);
    assert.ok(/6\.9 \/ 7\.9 GB/.test(html), 'нет свободно/всего из снимка: ' + html);
    assert.ok(/12 мин назад/.test(html), 'нет возраста снимка (720 с → 12 мин): ' + html);
    assert.ok(!/0\.0 \/ 0\.0/.test(html), 'показаны нули вместо снимка: ' + html);
});

check('R883: живой замер есть → историю не подмешиваем', function () {
    const html = MB.rpcLastKnownNote(backendR883({
        llamaCpp: { rpcEnabled: true, vramRemoteFreeMb: 4096, vramRemoteNodes: 1 }
    }));
    assert.strictEqual(html, '', 'живой замер не должен сопровождаться строкой истории: ' + html);
});

check('R883: снимка нет, но раскладка включена → явное «нет данных», а не 0', function () {
    const html = MB.rpcLastKnownNote(backendR883({
        rpcRemoteLastKnown: { freeMb: 0, totalMb: 0, nodes: 0, ageSec: 0, known: false }
    }));
    assert.ok(/нет данных о доноре/.test(html), 'нет явного «нет данных»: ' + html);
    assert.ok(!/rpc-last-known:/.test(html), '«нет данных» не должно выглядеть как снимок: ' + html);
});

check('R883: без полей раскладки (старый балансер) строку не выдумываем', function () {
    assert.strictEqual(MB.rpcLastKnownNote({ id: 'x', type: 'llama_cpp' }), '',
        'без llamaCpp/rpcRemoteLastKnown строки быть не должно');
    assert.strictEqual(MB.rpcLastKnownNote(null), '', 'null не должен ронять рендер');
});

check('R883: слои донора — всего и разбивка по модели/мастеру', function () {
    const html = MB.donorLayersNote(backendR883({
        role: 'donor',
        donorServes: {
            known: true, totalLayers: 27,
            models: [{ model: 'Ternary-Bonsai-2.5-27B-Q2_0', backend: 'cppworker-gpu-bundled', layers: 27 }]
        }
    }));
    assert.ok(/слоёв у донора: 27/.test(html), 'нет числа слоёв донора: ' + html);
    assert.ok(/Ternary-Bonsai-2\.5-27B-Q2_0/.test(html), 'нет разбивки по модели: ' + html);
    assert.ok(/cppworker-gpu-bundled/.test(html), 'нет мастера в разбивке: ' + html);
});

check('R883: донор с 0 слоёв — факт; без метрик — «нет данных», а не 0', function () {
    const zero = MB.donorLayersNote(backendR883({
        role: 'donor', donorServes: { known: true, totalLayers: 0 }
    }));
    assert.ok(/слоёв у донора: 0/.test(zero), '0 слоёв должен быть виден как факт: ' + zero);

    const unknown = MB.donorLayersNote(backendR883({
        role: 'donor', donorServes: { known: false, totalLayers: 0 }
    }));
    assert.ok(/нет данных/.test(unknown), 'без метрик нужно «нет данных»: ' + unknown);
    assert.ok(!/слоёв у донора: 0/.test(unknown), '0 нельзя выдавать за факт без метрик: ' + unknown);
});

check('R883: мастеру строку «слоёв у донора: 0» не рисуем (это шум)', function () {
    assert.strictEqual(MB.donorLayersNote(backendR883({
        role: 'main', donorServes: { known: true, totalLayers: 0 }
    })), '', 'мастер не донор: пустая строка');
    assert.strictEqual(MB.donorLayersNote(backendR883({ role: 'donor' })), '',
        'без donorServes (старый балансер) строки быть не должно');
});

check('R883: строка таблицы модуля содержит обе подписи', function () {
    const row = MB.renderRow(backendR883({
        role: 'donor',
        donorServes: {
            known: true, totalLayers: 27,
            models: [{ model: 'm', backend: 'master', layers: 27 }]
        }
    }));
    assert.ok(/rpc-last-known/.test(row), 'в строке нет rpc-last-known: ' + row);
    assert.ok(/слоёв у донора: 27/.test(row), 'в строке нет слоёв донора: ' + row);
});

check('R883: ЖИВАЯ строка Monitor (layout-panel) содержит обе подписи', function () {
    // Роль донора в снапшоте кластера не едет — layout-panel берёт её из
    // /api/v1/backends (state.backends).
    ML._state.backends = [
        { id: 'cppworker-gpu-bundled', role: 'main' },
        { id: 'cppworker-cyborg-bundled', role: 'donor' }
    ];

    const masterCell = ML.rowLayoutCell(backendR883({}));
    assert.ok(/rpc-last-known/.test(masterCell), 'в ячейке мастера нет rpc-last-known: ' + masterCell);
    assert.ok(/12 мин назад/.test(masterCell), 'в ячейке мастера нет возраста снимка: ' + masterCell);

    const donorCell = ML.rowLayoutCell({
        id: 'cppworker-cyborg-bundled', backendType: 'llama_cpp',
        donorServes: {
            known: true, totalLayers: 27,
            models: [{ model: 'm', backend: 'cppworker-gpu-bundled', layers: 27 }]
        }
    });
    assert.ok(/слоёв у донора: 27/.test(donorCell),
        'в ячейке донора нет числа слоёв (роль из /api/v1/backends): ' + donorCell);
});

check('R883: ключи новых подписей есть и в ru, и в en', function () {
    assert.ok(RU && EN, 'словари ru/en должны загрузиться');
    NEW_KEYS.forEach(function (k) {
        assert.ok(Object.prototype.hasOwnProperty.call(RU, k), 'нет в ru: ' + k);
        assert.ok(Object.prototype.hasOwnProperty.call(EN, k), 'нет в en: ' + k);
    });
});

console.log('\nmonitor-rpc-last-known-r883: ' + checks + ' проверок пройдено');
