// js/modules/gguf-form-drafts.js — R909 follow-up: после удаления special
// snapshot/restore-модуля (R688/R689) остаётся только то, что ему принадлежало
// по делу: черновик полей backend-options в UIState и память раскрытых секций.
//
// Модуль НЕ защищает пересборку панели: keyed shell сам держит input-узлы, а
// legacy-fallback больше не обязан откладывать обновление из-за фокуса. Здесь
// нет зависимостей от RefreshGuard/FormDirty/SafeForm.
(function () {
    'use strict';

    var DRAFT_KEY = 'gguf.formDraft';
    var FIELD_SELECTOR = 'input[id], select[id], textarea[id]';
    var openState = Object.create(null);

    function uiState() {
        return (typeof window !== 'undefined' && window.UIState) || null;
    }

    function ggufState() {
        var w = (typeof window !== 'undefined') ? window : null;
        var M = w && w.GgufModule;
        return (M && M.state && typeof M.state === 'object') ? M.state : {};
    }

    function currentBackendID() {
        var st = ggufState();
        return (st && st.selectedBackendId) ? String(st.selectedBackendId) : '';
    }

    function readAll() {
        var ui = uiState();
        try {
            if (ui && typeof ui.getJSON === 'function') {
                var all = ui.getJSON(DRAFT_KEY, null);
                if (all && typeof all === 'object' && !Array.isArray(all)) return all;
            }
        } catch (e) { /* UIState не критичен */ }
        return {};
    }

    function writeAll(all) {
        var ui = uiState();
        if (!ui) return;
        try {
            var keys = Object.keys(all || {});
            if (!keys.length) {
                if (typeof ui.remove === 'function') ui.remove(DRAFT_KEY);
                return;
            }
            if (typeof ui.setJSON === 'function') ui.setJSON(DRAFT_KEY, all);
        } catch (e) { /* UIState не критичен */ }
    }

    function currentDraft() {
        var id = currentBackendID();
        if (!id) return null;
        var all = readAll();
        var d = all[id];
        return (d && typeof d === 'object' && !Array.isArray(d)) ? d : null;
    }

    function persistField(target) {
        if (!target || !target.id) return false;
        var panel = (typeof document !== 'undefined') ? document.getElementById('ggufDetailPanel') : null;
        if (!panel || typeof panel.contains !== 'function' || !panel.contains(target)) return false;
        var id = currentBackendID();
        if (!id) return false;
        var all = readAll();
        var draft = (all[id] && typeof all[id] === 'object' && !Array.isArray(all[id])) ? all[id] : {};
        draft[String(target.id)] = (target.type === 'checkbox' || target.type === 'radio')
            ? (target.checked === true)
            : String(target.value === undefined || target.value === null ? '' : target.value);
        all[id] = draft;
        writeAll(all);
        return true;
    }

    function onFieldEvent(event) {
        var target = event && event.target;
        if (!target || !target.id) return;
        persistField(target);
    }

    if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
        document.addEventListener('input', onFieldEvent, true);
        document.addEventListener('change', onFieldEvent, true);
    }

    function clearCurrentDraft() {
        var id = currentBackendID();
        if (!id) return false;
        var all = readAll();
        if (!Object.prototype.hasOwnProperty.call(all, id)) return false;
        delete all[id];
        writeAll(all);
        return true;
    }

    function applyDraft(root) {
        var draft = currentDraft();
        if (!draft || !root || typeof root.querySelectorAll !== 'function') return 0;
        var nodes = root.querySelectorAll(FIELD_SELECTOR);
        var applied = 0;
        for (var i = 0; i < nodes.length; i++) {
            var node = nodes[i];
            if (!node || !node.id || !Object.prototype.hasOwnProperty.call(draft, node.id)) continue;
            var value = draft[node.id];
            if (node.type === 'checkbox' || node.type === 'radio') {
                var wantChecked = value === true || value === 'true' || value === '1';
                if (node.checked !== wantChecked) { node.checked = wantChecked; applied++; }
            } else {
                var wantValue = (value === undefined || value === null) ? '' : String(value);
                if (node.value !== wantValue) { node.value = wantValue; applied++; }
            }
        }
        return applied;
    }

    function detailsKey(node) {
        if (!node || typeof node.getAttribute !== 'function') return '';
        var own = node.getAttribute('data-acc');
        var model = node.getAttribute('data-model-acc');
        var id = node.id || node.getAttribute('id') || '';
        var kind = String(node.className || node.getAttribute('class') || '').split(/\s+/).filter(function (c) {
            return c.indexOf('gguf-') === 0;
        })[0] || '';
        if (model) return kind + '|model:' + String(model);
        if (own) return kind + '|acc:' + String(own);
        if (id) return kind + '|id:' + String(id);
        return '';
    }

    function rememberOpen(root) {
        if (!root || typeof root.querySelectorAll !== 'function') return 0;
        var nodes = root.querySelectorAll('details');
        var saved = 0;
        for (var i = 0; i < nodes.length; i++) {
            var key = detailsKey(nodes[i]);
            if (!key) continue;
            openState[key] = nodes[i].open === true;
            saved++;
        }
        return saved;
    }

    function applyOpen(root) {
        if (!root || typeof root.querySelectorAll !== 'function') return 0;
        var nodes = root.querySelectorAll('details');
        var moved = 0;
        for (var i = 0; i < nodes.length; i++) {
            var key = detailsKey(nodes[i]);
            if (!key || !Object.prototype.hasOwnProperty.call(openState, key)) continue;
            var want = openState[key] === true;
            if (nodes[i].open !== want) { nodes[i].open = want; moved++; }
        }
        return moved;
    }

    function normalizeHtml(html) {
        if (html === null || html === undefined) return '';
        return String(html)
            .replace(/\r\n?/g, '\n')
            .replace(/>[\t ]*\n[\t ]*</g, '><')
            .replace(/^[\t\n\r ]+|[\t\n\r ]+$/g, '');
    }

    function afterRender(root) {
        if (!root) return false;
        applyDraft(root);
        applyOpen(root);
        return true;
    }

    function noteSaved() {
        clearCurrentDraft();
        var w = (typeof window !== 'undefined') ? window : null;
        var C = w && w.GgufAsyncCache;
        if (C && typeof C.invalidate === 'function') {
            try { C.invalidate('saved'); } catch (e) { /* кэш не должен мешать сохранению */ }
        }
        return true;
    }

    var api = {
        currentBackendID: currentBackendID,
        currentDraft: currentDraft,
        persistField: persistField,
        clearCurrentDraft: clearCurrentDraft,
        applyDraft: applyDraft,
        rememberOpen: rememberOpen,
        applyOpen: applyOpen,
        detailsKey: detailsKey,
        afterRender: afterRender,
        noteSaved: noteSaved,
        normalizeHtml: normalizeHtml,
        _openState: function () { return openState; }
    };
    if (typeof window !== 'undefined') window.GgufFormDraftsR909 = api;
    if (typeof module !== 'undefined' && module.exports) module.exports = api;
})();
