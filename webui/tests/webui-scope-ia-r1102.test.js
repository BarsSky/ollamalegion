// webui-scope-ia-r1102.test.js — R1102: разделение областей WebUI.
//
// Проверяет информационную архитектуру без браузера:
//   * настройки бэкенда больше не содержат профили/дефолты/каталог;
//   * профили моделей — отдельная вкладка GGUF;
//   * справка перенесена из общих «Настроек» в «Справка и шаблоны»;
//   * async-кэш профилей привязан к новой вкладке.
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

check('общие Настройки больше не содержат Help; он на странице «Справка и шаблоны»', () => {
    const html = read('webui/index.html');
    assert.strictEqual(html.indexOf('id="section-help"'), -1, 'секция Help осталась в общих Настройках');
    const refAt = html.indexOf('id="reference-page"');
    const helpPaneAt = html.indexOf('id="referenceHelpPane"');
    const helpLinkAt = html.indexOf('class="help-link"');
    const settingsAt = html.indexOf('<!-- Settings Page -->');
    assert.ok(refAt >= 0 && helpPaneAt > refAt, 'нет Help-панели на странице reference');
    assert.ok(helpLinkAt > helpPaneAt, 'Help-ссылки не внутри referenceHelpPane');
    assert.ok(settingsAt > helpLinkAt, 'Help-ссылки должны находиться до Settings Page');
    assert.ok(/data-ref-tab="help"/.test(html), 'нет вкладки Help');
});

check('reference-page.js сохраняет/восстанавливает/переключает help-вкладку', () => {
    const src = read('webui/js/modules/reference-page.js');
    assert.ok(src.indexOf("state.tab === 'help'") >= 0, 'save не учитывает help');
    assert.ok(src.indexOf("tab === 'help'") >= 0, 'restore/select не учитывает help');
    assert.ok(src.indexOf("byId('referenceHelpPane')") >= 0, 'renderTabs не управляет referenceHelpPane');
});

check('GGUF: профили моделей — отдельная вкладка, настройки бэкенда — без них', () => {
    const render = read('webui/js/modules/gguf-renderer-detail-render.js');
    const settings = read('webui/js/modules/gguf-detail-settings.js');
    assert.ok(/id:\s*'profiles'/.test(render), 'нет вкладки profiles');
    assert.ok(/case 'profiles':\s*return renderProfilesPane\(\)/.test(render),
        'renderDetailPane не обрабатывает profiles');
    const s0 = settings.indexOf('function renderSettingsPane()');
    const s1 = settings.indexOf('function renderProfilesPane()');
    assert.ok(s0 >= 0 && s1 > s0, 'функции панелей не найдены');
    const settingsBody = settings.slice(s0, s1);
    assert.strictEqual(settingsBody.indexOf('cppProfilesList'), -1,
        'настройки бэкенда всё ещё содержат профили');
    assert.strictEqual(settingsBody.indexOf('cpp-load-defaults'), -1,
        'настройки бэкенда всё ещё содержат defaults');
    assert.strictEqual(settingsBody.indexOf('cpp-model-catalog'), -1,
        'настройки бэкенда всё ещё содержат каталог');
    const p0 = s1;
    const p1 = settings.indexOf('// ---- Backend options load/save ----', p0);
    assert.ok(p1 > p0, 'не найден конец renderProfilesPane');
    const profilesBody = settings.slice(p0, p1);
    assert.ok(profilesBody.indexOf('cppProfilesList') >= 0, 'профили не попали в новую вкладку');
    assert.ok(profilesBody.indexOf('cpp-load-defaults') >= 0, 'defaults не попали в новую вкладку');
    assert.ok(profilesBody.indexOf('cpp-model-catalog') >= 0, 'каталог не попал в новую вкладку');
});

check('профили поднимаются после legacy-пересборки; Настройки их не монтируют', () => {
    const refresh = read('webui/js/modules/gguf-renderer-refresh.js');
    const a = refresh.indexOf('function renderIntoDetail');
    const b = refresh.indexOf('function mountReexportIfPaneR746', a);
    assert.ok(a >= 0 && b > a, 'renderIntoDetail не найден');
    assert.ok(/M\.mountProfilesPane/.test(refresh.slice(a, b)),
        'renderIntoDetail не монтирует профили новой вкладки');
    const c = refresh.indexOf('function afterModernSettingsMountR910');
    const d = refresh.indexOf('M.refreshDetailPanel = function', c);
    assert.ok(c >= 0 && d > c, 'afterModernSettingsMountR910 не найден');
    assert.strictEqual(/mountProfilesInSettings/.test(refresh.slice(c, d)), false,
        'Настройки всё ещё монтируют профили');
});

check('async-кэш профилей привязан к вкладке profiles', () => {
    const src = read('webui/js/modules/cppworker-params.js');
    ['cppProfiles', 'cppLoadDefaults', 'cppModelCatalog'].forEach((kind) => {
        const re = new RegExp("kind:\\s*'" + kind + "',\\s*pane:\\s*'profiles'");
        assert.ok(re.test(src), kind + ' не привязан к pane=profiles');
    });
});

check('i18n: есть подписи новых областей и Help-вкладки в обоих языках', () => {
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    const keys = [
        'gguf.tab_profiles', 'gguf.backend_scope_title', 'gguf.backend_scope_banner',
        'gguf.profiles_scope_title', 'gguf.profiles_scope_banner',
        'gguf.open_profiles', 'gguf.open_backend_settings', 'gguf.open_reference',
        'reference.tab.help', 'reference.help_hint',
        'settings.profiles.slot_plan_total', 'settings.profiles.slot_plan_reserve',
        'settings.profiles.slot_plan_col_class', 'settings.profiles.slot_plan_col_slots',
        'settings.profiles.slot_plan_col_ctx', 'settings.profiles.slot_plan_col_priority',
        'settings.profiles.slot_plan_col_spill', 'settings.profiles.slot_plan_summary'
    ];
    keys.forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
    assert.ok(/"gguf\.tab_settings":\s*"Настройки бэкенда"/.test(ru),
        'вкладка настроек всё ещё называется просто «Настройки»');
});

console.log('\nWebUI scope IA R1102: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
