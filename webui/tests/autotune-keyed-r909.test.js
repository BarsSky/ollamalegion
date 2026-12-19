// autotune-keyed-r909.test.js — R909 stage 3: per-model список AutoTune
// рендерится keyed Preact-островом, выбор оператора не зависит от RefreshGuard.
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

check('остров и стор AutoTune существуют, строки keyed по модели', () => {
    const component = read('webui/src/modern/pages/autotune-per-model-list.jsx');
    const store = read('webui/src/modern/stores/autotune-store.js');
    assert.ok(component.indexOf('key={name}') >= 0, 'нет key по имени модели');
    assert.ok(component.indexOf('autotune-per-model-override') >= 0, 'нет селектора override');
    assert.ok(component.indexOf('data-model={name}') >= 0, 'нет data-model для saveConfig');
    assert.ok(component.indexOf("autotune.draft") >= 0, 'черновик не хранится в UIState');
    assert.ok(component.indexOf('resetVersion') >= 0, 'нет сброса локальных правок после save');
    assert.ok(store.indexOf('setSnapshot') >= 0 && store.indexOf('subscribe') >= 0,
        'стор не публикует setSnapshot/subscribe');
});

check('AutoTuneSettings предпочитает ModernUI, legacy guard удалён, fallback сохранён', () => {
    const src = read('webui/js/modules/autotune_settings.js');
    assert.ok(src.indexOf('window.ModernUI.autotune') >= 0, 'нет интеграции с ModernUI');
    assert.ok(src.indexOf('window.ModernUI.autotune.setSnapshot(availableModels, currentConfig)') >= 0,
        'снимок не передаётся в остров');
    assert.strictEqual(src.indexOf('RefreshGuard.isEditingIn(list)'), -1, 'legacy guard всё ещё вызывается');
    assert.ok(src.indexOf('swapPerModelList(list, fragment)') >= 0, 'legacy fallback потерян');
    assert.ok(src.indexOf('autotune.globalDraft') >= 0, 'нет UIState-черновика глобального тумблера');
});

check('ModernUI экспортирует autotune и монтирует список', () => {
    const index = read('webui/src/modern/index.jsx');
    assert.ok(index.indexOf('autotune:') >= 0);
    assert.ok(index.indexOf('mountAutotuneList') >= 0);
    const bundle = read('webui/js/modules/modern-ui.js');
    assert.ok(bundle.indexOf('autotune') >= 0);
});

console.log('\nautotune keyed R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
