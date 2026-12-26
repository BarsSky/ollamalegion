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

    // R1137: человекочитаемые requested/planned/applied/capability.
    function operatorLoadValue(o) {
        if (!o || typeof o !== 'object') return '';
        var parts = [];
        if (o.moeCacheMib !== null && o.moeCacheMib !== undefined) parts.push('moeCacheMib=' + o.moeCacheMib);
        if (o.moeCacheCpuShare !== null && o.moeCacheCpuShare !== undefined) parts.push('moeCacheCpuShare=' + o.moeCacheCpuShare);
        if (o.nCpuMoe !== null && o.nCpuMoe !== undefined) parts.push('nCpuMoe=' + o.nCpuMoe);
        if (o.mtp !== null && o.mtp !== undefined) parts.push('mtp=' + (o.mtp ? 'true' : 'false'));
        return parts.join(', ');
    }
    function operatorCapabilityValue(c) {
        if (!c || typeof c !== 'object') return '';
        var parts = [];
        if (typeof c.moe === 'boolean') parts.push('MoE=' + (c.moe ? '✓' : '—'));
        if (typeof c.moeCache === 'boolean') parts.push('MoECache=' + (c.moeCache ? '✓' : '—'));
        if (typeof c.nCpuMoe === 'boolean') parts.push('nCpuMoe=' + (c.nCpuMoe ? '✓' : '—'));
        if (typeof c.mtpModel === 'boolean') parts.push('MTPModel=' + (c.mtpModel ? '✓' : '—'));
        if (typeof c.mtpFeature === 'boolean') parts.push('MTPFeature=' + (c.mtpFeature ? '✓' : '—'));
        if (typeof c.mtp === 'boolean') parts.push('MTP=' + (c.mtp ? '✓' : '—'));
        if (c.mode) parts.push('mode=' + c.mode);
        if (c.reason) parts.push('reason=' + c.reason);
        return parts.join(', ');
    }
    function operatorFactsHtml(info) {
        if (!info || typeof info !== 'object') return '';
        var rows = [];
        var notSet = tr('gguf.mp_operator_not_set', '—');
        var line = function (label, value) {
            return '<div><b>' + esc(label) + ':</b> ' + esc(value || notSet) + '</div>';
        };
        if (info.loaded || info.requested) rows.push(line(tr('gguf.mp_operator_facts_requested', 'Запрошено'), operatorLoadValue(info.requested)));
        if (info.loaded || info.planned) rows.push(line(tr('gguf.mp_operator_facts_planned', 'План'), operatorLoadValue(info.planned)));
        if (info.loaded || info.applied) rows.push(line(tr('gguf.mp_operator_facts_applied', 'Применено'), operatorLoadValue(info.applied)));
        if (info.loadCapabilities) rows.push(line(tr('gguf.mp_operator_facts_capabilities', 'Capability'), operatorCapabilityValue(info.loadCapabilities)));
        if (!rows.length) return '';
        return '<div class="gguf-mp-slotplan-hint" data-role="operator-facts" style="margin-top:6px;">' + rows.join('') + '</div>';
    }

    M.operatorLoadBlockHtml = function (info) {
        // R1135: MTP-поле показываем только для модели с фактическим MTP-слоем.
        // Для dense/Nemotron и моделей с неизвестной capability поле не
        // появляется и в operatorLoad не отправляется.
        var mtpKnown = !!(info && typeof info.mtpModel === 'boolean');
        var mtpSupported = mtpKnown && info.mtpModel === true;
        var mtpField = '';
        var mtpNote = '';
        if (mtpSupported) {
            mtpField = '<label>' + esc(tr('gguf.mp_operator_mtp', 'MTP')) +
                '<select class="form-control form-control-sm" data-mp-operator="mtp">' +
                    '<option value="">' + esc(tr('gguf.mp_operator_inherit', '— не задано —')) + '</option>' +
                    '<option value="true">' + esc(tr('gguf.mp_operator_on', 'включить')) + '</option>' +
                    '<option value="false">' + esc(tr('gguf.mp_operator_off', 'выключить')) + '</option>' +
                '</select></label>';
        } else {
            mtpNote = '<div class="gguf-mp-slotplan-hint" data-mp-mtp-note="unsupported">' +
                esc(tr(mtpKnown ? 'gguf.mp_operator_mtp_unsupported' : 'gguf.mp_operator_mtp_unknown',
                    mtpKnown
                        ? 'MTP: у модели нет MTP-слоя — поле скрыто и не передаётся в загрузку.'
                        : 'MTP: поддержка не определена по метаданным — поле скрыто.')) +
                '</div>';
        }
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
                mtpField +
            '</div>' +
            mtpNote +
            operatorFactsHtml(info) +
            '<div class="gguf-mp-slotplan-hint">' +
                esc(tr('gguf.mp_operator_gate_hint',
                    'Сначала включите MoE-кэш/nCpuMoe в настройках бэкенда (или CPPWORKER_ENABLE_MOE_CACHE/CPPWORKER_ENABLE_N_CPU_MOE). MTP=true сейчас даёт явный отказ воркера.')) +
            '</div>' +
            '<details class="gguf-mp-help" data-role="moe-help" style="margin-top:8px;">' +
                '<summary>' + esc(tr('gguf.moe_help_title', 'MoE: как настроить и загрузить')) + '</summary>' +
                '<div style="white-space:pre-line;color:var(--text-secondary);font-size:var(--font-size-xs);">' +
                    esc(tr('gguf.moe_help_body',
                        '1. В настройках бэкенда включите enableMoECache и/или enableNCPUMoe (по умолчанию выключены; автовключения нет).\n' +
                        '2. Откройте «Параметры запуска» модели. Заполните только нужные поля: moeCacheMib — размер GPU-кэша экспертов (0 = выкл); moeCacheCpuShare — доля промахов на CPU (0..1); nCpuMoe — сколько первых слоёв держать экспертов в CPU (0 = выкл).\n' +
                        '3. Если nCpuMoe > 0, в расширенных параметрах задайте load_mode=none: при mmap+CPU-экспертах скорость падает (в тестах Q2: 9.1 → 3.4 tok/s; Q4: 1.5 → 0.25 tok/s).\n' +
                        '4. Сохраните профиль и загрузите модель. Проверьте «запрошено / план / применено» и capability; если локально не хватает памяти — используйте RPC-донора.\n' +
                        '5. MTP-поле появляется только у модели с MTP-слоем (Qwen4); для Nemotron и dense-моделей оно скрыто. MTP-helper пока не включён.')) +
                '</div>' +
            '</details>' +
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
