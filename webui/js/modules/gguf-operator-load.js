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
        if (o.mtpMaxDraft !== null && o.mtpMaxDraft !== undefined) parts.push('mtpMaxDraft=' + o.mtpMaxDraft);
        return parts.join(', ');
    }
    function mtpStatsValue(s) {
        if (!s || typeof s !== 'object') return '';
        var parts = [];
        if (s.active !== undefined && s.active !== null) parts.push('helper=' + (s.active ? 'active' : '—'));
        if (s.requests !== undefined && s.requests !== null) parts.push('requests=' + s.requests);
        if (s.drafted !== undefined && s.drafted !== null) parts.push('drafted=' + s.drafted);
        if (s.accepted !== undefined && s.accepted !== null) parts.push('accepted=' + s.accepted);
        if (s.generated !== undefined && s.generated !== null) parts.push('generated=' + s.generated);
        if (s.drafted && s.accepted !== undefined && s.accepted !== null) {
            parts.push('acceptRate=' + ((100 * Number(s.accepted)) / Number(s.drafted)).toFixed(1) + '%');
        }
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
        if (info.mtpStats) rows.push(line(tr('gguf.mp_operator_facts_mtp_stats', 'MTP helper/acceptance'), mtpStatsValue(info.mtpStats)));
        if (!rows.length) return '';
        return '<div class="gguf-mp-slotplan-hint" data-role="operator-facts" style="margin-top:6px;">' + rows.join('') + '</div>';
    }

    // R1141: advisor — read-only расчёт; поля подставляются только отдельной
    // кнопкой и требуют обычного Apply профиля/перезагрузки.
    function operatorAdviceBlockHtml(info) {
        if (!info || !info.model) return '';
        return '<div class="gguf-mp-operator-advice" data-mp-advice-block="' + esc(info.model) + '">' +
            '<button type="button" class="btn btn-sm btn-secondary" data-mp-advice="' + esc(info.model) + '"' +
                ' data-mp-advice-model="' + esc(info.model) + '"' +
                ' data-mp-advice-context="' + esc(info.contextSize || '') + '"' +
                ' data-mp-advice-kv="' + esc(info.kvCacheType || '') + '">' +
                esc(tr('gguf.mp_operator_advice_button', 'Рассчитать рекомендацию')) + '</button>' +
            '<div class="gguf-mp-slotplan-hint" data-mp-advice-result style="margin-top:6px;"></div>' +
        '</div>';
    }

    function operatorAdviceResultHtml(adv) {
        if (!adv || typeof adv !== 'object') return '';
        var lines = [];
        if (adv.reason) lines.push(esc(adv.reason));
        if (adv.fitReason) lines.push('<b>' + esc(tr('gguf.mp_operator_advice_fit_reason', 'Причина fit')) + ':</b> ' + esc(adv.fitReason));
        if (adv.rpcRecommended) lines.push('<b>' + esc(tr('gguf.mp_operator_advice_rpc', 'Локально не помещается — рекомендуется RPC')) + '</b>');
        if (adv.warnings && adv.warnings.length) {
            lines.push('<b>' + esc(tr('gguf.mp_operator_advice_warnings', 'Предупреждения')) + ':</b> ' +
                adv.warnings.map(function (w) { return esc(w); }).join('<br>'));
        }
        var rec = adv.recommendedOperatorLoad || {};
        var recParts = [];
        if (rec.nCpuMoe !== undefined && rec.nCpuMoe !== null) recParts.push('nCpuMoe=' + rec.nCpuMoe);
        if (rec.moeCacheMib !== undefined && rec.moeCacheMib !== null) recParts.push('moeCacheMib=' + rec.moeCacheMib);
        if (rec.moeCacheCpuShare !== undefined && rec.moeCacheCpuShare !== null) recParts.push('moeCacheCpuShare=' + rec.moeCacheCpuShare);
        if (recParts.length) lines.push('<b>' + esc(tr('gguf.mp_operator_advice_recommended', 'Рекомендация')) + ':</b> ' + esc(recParts.join(', ')));
        if (adv.recommendedLoadMode) lines.push('<b>loadMode:</b> ' + esc(adv.recommendedLoadMode));
        if (adv.moe === false) lines.push(esc(tr('gguf.mp_operator_advice_not_moe', 'Модель не MoE — operatorLoad не требуется.')));
        var applyBtn = '';
        if (recParts.length) {
            applyBtn = '<button type="button" class="btn btn-sm btn-primary" data-mp-advice-apply="1"' +
                ' data-mp-advice-ncpu="' + esc(rec.nCpuMoe === undefined || rec.nCpuMoe === null ? '' : rec.nCpuMoe) + '"' +
                ' data-mp-advice-cache="' + esc(rec.moeCacheMib === undefined || rec.moeCacheMib === null ? '' : rec.moeCacheMib) + '"' +
                ' data-mp-advice-share="' + esc(rec.moeCacheCpuShare === undefined || rec.moeCacheCpuShare === null ? '' : rec.moeCacheCpuShare) + '">' +
                esc(tr('gguf.mp_operator_advice_apply', 'Подставить в поля (без загрузки)')) + '</button>';
        }
        lines.push('<small>' + esc(tr('gguf.mp_operator_advice_manual', 'Это оценка; загрузка не запускается автоматически. Проверьте поля и нажмите Apply профиля.')) + '</small>');
        return '<div data-mp-advice-output="1">' + lines.join('<br>') + '</div>' + applyBtn;
    }

    M.operatorLoadAdviceHtmlR1141 = operatorAdviceResultHtml;

    M.loadOperatorLoadAdviceR1141 = function (btn) {
        if (!btn) return;
        var root = btn.closest ? btn.closest('.gguf-mp-editor') : null;
        var result = root ? root.querySelector('[data-mp-advice-result]') : null;
        if (!result) return;
        var model = btn.getAttribute('data-mp-advice-model') || btn.getAttribute('data-mp-advice');
        var contextSize = Number(btn.getAttribute('data-mp-advice-context')) || 0;
        var kvCacheType = btn.getAttribute('data-mp-advice-kv') || '';
        var api = window.GgufApi || null;
        var backendId = '';
        if (api && typeof api.getBackendId === 'function') backendId = api.getBackendId() || '';
        if (!backendId && M.state && M.state.selectedBackendId) backendId = M.state.selectedBackendId;
        if (!api || typeof api.requestViaBackend !== 'function' || !backendId || !model) {
            result.innerHTML = '<span style="color:var(--danger,#f85149)">' +
                esc(tr('gguf.mp_operator_advice_unavailable', 'Нет выбранного backend/API для расчёта.')) + '</span>';
            return;
        }
        result.textContent = tr('gguf.mp_operator_advice_loading', 'Расчёт…');
        api.requestViaBackend(backendId, '/api/v1/cppworker/operator-load/advice', {
            method: 'POST',
            body: JSON.stringify({ model: model, contextSize: contextSize, kvCacheType: kvCacheType })
        }).then(function (adv) {
            result.innerHTML = operatorAdviceResultHtml(adv);
        }).catch(function (err) {
            result.innerHTML = '<span style="color:var(--danger,#f85149)">' +
                esc(tr('gguf.mp_operator_advice_error', 'Ошибка advisor')) + ': ' + esc(err && err.message ? err.message : String(err)) + '</span>';
        });
    };

    M.applyOperatorLoadAdviceR1141 = function (btn) {
        if (!btn) return;
        var root = btn.closest ? btn.closest('.gguf-mp-editor') : null;
        if (!root) return;
        var setField = function (name, value) {
            var el = root.querySelector('[data-mp-operator="' + name + '"]');
            if (!el) return;
            el.value = (value === null || value === undefined) ? '' : String(value);
        };
        setField('nCpuMoe', btn.getAttribute('data-mp-advice-ncpu'));
        setField('moeCacheMib', btn.getAttribute('data-mp-advice-cache'));
        setField('moeCacheCpuShare', btn.getAttribute('data-mp-advice-share'));
    };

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
                '</select></label>' +
                '<label>' + esc(tr('gguf.mp_operator_mtp_draft', 'MTP draft tokens (1..16)')) +
                    '<input type="number" class="form-control form-control-sm" data-mp-operator="mtpMaxDraft" min="1" max="16" step="1" placeholder="3"></label>';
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
                    'Поля применяются только из профиля/админской загрузки. Feature gates — в настройках бэкенда (по умолчанию выключены). MTP требует включённого enableMTP, MTP-слоя у модели и operatorLoad.mtp=true; при активной reasoning-сессии batched MTP отключается на весь батч.')) +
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
            operatorAdviceBlockHtml(info) +
            '<div class="gguf-mp-slotplan-hint">' +
                esc(tr('gguf.mp_operator_gate_hint',
                    'Сначала включите MoE-кэш/nCpuMoe/MTP в настройках бэкенда (или CPPWORKER_ENABLE_MOE_CACHE/CPPWORKER_ENABLE_N_CPU_MOE/CPPWORKER_ENABLE_MTP). При выключенном гейте загрузка отклоняется до запуска.')) +
            '</div>' +
            '<details class="gguf-mp-help" data-role="moe-help" style="margin-top:8px;">' +
                '<summary>' + esc(tr('gguf.moe_help_title', 'MoE: как настроить и загрузить')) + '</summary>' +
                '<div style="white-space:pre-line;color:var(--text-secondary);font-size:var(--font-size-xs);">' +
                    esc(tr('gguf.moe_help_body',
                        '1. В настройках бэкенда включите enableMoECache и/или enableNCPUMoe (по умолчанию выключены; автовключения нет).\n' +
                        '2. Откройте «Параметры запуска» модели. Заполните только нужные поля: moeCacheMib — размер GPU-кэша экспертов (0 = выкл); moeCacheCpuShare — доля промахов на CPU (0..1); nCpuMoe — сколько первых слоёв держать экспертов в CPU (0 = выкл).\n' +
                        '3. Если nCpuMoe > 0, в расширенных параметрах задайте load_mode=none: при mmap+CPU-экспертах скорость падает (в тестах Q2: 9.1 → 3.4 tok/s; Q4: 1.5 → 0.25 tok/s).\n' +
                        '4. Сохраните профиль и загрузите модель. Проверьте «запрошено / план / применено» и capability; если локально не хватает памяти — используйте RPC-донора.\n' +
                        '5. MTP-поле появляется только у модели с MTP-слоем (Qwen4); для Nemotron и dense-моделей оно скрыто. Включите enableMTP и mtp=true; mtpMaxDraft (1..16, пусто = 3) задаёт глубину draft-проверки. Параллельный MTP разрешён при CPPWORKER_ENABLE_MTP_PARALLEL (по умолчанию включён). Пока в батче активна reasoning-сессия, MTP отключается для всего батча.')) +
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
