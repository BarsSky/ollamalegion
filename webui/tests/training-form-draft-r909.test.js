// training-form-draft-r909.test.js — R909: черновик формы обучения и manifest
// движка переживают F5 через общий UIState.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');
const src = read('webui/js/modules/training-page.js');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('черновик формы читается и сохраняется в UIState', () => {
    assert.ok(src.indexOf("getJSON('training.formDraft'") >= 0, 'нет чтения training.formDraft');
    assert.ok(src.indexOf("setJSON('training.formDraft'") >= 0, 'нет записи training.formDraft');
    assert.ok(src.indexOf('saveTrainingFormDraftR909') >= 0, 'нет сохранения формы');
    assert.ok(src.indexOf('restoreTrainingUiR909') >= 0, 'нет восстановления при init');
});

check('form слушает input/change, manifest и logLines сохраняются', () => {
    assert.ok(src.indexOf("form.addEventListener('input', saveTrainingFormDraftR909)") >= 0);
    assert.ok(src.indexOf("form.addEventListener('change', saveTrainingFormDraftR909)") >= 0);
    assert.ok(src.indexOf("training.manifestDraft") >= 0, 'нет manifestDraft');
    assert.ok(src.indexOf("training.logLines") >= 0, 'нет logLines');
});

check('динамические select применяют черновик после загрузки опций', () => {
    assert.ok(src.indexOf('trainingFormDraftR909.trainingEngine') >= 0, 'движок не восстанавливается');
    assert.ok(src.indexOf('trainingFormDraftR909.trainingDataset') >= 0, 'датасет не восстанавливается');
    assert.ok(src.indexOf('trainingFormDraftR909.trainingResume') >= 0, 'resume не восстанавливается');
});

console.log('\ntraining form draft R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
