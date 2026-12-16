// unimate-page-contract.test.js - R903 (2026-12-16): статический контракт
// страницы «Анимация».
//
// Проверяется: разметка index.html (nav-пункт, контейнер, css/js), все
// data-i18n ключи страницы есть в ru.js и en.js, страница ходит только на
// админ-поверхность /api/v1/unimate/* и не содержит токена воркера.
//
// Запуск: node webui/tests/unimate-page-contract.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.join(__dirname, '..', '..');
const html = fs.readFileSync(path.join(ROOT, 'webui', 'index.html'), 'utf8');
const js = fs.readFileSync(path.join(ROOT, 'webui', 'js', 'modules', 'unimate-page.js'), 'utf8');
const css = fs.readFileSync(path.join(ROOT, 'webui', 'css', 'unimate.css'), 'utf8');
const ru = fs.readFileSync(path.join(ROOT, 'webui', 'js', 'i18n', 'ru.js'), 'utf8');
const en = fs.readFileSync(path.join(ROOT, 'webui', 'js', 'i18n', 'en.js'), 'utf8');

let passed = 0;
function check(name, fn) {
    fn();
    passed++;
    console.log('  ✓ ' + name);
}

function keysOf(src) {
    const set = new Set();
    const re = /"([A-Za-z][A-Za-z0-9_.]*)"\s*:/g;
    let m;
    while ((m = re.exec(src))) set.add(m[1]);
    return set;
}

function unimatePageBlock() {
    const start = html.indexOf('id="unimate-page"');
    assert.ok(start >= 0, 'в index.html нет #unimate-page');
    const end = html.indexOf('<!-- R802 (2026-11-29)', start);
    return html.slice(start, end > start ? end : start + 30000);
}

check('index.html: nav-пункт «Анимация» с data-page="unimate"', function () {
    assert.ok(/<a[^>]+href="#unimate"[^>]+data-page="unimate"/.test(html), 'нет пункта меню #unimate');
    assert.ok(/data-i18n="nav\.unimate"/.test(html), 'nav.unimate не размечен');
});

check('index.html: контейнер #unimate-page и подключения css/js', function () {
    assert.ok(/<div class="page" id="unimate-page">/.test(html), 'нет #unimate-page');
    assert.ok(/css\/unimate\.css\?v=/.test(html), 'не подключён unimate.css');
    assert.ok(/js\/modules\/unimate-page\.js\?v=/.test(html), 'не подключён unimate-page.js');
});

check('index.html: ключевые id формы, списков и сообщений', function () {
    const block = unimatePageBlock();
    for (const id of [
        'unimateBackends', 'unimateBackendSelect', 'unimateEngines', 'unimateModels',
        'unimateUploadForm', 'unimateAssetFile', 'unimateUploadBtn', 'unimateAssets',
        'unimateJobForm', 'unimateJobAsset', 'unimateJobModel', 'unimateJobPrompt',
        'unimatePromptPresets', 'unimateJobRepetitions', 'unimateJobSeed', 'unimateJobCfgScale',
        'unimateJobFormat', 'unimateGenerateBtn', 'unimateJobs',
        'unimateJobMessage', 'unimateAssetMessage', 'unimateEngineMessage',
        'unimateHelp'
    ]) {
        assert.ok(block.indexOf('id="' + id + '"') >= 0, 'нет #' + id);
    }
});

check('index.html: подробная справка по параметрам', function () {
    const block = unimatePageBlock();
    assert.ok(/<details id="unimateHelp"/.test(block), 'нет блока #unimateHelp');
    assert.ok(/data-i18n="unimate\.help\.title"/.test(block), 'у справки нет заголовка');
    const keys = ['workflow', 'rig', 'prompt', 'model', 'format', 'repetitions', 'seed', 'cfg', 'limits', 'auto', 'errors'];
    for (const k of keys) {
        assert.ok(block.indexOf('data-i18n="unimate.help.' + k + '"') >= 0,
            'в справке нет пункта unimate.help.' + k);
    }
});

check('страница: data-i18n ключи есть в ru.js и en.js', function () {
    const block = unimatePageBlock();
    const ruKeys = keysOf(ru);
    const enKeys = keysOf(en);
    const re = /data-i18n(?:-placeholder|-title)?="([A-Za-z][A-Za-z0-9_.]*)"/g;
    let m;
    const seen = new Set();
    while ((m = re.exec(block))) {
        const key = m[1];
        if (seen.has(key)) continue;
        seen.add(key);
        assert.ok(ruKeys.has(key), 'нет ru перевода: ' + key);
        assert.ok(enKeys.has(key), 'нет en перевода: ' + key);
    }
    assert.ok(seen.has('unimate.title'), 'не найдены ключи страницы');
    // Ключи заголовка и меню (вне блока контейнера).
    assert.ok(ruKeys.has('nav.unimate') && enKeys.has('nav.unimate'), 'нет nav.unimate');
    assert.ok(ruKeys.has('header.unimate') && enKeys.has('header.unimate'), 'нет header.unimate');
});

check('страница ходит только на /api/v1/unimate/*', function () {
    assert.ok(js.indexOf('/api/v1/unimate') >= 0, 'нет обращений к админ-поверхности');
    assert.ok(js.indexOf('/api/unimate/') < 0, 'недопустимый прямой путь к воркеру /api/unimate/');
    assert.ok(js.indexOf('X-API-Token') < 0, 'страница не должна подставлять токен воркера');
    assert.ok(/credentials:\s*'same-origin'/.test(js), 'нет credentials: same-origin');
    assert.ok(/Api\.getAuthHeaders/.test(js), 'нет window.Api.getAuthHeaders');
});

check('multipart-загрузка убирает Content-Type: application/json', function () {
    assert.ok(/delete uploadHeaders\['Content-Type'\]/.test(js),
        'Api.getAuthHeaders() кладёт JSON Content-Type; с FormData его нужно удалить');
    assert.ok(/new FormData\(\)/.test(js), 'нет multipart-загрузки рига');
});

check('страница: гейт по бэкендам и периодическая проверка', function () {
    assert.ok(/api\/v1\/unimate\/backends/.test(js), 'гейт не читает /backends');
    assert.ok(/setInterval\(gate,\s*15000\)/.test(js), 'нет повтора проверки раз в 15 с');
    assert.ok(/leaveToDashboard/.test(js), 'нет ухода с пропавшей страницы');
    assert.ok(/switchPage\('dashboard'\)/.test(js), 'нет перехода на дашборд');
});

check('чистые помощники экспортированы', function () {
    for (const name of [
        'gate', 'refreshCapabilities', 'refreshAssets', 'refreshJobs',
        'modelOptions', 'assetOptions', 'promptPresets', 'jobArtifactName',
        'statusClass', 'isActiveStatus', 'formatBytes'
    ]) {
        assert.ok(new RegExp('\\b' + name + ':').test(js.slice(js.lastIndexOf('window.UnimatePage'))), 'не экспортирован ' + name);
    }
});

check('css: используются только классы unimate-*', function () {
    assert.ok(/\.unimate-status-done/.test(css));
    assert.ok(/\.unimate-preset-chips/.test(css));
    assert.ok(/\.unimate-asset-card/.test(css));
    assert.ok(!/—/.test(css), 'в unimate.css найден em-dash (стиль-линт запрещает)');
});

console.log('\nOK: ' + passed + ' проверок (unimate-page-contract)');
