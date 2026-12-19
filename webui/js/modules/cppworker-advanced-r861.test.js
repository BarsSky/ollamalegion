// cppworker-advanced-r861.test.js — R861 (2026-12-07).
//
// Расширенные параметры llama.cpp в WebUI: схема полей (cppworker-advanced.js),
// её связь с формой профиля (cppworker-params.js) и с серверным типом
// (pkg/types/llama_advanced.go).
//
// ПОЧЕМУ ЭТОТ ТЕСТ СУЩЕСТВУЕТ. Три места описывают один и тот же набор:
//   1. WebUI-схема (FIELD: JSON-ключ, тип, min/enum);
//   2. серверный тип types.LlamaAdvanced (json-теги);
//   3. бэкенд-маппинг в internal/cppbackend.
// Разъехавшаяся схема не даёт ошибки в момент правки: WebUI просто отправит
// ключ, которого сервер не знает (строгий декодер → 400 invalid JSON), или
// покажет поле, которое никуда не едет. Тест держит (1) и (2) синхронными и
// проверяет, что форма профиля реально использует модуль.
//
// Run: node webui/js/modules/cppworker-advanced-r861.test.js

'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

let passed = 0;
const failures = [];
async function check(name, fn) {
    try {
        await fn();
        passed++;
        console.log('  ✓ ' + name);
    } catch (e) {
        failures.push(name + ': ' + e.message);
        console.log('  ✗ ' + name + ' — ' + e.message);
    }
}

// --- загрузка модуля в минимальном «браузерном» окружении ---
function loadModule(relPath, extraWindow) {
    const src = fs.readFileSync(path.join(__dirname, relPath), 'utf8');
    const sandboxWindow = extraWindow || {};
    // Модуль — IIFE, которому нужен только window.
    const fn = new Function('window', src + '\nreturn window;');
    return fn(sandboxWindow);
}

const win = loadModule('cppworker-advanced.js');
const ADV = win.CppWorkerAdvanced;
const ADV_FIXTURE = JSON.parse(fs.readFileSync(path.join(__dirname, '..', '..', 'tests', 'cppworker-advanced-fixture-r861.json'), 'utf8'));

// --- серверный тип: JSON-теги из pkg/types/llama_advanced.go ---
function serverAdvancedKeys() {
    const goPath = path.join(__dirname, '..', '..', '..', 'pkg', 'types', 'llama_advanced.go');
    const src = fs.readFileSync(goPath, 'utf8');
    const keys = new Set();
    // json:"n_ubatch,omitempty" — ключ до запятой/закрывающей кавычки.
    const re = /json:"([a-z0-9_]+)[,"]/g;
    let m;
    while ((m = re.exec(src)) !== null) {
        keys.add(m[1]);
    }
    return keys;
}

