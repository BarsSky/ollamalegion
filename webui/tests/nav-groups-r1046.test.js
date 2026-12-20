// nav-groups-r1046.test.js — R1046 (2026-12-20): семантические группы WebUI.
//
// Проверяет разметку групп, i18n, CSS, подключение nav-groups.js и базовую
// логику скрытия пустых групп/раскрытия активной без браузера.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const ROOT = path.join(__dirname, '..', '..');
const read = function (p) { return fs.readFileSync(path.join(ROOT, p), 'utf8'); };
const html = read('webui/index.html');
const css = read('webui/css/layout.css');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');
const page = read('webui/js/modules/studio2d-page.js');

let passed = 0;
const failures = [];
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { failures.push(name + ': ' + (e && e.message)); console.error('  ✗ ' + name + ' — ' + (e && e.message)); }
}

check('index.html: шесть семантических групп и все страницы сохранены', function () {
    const groups = ['overview', 'media', 'models', 'workers', 'training', 'system'];
    for (const g of groups) {
        assert.ok(html.indexOf('data-nav-group="' + g + '"') >= 0, 'нет группы ' + g);
        assert.ok(html.indexOf('data-nav-group-toggle="' + g + '"') >= 0, 'нет кнопки группы ' + g);
        assert.ok(html.indexOf('data-i18n="nav.group_' + g + '"') >= 0, 'нет i18n заголовка ' + g);
    }
    for (const p of ['dashboard', 'monitor', 'sessions', 'queue', 'backends', 'models',
        'gguf', 'image', 'media', 'training', 'reexport', 'unimate', 'studio2d', 'virtual-models',
        'agents', 'logs', 'health', 'tests', 'reference', 'settings']) {
        assert.ok(html.indexOf('data-page="' + p + '"') >= 0, 'потеряна страница ' + p);
    }
    assert.ok(/class="nav-group-toggle"/.test(html), 'заголовок группы не оформлен кнопкой');
    assert.ok(/<a[^>]*class="nav-item[^"]*"[^>]*data-page="dashboard"/.test(html), 'dashboard вне nav-item');
});

check('index.html: studio2d скрыта до health-пробы, страница тоже скрыта', function () {
    const nav = /<a[^>]*data-page="studio2d"[^>]*>/.exec(html);
    assert.ok(nav, 'нет пункта studio2d');
    assert.ok(/style="display:none"/.test(nav[0]), 'пункт studio2d не скрыт по умолчанию: ' + nav[0]);
    const pageDiv = /<div[^>]*id="studio2d-page"[^>]*>/.exec(html);
    assert.ok(pageDiv, 'нет #studio2d-page');
    assert.ok(/style="display:none"/.test(pageDiv[0]), '#studio2d-page не скрыт по умолчанию');
});

check('index.html: nav-groups.js загружается до гейтов и studio2d-page', function () {
    const groupsAt = html.indexOf('js/modules/nav-groups.js');
    const appAt = html.indexOf('js/app.js');
    const studioAt = html.indexOf('js/modules/studio2d-page.js');
    const typeFilterAt = html.indexOf('js/modules/backend-type-filter.js');
    assert.ok(groupsAt > 0, 'нет подключения nav-groups.js');
    assert.ok(groupsAt < appAt && groupsAt < studioAt && groupsAt < typeFilterAt,
        'nav-groups.js должен идти до app.js, studio2d-page.js и backend-type-filter.js');
});

