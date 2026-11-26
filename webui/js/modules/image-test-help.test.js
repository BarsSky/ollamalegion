// image-test-help.test.js — R769 (2026-11-26): справка по параметрам таба «Тест».
//
// Запуск: node webui/js/modules/image-test-help.test.js
//
// ЧТО ЗАЩИЩАЕМ (живая жалоба: «требуется полная справка и помощь во вкладке Тест
// здесь же у модели, чтобы понимать какой параметр за что отвечает»):
//   1. Каждый параметр формы таба имеет строку справки: prompt, negative, size,
//      steps, cfg, sampler, scheduler, seed, batch, surface + модель и кнопка
//      «Из профиля». Потерянная строка = оператор снова не знает, что это.
//   2. Все ключи существуют в ru.js И en.js и не равны сами себе (иначе на экране
//      литерал ключа — ровно тот дефект, от которого есть check_webui_i18n_keys.py,
//      но он смотрит только data-i18n в index.html, а таблица собирается в JS).
//   3. Разметка оболочки в index.html: #imgTestHelpDetails + #imgTestHelp, и
//      модуль в списке defer-скриптов (иначе справка не отрисуется никогда).
//   4. Справка собрана из ОДНОГО источника: html() упоминает каждый PARAMS.id
//      (data-param) и каждый hint (data-hint), т.е. таблица не отстаёт от данных.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}

// --- mocks: window / i18n ---------------------------------------------------
global.window = global;
global.addEventListener = function () {};
global.removeEventListener = function () {};

require('../i18n/ru.js');
require('../i18n/en.js');
const RU = global.I18N_RU;
const EN = global.I18N_EN;

const missingRu = [];
const missingEn = [];
global.I18N = {
    getLang: function () { return 'ru'; },
    t: function (key) {
        let s = RU[key];
        if (s === undefined) { if (missingRu.indexOf(key) === -1) missingRu.push(key); s = key; }
        return s;
    },
};

const helpEl = { innerHTML: '' };
const detailsEl = { open: false, scrollIntoView: function () {} };
global.document = {
    getElementById: function (id) {
        if (id === 'imgTestHelp') return helpEl;
        if (id === 'imgTestHelpDetails') return detailsEl;
        return null;
    },
    addEventListener: function () {},
};

require('./image-test-help.js');
const H = global.ImageTestHelp;
assert.ok(H, 'window.ImageTestHelp должен быть экспортирован');

const MODULE_SRC = fs.readFileSync(path.join(__dirname, 'image-test-help.js'), 'utf8');
const INDEX_HTML = fs.readFileSync(path.join(__dirname, '..', '..', 'index.html'), 'utf8');
const TEST_PAGE_SRC = fs.readFileSync(path.join(__dirname, 'image-test-page.js'), 'utf8');

console.log('image-test-help');

// --- 1. Состав справки ------------------------------------------------------
check('справка покрывает все параметры формы таба «Тест»', function () {
    const want = ['model', 'defaults', 'prompt', 'negative', 'size', 'steps', 'cfg',
        'sampler', 'scheduler', 'seed', 'batch', 'surface'];
    assert.deepStrictEqual(H._ids, want, 'состав параметров справки изменился: ' + H._ids.join(', '));
});

check('для каждого параметра есть подпись (ключ подписи поля) и описание', function () {
    const rows = H.params();
    assert.strictEqual(rows.length, H._ids.length);
    rows.forEach(function (r) {
        assert.ok(r.label && r.label !== r.labelKey, 'нет перевода подписи ' + r.labelKey);
        assert.ok(r.desc && r.desc !== r.descKey, 'нет перевода описания ' + r.descKey);
        assert.ok(r.desc.length >= 60, 'описание «' + r.id + '» слишком короткое, чтобы объяснять: ' + r.desc.length);
    });
});

check('«что делать, если» — на месте (гейт, медленно, чёрная картинка, VRAM, движок)', function () {
    assert.deepStrictEqual(H._hintIds, ['gate', 'slow', 'black', 'vram', 'engine']);
    H.hints().forEach(function (h) {
        assert.ok(h.text && h.text !== h.key, 'нет перевода подсказки ' + h.key);
    });
});

// --- 2. Переводы ------------------------------------------------------------
check('все ключи справки есть в ru.js', function () {
    H.html(); // собирает строки через I18N.t, пополняя missingRu
    assert.deepStrictEqual(missingRu, [], 'нет ключей в ru.js: ' + missingRu.join(', '));
});

