// js/modules/settings-form-drafts.js — R909 follow-up: стабильные поля основной
// формы «Настроек» владеют своим значением и черновиком в UIState.
//
// Заменяет общие legacy-заслоны SafeForm/FormDirty/RefreshGuard для этой формы:
//  - серверная запись не трогает поле, если в нём фокус или есть черновик
//    оператора (`settings.formDraft`);
//  - страница больше не «замирает» целиком на TTL: остальные поля и данные
//    обновляются;
//  - успешное сохранение/сброс очищает черновик.
(function () {
    'use strict';

    var DRAFT_KEY = 'settings.formDraft';
    // Только поля, которые реально читает saveSettings (не пароли/таблицы).
    var DRAFT_IDS = [
        'useEnhancedScoring', 'modelAffinity', 'sessionStickiness', 'predictionFiltering',
        'gpuMaxUsage', 'vramMaxUsage', 'cpuMaxUsage', 'ramMaxUsage', 'minFreeDisk', 'gpuMaxTemp',
        'modelReplicationMinInstances', 'modelReplicationMaxInstances', 'modelReplicationIdleUnload',
        'rpcCoordinatorURL', 'rpcCoordinatorWorkerPort', 'rpcCoordinatorProtocol',
        'virtualModelsCoordMode', 'distInferenceGrpcPort',
        'gpuLayers', 'ctxSize', 'batchSize', 'flashAttnType', 'nThreads',
        'flashAttn', 'numa', 'useMmap', 'useMlock', 'gpuStrategy', 'tensorSplit',
        'splitMode', 'mainGpu', 'rpcBackend', 'autoGpuDistribution', 'noMemoryMap',
        'kvCacheType', 'noKvOffload', 'ropeFreqBase', 'ropeFreqScale', 'ropeScalingType',
        'ropeScalingFactor', 'yarnExtFactor', 'yarnAttnFactor', 'yarnBetaFast', 'yarnBetaSlow',
        'rmsNormEps', 'idleUnloadMinutes', 'enableMetrics', 'metricsRetention',
        'enableReasoning', 'reasoningBudget'
    ];

    function uiState() {
        return (typeof window !== 'undefined' && window.UIState) || null;
    }

    function readDraft() {
        var ui = uiState();
        try {
            if (ui && typeof ui.getJSON === 'function') {
                var d = ui.getJSON(DRAFT_KEY, null);
                if (d && typeof d === 'object' && !Array.isArray(d)) return d;
            }
        } catch (e) { /* UIState не критичен */ }
        return null;
    }

    function writeDraft(draft) {
        var ui = uiState();
        if (!ui) return;
        try {
            if (draft && Object.keys(draft).length) {
                if (typeof ui.setJSON === 'function') ui.setJSON(DRAFT_KEY, draft);
            } else if (typeof ui.remove === 'function') {
                ui.remove(DRAFT_KEY);
            }
        } catch (e) { /* UIState не критичен */ }
    }

    function clearDraft() {
        var ui = uiState();
        try {
            if (ui && typeof ui.remove === 'function') ui.remove(DRAFT_KEY);
        } catch (e) { /* UIState не критичен */ }
    }

    function valueOf(el) {
        if (!el) return '';
        if (el.type === 'checkbox' || el.type === 'radio') return el.checked === true;
        return (el.value === undefined || el.value === null) ? '' : String(el.value);
    }

    function isDraftId(id) {
        return DRAFT_IDS.indexOf(String(id || '')) !== -1;
    }

    function hasDraft(id) {
        if (!isDraftId(id)) return false;
        var d = readDraft();
        return !!(d && Object.prototype.hasOwnProperty.call(d, String(id)));
    }

    function noteEdit(el) {
        if (!el || !isDraftId(el.id)) return;
        var draft = readDraft() || {};
        draft[el.id] = valueOf(el);
        writeDraft(draft);
    }

    function onFieldEvent(event) {
        var target = event && event.target;
        if (target) noteEdit(target);
    }

    if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
        document.addEventListener('input', onFieldEvent, true);
        document.addEventListener('change', onFieldEvent, true);
    }

    function blocked(el, opts) {
        if (!el) return true;
        if (opts && opts.force) return false;
        if (typeof document !== 'undefined' && document.activeElement === el) return true;
        if (el.id && hasDraft(el.id)) return true;
        return false;
    }

    function writeValue(el, value, opts) {
        if (!el) return false;
        if (blocked(el, opts)) return false;
        var next = (value === undefined || value === null) ? '' : String(value);
        if (String(valueOf(el)) !== next) el.value = next;
        return true;
    }

    function writeChecked(el, value, opts) {
        if (!el) return false;
        if (blocked(el, opts)) return false;
        var next = !!value;
        if (el.checked !== next) el.checked = next;
        return true;
    }

    function restoreDraft() {
        var draft = readDraft();
        if (!draft) return 0;
        var applied = 0;
        Object.keys(draft).forEach(function (id) {
            if (!isDraftId(id)) return;
            var el = (typeof document !== 'undefined' && document.getElementById)
                ? document.getElementById(id) : null;
            if (!el) return;
            var value = draft[id];
            if (el.type === 'checkbox' || el.type === 'radio') {
                if (el.checked !== (value === true)) { el.checked = value === true; applied++; }
            } else if (String(valueOf(el)) !== String(value)) {
                el.value = String(value);
                applied++;
            }
        });
        return applied;
    }

    var api = {
        DRAFT_IDS: DRAFT_IDS,
        readDraft: readDraft,
        clearDraft: clearDraft,
        hasDraft: hasDraft,
        noteEdit: noteEdit,
        writeValue: writeValue,
        writeChecked: writeChecked,
        restoreDraft: restoreDraft
    };
    if (typeof window !== 'undefined') window.SettingsFormDraftsR909 = api;
    if (typeof module !== 'undefined' && module.exports) module.exports = api;
})();
