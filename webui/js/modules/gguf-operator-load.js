// gguf-operator-load.js — R1115 A+: отдельный operator-only блок MoE/MTP.
//
// Поля НЕ входят в advanced (его извлекает reflection inference-тела) и
// управляются только профилем/оператором. Блок сохраняет профиль через
// collectModelParams; feature gates и capability проверяет воркер.
(function () {
    'use strict';
    var M = window.GgufModule || (window.GgufModule = {});
    var Utils = window.Utils || { escapeHtml: function (s) { return String(s == null ? '' : s); } };
    function esc(v) { return Utils.escapeHtml(v == null ? '' : String(v)); }
    function tr(key, fallback, vars) {
        var out = '';
        try { out = window.I18N && window.I18N.t ? window.I18N.t(key, vars) : ''; } catch (e) {}
        if (out && out !== key) return out;
        return String(fallback || key).replace(/\{(\w+)\}/g, function (m, n) {
            return vars && vars[n] !== undefined ? String(vars[n]) : m;
        });
    }
    function blockOf(root) {
        return root && typeof root.querySelector === 'function'
            ? root.querySelector('[data-mp-block="operator-load"]') : null;
    }
    function numOrEmpty(v) { return (v === null || v === undefined || v === '') ? '' : String(v); }

    M.operatorLoadBlockHtml = function () {
        return '<div class="gguf-mp-block gguf-mp-operator-load" data-mp-block="operator-load">' +
            '<div class="gguf-mp-title">' +
                esc(tr('gguf.mp_operator_title', 'MoE и MTP (только оператор)')) +
                '<span class="gguf-mp-sub">' + esc(tr('gguf.mp_operator_sub', 'не inference-клиент')) + '</span>' +
            '</div>' +
            '<div class="gguf-mp-hint">' +
                esc(tr('gguf.mp_operator_hint',
                    'Поля применяются только из профиля/админской загрузки. Feature gates — в настройках бэкенда (по умолчанию выключены); MTP пока недоступен (design gate).')) +
            '</div>' +
            '<div class="gguf-mp-slotplan-fields">' +
                '<label>' + esc(tr('gguf.mp_operator_moe_cache', 'MoE-кэш, MiB')) +
                    '<input type="number" class="form-control form-control-sm" data-mp-operator="moeCacheMib" min="0" step="1" placeholder="— не задано —"></label>' +
                '<label>' + esc(tr('gguf.mp_operator_moe_share', 'Доля CPU при промахах, 0..1')) +
                    '<input type="number" class="form-control form-control-sm" data-mp-operator="moeCacheCpuShare" min="0" max="1" step="0.05" placeholder="— не задано —"></label>' +
                '<label>' + esc(tr('gguf.mp_operator_n_cpu_moe', 'nCpuMoe — первых слоёв на CPU')) +
                    '<input type="number" class="form-control form-control-sm" data-mp-operator="nCpuMoe" min="0" step="1" placeholder="— не задано —"></label>' +
                '<label>' + esc(tr('gguf.mp_operator_mtp', 'MTP')) +
                    '<select class="form-control form-control-sm" data-mp-operator="mtp">' +
                        '<option value="">' + esc(tr('gguf.mp_operator_inherit', '— не задано —')) + '</option>' +
                        '<option value="true">' + esc(tr('gguf.mp_operator_on', 'включить')) + '</option>' +
                        '<option value="false">' + esc(tr('gguf.mp_operator_off', 'выключить')) + '</option>' +
                    '</select></label>' +
            '</div>' +
            '<div class="gguf-mp-slotplan-hint">' +
                esc(tr('gguf.mp_operator_gate_hint',
                    'Сначала включите MoE-кэш/nCpuMoe в настройках бэкенда (или CPPWORKER_ENABLE_MOE_CACHE/CPPWORKER_ENABLE_N_CPU_MOE). MTP=true сейчас даёт явный отказ воркера.')) +
            '</div>' +
        '</div>';
    };

    M.operatorLoadRead = function (root) {
        var block = blockOf(root);
        if (!block) return {};
        var out = {};
        var fields = block.querySelectorAll ? block.querySelectorAll('[data-mp-operator]') : [];
        for (var i = 0; i < fields.length; i++) {
            var el = fields[i];
            var key = el.getAttribute('data-mp-operator');
            var raw = String(el.value == null ? '' : el.value).trim();
            if (!raw) continue;
            if (key === 'mtp') out.mtp = raw === 'true';
            else {
                var n = Number(raw);
                if (Number.isFinite(n)) out[key] = n;
            }
        }
        return out;
    };

    M.operatorLoadFill = function (root, profile) {
        var block = blockOf(root);
        if (!block) return;
        var op = (profile && profile.operatorLoad) || null;
        var vals = op || {};
        var fields = block.querySelectorAll ? block.querySelectorAll('[data-mp-operator]') : [];
        for (var i = 0; i < fields.length; i++) {
            var el = fields[i];
            var key = el.getAttribute('data-mp-operator');
            if (key === 'mtp') {
                el.value = vals.mtp === true ? 'true' : (vals.mtp === false ? 'false' : '');
            } else {
                el.value = numOrEmpty(vals[key]);
            }
        }
        root._ggufMpOperatorHadProfile = !!op;
    };
})();
