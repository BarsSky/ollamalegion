// gguf-settings-keyed-r909.test.js — R909 stage 3: форма настроек GGUF-бэкенда
// живёт в keyed Preact-острове (секции по data-acc), а спиннер/ошибки не
// уничтожают уже показанную форму.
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

check('остров и стор формы настроек существуют', () => {
    const component = read('webui/src/modern/pages/gguf-settings-form.jsx');
    const store = read('webui/src/modern/stores/gguf-settings-form-store.js');
    assert.ok(component.indexOf("key={'section:' + section.key}") >= 0, 'нет keyed-секций');
    assert.ok(component.indexOf('data-acc') >= 0, 'секции не используют data-acc');
    assert.ok(component.indexOf('parseSections') >= 0, 'нет разбора секций');
    assert.ok(store.indexOf('setForm(backendId') >= 0 && store.indexOf('begin(backendId') >= 0,
        'стор не умеет begin/setForm');
});

check('legacy-форма использует ModernUI, а spinner не стирает форму', () => {
    const src = read('webui/js/modules/gguf-detail-settings.js');
    assert.ok(src.indexOf('modernBackendOptionsR909') >= 0, 'нет доступа к ModernUI');
    assert.ok(src.indexOf('modernForm.setForm') >= 0, 'форма не отдаётся в keyed-остров');
    assert.ok(src.indexOf('modernForm.begin') >= 0, 'спиннер не отделён от формы');
    assert.ok(src.indexOf('bindBackendOptionsButtonsR909') >= 0,
        'кнопки формы не привязываются после отрисовки');
});

check('ModernUI монтирует остров после сборки detail-панели', () => {
    const refresh = read('webui/js/modules/gguf-renderer-refresh.js');
    const renderer = read('webui/js/modules/gguf-renderer.js');
    const index = read('webui/src/modern/index.jsx');
    assert.ok(refresh.indexOf('mountBackendOptionsModernR909()') >= 0,
        'renderIntoDetail не монтирует остров');
    assert.ok(renderer.indexOf('mountBackendOptionsModernR909') >= 0,
        'начальная отрисовка GGUF не монтирует остров');
    assert.ok(index.indexOf('ggufSettingsForm:') >= 0, 'ModernUI не экспортирует ggufSettingsForm');
    assert.ok(index.indexOf('mountGgufSettingsForm') >= 0, 'нет mount-функции острова');
});

check('без ModernUI сохранён innerHTML-fallback', () => {
    const src = read('webui/js/modules/gguf-detail-settings.js');
    assert.ok(src.indexOf('container.innerHTML = formHtml') >= 0);
    assert.ok(src.indexOf('container.innerHTML = errorHtml') >= 0);
    assert.ok(src.indexOf('container.innerHTML = html') >= 0);
});

console.log('\ngguf settings keyed R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
