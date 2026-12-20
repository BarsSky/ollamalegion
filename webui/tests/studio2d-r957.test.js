// studio2d-r957.test.js - R957 (2026-12-20): прототип 2D-студии.
//
// Проверяет: проводку страницы (nav, секция, плеер, скрипты), вендоренный
// OpenBone-плеер и лицензию, демо-файл, чистые помощники модуля и i18n-пары.
//
// Запуск: node webui/tests/studio2d-r957.test.js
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
const css = read('webui/css/studio2d.css');
const page = read('webui/js/modules/studio2d-page.js');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');
const bundle = read('webui/js/vendor/openbone-player.js');

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

check('index.html: nav и страница 2D-студии', function () {
    assert.ok(html.indexOf('href="#studio2d"') >= 0, 'нет пункта меню #studio2d');
    assert.ok(html.indexOf('data-page="studio2d"') >= 0, 'нет data-page=studio2d');
    assert.ok(html.indexOf('data-i18n="nav.studio2d"') >= 0, 'пункт меню не переводится');
    assert.ok(html.indexOf('id="studio2d-page"') >= 0, 'нет страницы #studio2d-page');
    assert.ok(html.indexOf('data-i18n="studio2d.title"') >= 0, 'нет заголовка страницы');
    const app = read('webui/js/app.js');
    assert.ok(/known\s*=\s*\[[^\]]*'studio2d'/.test(app), 'studio2d не добавлен в known (F5/прямая ссылка)');
    assert.ok(app.indexOf('studio2d: \'2D Studio\'') >= 0 || app.indexOf("studio2d: '2D Studio'") >= 0,
        'нет fallback-заголовка Studio2D');
});

check('index.html: плеер, файл, демо и кнопки 2D-студии', function () {
    for (const id of [
        'studio2dFileInput', 'studio2dDemoBtn', 'studio2dPlayBtn', 'studio2dPauseBtn',
        'studio2dMessage', 'studio2dPlayer', 'studio2dSummary', 'studio2dEvents'
    ]) {
        assert.ok(html.indexOf('id="' + id + '"') >= 0, 'нет #' + id);
    }
    assert.ok(html.indexOf('<openbone-player') >= 0, 'нет элемента <openbone-player>');
    assert.ok(html.indexOf('accept=".obonb,.obone"') >= 0, 'file input не принимает .obonb/.obone');
    assert.ok(html.indexOf('data-i18n="studio2d.import"') >= 0, 'кнопка импорта не переводится');
});

check('index.html: CSS и скрипты подключены в правильном порядке', function () {
    assert.ok(html.indexOf('css/studio2d.css') >= 0, 'нет CSS студии');
    const bundleAt = html.indexOf('js/vendor/openbone-player.js');
    const pageAt = html.indexOf('js/modules/studio2d-page.js');
    assert.ok(bundleAt > 0 && pageAt > 0, 'нет одного из скриптов 2D-студии');
    assert.ok(bundleAt < pageAt, 'OpenBone-плеер подключён после studio2d-page.js');
});

check('vendor: OpenBone-плеер 0.4.21, лицензия и описание сборки', function () {
    assert.ok(bundle.length > 100000, 'вендоренный бандл подозрительно мал');
    assert.ok(bundle.indexOf('OpenBone web player 0.4.21') >= 0, 'в бандле нет версии 0.4.21');
    assert.ok(bundle.indexOf('var OpenBone=') >= 0, 'бандл не выставляет window.OpenBone');
    assert.ok(fs.existsSync(path.join(ROOT, 'webui/js/vendor/OPENBONE-PLAYER-LICENSE.txt')), 'нет лицензии OpenBone');
    assert.ok(fs.existsSync(path.join(ROOT, 'webui/js/vendor/OPENBONE_PLAYER.md')), 'нет описания сборки бандла');
});

check('demo: синтетический .obonb в examples', function () {
    const p = path.join(ROOT, 'webui/js/examples/studio2d/demo.obonb');
    assert.ok(fs.existsSync(p), 'нет demo.obonb');
    const bytes = fs.readFileSync(p);
    assert.strictEqual(bytes.subarray(0, 4).toString('ascii'), 'OBNB', 'demo.obonb не бинарный OpenBone');
    assert.ok(bytes.length > 10000, 'demo.obonb подозрительно мал');
});

