// gguf-form-drafts-r909.test.js — R909 follow-up: после удаления special
// snapshot-модуля черновик полей GGUF и раскрытые секции работают отдельно,
// без RefreshGuard/FormDirty/SafeForm.
'use strict';

const assert = require('assert');
const path = require('path');

const store = {};
global.window = global;
global.UIState = {
    getJSON: function (key, fallback) { return Object.prototype.hasOwnProperty.call(store, key) ? store[key] : fallback; },
    setJSON: function (key, value) { store[key] = value; },
    remove: function (key) { delete store[key]; }
};
global.GgufModule = { state: { selectedBackendId: 'gpu-1' } };
global.GgufAsyncCache = {
    invalidated: [],
    invalidate(reason) { this.invalidated.push(reason); }
};
const listeners = {};
const panel = {
    children: [],
    contains(node) { return this.children.indexOf(node) >= 0; }
};
global.document = {
    getElementById(id) { return id === 'ggufDetailPanel' ? panel : null; },
    addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    querySelectorAll() { return []; }
};

const drafts = require(path.join(__dirname, '..', 'js', 'modules', 'gguf-form-drafts.js'));
assert.ok(drafts && drafts.persistField, 'модуль обязан экспортировать API');

const ctx = { id: 'ggufCtxSize', value: '4096', type: 'number' };
const mmap = { id: 'ggufUseMmap', value: 'true', type: 'checkbox', checked: true };
panel.children.push(ctx, mmap);

// Ввод оператора сохраняется по backendId.
ctx.value = '8192';
assert.strictEqual(drafts.persistField(ctx), true);
assert.deepStrictEqual(store['gguf.formDraft'], { 'gpu-1': { ggufCtxSize: '8192' } });
mmap.checked = false;
drafts.persistField(mmap);
assert.strictEqual(store['gguf.formDraft']['gpu-1'].ggufUseMmap, false);

// Смена backend: у второго узла свой черновик.
global.GgufModule.state.selectedBackendId = 'gpu-2';
const ctx2 = { id: 'ggufCtxSize', value: '2048' };
panel.children = [ctx2];
ctx2.value = '16384';
drafts.persistField(ctx2);
assert.deepStrictEqual(store['gguf.formDraft']['gpu-2'], { ggufCtxSize: '16384' });
assert.strictEqual(store['gguf.formDraft']['gpu-1'].ggufCtxSize, '8192', 'чужой backend затёрт');

// Возврат: свежие серверные узлы получают сохранённый ввод и раскрытые секции.
global.GgufModule.state.selectedBackendId = 'gpu-1';
const freshCtx = { id: 'ggufCtxSize', value: '4096' };
const freshMmap = { id: 'ggufUseMmap', type: 'checkbox', checked: true };
const details = { open: false, getAttribute(n) { if (n === 'data-acc') return 'ctx'; return null; }, className: 'gguf-acc' };
const root = {
    querySelectorAll(sel) {
        if (sel === 'details') return [details];
        if (sel.indexOf('input') >= 0) return [freshCtx, freshMmap];
        return [];
    }
};
drafts.rememberOpen({ querySelectorAll(sel) { return sel === 'details' ? [{ ...details, open: true }] : []; } });
drafts.afterRender(root);
assert.strictEqual(freshCtx.value, '8192', 'черновик ctx не восстановлен после нового DOM');
assert.strictEqual(freshMmap.checked, false, 'черновик чекбокса не восстановлен');
assert.strictEqual(details.open, true, 'раскрытая секция потеряна');

// Сохранение очищает только текущий backend и инвалидирует кэш.
drafts.noteSaved();
assert.strictEqual(store['gguf.formDraft']['gpu-1'], undefined, 'draft текущего backend не очищен');
assert.deepStrictEqual(store['gguf.formDraft']['gpu-2'], { ggufCtxSize: '16384' });
assert.deepStrictEqual(global.GgufAsyncCache.invalidated, ['saved']);

console.log('gguf form drafts: OK');
