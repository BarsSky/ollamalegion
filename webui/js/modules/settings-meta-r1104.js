// settings-meta-r1104.js — R1104: метаданные полей бэкенда.
//
// Реестр ниже отвечает на вопросы «что это меняет» и «когда применяется».
// Он не управляет значениями и не дублирует API: только добавляет к
// .form-group бейдж «Влияет: …» и подсказку с уровнем/применением. Профиль
// модели использует собственный MODEL_PARAM_SPECS (там эти же impact-поля).
(function () {
    'use strict';

    var FIELD_META = {
        ggufOptCtxSize: { impact: ['context', 'vram'] },
        ggufOptGpuLayers: { impact: ['vram', 'speed'] },
        ggufOptBatchSize: { impact: ['speed', 'vram'] },
        ggufOptFlashAttn: { impact: ['speed', 'vram'] },
        ggufOptNuma: { impact: ['speed'] },
        ggufOptUseMmap: { impact: ['memory'] },
        ggufOptUseMlock: { impact: ['memory'] },
        ggufOptNThreads: { impact: ['speed'] },
        ggufOptAutoGpu: { impact: ['vram'] },
        ggufOptTensorSplit: { impact: ['vram', 'speed'] },
        ggufOptSplitMode: { impact: ['vram', 'speed'] },
        ggufOptMainGpu: { impact: ['vram', 'speed'] },
        ggufOptNoMemoryMap: { impact: ['memory'] },
        ggufOptRpcEnabled: { impact: ['rpc', 'compat'] },
        ggufOptRpcServers: { impact: ['rpc', 'compat'] },
        ggufOptRpcServerPort: { impact: ['rpc'] },
        ggufOptRpcServerEnabled: { impact: ['rpc'] },
        ggufOptKvCacheType: { impact: ['vram'] },
        ggufOptNoKvOffload: { impact: ['vram'] },
        ggufOptRopeFreqBase: { impact: ['context', 'behavior'] },
        ggufOptRopeFreqScale: { impact: ['context', 'behavior'] },
        ggufOptRopeScalingType: { impact: ['context', 'behavior'] },
        ggufOptRopeScalingFactor: { impact: ['context', 'behavior'] },
        ggufOptYarnExtFactor: { impact: ['context', 'behavior'] },
        ggufOptYarnAttnFactor: { impact: ['context', 'behavior'] },
        ggufOptYarnBetaFast: { impact: ['context', 'behavior'] },
        ggufOptYarnBetaSlow: { impact: ['context', 'behavior'] },
        ggufOptRmsNormEps: { impact: ['compat', 'behavior'] },
        ggufOptIdleUnloadMinutes: { impact: ['memory', 'behavior'] },
        ggufOptEnableMetrics: { impact: ['behavior'] },
        ggufOptMetricsRetention: { impact: ['behavior'] },
        ggufOptNParallel: { impact: ['concurrency', 'vram'] },
        ggufOptEnableReasoning: { impact: ['behavior'] },
        ggufOptReasoningBudget: { impact: ['behavior'] }
    };

    function translate(key, fallback, vars) {
        var out = '';
        try {
            if (typeof window !== 'undefined' && window.I18N &&
                typeof window.I18N.t === 'function') {
                out = window.I18N.t(key, vars);
            }
        } catch (e) { out = ''; }
        if (typeof out === 'string' && out && out !== key) return out;
        var text = String(fallback === undefined || fallback === null ? key : fallback);
        if (vars && typeof vars === 'object') {
            Object.keys(vars).forEach(function (name) {
                text = text.split('{' + name + '}').join(String(vars[name]));
            });
        }
        return text;
    }

    function impactLabel(keys) {
        return (keys || []).map(function (key) {
            return translate('gguf.meta.impact_' + key, key);
        }).join(' · ');
    }

    function annotate(container) {
        if (!container || typeof document === 'undefined' ||
            typeof container.querySelector !== 'function') return 0;
        var added = 0;
        Object.keys(FIELD_META).forEach(function (id) {
            var input = container.querySelector('#' + id);
            if (!input || typeof input.closest !== 'function') return;
            var group = input.closest('.form-group');
            if (!group) return;
            if (group.getAttribute && group.getAttribute('data-gguf-field-meta') === '1') return;
            var impact = impactLabel(FIELD_META[id].impact);
            if (!impact) return;
            var badge = document.createElement('span');
            badge.className = 'gguf-field-meta';
            badge.textContent = translate('gguf.meta.impact_short', 'Влияние: {impact}', { impact: impact });
            badge.title = translate('gguf.meta.backend_effect',
                'Уровень: бэкенд · влияние: {impact} · применение: reload', { impact: impact });
            group.appendChild(badge);
            if (group.setAttribute) group.setAttribute('data-gguf-field-meta', '1');
            added++;
        });
        return added;
    }

    if (typeof window !== 'undefined') {
        window.SettingsMetaR1104 = {
            FIELD_META: FIELD_META,
            impactLabel: impactLabel,
            annotate: annotate
        };
    }
})();