check('все ключи справки есть в en.js (EN/RU не разъезжаются)', function () {
    const keys = ['imageTest.help_title', 'imageTest.help_btn', 'imageTest.model_hint',
        'imageTest.help_unavailable', 'imageTest.help_intro', 'imageTest.help_col_param',
        'imageTest.help_col_meaning', 'imageTest.help_hints_title'];
    H._ids.forEach(function (id) { keys.push('imageTest.help.' + id); });
    H._hintIds.forEach(function (id) { keys.push('imageTest.help.hint_' + id); });
    keys.forEach(function (k) {
        if (EN[k] === undefined) missingEn.push(k);
        assert.notStrictEqual(EN[k], undefined, 'нет ключа в en.js: ' + k);
        assert.notStrictEqual(EN[k], k, 'значение в en.js равно ключу: ' + k);
    });
    assert.deepStrictEqual(missingEn, []);
});

// --- 3. Разметка ------------------------------------------------------------
check('оболочка справки есть в index.html и модуль подключён defer-скриптом после страницы теста', function () {
    assert.ok(INDEX_HTML.indexOf('id="imgTestHelpDetails"') !== -1, 'нет #imgTestHelpDetails в index.html');
    assert.ok(INDEX_HTML.indexOf('id="imgTestHelp"') !== -1, 'нет #imgTestHelp в index.html');
    // Порядок проверяем по ТЕГАМ <script>, а не по первому упоминанию имени:
    // имена встречаются и в комментариях разметки, и такой indexOf сравнивал бы
    // комментарий с тегом (ложное падение).
    const tags = [];
    const re = /<script defer src="js\/modules\/([^"?]+)/g;
    let m;
    while ((m = re.exec(INDEX_HTML)) !== null) tags.push(m[1]);
    const pageAt = tags.indexOf('image-test-page.js');
    const helpAt = tags.indexOf('image-test-help.js');
    assert.ok(pageAt !== -1, 'image-test-page.js не подключён в index.html');
    assert.ok(helpAt !== -1, 'image-test-help.js не подключён в index.html');
    assert.ok(helpAt > pageAt, 'image-test-help.js должен идти после image-test-page.js');
});

check('кнопка «Справка» в шапке таба обрабатывается страницей теста', function () {
    assert.ok(INDEX_HTML.indexOf('data-imt-action="help"') !== -1, 'нет кнопки «Справка» в разметке');
    assert.ok(TEST_PAGE_SRC.indexOf("act === 'help'") !== -1, 'image-test-page.js не обрабатывает действие help');
    assert.ok(TEST_PAGE_SRC.indexOf('ImageTestHelp.open') !== -1, 'страница не открывает модуль справки');
});

// --- 4. Единый источник -----------------------------------------------------
check('html() строит строку на каждый параметр и каждую подсказку', function () {
    const html = H.html();
    H._ids.forEach(function (id) {
        assert.ok(html.indexOf('data-param="' + id + '"') !== -1, 'в таблице нет строки параметра ' + id);
    });
    H._hintIds.forEach(function (id) {
        assert.ok(html.indexOf('data-hint="' + id + '"') !== -1, 'в справке нет подсказки ' + id);
    });
    assert.ok(html.indexOf('imgTestHelpTable') !== -1, 'нет таблицы #imgTestHelpTable');
    // Экранирование: в тексте справки встречаются кавычки/апострофы — они не
    // должны ломать разметку (это ровно тот класс дефекта, что XSS через i18n).
    assert.strictEqual(html.indexOf('<script'), -1, 'в справке не должно быть скриптов');
});

check('open() раскрывает блок справки (details.open=true)', function () {
    assert.strictEqual(H.open(), true, 'open() не нашёл #imgTestHelpDetails');
    assert.strictEqual(global.document.getElementById('imgTestHelpDetails').open, true);
});

check('модуль не тянет сеть и не зависит от страницы теста (только i18n + DOM)', function () {
    assert.strictEqual(MODULE_SRC.indexOf('fetch('), -1, 'справка не должна ходить в сеть');
    assert.strictEqual(MODULE_SRC.indexOf('window.ImageTestPage'), -1, 'справка не должна зависеть от страницы теста');
});

console.log('\n' + (failures.length ? 'FAILED: ' + failures.length : 'OK: ' + passed + ' checks passed'));
if (failures.length) {
    failures.forEach(function (f) { console.error(' - ' + f); });
    process.exit(1);
}
