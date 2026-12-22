// gguf-detail-pane-ui-state-r909.test.js — R909 follow-up: активная вкладка
// деталей GGUF переживает F5 через общий window.UIState.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const STATE_MODULE = path.join(ROOT, 'webui', 'js', 'modules', 'gguf-renderer-state.js');
const DETAIL_MODULE = path.join(ROOT, 'webui', 'js', 'modules', 'gguf-renderer-detail.js');

global.window = global;

function loadState(saved, showUnhealthy, hfQuery) {
    global.GgufModule = {};
    global.UIState = {
        getString(key, fallback) {
            if (key === 'gguf.detailPane') return saved;
            if (key === 'gguf.showUnhealthy') return showUnhealthy || fallback;
            if (key === 'gguf.hfQuery') return hfQuery || fallback;
            return fallback;
        },
        setString() {},
    };
    delete require.cache[require.resolve(STATE_MODULE)];
    require(STATE_MODULE);
    return global.GgufModule.state;
}

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { process.exitCode = 1; console.error('  ✗ ' + name + ' — ' + (e && e.message)); }
}

check('сохранённая вкладка GGUF восстанавливается из UIState', () => {
    const state = loadState('models');
    assert.strictEqual(state.detailPane, 'models');
});

check('R1102: сохранённая вкладка profiles тоже восстанавливается', () => {
    const state = loadState('profiles');
    assert.strictEqual(state.detailPane, 'profiles');
});

check('неизвестная сохранённая вкладка откатывается на about', () => {
    const state = loadState('not-a-real-tab');
    assert.strictEqual(state.detailPane, 'about');
});

check('без UIState вкладка по умолчанию — about', () => {
    global.GgufModule = {};
    delete global.UIState;
    delete require.cache[require.resolve(STATE_MODULE)];
    require(STATE_MODULE);
    assert.strictEqual(global.GgufModule.state.detailPane, 'about');
});

check('клик по вкладке GGUF сохраняет её в UIState', () => {
    const src = fs.readFileSync(DETAIL_MODULE, 'utf8');
    assert.ok(src.indexOf('window.UIState.setString(\'gguf.detailPane\', id)') > 0,
        'обработчик вкладки не сохраняет gguf.detailPane');
});

check('фильтр «показывать нерабочие бэкенды» восстанавливается из UIState', () => {
    const state = loadState('about', '1');
    assert.strictEqual(state.showUnhealthy, true);
    const src = fs.readFileSync(DETAIL_MODULE, 'utf8');
    assert.ok(src.indexOf("setString('gguf.showUnhealthy'") > 0,
        'обработчик чекбокса не сохраняет gguf.showUnhealthy');
});

check('поисковый запрос HF восстанавливается из UIState и сохраняется', () => {
    const state = loadState('hf', '0', 'qwen3.8');
    assert.strictEqual(state.hfSearchQuery, 'qwen3.8');
    const src = fs.readFileSync(DETAIL_MODULE, 'utf8');
    assert.ok(src.indexOf("setString('gguf.hfQuery'") > 0,
        'обработчики HF-поиска не сохраняют gguf.hfQuery');
});

console.log('\ngguf detail-pane UI state R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