(async function main() {
    console.log('cppworker-advanced-r861:');

    await check('модуль экспортирует render/read/validate/FIELDS', () => {
        assert.strictEqual(typeof ADV.render, 'function');
        assert.strictEqual(typeof ADV.read, 'function');
        assert.strictEqual(typeof ADV.validate, 'function');
        assert.ok(Array.isArray(ADV.FIELDS) && ADV.FIELDS.length >= 15,
            'ожидалось >= 15 полей, got ' + ADV.FIELDS.length);
    });

    await check('набор ключей схемы совпадает с types.LlamaAdvanced', () => {
        const server = serverAdvancedKeys();
        const ui = new Set(ADV.FIELDS.map(f => f.key));
        const missingOnUI = [...server].filter(k => !ui.has(k));
        const extraOnUI = [...ui].filter(k => !server.has(k));
        assert.deepStrictEqual(missingOnUI, [], 'поля типа не показаны в UI: ' + missingOnUI.join(','));
        assert.deepStrictEqual(extraOnUI, [], 'UI шлёт ключи, которых нет в типе: ' + extraOnUI.join(','));
    });

    await check('у каждого поля есть подпись и подсказка', () => {
        ADV.FIELDS.forEach(f => {
            assert.ok(f.label && f.label.length > 0, f.key + ': нет label');
            assert.ok(f.help && f.help.length > 0, f.key + ': нет help');
            assert.ok(['int', 'float', 'bool3', 'enum'].indexOf(f.type) !== -1,
                f.key + ': неизвестный тип ' + f.type);
            if (f.type === 'enum') {
                assert.ok(Array.isArray(f.options) && f.options.length > 1, f.key + ': нет options');
            }
        });
    });

    await check('R861: JSON-фикстура проходит validate и roundtrip render→read', () => {
        const v = ADV.validate(ADV_FIXTURE);
        assert.strictEqual(v.ok, true, v.error);
        const container = { innerHTML: '' };
        ADV.render(container, ADV_FIXTURE);
        assert.ok(container.innerHTML.indexOf('wizAdv_n-ubatch') !== -1,
            'render не создал поле n_ubatch');
        const byId = {};
        ADV.FIELDS.forEach(function (f) {
            const id = 'wizAdv_' + f.key.replace(/_/g, '-');
            let value = ADV_FIXTURE[f.key];
            if (f.type === 'bool3') value = value ? 'on' : 'off';
            byId[id] = { value: String(value) };
        });
        const got = ADV.read({ querySelector: function (sel) { return byId[String(sel).replace(/^#/, '')] || null; } });
        assert.deepStrictEqual(got, ADV_FIXTURE,
            'read() разошёлся с JSON-фикстурой: ' + JSON.stringify(got));
    });

    await check('R941: render и validate используют i18n-ключи схемы', () => {
        const winI18n = loadModule('cppworker-advanced.js', {
            I18N: { t: function (key) { return 'T(' + key + ')'; } },
        });
        const container = { innerHTML: '' };
        winI18n.CppWorkerAdvanced.render(container, {});
        assert.ok(container.innerHTML.indexOf('T(advanced.group.main)') !== -1,
            'группа не переведена');
        assert.ok(container.innerHTML.indexOf('T(advanced.n_ubatch.label)') !== -1,
            'label поля не переведён');
        assert.ok(container.innerHTML.indexOf('T(advanced.n_ubatch.help)') !== -1,
            'help поля не переведён');
        assert.ok(container.innerHTML.indexOf('T(advanced.opt.not_set)') !== -1,
            'опция enum/bool3 не переведена');
        const bad = winI18n.CppWorkerAdvanced.validate({ n_ubatch: 0 });
        assert.ok(/T\(advanced\.error\.min\)/.test(bad.error),
            'ошибка валидации не переведена: ' + bad.error);
    });

    await check('validate: корректный набор проходит', () => {
        const r = ADV.validate({
            n_ubatch: 256,
            n_threads_batch: 8,
            load_mode: 'mmap_mlock',
            offload_kqv: false,
            kv_unified: true,
            n_rs_seq: 4,
            ctx_type: 'default',
            pooling_type: 'mean',
            rope_scaling_type: 'yarn',
            rope_freq_base: 10000,
            yarn_orig_ctx: 4096
        });
        assert.strictEqual(r.ok, true, r.error);
    });

    await check('validate: n_ubatch=0 отклоняется (как на сервере)', () => {
        const r = ADV.validate({ n_ubatch: 0 });
        assert.strictEqual(r.ok, false);
        assert.ok(/n_ubatch/.test(r.error), r.error);
    });

    await check('validate: неизвестный load_mode отклоняется', () => {
        const r = ADV.validate({ load_mode: 'bogus' });
        assert.strictEqual(r.ok, false);
    });

    await check('validate: дробный n_ubatch отклоняется', () => {
        const r = ADV.validate({ n_ubatch: 1.5 });
        assert.strictEqual(r.ok, false);
    });

    await check('validate: rope_freq_base=0 отклоняется', () => {
        const r = ADV.validate({ rope_freq_base: 0 });
        assert.strictEqual(r.ok, false);
    });

    await check('validate: пустой объект — валиден (снятие настроек)', () => {
        const r = ADV.validate({});
        assert.strictEqual(r.ok, true, r.error);
    });

    // Форма профиля (cppworker-params.js) должна реально использовать модуль:
    // контейнер, render, read и отправка advanced в теле.
    const paramsSrc = fs.readFileSync(path.join(__dirname, 'cppworker-params.js'), 'utf8');
    await check('форма профиля содержит контейнер wizAdvancedLlama', () => {
        assert.ok(paramsSrc.indexOf('id="wizAdvancedLlama"') !== -1,
            'нет контейнера для расширенных полей');
    });
    await check('форма профиля рисует и читает расширенные поля через модуль', () => {
        assert.ok(/CppWorkerAdvanced\.render\s*\(/.test(paramsSrc), 'render не вызывается');
        assert.ok(/CppWorkerAdvanced\.read\s*\(/.test(paramsSrc), 'read не вызывается');
    });
    await check('форма профиля отправляет advanced в теле профиля', () => {
        assert.ok(/body\.advanced\s*=\s*state\.advanced/.test(paramsSrc),
            'body.advanced не заполняется — сохранение потеряет настройки');
    });
    await check('форма профиля валидирует advanced до отправки', () => {
        assert.ok(/CppWorkerAdvanced\.validate\s*\(/.test(paramsSrc),
            'нет валидации advanced в validateWizardState');
    });
    await check('index.html подключает модуль до cppworker-params.js', () => {
        const html = fs.readFileSync(path.join(__dirname, '..', '..', 'index.html'), 'utf8');
        const iAdv = html.indexOf('cppworker-advanced.js');
        const iParams = html.indexOf('cppworker-params.js');
        assert.ok(iAdv !== -1, 'cppworker-advanced.js не подключён в index.html');
        assert.ok(iParams !== -1, 'cppworker-params.js не подключён в index.html');
        assert.ok(iAdv < iParams, 'модуль должен идти ДО cppworker-params.js (defer — порядок важен)');
    });

    console.log('');
    if (failures.length) {
        console.log('cppworker-advanced-r861: FAILED (' + failures.length + ')');
        failures.forEach(f => console.log('  - ' + f));
        process.exit(1);
    }
    console.log('cppworker-advanced-r861: OK (' + passed + ' checks passed)');
})();