check('css: адаптивная раскладка и плеер', function () {
    assert.ok(css.indexOf('.studio2d-layout') >= 0, 'нет раскладки студии');
    assert.ok(css.indexOf('.studio2d-player') >= 0, 'нет стиля плеера');
    assert.ok(css.indexOf('@media (max-width: 900px)') >= 0, 'нет мобильного брейкпоинта');
});

check('page: OpenBone parseDocument и безопасный вывод через textContent', function () {
    assert.ok(page.indexOf('window.OpenBone.parseDocument') >= 0, 'модуль не парсит OpenBone-документ');
    assert.ok(page.indexOf('window.Studio2DPage') >= 0, 'модуль не экспортирует Studio2DPage');
    assert.ok(page.indexOf('Blob') >= 0 && page.indexOf('createObjectURL') >= 0, 'файл не превращается в Blob URL');
    assert.ok(page.indexOf('textContent') >= 0, 'значения документа не выводятся через textContent');
    assert.ok(page.indexOf('innerHTML') < 0, 'модуль не должен вставлять имена из документа через innerHTML');
    // R985: список image-моделей читается через штатный API; документ и файлы
    // по-прежнему не отправляются на сервер.
    assert.ok(page.indexOf('/api/v1/image/backends') >= 0, 'нет чтения списка image-бэкендов');
    assert.ok(page.indexOf('/v1/images/generations') >= 0, 'T2I-форма не использует штатный API');
});

check('i18n: ключи nav/header/студии есть в ru.js и en.js', function () {
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    for (const k of [
        'nav.studio2d', 'header.studio2d', 'studio2d.title', 'studio2d.prototype',
        'studio2d.hint', 'studio2d.import', 'studio2d.demo', 'studio2d.play', 'studio2d.pause',
        'studio2d.summary.title', 'studio2d.summary.empty', 'studio2d.summary.name',
        'studio2d.summary.canvas', 'studio2d.summary.fps', 'studio2d.summary.images',
        'studio2d.summary.audio', 'studio2d.summary.animations', 'studio2d.summary.states',
        'studio2d.summary.events', 'studio2d.events.title', 'studio2d.events.empty',
        'studio2d.side.title', 'studio2d.side.import', 'studio2d.side.preview',
        'studio2d.side.summary', 'studio2d.side.scripts', 'studio2d.side.next',
        'studio2d.loading', 'studio2d.loaded', 'studio2d.error.open', 'studio2d.error.read',
        'studio2d.error.demo', 'studio2d.error.player', 'studio2d.error.player_runtime',
        'studio2d.error.play'
    ]) {
        assert.ok(ruKeys.has(k), 'нет ru перевода: ' + k);
        assert.ok(enKeys.has(k), 'нет en перевода: ' + k);
    }
});

// Чистые помощники модуля (без DOM-инициализации).
global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    createElement() { return {}; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;
assert.ok(S, 'studio2d-page.js обязан выставить window.Studio2DPage');

check('summaryFromDoc: поля, массивы и счётчики', function () {
    const s = S.summaryFromDoc({
        name: 'walker', width: 128, height: 128, fps: 8,
        images: [{ id: 'a' }, { id: 'b' }],
        audio: { assets: [{ id: 'step' }] },
        animations: [{ name: 'walk' }, { id: 'idle' }],
        stateMachines: [{ name: 'character' }],
        events: [{ name: 'footstep' }, { id: 'first' }]
    });
    assert.strictEqual(s.name, 'walker');
    assert.strictEqual(s.canvas, '128×128');
    assert.strictEqual(s.fps, 8);
    assert.strictEqual(s.images, 2);
    assert.strictEqual(s.audioAssets, 1);
    assert.deepStrictEqual(s.animations, ['walk', 'idle']);
    assert.deepStrictEqual(s.stateMachines, ['character']);
    assert.deepStrictEqual(s.events, ['footstep', 'first']);
    assert.strictEqual(S.summaryFromDoc(null), null);
    assert.strictEqual(S.summaryFromDoc({}).canvas, '0×0');
});

check('formatEventDetail: время, имя и payload', function () {
    assert.strictEqual(S.formatEventDetail({ time: 0.5, name: 'footstep', string: 'frame:4' }), '0.500 s footstep frame:4');
    assert.strictEqual(S.formatEventDetail({ time: 0.25, name: 'hit' }), '0.250 s hit');
    assert.strictEqual(S.formatEventDetail({ name: 'first' }), 'first');
    assert.strictEqual(S.formatEventDetail(null), '');
});

console.log('\nPASS=' + passed);
