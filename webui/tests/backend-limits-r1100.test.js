// backend-limits-r1100.test.js — R1100: для llama.cpp операторские
// maxConcurrent/maxModels не предлагаются в UI; слоты задаёт профиль модели.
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

check('modern limits rows скрывают операторские лимиты для llama.cpp', () => {
    const src = read('webui/src/modern/pages/backend-limits-rows.jsx');
    assert.ok(src.indexOf('isLlamaBackend') >= 0, 'нет определения llama-backend');
    assert.ok(src.indexOf('определяется слотами модели') >= 0, 'нет пояснения про слоты модели');
    assert.ok(src.indexOf('не ограничивается') >= 0, 'нет пояснения про maxModels');
});

check('legacy limits table и backend modal знают про llama.cpp', () => {
    const table = read('webui/js/modules/app-models.js');
    assert.ok(table.indexOf('определяется слотами модели') >= 0, 'legacy-таблица не скрывает лимит');
    assert.ok(table.indexOf('не ограничивается') >= 0, 'legacy-таблица не скрывает maxModels');
    const modal = read('webui/js/app-modals.js');
    assert.ok(modal.indexOf('isLlamaBackend') >= 0, 'модалка не различает llama.cpp');
    assert.ok(modal.indexOf('if (!isLlamaBackend)') >= 0, 'модалка всё ещё шлёт PUT limits для llama.cpp');
});

check('настройки сохраняют таблицу и ведут к профилю модели', () => {
    const settings = read('webui/js/modules/app-settings.js');
    assert.ok(settings.indexOf('saveBackendLimits(true)') >= 0, 'общая кнопка не сохраняет лимиты');
    const html = read('webui/index.html');
    assert.ok(html.indexOf('backend-field-operator-limit') >= 0, 'нет класса скрытия полей');
    assert.ok(html.indexOf('GGUF → Per-Model Profiles') >= 0, 'нет ссылки на профиль модели');
    // minified bundle escapes non-ASCII; the R1100 marker is ASCII and proves
    // the rebuilt island contains the new branch.
    const bundle = read('webui/js/modules/modern-ui.js');
    assert.ok(bundle.indexOf('R1100') >= 0, 'modern bundle не пересобран');
});

console.log('\nbackend limits R1100: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
