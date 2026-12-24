// settings-meta-r1104.test.js — R1104: метаданные полей («что меняет»).
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const ROOT = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

global.window = global;
global.I18N = { t: (key) => key };
global.document = {
    createElement() {
        return { className: '', textContent: '', title: '' };
    }
};
require('../js/modules/settings-meta-r1104.js');
const Meta = global.SettingsMetaR1104;

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('R1104: реестр описывает ключевые поля бэкенда', () => {
    assert.ok(Meta.FIELD_META.ggufOptCtxSize.impact.indexOf('context') >= 0);
    assert.ok(Meta.FIELD_META.ggufOptCtxSize.impact.indexOf('vram') >= 0);
    assert.ok(Meta.FIELD_META.ggufOptNParallel.impact.indexOf('concurrency') >= 0);
    assert.ok(Meta.FIELD_META.ggufOptRpcEnabled.impact.indexOf('rpc') >= 0);
    assert.strictEqual(Meta.impactLabel(['context', 'vram']), 'context · vram');
});

check('R1104: annotate добавляет бейдж один раз и не меняет поля', () => {
    let appended = 0;
    const group = {
        attrs: {},
        getAttribute(n) { return this.attrs[n] || null; },
        setAttribute(n, v) { this.attrs[n] = v; },
        appendChild(node) { appended++; this.node = node; }
    };
    const input = { closest(sel) { return sel === '.form-group' ? group : null; } };
    const container = {
        querySelector(sel) { return sel === '#ggufOptCtxSize' ? input : null; }
    };
    assert.strictEqual(Meta.annotate(container), 1);
    assert.strictEqual(appended, 1);
    assert.ok(group.node.textContent.indexOf('Влияние') >= 0, 'нет текста влияния');
    assert.ok(group.node.title.indexOf('reload') >= 0, 'нет применения в подсказке');
    assert.strictEqual(Meta.annotate(container), 0, 'annotate добавил бейдж повторно');
});

check('R1104: метаданные используются в UI и i18n', () => {
    const html = read('webui/index.html');
    assert.ok(html.indexOf('settings-meta-r1104.js') >= 0, 'скрипт метаданных не подключён');
    const settings = read('webui/js/modules/gguf-model-param-specs.js') + '\n' +
        read('webui/js/modules/gguf-detail-settings.js');
    assert.ok(settings.indexOf("impact: ['context', 'vram']") >= 0, 'нет impact у contextLength');
    const params = read('webui/js/modules/gguf-detail-params.js');
    assert.ok(params.indexOf('gguf-mp-impact') >= 0, 'редактор профиля не выводит impact');
    const css = read('webui/css/pages.css');
    assert.ok(css.indexOf('.gguf-field-meta') >= 0 && css.indexOf('.gguf-mp-impact') >= 0,
        'нет CSS для метаданных');
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    ['gguf.meta.impact_context', 'gguf.meta.impact_vram', 'gguf.meta.impact_short',
        'gguf.meta.backend_effect', 'gguf.meta.profile_effect'].forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
});

console.log('\nsettings field metadata R1104: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
