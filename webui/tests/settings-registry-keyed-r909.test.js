// settings-registry-keyed-r909.test.js — R909 stage 3: строки реестра горячих
// настроек рендерятся keyed Preact-островом; legacy swapPanel остаётся fallback.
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

check('компонент и стор существуют, rows keyed по имени настройки', () => {
    const component = read('webui/src/modern/pages/hot-settings-panel.jsx');
    const store = read('webui/src/modern/stores/settings-registry-store.js');
    assert.ok(component.indexOf("key={'row:' + name}") >= 0, 'нет key по имени настройки');
    assert.ok(component.indexOf('renderGroupHeader') >= 0, 'остров не использует общий заголовок группы');
    assert.ok(component.indexOf('rowView') >= 0, 'остров не использует view-model строки');
    assert.ok(store.indexOf('refresh()') >= 0 && store.indexOf('subscribe') >= 0,
        'стор не публикует refresh/subscribe');
});

check('SettingsRegistry отдаёт разметку и вызывает ModernUI.refresh', () => {
    const src = read('webui/js/modules/settings-registry.js');
    assert.ok(src.indexOf('renderGroupHeader: renderGroupHeader') >= 0);
    assert.ok(src.indexOf('renderRow: renderRow') >= 0);
    assert.ok(src.indexOf('window.ModernUI && window.ModernUI.settingsRegistry') >= 0);
    assert.ok(src.indexOf('MU.refresh()') >= 0);
});

check('legacy swapPanel-fallback сохранён без SafeForm', () => {
    const src = read('webui/js/modules/settings-registry.js');
    assert.ok(src.indexOf('swapPanel(el, renderPanel())') >= 0);
    assert.strictEqual(src.indexOf('SF.collectInputs'), -1, 'SafeForm всё ещё используется fallback-ом');
    assert.strictEqual(src.indexOf('RefreshGuard.isEditingIn(el)'), -1, 'RefreshGuard всё ещё используется');
});

check('ModernUI экспортирует settingsRegistry и монтирует панель', () => {
    const index = read('webui/src/modern/index.jsx');
    assert.ok(index.indexOf('settingsRegistry:') >= 0);
    assert.ok(index.indexOf('mountHotSettingsPanel') >= 0);
    const bundle = read('webui/js/modules/modern-ui.js');
    assert.ok(bundle.indexOf('settingsRegistry') >= 0);
});

console.log('\nsettings-registry keyed R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
