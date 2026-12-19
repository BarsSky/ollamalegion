// backend-limits-keyed-r909.test.js — R909 stage 3: таблица лимитов бэкендов
// рендерится keyed Preact-островом; legacy-ветка с RefreshGuard остаётся fallback.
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

check('остров и стор лимитов существуют, строки keyed по backend id', () => {
    const component = read('webui/src/modern/pages/backend-limits-rows.jsx');
    const store = read('webui/src/modern/stores/backend-limits-store.js');
    assert.ok(component.indexOf('key={id}') >= 0, 'нет key по backend id');
    assert.ok(component.indexOf('backend-limit-input') >= 0, 'нет input-контракта saveBackendLimits');
    assert.ok(component.indexOf('data-limit-type="maxConcurrent"') >= 0, 'нет maxConcurrent');
    assert.ok(component.indexOf("backendLimits.draft") >= 0, 'черновик не хранится в UIState');
    assert.ok(component.indexOf('resetVersion') >= 0, 'нет сброса локальных правок после save');
    assert.ok(store.indexOf('setBackends') >= 0 && store.indexOf('subscribe') >= 0,
        'стор не публикует setBackends/subscribe');
});

check('AppModels предпочитает ModernUI, legacy guard удалён, fallback сохранён', () => {
    const src = read('webui/js/modules/app-models.js');
    assert.ok(src.indexOf('window.ModernUI.backendLimits') >= 0, 'нет интеграции с ModernUI');
    assert.ok(src.indexOf('window.ModernUI.backendLimits.setBackends(data.backends || [])') >= 0,
        'бэкенды не передаются в остров');
    assert.strictEqual(src.indexOf('RefreshGuard.isEditingIn(tbody)'), -1, 'legacy guard всё ещё вызывается');
    assert.ok(src.indexOf('replaceRowsPreserving(tbody, rowsHtml)') >= 0, 'legacy fallback потерян');
});

check('ModernUI экспортирует backendLimits', () => {
    const index = read('webui/src/modern/index.jsx');
    assert.ok(index.indexOf('backendLimits:') >= 0);
    assert.ok(index.indexOf('mountBackendLimits') >= 0);
    const bundle = read('webui/js/modules/modern-ui.js');
    assert.ok(bundle.indexOf('backendLimits') >= 0);
});

console.log('\nbackend limits keyed R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
