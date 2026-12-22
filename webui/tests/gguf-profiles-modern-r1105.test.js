// gguf-profiles-modern-r1105.test.js — R1105: вкладка профилей в keyed-оболочке
// не пересобирает DOM при авто-обновлении; плюс явные пути «настроить слоты»
// и «загрузить модель».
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

check('R1105: profiles отдаётся ModernUI keyed-секцией, а не legacy-пересборкой', () => {
    const render = read('webui/js/modules/gguf-renderer-detail-render.js');
    assert.ok(render.indexOf("pane: 'profiles'") >= 0, 'нет modern payload профилей');
    assert.ok(render.indexOf("sections: [{ key: 'profiles', html: renderProfilesPane() }]") >= 0,
        'секция профилей не стабильна');
    const shell = read('webui/src/modern/pages/gguf-detail-shell.jsx');
    assert.ok(shell.indexOf("data.pane !== 'profiles'") >= 0, 'shell не обрабатывает profiles');
    assert.ok(shell.indexOf('afterModernProfilesMountR1104') >= 0, 'shell не вызывает profiles mount');
    const bundle = read('webui/js/modules/modern-ui.js');
    assert.ok(bundle.indexOf('afterModernProfilesMountR1104') >= 0,
        'modern-ui.js не пересобран после изменения shell');
});

check('R1104/R1105: profiles mount дедуплицируется и вызывается из keyed-оболочки', () => {
    const refresh = read('webui/js/modules/gguf-renderer-refresh.js');
    assert.ok(refresh.indexOf('function afterModernProfilesMountR1104') >= 0, 'нет mount-функции профилей');
    assert.ok(refresh.indexOf("section.dataset.ggufProfilesHooked === '1'") >= 0,
        'mount профилей не дедуплицируется по DOM');
    assert.ok(refresh.indexOf('M.afterModernProfilesMountR1104 = afterModernProfilesMountR1104') >= 0,
        'mount профилей не экспортирован');
});

check('R1105: «настроить слоты» и «загрузить» видны на вкладке профилей', () => {
    const settings = read('webui/js/modules/gguf-detail-settings.js');
    assert.ok(settings.indexOf('gguf.profiles_howto') >= 0, 'нет подсказки про ручной план слотов');
    assert.ok(settings.indexOf("id=\"cppProfileAddBtn\"") >= 0, 'нет кнопки добавления профиля');
    const params = read('webui/js/modules/cppworker-params.js');
    assert.ok(params.indexOf('data-action="catalog-load"') >= 0, 'нет кнопки загрузки модели в каталоге');
    assert.ok(params.indexOf("gm.loadOnSelectedBackend({ name: file.name") >= 0,
        'кнопка загрузки не подключена к существующему загрузчику');
    assert.ok(params.indexOf('Настройки по умолчанию для новых моделей') >= 0 ||
        params.indexOf('settings.load_defaults.title') >= 0, 'нет блока defaults (не сломали)');
});

check('R1105: RU/EN подсказки и подписи добавлены', () => {
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    ['gguf.profiles_howto', 'settings.profiles.wizard_desc', 'settings.catalog.assign'].forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
    assert.ok(/"settings\.catalog\.assign":\s*"Настроить профиль и слоты"/.test(ru),
        'подпись «Настроить профиль и слоты» не обновлена');
});

console.log('\nGGUF profiles modern R1105: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
