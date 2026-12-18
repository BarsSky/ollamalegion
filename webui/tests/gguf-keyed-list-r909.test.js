// gguf-keyed-list-r909.test.js — R909 stage 3: левый список GGUF — keyed
// Preact-остров, legacy-разметка остаётся fallback'ом.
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

check('остров и стор существуют и используют key по backend id', () => {
    const component = read('webui/src/modern/pages/gguf-backends-list.jsx');
    const store = read('webui/src/modern/stores/gguf-backends-store.js');
    assert.ok(component.indexOf('key={id}') >= 0, 'нет стабильного key');
    assert.ok(component.indexOf('renderBackendItemParts') >= 0, 'остров не использует общую разметку');
    assert.ok(store.indexOf('setBackends') >= 0 && store.indexOf('subscribe') >= 0,
        'стор не публикует setBackends/subscribe');
});

check('ModernUI экспортирует ggufBackends', () => {
    const index = read('webui/src/modern/index.jsx');
    assert.ok(index.indexOf('ggufBackends:') >= 0, 'ModernUI.ggufBackends не экспортирован');
    assert.ok(index.indexOf('mountGgufBackendsList') >= 0, 'нет mount-функции');
    const bundle = read('webui/js/modules/modern-ui.js');
    assert.ok(bundle.indexOf('ggufBackends') >= 0, 'бандл не содержит ggufBackends');
});

check('legacy-fallback списка сохранён', () => {
    const refresh = read('webui/js/modules/gguf-renderer-refresh.js');
    const list = read('webui/js/modules/gguf-renderer-list.js');
    assert.ok(refresh.indexOf('list.innerHTML = M.renderBackendsList()') >= 0,
        'без ModernUI список должен рисоваться прежним innerHTML');
    assert.ok(list.indexOf('renderBackendItemParts') >= 0, 'нет общей item-разметки');
});

check('обновление сообщает keyed-острову', () => {
    const refresh = read('webui/js/modules/gguf-renderer-refresh.js');
    assert.ok(refresh.indexOf('MU.setBackends(visible)') >= 0,
        'updateBackendsList не передаёт видимые backends в остров');
    assert.ok(refresh.indexOf('MU.mount()') >= 0, 'остров не монтируется при обновлении');
});

console.log('\ngguf keyed list R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
