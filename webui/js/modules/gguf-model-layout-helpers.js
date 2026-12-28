// gguf-model-layout-helpers.js — R1252: pure layer-plan/layout-flag helpers
// extracted from gguf-detail-models.js (R628: keep models below 1500 lines).
// Behaviour and exported names are unchanged.
(function () {
    'use strict';

    window.GgufModelLayoutHelpers = function (ctx) {
        var tx = ctx.tx;

    /**
     * exactLayerPlanJS — R118.16 (2026-10-14): план слоёв из ФАКТА.
     *
     * Источник — device_layers_exact от cppworker: массив диапазонов
     * [{device,from,to,count,node}], собранный мостом из строк лога llama.cpp
     * («load_tensors: layer N assigned to device X»). Это не расчёт: оператор
     * сверяет числа с `docker logs` воркера.
     *
     * @param {Array} ranges device_layers_exact из
     *   /api/v1/cppworker/config/runtime (или /api/models)
     * @param {number} nLayers n_layers модели (для проверки полноты)
     * @returns {Object|null} план формы deriveLayerPlanJS с estimated=false;
     *   null = факта нет или он неполный (тогда вызывающий показывает расчёт).
     */
    function exactLayerPlanJS(ranges, nLayers) {
        nLayers = Number(nLayers) || 0;
        if (!Array.isArray(ranges) || ranges.length === 0 || nLayers <= 0) return null;
        let total = 0;
        for (let i = 0; i < ranges.length; i++) {
            const r = ranges[i];
            if (!r || !r.device || !(Number(r.count) > 0)) return null;
            total += Number(r.count);
        }
        // llama.cpp печатает ровно n_layer + 1 назначение (n_layer блоков плюс
        // выходной слой). Не сходится — это не наша раскладка (или воркер сменил
        // формат): честнее показать расчёт, чем чужой факт.
        if (total !== nLayers + 1) return null;

        const plan = {
            total_layers: total,
            gpu_layers: 0,
            cpu_layers: 0,
            estimated: false,
            note: tx('gguf.note.exact_layers',
                'точный список из лога llama.cpp (load_tensors: layer N assigned to device X); ' +
                'нумерация слоёв как в логе — 0…n_layer, последний номер это выходной слой'),
            devices: []
        };
        ranges.forEach(function (r) {
            if (String(r.device).toUpperCase() === 'CPU') {
                plan.cpu_layers += Number(r.count);
                return;
            }
            plan.devices.push({
                device: r.device,
                kind: String(r.device).toUpperCase().indexOf('RPC') === 0 ? 'rpc' : 'local',
                node: r.node || '',
                count: Number(r.count),
                from: Number(r.from) || 0,
                to: Number(r.to) || 0
            });
        });
        plan.gpu_layers = plan.total_layers - plan.cpu_layers;
        return plan;
    }

    /**
     * deriveLayerPlanJS — R118 (2026-10-14): какие слои на каком устройстве.
     *
     * Зеркало балансерного deriveLayerPlanR118: GPU получает ПОСЛЕДНИЕ
     * gpu_layers слоёв, они делятся между устройствами подряд по долям
     * tensor_split с накопительным округлением ВВЕРХ, на CPU остаётся
     * n_layers − gpu_layers ПЛЮС выходной слой. Сверено с логом llama.cpp на трёх
     * живых прогонах:
     *   42 слоя, split [0.537, 0.463], все слои → CUDA0 23, RPC0 19, CPU 1
     *   42 слоя, split [0.537, 0.463], gpu=10  → CUDA0 6 (33–38), RPC0 4 (39–42), CPU 33
     *   42 слоя, split [0.605, 0.395], gpu=10  → CUDA0 7 (33–39), RPC0 3 (40–42), CPU 33
     *
     * @returns {Object|null} план вида {total_layers, gpu_layers, cpu_layers,
     *   estimated, note, devices:[{device,kind,node,count,from,to}]}
     */
    function deriveLayerPlanJS(nLayers, gpuLayers, split, localGPUCount, nodes) {
        nLayers = Number(nLayers) || 0;
        gpuLayers = Number(gpuLayers);
        if (!isFinite(gpuLayers)) gpuLayers = 0;
        if (nLayers <= 0) return null;
        // R760: n_gpu_layers считается вместе с ВЫХОДНЫМ слоем
        // (llama.cpp: «plus 1 for the output layer»), поэтому полный оффлоад —
        // это nLayers+1, а nLayers оставляет один блок на CPU. Тот же предел,
        // что в internal/balancer/llamacpp_runtime_config.go (deriveLayerPlanR118).
        if (gpuLayers < 0) gpuLayers = nLayers + 1;
        if (gpuLayers > nLayers + 1) gpuLayers = nLayers + 1;

        const plan = {
            total_layers: nLayers,
            gpu_layers: gpuLayers,
            cpu_layers: gpuLayers > 0 ? (nLayers - gpuLayers + 1) : nLayers,
            estimated: true,
            note: tx('gguf.note.estimated_layers',
                'расчёт по n_layers/gpu_layers/tensor_split; точный список — в логе cppworker ' +
                '(load_tensors: layer N assigned to device X)'),
            devices: []
        };
        if (gpuLayers === 0) return plan;

        const rpcNodes = Array.isArray(nodes) ? nodes : [];
        const nLocal = Number(localGPUCount) > 0 ? Number(localGPUCount) : 1;
        const devs = [];
        for (let i = 0; i < nLocal; i++) devs.push({ name: 'CUDA' + i, kind: 'local', node: '' });
        rpcNodes.forEach(function (node, i) {
            devs.push({ name: 'RPC' + i, kind: 'rpc', node: String(node || '') });
        });
        if (devs.length === 0) devs.push({ name: 'CUDA0', kind: 'local', node: '' });

        const props = devs.map(function (_, i) {
            const v = (Array.isArray(split) && i < split.length) ? Number(split[i]) : 0;
            return (isFinite(v) && v > 0) ? v : 0;
        });
        let sum = props.reduce(function (a, b) { return a + b; }, 0);
        if (sum <= 0) {
            props.fill(1);
            sum = props.length;
        }

        const firstGPU = nLayers - gpuLayers + 1;
        let assigned = 0;
        let prevCum = 0;
        for (let i = 0; i < devs.length; i++) {
            let cum;
            if (i === devs.length - 1) {
                cum = gpuLayers;
            } else {
                let acc = 0;
                for (let k = 0; k <= i; k++) acc += props[k];
                cum = Math.ceil(gpuLayers * acc / sum);
            }
            if (cum < prevCum) cum = prevCum;
            const count = cum - prevCum;
            prevCum = cum;
            if (count <= 0 && i !== devs.length - 1) continue;
            assigned += count;
            plan.devices.push({
                device: devs[i].name,
                kind: devs[i].kind,
                node: devs[i].node,
                count: count,
                from: firstLayerFrom(firstGPU, assigned, count),
                to: firstGPU + assigned - 1
            });
        }
        return plan;
    }

    function firstLayerFrom(firstGPU, assigned, count) {
        return firstGPU + assigned - count;
    }

    /**
     * buildLayoutFlags — R118 (2026-10-14): пометки раскладки слоёв.
     *
     * ЖАЛОБА: «не хватает пометок в webui, что осуществлена раскладка на донора и
     * по какой модели и по каким слоям, а также замер пропускной способности
     * канала». Здесь это и появляется: чип «раскладка=...» со списком устройств и
     * диапазонов слоёв и отдельный чип «канал=...» с замером.
     *
     * Источник — GET /api/v1/cppworker/config/runtime (балансер): layout (узлы,
     * VRAM, link_mbps) + device_layers у каждой модели. R118.16: раскладка
     * помечена как ФАКТ (device_layers.estimated=false), если воркер отдал
     * device_layers_exact — перехваченные строки лога llama.cpp; иначе это
     * расчёт и так и подписано.
     *
     * @param {Object} m элемент state.loadedModels
     * @param {Object|null} layout state.rpcLayout
     * @returns {Array<{label:string,value:string,title:string,tone:string}>}
     */
    function buildLayoutFlags(m, layout) {
        m = m || {};
        const out = [];
        const plan = m.device_layers || null;
        const active = !!(layout && layout.active);
        const nodes = (layout && Array.isArray(layout.nodes)) ? layout.nodes : [];
        if (!active && !plan) return out;

        const nodeText = nodes.length ? nodes.join(', ') : '';
        const parts = [];
        if (plan && Array.isArray(plan.devices)) {
            plan.devices.forEach(function (d) {
                if (!d) return;
                let txt = String(d.device || '?');
                if (d.from && d.to) txt += ' ' + d.from + '–' + d.to;
                txt += ' (' + (d.count || 0) + ')';
                if (d.kind === 'rpc' && d.node) txt += ' → ' + d.node;
                parts.push(txt);
            });
        }
        if (plan && typeof plan.cpu_layers === 'number') {
            parts.push('CPU (' + plan.cpu_layers + ')');
        }

        const titleBits = [];
        titleBits.push(active
            ? tx('gguf.layout.enabled', 'Раскладка слоёв включена: GPU модели делится между локальной картой и узлом(ами) раскладки.')
            : tx('gguf.layout.disabled', 'Раскладка выключена — все слои считает локальная карта/CPU.'));
        if (plan && plan.note) titleBits.push(plan.note);
        if (plan && plan.total_layers) {
            titleBits.push(tx('gguf.layout.layers_summary',
                'Слоёв в модели: {total}, на GPU: {gpu}, на CPU: {cpu}.',
                { total: plan.total_layers, gpu: plan.gpu_layers || 0, cpu: plan.cpu_layers || 0 }));
        }

        if (active || parts.length) {
            out.push({
                label: tx('gguf.layout.label', 'раскладка'),
                value: nodeText
                    ? tx('gguf.layout.value_donor', 'донор {node} · {parts}',
                        { node: nodeText, parts: parts.join(' · ') })
                    : tx('gguf.layout.value_local', 'только локально · {parts}',
                        { parts: parts.join(' · ') }),
                title: titleBits.join(' '),
                tone: active ? 'ok' : 'off'
            });
        }

        // R118.2 (2026-10-14): балансер сам следит за доступностью узлов и
        // выключает раскладку, если узел пропал (иначе загрузка модели падала с
        // «Remote RPC server crashed»). Оператор должен видеть ЭТО, а не гадать,
        // почему модель поднялась локально.
        if (layout && layout.degraded) {
            out.push({
                label: tx('gguf.layout.label', 'раскладка'),
                value: tx('gguf.layout.degraded_value', 'внимание: {reason}', {
                    reason: layout.degrade_reason || tx('gguf.layout.degraded_reason', 'узлы раскладки недоступны')
                }),
                title: tx('gguf.layout.degraded_title',
                    'Балансер проверяет доступность узлов раскладки и работает только на живых. {reason} ' +
                    'Локальная загрузка вместо отказа: узел вернётся — раскладка включится сама.',
                    { reason: layout.degrade_reason || '' }),
                tone: 'warn'
            });
        }

        // R118.15 (2026-10-14): ДВА ЧИСЛА О КАНАЛЕ, и они означают разное.
        //
        //   link_mbps      — замер ОПЕРАТОРА (LB_RPC_LINK_MBPS): хост↔хост,
        //                    scripts/measure-network.ps1. На стенде 889 Мбит/с.
        //   link_auto_mbps — АВТОзамер балансера: он качает известный объём с
        //                    cppworker'а узла. Идёт через контейнерную сеть Docker
        //                    на обеих машинах и на стенде даёт 99..143 Мбит/с при
        //                    748 Мбит/с по прямому curl с хоста. Слои раскладки
        //                    передаёт cppworker (тоже контейнер), поэтому именно
        //                    автозамер ближе к тому, что реально получат слои.
        // Показываем оба и подписываем источники: одно «правильное» число тут
        // было бы обманом.
        const linkParts = [];
        if (layout && layout.link_mbps) {
            const mbps = (layout.link_mbps / 8).toFixed(1);
            const when = layout.link_measured_at
                ? tx('gguf.layout.measured_at', ', замер {at}', { at: layout.link_measured_at }) : '';
            const src = layout.link_source ? ' (' + layout.link_source + when + ')' : '';
            linkParts.push({
                label: tx('gguf.layout.channel', 'канал'),
                value: tx('gguf.layout.link_value', '{mbps} Мбит/с ({mb} МБ/с)',
                    { mbps: layout.link_mbps, mb: mbps }),
                title: tx('gguf.layout.link_title',
                    'Пропускная способность канала до узла раскладки (замер оператора, хост↔хост): ' +
                    '{mbps} Мбит/с = {mb} МБ/с{src}. Для раскладки это потолок: веса и префилл ' +
                    'идут на узел, токены — обратно.',
                    { mbps: layout.link_mbps, mb: mbps, src: src }),
                tone: 'normal'
            });
        }
        if (layout && layout.link_auto_mbps) {
            const mbpsAuto = (layout.link_auto_mbps / 8).toFixed(1);
            const node = layout.link_auto_node
                ? tx('gguf.layout.auto_node', ' до {node}', { node: layout.link_auto_node }) : '';
            const whenAuto = layout.link_auto_at
                ? tx('gguf.layout.measured_at', ', замер {at}', { at: layout.link_auto_at }) : '';
            linkParts.push({
                label: tx('gguf.layout.channel', 'канал'),
                value: tx('gguf.layout.auto_link_value', '{mbps} Мбит/с (авто)',
                    { mbps: layout.link_auto_mbps }),
                title: tx('gguf.layout.auto_link_title',
                    'Автозамер балансера{node}: {mbps} Мбит/с = {mb} МБ/с{when}. ' +
                    'Балансер сам качает известный объём с cppworker\'а узла, поэтому число ' +
                    'идёт через контейнерную сеть Docker (NAT) и обычно НИЖЕ замера оператора ' +
                    'хост↔хост. Слои раскладки передаёт cppworker (тоже контейнер), так что ' +
                    'для бюджета раскладки ориентируйтесь на это число.',
                    { node: node, mbps: layout.link_auto_mbps, mb: mbpsAuto, when: whenAuto }),
                tone: 'normal'
            });
        }
        for (const part of linkParts) out.push(part);
        return out;
    }

        return {
            exactLayerPlanJS: exactLayerPlanJS,
            deriveLayerPlanJS: deriveLayerPlanJS,
            firstLayerFrom: firstLayerFrom,
            buildLayoutFlags: buildLayoutFlags
        };
    };
})();