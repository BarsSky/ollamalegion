/**
 * gguf-reexport-draft.js — R909 follow-up: UIState-черновик формы блока
 * «Ре-экспорт GGUF».
 *
 * Вынесен отдельным слоем, чтобы gguf-reexport.js оставался ниже порога R628
 * (< 1500 непустых строк). Модуль не знает DOM-жизни блока: он только читает
 * поля по id из переданного корня и пишет/читает JSON в window.UIState.
 * Выбор модели хранится в state.selectedModel, который передаёт владелец.
 *
 * Экспорт: window.GgufReexportDraft = { key, collect, save, restore }.
 */
(function () {
    'use strict';

    var KEY = 'gguf.reexportDraft';

    function ui() {
        return (typeof window !== 'undefined' && window.UIState) || null;
    }

    function valueOf(el, id) {
        var n = el && typeof el.querySelector === 'function' ? el.querySelector(id) : null;
        return n && n.value !== undefined ? String(n.value) : '';
    }

    function collect(el, state) {
        if (!el || typeof el.querySelector !== 'function') return {};
        var fuse = el.querySelector('#rxFuse');
        return {
            out: valueOf(el, '#rxOut'),
            fuse: !!(fuse && fuse.checked),
            bundleDir: valueOf(el, '#rxBundleDir'),
            bundleName: valueOf(el, '#rxBundleName'),
            model: (state && state.selectedModel) || ''
        };
    }

    function save(el, state) {
        var u = ui();
        if (!u || typeof u.setJSON !== 'function') return;
        try { u.setJSON(KEY, collect(el, state)); } catch (e) { /* UI-state не критичен */ }
    }

    function restore(el, state) {
        var u = ui();
        if (!u || typeof u.getJSON !== 'function' || !el || typeof el.querySelector !== 'function') return false;
        var draft = null;
        try { draft = u.getJSON(KEY, null); } catch (e) { return false; }
        if (!draft || typeof draft !== 'object' || Array.isArray(draft)) return false;
        function setValue(id, value) {
            var n = el.querySelector(id);
            if (n && value !== undefined && value !== null) n.value = String(value);
        }
        setValue('#rxOut', draft.out);
        setValue('#rxBundleDir', draft.bundleDir);
        setValue('#rxBundleName', draft.bundleName);
        var fuse = el.querySelector('#rxFuse');
        if (fuse && typeof draft.fuse === 'boolean') fuse.checked = draft.fuse;
        if (draft.model && state) state.selectedModel = String(draft.model);
        return true;
    }

    /**
     * wire — навесить на корень блока bubbling-обработчики один раз. Клик
     * сохраняет выбор модели после tbody-обработчика (событие всплывает).
     */
    function wire(el, state) {
        if (!el || typeof el.addEventListener !== 'function' || el._rxDraftBound) return false;
        el._rxDraftBound = true;
        el.addEventListener('input', function () { save(el, state); });
        el.addEventListener('change', function () { save(el, state); });
        el.addEventListener('click', function () { save(el, state); });
        return true;
    }

    window.GgufReexportDraft = {
        key: KEY,
        collect: collect,
        save: save,
        restore: restore,
        wire: wire
    };
})();
