// cpp-profiles-keyed-r909.test.js — R909 stage 3: карточки per-model профилей
// рендерятся keyed Preact-островом; legacy innerHTML остаётся fallback'ом.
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

check('остров и стор профилей существуют, карточки keyed по имени', () => {
    const component = read('webui/src/modern/pages/cpp-profiles-list.jsx');
    const store = read('webui/src/modern/stores/cpp-profiles-store.js');
    assert.ok(component.indexOf("key={'profile:' + name}") >= 0, 'нет key по имени профиля');
    assert.ok(component.indexOf('renderProfileItem') >= 0, 'остров не использует общую разметку');
    assert.ok(store.indexOf('setModels') >= 0 && store.indexOf('subscribe') >= 0,
        'стор не публикует setModels/subscribe');
});

check('CppWorkerParams отдаёт разметку и вызывает ModernUI.cppProfiles', () => {
    const src = read('webui/js/modules/cppworker-params.js');
    assert.ok(src.indexOf('window.ModernUI.cppProfiles') >= 0, 'нет интеграции с ModernUI');
    assert.ok(src.indexOf('renderProfilesEmptyHtml,') >= 0, 'нет экспорта пустого состояния');
    assert.ok(src.indexOf('ensureProfileDelegation') >= 0, 'нет делегированного обработчика');
    assert.ok(src.indexOf('container.innerHTML = keys.map') >= 0, 'legacy fallback потерян');
});

check('ModernUI экспортирует cppProfiles и монтирует список', () => {
    const index = read('webui/src/modern/index.jsx');
    assert.ok(index.indexOf('cppProfiles:') >= 0);
    assert.ok(index.indexOf('mountCppProfilesList') >= 0);
    const bundle = read('webui/js/modules/modern-ui.js');
    assert.ok(bundle.indexOf('cppProfiles') >= 0);
});

console.log('\ncpp profiles keyed R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
