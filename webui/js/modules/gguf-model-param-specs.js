/**
 * gguf-model-param-specs.js — реестр параметров модели и чистые компараторы
 * «запрошено ≠ факт». Вынесены из gguf-detail-settings.js (R1111), чтобы
 * settings оставался ниже порога читаемости R628.
 *
 * Зависимости: только window.GgufModelFields (необязательный источник
 * псевдонимов) и чистые JS-структуры; состояние UI не затрагивается.
 */
(function () {
    'use strict';
    function create() {
        // MODEL_PARAM_SPECS — ЕДИНЫЙ реестр параметров модели (R134, 2026-10-16).
        //
        // ЗАЧЕМ РЕЕСТР. До R134 каждый параметр был описан своей разметкой, карточка
        // показывала 7 полей из 11, которые реально уезжают в загрузку, а имена полей
        // расходились (форма читала gpuLayers, значения приходили как numGpuLayers —
        // поле оставалось пустым). Список ниже — ЕДИНЫЙ источник для ДВУХ таблиц
        // (действующие значения и то, что можно задать) и для ОБОИХ мест: карточка
        // модели на диске и карточка загруженной модели. Иначе они снова разойдутся.
        //
        // ГРАНИЦА ДОСТОВЕРНОСТИ. Набор параметров — не выдумка UI, а контракт бэкенда:
        //   * internal/balancer/model_management.go: llamaCppLoadBodyKeys — что едет в
        //     теле загрузки;
        //   * internal/balancer/load_provenance_r119.go: trackedLoadParams — по каким из
        //     них бэкенд отдаёт ПРОИСХОЖДЕНИЕ значения;
        //   * pkg/types/balancing.go: LlamaCppModelProfile — что принимает профиль.
        //
        // field    — имя поля в профиле модели (PUT /api/v1/cppworker/model-profiles/{name});
        // loadKey  — как то же значение называется в теле загрузки;
        // factKeys — как это значение называет ВОРКЕР в /api/models. Читаем ФАКТ, а не
        //            догадку: именно на этом расхождении карточка показывала
        //            «размышления выключены» у модели, где они включены.
        const MODEL_PARAM_SPECS = [
            { field: 'contextLength', loadKey: 'contextSize', type: 'int', min: 256, max: 1048576, step: 256,
              label: 'gguf.ctx_size', hint: 'gguf.mp_ctx_hint', defaultKey: 'contextLength',
              impact: ['context', 'vram'],
              factKeys: ['context_size', 'contextSize', 'contextLength'] },
            { field: 'contextPerSeq', loadKey: 'contextPerSeq', type: 'int', min: 0, max: 262144, step: 256,
              label: 'gguf.context_per_seq', hint: 'gguf.mp_ctx_seq_hint', defaultKey: 'contextPerSlot',
              impact: ['context', 'vram', 'concurrency'],
              factKeys: ['context_per_seq', 'contextPerSeq'] },
            { field: 'numGpuLayers', loadKey: 'gpuLayers', type: 'int', min: -2, max: 200, step: 1,
              label: 'gguf.gpu_layers', hint: 'gguf.mp_gpu_hint', defaultKey: 'numGpuLayers',
              impact: ['vram', 'speed'],
              factKeys: ['gpu_layers', 'gpuLayers', 'numGpuLayers'] },
            { field: 'batchSize', loadKey: 'batchSize', type: 'int', min: 1, max: 4096, step: 1,
              label: 'gguf.batch_size', hint: 'gguf.mp_batch_hint', defaultKey: 'batchSize',
              impact: ['speed', 'vram'],
              factKeys: ['batch_size', 'batchSize'] },
            { field: 'parallel', loadKey: 'parallel', type: 'int', min: 0, max: 32, step: 1,
              label: 'gguf.parallel', hint: 'gguf.mp_parallel_hint', defaultKey: 'parallel',
              impact: ['concurrency', 'vram'],
              factKeys: ['parallel', 'max_slots', 'maxSlots'] },
            { field: 'kvCacheType', loadKey: 'kvCacheType', type: 'enum', options: ['f16', 'q8_0', 'q4_0'],
              label: 'gguf.kv_cache_type', hint: 'gguf.mp_kv_hint', defaultKey: 'kvCacheType',
              impact: ['vram'],
              factKeys: ['kv_cache_type', 'kvCacheType'] },
            { field: 'flashAttn', loadKey: 'flashAttn', type: 'bool',
              label: 'gguf.flash_attn', hint: 'gguf.mp_flash_hint', defaultKey: 'flashAttn',
              impact: ['speed', 'vram'],
              factKeys: ['flash_attn', 'flashAttn', 'flashAttnType'] },
            { field: 'useMmap', loadKey: 'useMmap', type: 'bool',
              label: 'gguf.use_mmap', hint: 'gguf.mp_mmap_hint', defaultKey: 'useMmap',
              impact: ['memory'],
              factKeys: ['use_mmap', 'useMmap'] },
            // R924: NUMA уже принимался профилем, но балансер/воркер его теряли,
            // а карточка модели не показывала значение вовсе.
            { field: 'numa', loadKey: 'numa', type: 'bool',
              label: 'gguf.numa', hint: 'gguf.numa_desc', defaultKey: 'numa',
              impact: ['speed'],
              factKeys: ['numa'] },
            { field: 'enableReasoning', loadKey: 'enableReasoning', type: 'bool',
              label: 'gguf.reasoning', hint: 'gguf.mp_reasoning_hint', defaultKey: 'enableReasoning',
              impact: ['behavior'],
              factKeys: ['reasoning_enabled', 'reasoningEnabled', 'reasoning', 'enableReasoning'] },
            // Дополнительно: per-tensor override для MoE — контракт загрузки их знает
            // (llamaCppLoadBodyKeys), происхождение по ним бэкенд не считает.
            { field: 'overrideTensors', loadKey: 'overrideTensors', type: 'list', advanced: true,
              label: 'gguf.override_tensors', hint: 'gguf.mp_override_hint',
              impact: ['vram', 'compat'], factKeys: [] },
            { field: 'overrideTensorBufts', loadKey: 'overrideTensorBufts', type: 'list', advanced: true,
              label: 'gguf.override_bufts', hint: 'gguf.mp_override_bufts_hint',
              impact: ['vram', 'compat'], factKeys: [] }
        ];


        // ADVANCED_VIEW_SPECS — 19 advanced-параметров для ЧТЕНИЯ в карточке.
        //
        // Это не редактор профиля (он в cppworker-advanced.js): здесь показано, что
        // запрошено у загруженной модели и кто это поставил. llama.cpp не отдаёт
        // обратно фактически применённые n_ubatch/load_mode/rope_*, поэтому таблица
        // честно называется «запрошено», а не «действует» (P0 #1/#2).
        const ADVANCED_VIEW_SPECS = [
            { field: 'n_ubatch', label: 'n_ubatch', factKeys: ['advanced.n_ubatch'] },
            { field: 'n_threads_batch', label: 'n_threads_batch', factKeys: ['advanced.n_threads_batch'] },
            { field: 'load_mode', label: 'load_mode', factKeys: ['advanced.load_mode'] },
            { field: 'offload_kqv', label: 'offload_kqv', factKeys: ['advanced.offload_kqv'] },
            { field: 'op_offload', label: 'op_offload', factKeys: ['advanced.op_offload'] },
            { field: 'kv_unified', label: 'kv_unified', factKeys: ['advanced.kv_unified'] },
            { field: 'swa_full', label: 'swa_full', factKeys: ['advanced.swa_full'] },
            { field: 'no_perf', label: 'no_perf', factKeys: ['advanced.no_perf'] },
            { field: 'n_rs_seq', label: 'n_rs_seq', factKeys: ['advanced.n_rs_seq'] },
            { field: 'ctx_type', label: 'ctx_type', factKeys: ['advanced.ctx_type'] },
            { field: 'pooling_type', label: 'pooling_type', factKeys: ['advanced.pooling_type'] },
            { field: 'rope_scaling_type', label: 'rope_scaling_type', factKeys: ['advanced.rope_scaling_type'] },
            { field: 'rope_freq_base', label: 'rope_freq_base', factKeys: ['advanced.rope_freq_base'] },
            { field: 'rope_freq_scale', label: 'rope_freq_scale', factKeys: ['advanced.rope_freq_scale'] },
            { field: 'yarn_ext_factor', label: 'yarn_ext_factor', factKeys: ['advanced.yarn_ext_factor'] },
            { field: 'yarn_attn_factor', label: 'yarn_attn_factor', factKeys: ['advanced.yarn_attn_factor'] },
            { field: 'yarn_beta_fast', label: 'yarn_beta_fast', factKeys: ['advanced.yarn_beta_fast'] },
            { field: 'yarn_beta_slow', label: 'yarn_beta_slow', factKeys: ['advanced.yarn_beta_slow'] },
            { field: 'yarn_orig_ctx', label: 'yarn_orig_ctx', factKeys: ['advanced.yarn_orig_ctx'] }
        ];

        function valueAtPath(obj, path) {
            var cur = obj;
            var parts = String(path || '').split('.');
            for (var i = 0; i < parts.length; i++) {
                if (cur === undefined || cur === null || typeof cur !== 'object') return undefined;
                cur = cur[parts[i]];
            }
            return cur;
        }

        // paramFact — что о параметре сообщает ВОРКЕР (факт загруженного инстанса).
        function paramFact(spec, m, rt) {
            m = m || {};
            rt = rt || {};
            var keys = spec.factKeys || [];
            // R937: имена фактов — из единой таблицы псевдонимов (helpers).
            if (typeof window !== 'undefined' && window.GgufModelFields && spec && spec.field) {
                var aliasName = spec.field === 'numGpuLayers' ? 'gpuLayers' : spec.field;
                var aliasKeys = window.GgufModelFields.aliases && window.GgufModelFields.aliases[aliasName];
                if (aliasKeys && aliasKeys.length) keys = aliasKeys;
            }
            for (var i = 0; i < keys.length; i++) {
                var k = keys[i];
                var mv = valueAtPath(m, k);
                if (mv !== undefined && mv !== null && mv !== '') return mv;
                var rv = valueAtPath(rt, k);
                if (rv !== undefined && rv !== null && rv !== '') return rv;
            }
            return null;
        }

        // normalizeDiffBool — bool/int из profile, provenance и воркера к одному
        // виду. Для flashAttn -1 (auto) остаётся отдельным значением.
        function normalizeDiffBool(v) {
            if (v === true || v === 1 || v === '1' || v === 'true') return 1;
            if (v === false || v === 0 || v === '0' || v === 'false') return 0;
            if (v === -1 || v === '-1') return -1;
            return null;
        }

        // diffParam — R926: чистый вердикт «запрошено ≠ факт».
        //
        // Правила нормализации:
        //   * numGpuLayers -1 (все слои) и -2 (авто) — намерение, а не число,
        //     поэтому с фактическим числом слоёв не сравниваются;
        //   * flashAttn: true/false ↔ 1/0, -1 = авто (сравнение не выдумываем);
        //   * contextLength — суммарное окно; при parallel>1 дополнительно
        //     принимается факт context_per_seq × parallel (если суммарного факта
        //     в ответе нет);
        //   * остальные bool/enum/int сравниваются после приведения типа.
        function diffParam(spec, requested, fact, opts) {
            if (!spec || requested === null || requested === undefined ||
                fact === null || fact === undefined || requested === '' || fact === '') {
                return false;
            }
            if (spec.type === 'list') return false;
            var field = spec.field;
            if (field === 'numGpuLayers') {
                var r = Number(requested), f = Number(fact);
                if (!isFinite(r) || !isFinite(f)) return false;
                if (r === -1 || r === -2 || f === -1 || f === -2) return false;
                return r !== f;
            }
            if (field === 'flashAttn') {
                var rf = normalizeDiffBool(requested), ff = normalizeDiffBool(fact);
                if (rf === null || ff === null || rf === -1 || ff === -1) return false;
                return rf !== ff;
            }
            if (spec.type === 'bool') {
                var rb = normalizeDiffBool(requested), fb = normalizeDiffBool(fact);
                if (rb === null || fb === null || rb === -1 || fb === -1) return false;
                return rb !== fb;
            }
            if (spec.type === 'int') {
                var ri = Number(requested), fi = Number(fact);
                if (!isFinite(ri) || !isFinite(fi)) return String(requested) !== String(fact);
                if (field === 'contextLength' && opts && Number(opts.parallel) > 1) {
                    var perSeq = Number(opts.contextPerSeq);
                    if (isFinite(perSeq) && perSeq > 0 && Math.round(perSeq * Number(opts.parallel)) === ri) {
                        return false;
                    }
                }
                return ri !== fi;
            }
            return String(requested).trim().toLowerCase() !== String(fact).trim().toLowerCase();
        }

        return {
            MODEL_PARAM_SPECS: MODEL_PARAM_SPECS,
            ADVANCED_VIEW_SPECS: ADVANCED_VIEW_SPECS,
            valueAtPath: valueAtPath,
            paramFact: paramFact,
            normalizeDiffBool: normalizeDiffBool,
            diffParam: diffParam
        };
    }
    window.GgufModelParamSpecs = { create: create };
})();