check('CSS: группы, свёрнутость и скрытие пустой группы', function () {
    assert.ok(/\.nav-group-toggle\s*\{/.test(css), 'нет стиля кнопки группы');
    assert.ok(/\.nav-group-items\s*\{/.test(css), 'нет контейнера пунктов группы');
    assert.ok(/\.nav-group\.collapsed\s+\.nav-group-items\s*\{\s*display:\s*none/.test(css),
        'свёрнутая группа не скрывает пункты');
    assert.ok(/\.nav-group\[hidden\]\s*\{\s*display:\s*none/.test(css),
        'скрытая группа не убирается из потока');
});

check('i18n: ключи групп и новые подписи в ru/en', function () {
    for (const k of ['nav.group_overview', 'nav.group_media', 'nav.group_models',
        'nav.group_workers', 'nav.group_training', 'nav.group_system']) {
        assert.ok(ru.indexOf('"' + k + '":') >= 0, 'нет ru ' + k);
        assert.ok(en.indexOf('"' + k + '":') >= 0, 'нет en ' + k);
    }
    assert.ok(ru.indexOf('"nav.image_models": "Изображения"') >= 0, 'RU Image-модели не переименованы');
    assert.ok(ru.indexOf('"nav.media": "Музыка и 3D"') >= 0, 'RU Медиа не переименовано');
    assert.ok(ru.indexOf('"nav.unimate": "Анимация 3D"') >= 0, 'RU Анимация не переименована');
    assert.ok(en.indexOf('"nav.image_models": "Images"') >= 0, 'EN image label');
    assert.ok(en.indexOf('"nav.media": "Music & 3D"') >= 0, 'EN media label');
    assert.ok(en.indexOf('"nav.unimate": "3D animation"') >= 0, 'EN animation label');
});

check('реехпорт: страница-обёртка, скрыта до доступности и подключена', function () {
    const pageDiv = /<div[^>]*id="reexport-page"[^>]*>/.exec(html);
    assert.ok(pageDiv && /style="display:none"/.test(pageDiv[0]), 'страница reexport не скрыта до пробы');
    const nav = /<a[^>]*data-page="reexport"[^>]*>/.exec(html);
    assert.ok(nav && /style="display:none"/.test(nav[0]), 'пункт reexport не скрыт до пробы');
    assert.ok(html.indexOf('id="ggufReexportPageHost"') >= 0, 'нет хоста страницы ре-экспорта');
    assert.ok(html.indexOf('js/modules/reexport-page.js') >= 0, 'нет reexport-page.js');
    assert.ok(ru.indexOf('"nav.reexport":') >= 0 && en.indexOf('"nav.reexport":') >= 0, 'нет nav.reexport');
    assert.ok(ru.indexOf('"header.reexport":') >= 0 && en.indexOf('"header.reexport":') >= 0, 'нет header.reexport');
});

check('студия: health-проба и скрытие при недоступном сервисе', function () {
    assert.ok(page.indexOf('/api/v1/studio2d/health') >= 0, 'нет health-пробы studio2dworker');
    assert.ok(page.indexOf('function gate()') >= 0 && page.indexOf('window.Studio2DPage') >= 0,
        'gate не интегрирован в studio2d-page.js');
    assert.ok(page.indexOf('setStudioVisible') >= 0, 'нет переключателя видимости студии');
    assert.ok(page.indexOf("window.addEventListener('hashchange', gate)") >= 0,
        'hashchange не перепроверяет доступность студии');
});

// --- исполняющая проверка NavGroups.sync на минимальном DOM -----------------
function makeItem(visible) {
    return { hidden: false, style: { display: visible ? '' : 'none' }, classList: { contains() { return false; } } };
}
function makeGroup(name, items, activeItem, collapsed) {
    const button = { attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; } };
    const classes = { collapsed: !!collapsed };
    return {
        hidden: false,
        items: items,
        classList: {
            contains(c) { return c === 'collapsed' ? classes.collapsed : !!classes[c]; },
            add(c) { classes[c] = true; },
            remove(c) { classes[c] = false; }
        },
        getAttribute(k) { return k === 'data-nav-group' ? name : ''; },
        querySelector(sel) { return sel === '[data-nav-group-toggle]' ? button : null; },
        querySelectorAll(sel) { return sel === '.nav-item' ? items : []; },
        contains(item) { return items.indexOf(item) >= 0; },
        _classes: classes,
        _button: button
    };
}
const visibleItem = makeItem(true);
const activeItem = makeItem(true);
const hiddenA = makeItem(false);
const hiddenB = makeItem(false);
const groups = [
    makeGroup('overview', [visibleItem], null, false),
    makeGroup('training', [hiddenA, hiddenB], null, false),
    makeGroup('system', [activeItem], activeItem, true)
];
global.window = global;
global.localStorage = {
    _v: { 'ollamalegion.nav.groups.v1': JSON.stringify({ system: true }) },
    getItem(k) { return this._v[k] || null; },
    setItem(k, v) { this._v[k] = String(v); }
};
global.document = {
    readyState: 'loading',
    addEventListener() {},
    querySelector(sel) {
        if (sel === '.nav-group') return groups[0];
        if (sel === '.nav-item.active') return activeItem;
        return null;
    },
    querySelectorAll(sel) { return sel === '.nav-group' ? groups : []; }
};
require(path.join(__dirname, '..', 'js', 'modules', 'nav-groups.js'));
const NG = global.NavGroups;
assert.ok(NG && typeof NG.sync === 'function', 'nav-groups.js не выставил NavGroups.sync');
NG.sync();

check('NavGroups.sync: пустая группа скрыта, активная раскрыта, остальные помнят состояние', function () {
    assert.strictEqual(groups[1].hidden, true, 'группа без видимых пунктов не скрыта');
    assert.strictEqual(groups[1]._classes.collapsed, false, 'скрытая группа не должна менять свёрнутость');
    assert.strictEqual(groups[2]._classes.collapsed, false, 'активная группа не раскрыта');
    assert.strictEqual(groups[2]._button.attrs['aria-expanded'], 'true', 'aria-expanded активной группы');
    assert.strictEqual(groups[0]._classes.collapsed, false, 'обычная группа не должна схлопнуться');
});

if (failures.length) {
    console.error('\nИТОГ: ' + failures.length + ' проверок красных');
    process.exit(1);
}
console.log('\nИТОГ: ' + passed + ' проверок зелёные');
