/**
 * gguf-slot-plan-editor.js — ручной slotPlan в редакторе параметров модели.
 * Вынесен из gguf-detail-params.js (R1111), чтобы params оставался ниже
 * порога R628. Зависимости — _ / tx / Utils, состояние не хранит.
 */
(function () {
    'use strict';
    function create(deps) {
        var _ = deps._;
        var tx = deps.tx;
        var Utils = deps.Utils;
        function formatBytes(bytes) {
            var n = Number(bytes) || 0;
            if (n >= 1024 * 1024 * 1024) return (n / (1024 * 1024 * 1024)).toFixed(2) + ' GiB';
            if (n >= 1024 * 1024) return (n / (1024 * 1024)).toFixed(1) + ' MiB';
            if (n >= 1024) return (n / 1024).toFixed(1) + ' KiB';
            return String(Math.round(n)) + ' B';
        }
            // R1107: ручной план слотов — отдельное необязательное поле в «Параметрах
            // запуска этой модели». Раньше он жил только в мастере профиля и занимал
            // широкую таблицу; здесь — карточки классов, явные обязательные поля и
            // «Дополнительно» для priority/spill.
            function mpSlotPlanDefault(totalCtx) {
                var c = Math.max(256, parseInt(totalCtx, 10) || 16384);
                if (c % 256 !== 0) c = Math.max(256, Math.floor(c / 256) * 256);
                return {
                    version: 1,
                    total_ctx: c,
                    reserve: 0,
                    policy: 'best_fit_no_spill',
                    classes: [{ name: 'chat', count: 1, ctx: c, priority: 0, allow_spill: false }]
                };
            }

            function mpSlotPlanStats(plan) {
                if (!plan || typeof plan !== 'object') return { ok: false, error: 'план не задан' };
                var total = parseInt(plan.total_ctx, 10) || 0;
                var reserve = parseInt(plan.reserve, 10) || 0;
                var classes = Array.isArray(plan.classes) ? plan.classes : [];
                if (total <= 0 || total % 256 !== 0) {
                    return { ok: false, error: 'Общий пул контекста должен быть положительным и кратным 256' };
                }
                if (reserve < 0 || reserve % 256 !== 0) {
                    return { ok: false, error: 'Резерв пула должен быть >= 0 и кратным 256' };
                }
                if (!classes.length) return { ok: false, error: 'Нужен хотя бы один класс слота' };
                var sum = 0, slots = 0, maxCtx = 0;
                var names = {};
                for (var i = 0; i < classes.length; i++) {
                    var c = classes[i] || {};
                    var name = String(c.name || '').trim();
                    var count = parseInt(c.count, 10) || 0;
                    var ctx = parseInt(c.ctx, 10) || 0;
                    if (!name) return { ok: false, error: 'У класса пустое имя' };
                    if (names[name]) return { ok: false, error: 'Класс повторяется: ' + name };
                    names[name] = true;
                    if (count <= 0) return { ok: false, error: 'Класс ' + name + ': число слотов должно быть > 0' };
                    if (ctx <= 0 || ctx % 256 !== 0) {
                        return { ok: false, error: 'Класс ' + name + ': окно должно быть положительным и кратным 256' };
                    }
                    sum += count * ctx;
                    slots += count;
                    if (ctx > maxCtx) maxCtx = ctx;
                }
                if (slots > 256) return { ok: false, error: 'Число слотов больше предела движка (256)' };
                if (sum + reserve > total) {
                    return { ok: false, error: 'Сумма окон классов + резерв больше общего пула' };
                }
                return { ok: true, total: total, reserve: reserve, slots: slots, maxCtx: maxCtx, sum: sum };
            }

            function mpSlotPlanSimulate(plan, promptTokens, maxTokens, classHint) {
                var st = mpSlotPlanStats(plan);
                if (!st.ok) return { ok: false, error: '⚠ ' + st.error };
                var prompt = Math.max(0, parseInt(promptTokens, 10) || 0);
                var maxOut = Math.max(0, parseInt(maxTokens, 10) || 0);
                var need = prompt + maxOut + 1;
                var classes = Array.isArray(plan.classes) ? plan.classes : [];
                if (classHint) {
                    var chosen = null;
                    for (var i = 0; i < classes.length; i++) {
                        if (String(classes[i].name || '') === String(classHint)) { chosen = classes[i]; break; }
                    }
                    if (!chosen) {
                        return { ok: false, error: tx('settings.profiles.slot_plan_sim_unknown',
                            'Класс «{class}» не описан в плане', { class: classHint }) };
                    }
                    var chosenCtx = parseInt(chosen.ctx, 10) || 0;
                    if (chosenCtx < need) {
                        return { ok: false, error: tx('settings.profiles.slot_plan_sim_no_fit',
                            'Ни один слот не вмещает {need} токенов (выбранный класс: {ctx})',
                            { need: need, ctx: chosenCtx }) };
                    }
                    return { ok: true, need: need, className: chosen.name, ctx: chosenCtx, spill: !!chosen.allow_spill };
                }
                var minCap = 0;
                var names = [];
                var allowSpill = false;
                for (var j = 0; j < classes.length; j++) {
                    var c = classes[j] || {};
                    var ctx = parseInt(c.ctx, 10) || 0;
                    if (ctx < need) continue;
                    if (!minCap || ctx < minCap) {
                        minCap = ctx;
                        names = [String(c.name || '')];
                        allowSpill = !!c.allow_spill;
                    } else if (ctx === minCap) {
                        names.push(String(c.name || ''));
                        allowSpill = allowSpill || !!c.allow_spill;
                    }
                }
                if (!minCap) {
                    return { ok: false, error: tx('settings.profiles.slot_plan_sim_no_fit_auto',
                        'Ни один слот не вмещает {need} токенов (максимум в плане: {max})',
                        { need: need, max: st.maxCtx }) };
                }
                return { ok: true, need: need, className: names.join(' / '), ctx: minCap, spill: allowSpill };
            }

            // R1114: рекомендация по окнам. Это только совет: runtime need не
            // меняется, профиль и форма без нажатия не изменяются.
            function mpSlotPlanAlignR1114(v) {
                var n = Math.max(0, Math.ceil(Number(v) || 0));
                return n <= 0 ? 0 : Math.ceil(n / 256) * 256;
            }

            function mpSlotPlanPercentileR1114(q, key) {
                if (!q || typeof q !== 'object') return 0;
                var k = key === 'max' ? 'max' : (key === 'p50' || key === 'p99' ? key : 'p95');
                return Math.max(0, parseInt(q[k], 10) || 0);
            }

            function mpSlotPlanRecommendR1114(plan, demand, opts) {
                opts = opts || {};
                var total = parseInt(opts.total, 10);
                if (!(total > 0)) total = plan ? (parseInt(plan.total_ctx, 10) || 0) : 0;
                if (!(total > 0)) return { ok: false, error: 'Не задан общий пул контекста' };
                var reserve = parseInt(opts.reserve, 10);
                if (!isFinite(reserve) || reserve < 0) reserve = plan ? (parseInt(plan.reserve, 10) || 0) : 0;
                var percentile = String(opts.percentile || 'p95');
                if (['p50', 'p95', 'p99', 'max'].indexOf(percentile) < 0) percentile = 'p95';
                var headroomPct = Number(opts.headroomPercent);
                if (!isFinite(headroomPct) || headroomPct < 0) headroomPct = 2;
                var targetChannels = Math.max(1, parseInt(opts.targetChannels, 10) || 1);
                var samples = demand && Number(demand.samples) > 0 ? Number(demand.samples) : 0;
                var prompt = 0;
                var output = 0;
                var need = 0;
                var source = 'manual';
                if (samples > 0) {
                    source = 'worker';
                    prompt = mpSlotPlanPercentileR1114(demand.promptTokens, percentile);
                    output = mpSlotPlanPercentileR1114(demand.outputBudget, percentile);
                    need = mpSlotPlanPercentileR1114(demand.need, percentile);
                } else {
                    prompt = Math.max(0, parseInt(opts.manualPrompt, 10) || 0);
                    output = Math.max(0, parseInt(opts.manualOutput, 10) || 0);
                    need = prompt + output + 1;
                    if (need <= 1) {
                        return { ok: false, noData: true, error: tx('gguf.mp_slot_rec_no_data',
                            'Нет измерений воркера — укажите prompt и ответ в «Проверить запрос» или дождитесь запросов к модели') };
                    }
                }
                need = Math.max(1, need);
                var minHeadroom = 256;
                var headroom = Math.max(minHeadroom, Math.ceil(need * headroomPct / 100));
                var classCtx = mpSlotPlanAlignR1114(need + headroom);
                var available = Math.max(0, total - reserve);
                var fit = classCtx > 0 ? Math.floor(available / classCtx) : 0;
                var fits = fit >= targetChannels;
                var applyCount = Math.min(targetChannels, fit);
                var classes = (plan && Array.isArray(plan.classes)) ? plan.classes : [];
                var currentSlots = 0;
                var covered = 0;
                classes.forEach(function (c) {
                    var cnt = parseInt(c && c.count, 10) || 0;
                    var ctx = parseInt(c && c.ctx, 10) || 0;
                    currentSlots += cnt;
                    if (ctx >= classCtx) covered += cnt;
                });
                var warnings = [];
                if (source === 'manual') {
                    warnings.push(tx('gguf.mp_slot_rec_manual_source',
                        'Нет измерений воркера: расчёт по ручным prompt/output.'));
                }
                if (!fits) {
                    warnings.push(tx('gguf.mp_slot_rec_no_fit',
                        'В пул помещается только {fit} классов по {ctx}; для цели {channels} нужно {needed} токенов, доступно {available}.',
                        { fit: fit, ctx: classCtx, channels: targetChannels, needed: targetChannels * classCtx, available: available }));
                }
                if (currentSlots > 0 && covered === 0) {
                    warnings.push(tx('gguf.mp_slot_rec_current_unfit',
                        'Текущие классы ({slots} слотов) не вмещают выбранную цель {need} токенов.',
                        { slots: currentSlots, need: need }));
                }
                return {
                    ok: true, source: source, samples: samples,
                    percentile: percentile, need: need, prompt: prompt, output: output,
                    headroom: headroom, headroomPercent: headroomPct, classCtx: classCtx,
                    total: total, reserve: reserve, available: available,
                    targetChannels: targetChannels, fit: fit, fits: fits, applyCount: applyCount,
                    currentSlots: currentSlots, currentCovered: covered,
                    warnings: warnings,
                    stats: demand || null
                };
            }

            function mpSlotPlanRecTableR1114(demand) {
                if (!demand || !(Number(demand.samples) > 0)) return '';
                var esc = Utils.escapeHtml;
                function q(qv) {
                    qv = qv || {};
                    return [qv.p50, qv.p95, qv.p99, qv.max].map(function (v) { return String(parseInt(v, 10) || 0); });
                }
                function row(label, qv) {
                    return '<tr><td>' + esc(label) + '</td>' + q(qv).map(function (v) { return '<td>' + esc(v) + '</td>'; }).join('') + '</tr>';
                }
                var period = '';
                if (demand.firstAt && demand.lastAt) {
                    var fmt = function (v) { return String(v || '').slice(0, 19).replace('T', ' '); };
                    period = ' · ' + esc(fmt(demand.firstAt)) + ' — ' + esc(fmt(demand.lastAt));
                }
                var head = '<div class="gguf-mp-slot-rec-meta">' +
                    esc(tx('gguf.mp_slot_rec_samples', 'Наблюдений: {samples}', { samples: demand.samples })) +
                    period + '</div>';
                return head + '<table class="gguf-mp-table gguf-mp-slot-rec-table"><thead><tr><th></th>' +
                    '<th>p50</th><th>p95</th><th>p99</th><th>max</th></tr></thead><tbody>' +
                    row('prompt', demand.promptTokens) +
                    row('output', demand.outputBudget) +
                    row('need', demand.need) +
                    '</tbody></table>';
            }

            function mpSlotPlanRecUpdateR1114(block, root) {
                if (!block || typeof block.querySelector !== 'function') return;
                var recHost = block.querySelector('[data-mp-slotplan-recommend]');
                if (!recHost) return;
                var rawDemand = block.getAttribute('data-mp-slotplan-demand') || '';
                var demand = null;
                if (rawDemand) {
                    try { demand = JSON.parse(rawDemand); } catch (e) { demand = null; }
                }
                var samples = demand && Number(demand.samples) > 0 ? Number(demand.samples) : 0;
                var plan = mpSlotPlanRead(root);
                var totalInput = block.querySelector('[data-mp-slotplan-total]');
                var reserveInput = block.querySelector('[data-mp-slotplan-reserve]');
                var total = parseInt((totalInput || {}).value, 10) || parseInt(block.getAttribute('data-default-total'), 10) || 0;
                var reserve = parseInt((reserveInput || {}).value, 10) || 0;
                var channelsInput = recHost.querySelector('[data-mp-slotplan-rec-channels]');
                var currentSlots = 0;
                (plan && Array.isArray(plan.classes) ? plan.classes : []).forEach(function (c) {
                    currentSlots += parseInt(c && c.count, 10) || 0;
                });
                if (channelsInput && !channelsInput.getAttribute('data-user-set')) {
                    if (currentSlots > 0) channelsInput.value = String(currentSlots);
                    else if (!channelsInput.value) channelsInput.value = '1';
                }
                var headroomInput = recHost.querySelector('[data-mp-slotplan-rec-headroom]');
                var percentileInput = recHost.querySelector('[data-mp-slotplan-rec-percentile]');
                var manualPromptEl = recHost.querySelector('[data-mp-slotplan-rec-manual-prompt]');
                var manualOutputEl = recHost.querySelector('[data-mp-slotplan-rec-manual-output]');
                var manualPrompt = manualPromptEl ? manualPromptEl.value : ((block.querySelector('[data-mp-slotplan-sim-prompt]') || {}).value || '0');
                var manualOutput = manualOutputEl ? manualOutputEl.value : ((block.querySelector('[data-mp-slotplan-sim-max]') || {}).value || '2048');
                var manualBox = recHost.querySelector('[data-mp-slotplan-rec-manual]');
                if (manualBox) manualBox.hidden = samples > 0;
                var rec = mpSlotPlanRecommendR1114(plan, demand, {
                    total: total, reserve: reserve,
                    percentile: percentileInput ? percentileInput.value : 'p95',
                    targetChannels: channelsInput ? channelsInput.value : '1',
                    headroomPercent: headroomInput ? headroomInput.value : '2',
                    manualPrompt: manualPrompt, manualOutput: manualOutput
                });
                var statsEl = recHost.querySelector('[data-mp-slotplan-rec-stats]');
                var resultEl = recHost.querySelector('[data-mp-slotplan-rec-result]');
                var applyEl = recHost.querySelector('[data-mp-slotplan-rec-apply]');
                if (statsEl) statsEl.innerHTML = mpSlotPlanRecTableR1114(demand);
                if (!resultEl) return;
                if (!rec.ok) {
                    resultEl.innerHTML = '<span style="color:var(--warning,#d29922);">' + Utils.escapeHtml(rec.error || '—') + '</span>';
                    if (applyEl) applyEl.hidden = true;
                    return;
                }
                var text = tx('gguf.mp_slot_rec_result',
                    'Цель {pct}: нужно {need}, запас {headroom} → класс {ctx}; в пул {total} резерв {reserve} помещается {fit} классов; цель {channels}.',
                    { pct: rec.percentile, need: rec.need, headroom: rec.headroom, ctx: rec.classCtx,
                      total: rec.total, reserve: rec.reserve, fit: rec.fit, channels: rec.targetChannels });
                text += ' ' + tx('gguf.mp_slot_rec_current',
                    'Текущих слотов, вмещающих цель: {covered} из {slots}.',
                    { covered: rec.currentCovered, slots: rec.currentSlots });
                var html = '<div>' + Utils.escapeHtml(text) + '</div>';
                if (rec.warnings && rec.warnings.length) {
                    html += '<div class="gguf-mp-slot-rec-warnings" style="color:var(--warning,#d29922);">' +
                        rec.warnings.map(function (w) { return Utils.escapeHtml('⚠ ' + w); }).join('<br>') + '</div>';
                }
                resultEl.innerHTML = html;
                if (applyEl) {
                    if (rec.applyCount > 0) {
                        applyEl.hidden = false;
                        applyEl.textContent = tx('gguf.mp_slot_rec_apply', 'Подставить {count}×{ctx}', {
                            count: rec.applyCount, ctx: rec.classCtx
                        });
                        applyEl.setAttribute('data-rec-count', String(rec.applyCount));
                        applyEl.setAttribute('data-rec-ctx', String(rec.classCtx));
                    } else {
                        applyEl.hidden = true;
                    }
                }
            }

            function mpSlotPlanFmtCtx(v) {
                var n = parseInt(v, 10) || 0;
                if (n >= 1024 && n % 1024 === 0) return (n / 1024) + 'K';
                return String(n);
            }

            function mpSlotPlanKVPreview(plan, shape) {
                if (!plan || !shape) return null;
                var globalPT = parseInt(shape.globalPerTokenBytes, 10) || 0;
                var swaPT = parseInt(shape.swaPerTokenBytes, 10) || 0;
                if (!globalPT && !swaPT) return null;
                var window = parseInt(shape.window, 10) || 0;
                var base = 0;
                var classes = Array.isArray(plan.classes) ? plan.classes : [];
                for (var i = 0; i < classes.length; i++) {
                    var c = classes[i] || {};
                    var count = parseInt(c.count, 10) || 0;
                    var ctx = parseInt(c.ctx, 10) || 0;
                    if (count <= 0 || ctx <= 0) continue;
                    var swaCtx = window > 0 ? Math.min(ctx, window) : ctx;
                    base += count * (globalPT * ctx + swaPT * swaCtx);
                }
                if (!base) return null;
                // q8_0 = 34/32 байта на элемент против f16 = 2 байта; отношение 17/32.
                return { f16: base, q8_0: Math.round(base * 17 / 32), exact: shape.exact === true };
            }

            function mpSlotPlanBlockHtml(defaultTotal, kvShape, demand) {
                var esc = Utils.escapeHtml;
                var fallbackTotal = parseInt(defaultTotal, 10) || 16384;
                var kvGlobal = kvShape ? (parseInt(kvShape.globalPerTokenBytes, 10) || 0) : 0;
                var kvSWA = kvShape ? (parseInt(kvShape.swaPerTokenBytes, 10) || 0) : 0;
                var kvWindow = kvShape ? (parseInt(kvShape.window, 10) || 0) : 0;
                var kvExact = kvShape && kvShape.exact ? '1' : '0';
                var demandAttr = '';
                if (demand) {
                    try { demandAttr = ' data-mp-slotplan-demand="' + esc(JSON.stringify(demand)) + '"'; }
                    catch (e) { demandAttr = ''; }
                }
                return '<div class="gguf-mp-block gguf-mp-slotplan" data-mp-block="slotplan" data-default-total="' + fallbackTotal + '"' +
                    ' data-kv-global="' + kvGlobal + '" data-kv-swa="' + kvSWA + '" data-kv-window="' + kvWindow + '" data-kv-exact="' + kvExact + '"' +
                    demandAttr + '>' +
                    '<div class="gguf-mp-title">' +
                        esc(_('gguf.mp_slotplan_title', 'Ручной план слотов (разные окна)')) +
                        '<span class="gguf-mp-sub">' + esc(_('gguf.mp_slotplan_optional', 'необязательно')) + '</span>' +
                    '</div>' +
                    '<div class="gguf-mp-hint">' +
                        esc(_('gguf.mp_slotplan_help', 'Один общий пул контекста, разбитый на классы логических слотов. Малый запрос попадает в минимально подходящий класс и не занимает большой слот без разрешения spill. Запросу нужно prompt + запрошенный ответ (num_predict/max_tokens) + 1 токен: если класс меньше этого целого, он для запроса не используется. Включайте, только если нужны разные окна; иначе оставьте выключенным. План сам задаёт n_ctx, parallel и contextPerSeq.')) +
                    '</div>' +
                    '<label class="gguf-mp-slot-toggle">' +
                        '<input type="checkbox" data-mp-slotplan-enabled> ' +
                        esc(_('gguf.mp_slotplan_enable', 'Включить ручной план слотов')) +
                    '</label>' +
                    '<div class="gguf-mp-slotplan-body" data-mp-slotplan-body hidden>' +
                        '<div class="gguf-mp-slotplan-fields">' +
                            '<label>' + esc(_('settings.profiles.slot_plan_total', 'Общий пул контекста (токенов)')) + ' *' +
                                '<input type="number" class="form-control form-control-sm" data-mp-slotplan-total min="256" step="256">' +
                            '</label>' +
                            '<label>' + esc(_('settings.profiles.slot_plan_reserve', 'Резерв пула (токенов)')) +
                                '<input type="number" class="form-control form-control-sm" data-mp-slotplan-reserve min="0" step="256">' +
                            '</label>' +
                        '</div>' +
                        '<div class="gguf-mp-slotplan-hint">' +
                            esc(_('gguf.mp_slotplan_required', 'Обязательны имя класса, число слотов и окно (кратно 256). Приоритет, «Занять больший» и резерв можно не заполнять: по умолчанию 0, выключено и 0.')) +
                        '</div>' +
                        '<div class="gguf-mp-slot-classes" data-mp-slotplan-classes></div>' +
                        '<button type="button" class="btn btn-secondary btn-sm" data-mp-slotplan-add>' +
                            esc(_('settings.profiles.slot_plan_add', '+ класс')) +
                        '</button>' +
                        '<div class="gguf-mp-slotplan-summary" data-mp-slotplan-summary></div>' +
                        '<details class="gguf-mp-slot-sim" data-mp-slotplan-sim>' +
                            '<summary>' + esc(_('settings.profiles.slot_plan_sim_title', 'Проверить запрос')) + '</summary>' +
                            '<div class="gguf-mp-slot-sim-row">' +
                                '<label>' + esc(_('settings.profiles.slot_plan_sim_prompt', 'Prompt, токенов')) +
                                    '<input type="number" class="form-control form-control-sm" data-mp-slotplan-sim-prompt min="0" step="1" value="0"></label>' +
                                '<label>' + esc(_('settings.profiles.slot_plan_sim_max', 'Ответ, токенов')) +
                                    '<input type="number" class="form-control form-control-sm" data-mp-slotplan-sim-max min="0" step="1" value="2048"></label>' +
                                '<label>' + esc(_('settings.profiles.slot_plan_sim_class_label', 'Класс')) +
                                    '<select class="form-control form-control-sm" data-mp-slotplan-sim-class><option value="">' +
                                    esc(_('settings.profiles.slot_plan_sim_class_auto', 'Авто (минимальный подходящий)')) +
                                    '</option></select></label>' +
                                '<button type="button" class="btn btn-secondary btn-sm" data-mp-slotplan-sim-run>' +
                                    esc(_('settings.profiles.slot_plan_sim_run', 'Проверить')) +
                                '</button>' +
                            '</div>' +
                            '<div class="gguf-mp-slot-sim-result" data-mp-slotplan-sim-result aria-live="polite"></div>' +
                        '</details>' +
                    '</div>' +
                    '<div class="gguf-mp-slot-recommend" data-mp-slotplan-recommend>' +
                        '<div class="gguf-mp-title">' +
                            esc(tx('gguf.mp_slot_rec_title', 'Рекомендация по окнам')) +
                            '<span class="gguf-mp-sub">' + esc(tx('gguf.mp_slot_rec_sub',
                                'Отдельный совет: поля плана и профиль не изменяются без нажатия «Подставить».')) + '</span>' +
                        '</div>' +
                        '<div class="gguf-mp-slot-rec-controls">' +
                            '<label>' + esc(tx('gguf.mp_slot_rec_percentile', 'Цель')) +
                                '<select class="form-control form-control-sm" data-mp-slotplan-rec-percentile>' +
                                    '<option value="p50">p50</option><option value="p95" selected>p95</option>' +
                                    '<option value="p99">p99</option><option value="max">max</option>' +
                                '</select></label>' +
                            '<label>' + esc(tx('gguf.mp_slot_rec_channels', 'Каналов')) +
                                '<input type="number" class="form-control form-control-sm" data-mp-slotplan-rec-channels min="1" max="256" step="1" value="1"></label>' +
                            '<label>' + esc(tx('gguf.mp_slot_rec_headroom', 'Запас, %')) +
                                '<input type="number" class="form-control form-control-sm" data-mp-slotplan-rec-headroom min="0" step="0.5" value="2"></label>' +
                        '</div>' +
                        '<div class="gguf-mp-slot-rec-manual" data-mp-slotplan-rec-manual>' +
                            '<label>' + esc(tx('settings.profiles.slot_plan_sim_prompt', 'Prompt, токенов')) +
                                '<input type="number" class="form-control form-control-sm" data-mp-slotplan-rec-manual-prompt min="0" step="1" value="0"></label>' +
                            '<label>' + esc(tx('settings.profiles.slot_plan_sim_max', 'Ответ, токенов')) +
                                '<input type="number" class="form-control form-control-sm" data-mp-slotplan-rec-manual-output min="0" step="1" value="2048"></label>' +
                        '</div>' +
                        '<div class="gguf-mp-slot-rec-stats" data-mp-slotplan-rec-stats></div>' +
                        '<div class="gguf-mp-slot-rec-result" data-mp-slotplan-rec-result aria-live="polite"></div>' +
                        '<button type="button" class="btn btn-secondary btn-sm" data-mp-slotplan-rec-apply hidden></button>' +
                    '</div>' +
                '</div>';
            }

            function mpSlotPlanClassHtml(c) {
                var esc = Utils.escapeHtml;
                c = c || {};
                return '<div class="gguf-mp-slot-class" data-mp-slot-class>' +
                    '<div class="gguf-mp-slot-class-head">' +
                        '<label>' + esc(_('settings.profiles.slot_plan_col_class', 'Класс слота')) + ' *' +
                            '<input type="text" class="form-control form-control-sm" data-slot-field="name" value="' + esc(String(c.name || '')) + '" placeholder="agent">' +
                        '</label>' +
                        '<button type="button" class="btn btn-danger btn-sm" data-mp-slotplan-remove title="Удалить класс">×</button>' +
                    '</div>' +
                    '<div class="gguf-mp-slot-class-grid">' +
                        '<label>' + esc(_('settings.profiles.slot_plan_col_slots', 'Слотов')) + ' *' +
                            '<input type="number" class="form-control form-control-sm" data-slot-field="count" min="1" step="1" value="' + (parseInt(c.count, 10) || 1) + '"></label>' +
                        '<label>' + esc(_('settings.profiles.slot_plan_col_ctx', 'Окно, токенов')) + ' *' +
                            '<input type="number" class="form-control form-control-sm" data-slot-field="ctx" min="256" step="256" value="' + (parseInt(c.ctx, 10) || 16384) + '"></label>' +
                    '</div>' +
                    '<details class="gguf-mp-slot-class-advanced">' +
                        '<summary>' + esc(_('gguf.mp_slotplan_advanced', 'Дополнительно (необязательно)')) + '</summary>' +
                        '<div class="gguf-mp-slot-class-grid">' +
                            '<label>' + esc(_('settings.profiles.slot_plan_col_priority', 'Приоритет очереди')) +
                                '<input type="number" class="form-control form-control-sm" data-slot-field="priority" step="1" value="' + (parseInt(c.priority, 10) || 0) + '"></label>' +
                            '<label class="gguf-mp-slot-spill"><input type="checkbox" data-slot-field="allow_spill"' + (c.allow_spill ? ' checked' : '') + '> ' +
                                esc(_('settings.profiles.slot_plan_col_spill', 'Занять больший')) + '</label>' +
                        '</div>' +
                        '<div class="gguf-mp-hint">' +
                            esc(_('gguf.mp_slotplan_advanced_hint', 'Приоритет нужен, только если несколько классов готовы обслужить один запрос; 0 — обычный. «Занять больший» разрешает spill, по умолчанию выключено.')) +
                        '</div>' +
                    '</details>' +
                '</div>';
            }

            function mpSlotPlanRead(root) {
                if (!root || typeof root.querySelector !== 'function') return null;
                var block = root.querySelector('[data-mp-block="slotplan"]');
                if (!block) return null;
                var toggle = block.querySelector('[data-mp-slotplan-enabled]');
                if (!toggle || !toggle.checked) return null;
                var total = parseInt((block.querySelector('[data-mp-slotplan-total]') || {}).value, 10) || 0;
                var reserve = parseInt((block.querySelector('[data-mp-slotplan-reserve]') || {}).value, 10) || 0;
                var cards = block.querySelectorAll('[data-mp-slot-class]');
                var classes = [];
                Array.prototype.forEach.call(cards, function (card) {
                    var get = function (field) { return card.querySelector('[data-slot-field="' + field + '"]'); };
                    var spill = get('allow_spill');
                    classes.push({
                        name: String((get('name') || {}).value || '').trim(),
                        count: parseInt((get('count') || {}).value, 10) || 0,
                        ctx: parseInt((get('ctx') || {}).value, 10) || 0,
                        priority: parseInt((get('priority') || {}).value, 10) || 0,
                        allow_spill: !!(spill && spill.checked)
                    });
                });
                return { version: 1, total_ctx: total, reserve: reserve, policy: 'best_fit_no_spill', classes: classes };
            }

            function mpSlotPlanRenderClasses(root, classes) {
                var host = root && root.querySelector ? root.querySelector('[data-mp-slotplan-classes]') : null;
                if (!host) return;
                host.innerHTML = (classes || []).map(mpSlotPlanClassHtml).join('');
            }

            function mpSlotPlanUpdate(root) {
                if (!root || typeof root.querySelector !== 'function') return;
                var block = root.querySelector('[data-mp-block="slotplan"]');
                if (!block) return;
                var toggle = block.querySelector('[data-mp-slotplan-enabled]');
                var body = block.querySelector('[data-mp-slotplan-body]');
                var enabled = !!(toggle && toggle.checked);
                if (body) body.hidden = !enabled;
                var summary = block.querySelector('[data-mp-slotplan-summary]');
                if (!summary) return;
                var simClass = block.querySelector('[data-mp-slotplan-sim-class]');
                var plan = mpSlotPlanRead(root);
                var names = [];
                if (plan && Array.isArray(plan.classes)) {
                    plan.classes.forEach(function (c) {
                        var n = String(c.name || '').trim();
                        if (n) names.push(n);
                    });
                }
                if (simClass) {
                    var current = simClass.value || '';
                    var sig = names.join('|');
                    if (simClass.getAttribute('data-options-sig') !== sig) {
                        simClass.setAttribute('data-options-sig', sig);
                        simClass.innerHTML = '<option value="">' +
                            Utils.escapeHtml(_('settings.profiles.slot_plan_sim_class_auto', 'Авто (минимальный подходящий)')) +
                            '</option>' + names.map(function (name) {
                                return '<option value="' + Utils.escapeHtml(name) + '"' +
                                    (name === current ? ' selected' : '') + '>' + Utils.escapeHtml(name) + '</option>';
                            }).join('');
                        if (current) simClass.value = current;
                    }
                }
                var simResult = block.querySelector('[data-mp-slotplan-sim-result]');
                if (simResult) simResult.textContent = '';
                mpSlotPlanRecUpdateR1114(block, root);
                if (!enabled) { summary.textContent = ''; return; }
                var st = mpSlotPlanStats(plan);
                if (!st.ok) {
                    summary.innerHTML = '<span style="color:var(--danger,#d9534f);">⚠ ' +
                        Utils.escapeHtml(st.error) + '</span>';
                    return;
                }
                var text = tx('settings.profiles.slot_plan_summary',
                    'Слотов: {slots} · сумма окон: {sum} · общий пул: {total} · резерв: {reserve}', {
                        slots: st.slots,
                        sum: mpSlotPlanFmtCtx(st.sum),
                        total: mpSlotPlanFmtCtx(st.total),
                        reserve: mpSlotPlanFmtCtx(st.reserve)
                    });
                var kvShape = {
                    globalPerTokenBytes: parseInt(block.getAttribute('data-kv-global'), 10) || 0,
                    swaPerTokenBytes: parseInt(block.getAttribute('data-kv-swa'), 10) || 0,
                    window: parseInt(block.getAttribute('data-kv-window'), 10) || 0,
                    exact: block.getAttribute('data-kv-exact') === '1'
                };
                var kv = mpSlotPlanKVPreview(plan, kvShape);
                if (kv) {
                    text += ' · ' + tx('settings.profiles.slot_plan_kv',
                        'KV: f16 {f16} · q8_0 {q8}', { f16: formatBytes(kv.f16), q8: formatBytes(kv.q8_0) }) +
                        (kv.exact ? '' : ' (' + tx('settings.profiles.slot_plan_kv_upper', 'верхняя оценка') + ')');
                }
                var usedPct = st.total > 0 ? Math.min(100, Math.round((st.sum / st.total) * 100)) : 0;
                var reservePct = st.total > 0 ? Math.min(100 - usedPct, Math.round((st.reserve / st.total) * 100)) : 0;
                summary.innerHTML = '<div>' + Utils.escapeHtml(text) + '</div>' +
                    '<div class="gguf-mp-slot-bar" title="' + Utils.escapeHtml(text) + '">' +
                        '<span style="width:' + usedPct + '%;background:var(--accent,#4a9eff);"></span>' +
                        '<span style="width:' + reservePct + '%;background:var(--warning,#d29922);"></span>' +
                    '</div>';
            }

            function mpSlotPlanPaint(editorEl, profile, demand) {
                var block = editorEl && editorEl.querySelector
                    ? editorEl.querySelector('[data-mp-block="slotplan"]') : null;
                if (!block) return;
                profile = profile || {};
                if (demand !== undefined) {
                    if (demand) {
                        try { block.setAttribute('data-mp-slotplan-demand', JSON.stringify(demand)); }
                        catch (e) { /* некорректный снимок спроса не ломает форму */ }
                    } else {
                        block.removeAttribute('data-mp-slotplan-demand');
                    }
                }
                var plan = profile.slotPlan && typeof profile.slotPlan === 'object' ? profile.slotPlan : null;
                var toggle = block.querySelector('[data-mp-slotplan-enabled]');
                var totalInput = block.querySelector('[data-mp-slotplan-total]');
                var reserveInput = block.querySelector('[data-mp-slotplan-reserve]');
                if (toggle) toggle.checked = !!plan;
                var fallbackTotal = parseInt(block.getAttribute('data-default-total'), 10) || 16384;
                var total = plan ? (parseInt(plan.total_ctx, 10) || 16384) : (parseInt(profile.contextLength, 10) || fallbackTotal);
                if (totalInput) totalInput.value = String(total);
                if (reserveInput) reserveInput.value = String(plan ? (parseInt(plan.reserve, 10) || 0) : 0);
                mpSlotPlanRenderClasses(editorEl, plan && Array.isArray(plan.classes) ? plan.classes : []);
                mpSlotPlanUpdate(editorEl);
            }

            function mpSlotPlanBind(editorEl) {
                if (!editorEl || editorEl._ggufMpSlotBoundR1107) return;
                var block = editorEl.querySelector ? editorEl.querySelector('[data-mp-block="slotplan"]') : null;
                if (!block) return;
                editorEl._ggufMpSlotBoundR1107 = true;
                var update = function () { mpSlotPlanUpdate(editorEl); };
                block.addEventListener('change', function (ev) {
                    var t = ev && ev.target;
                    if (t && t.matches && t.matches('[data-mp-slotplan-enabled]')) {
                        if (t.checked && !block.querySelector('[data-mp-slot-class]')) {
                            var total = parseInt((block.querySelector('[data-mp-slotplan-total]') || {}).value, 10) ||
                                parseInt((editorEl._ggufMpProfileR1107 || {}).contextLength, 10) || 16384;
                            var def = mpSlotPlanDefault(total);
                            var totalInput = block.querySelector('[data-mp-slotplan-total]');
                            if (totalInput && !totalInput.value) totalInput.value = String(def.total_ctx);
                            mpSlotPlanRenderClasses(editorEl, def.classes);
                        }
                        update();
                        return;
                    }
                    if (t && t.closest && (t.closest('[data-mp-slotplan-body]') || t.closest('[data-mp-slotplan-recommend]'))) update();
                });
                block.addEventListener('input', function (ev) {
                    var t = ev && ev.target;
                    if (t && t.matches && t.matches('[data-mp-slotplan-rec-channels]')) {
                        t.setAttribute('data-user-set', '1');
                    }
                    if (t && t.closest && (t.closest('[data-mp-slotplan-body]') || t.closest('[data-mp-slotplan-recommend]'))) update();
                });
                block.addEventListener('click', function (ev) {
                    var t = ev && ev.target;
                    if (!t || !t.closest) return;
                    if (t.closest('[data-mp-slotplan-rec-apply]')) {
                        var totalInputR = block.querySelector('[data-mp-slotplan-total]');
                        var reserveInputR = block.querySelector('[data-mp-slotplan-reserve]');
                        var totalR = parseInt((totalInputR || {}).value, 10) ||
                            parseInt(block.getAttribute('data-default-total'), 10) || 0;
                        var reserveR = parseInt((reserveInputR || {}).value, 10) || 0;
                        var rawDemandR = block.getAttribute('data-mp-slotplan-demand') || '';
                        var demandR = null;
                        if (rawDemandR) { try { demandR = JSON.parse(rawDemandR); } catch (e) { demandR = null; } }
                        var channelsR = block.querySelector('[data-mp-slotplan-rec-channels]');
                        var percentileR = block.querySelector('[data-mp-slotplan-rec-percentile]');
                        var headroomR = block.querySelector('[data-mp-slotplan-rec-headroom]');
                        var promptR = (block.querySelector('[data-mp-slotplan-rec-manual-prompt]') || {}).value || '0';
                        var outputR = (block.querySelector('[data-mp-slotplan-rec-manual-output]') || {}).value || '2048';
                        var planR = mpSlotPlanRead(editorEl) || { version: 1, total_ctx: totalR, reserve: reserveR, classes: [] };
                        var recR = mpSlotPlanRecommendR1114(planR, demandR, {
                            total: totalR, reserve: reserveR,
                            percentile: percentileR ? percentileR.value : 'p95',
                            targetChannels: channelsR ? channelsR.value : '1',
                            headroomPercent: headroomR ? headroomR.value : '2',
                            manualPrompt: promptR, manualOutput: outputR
                        });
                        if (!recR.ok || recR.applyCount <= 0) return;
                        var toggleR = block.querySelector('[data-mp-slotplan-enabled]');
                        var bodyR = block.querySelector('[data-mp-slotplan-body]');
                        if (toggleR) toggleR.checked = true;
                        if (bodyR) bodyR.hidden = false;
                        if (totalInputR) totalInputR.value = String(recR.total);
                        if (reserveInputR) reserveInputR.value = String(recR.reserve);
                        mpSlotPlanRenderClasses(editorEl, [{
                            name: 'recommended', count: recR.applyCount, ctx: recR.classCtx,
                            priority: 0, allow_spill: false
                        }]);
                        update();
                        return;
                    }
                    if (t.closest('[data-mp-slotplan-add]')) {
                        var plan = mpSlotPlanRead(editorEl);
                        if (!plan) return;
                        var total = plan.total_ctx || 16384;
                        var reserve = plan.reserve || 0;
                        var used = 0;
                        (plan.classes || []).forEach(function (c) {
                            used += (parseInt(c.count, 10) || 0) * (parseInt(c.ctx, 10) || 0);
                        });
                        var remaining = Math.max(0, total - used - reserve);
                        var base = (plan.classes && plan.classes[0] && parseInt(plan.classes[0].ctx, 10)) || Math.floor(total / 2);
                        var ctx = Math.max(256, Math.floor(Math.min(base, remaining || base) / 256) * 256);
                        var taken = {};
                        (plan.classes || []).forEach(function (c) { taken[String(c.name || '').trim()] = true; });
                        var n = (plan.classes || []).length + 1;
                        while (taken['class' + n]) n++;
                        plan.classes.push({ name: 'class' + n, count: 1, ctx: ctx, priority: 0, allow_spill: false });
                        mpSlotPlanRenderClasses(editorEl, plan.classes);
                        update();
                        return;
                    }
                    var remove = t.closest('[data-mp-slotplan-remove]');
                    if (remove) {
                        var plan2 = mpSlotPlanRead(editorEl);
                        if (!plan2) return;
                        var card = remove.closest('[data-mp-slot-class]');
                        var cards = Array.prototype.slice.call(block.querySelectorAll('[data-mp-slot-class]'));
                        var idx = cards.indexOf(card);
                        if (idx >= 0) {
                            plan2.classes.splice(idx, 1);
                            mpSlotPlanRenderClasses(editorEl, plan2.classes);
                            update();
                        }
                        return;
                    }
                    if (t.closest('[data-mp-slotplan-sim-run]')) {
                        var plan3 = mpSlotPlanRead(editorEl);
                        var result = block.querySelector('[data-mp-slotplan-sim-result]');
                        if (!result) return;
                        if (!plan3) {
                            result.textContent = tx('settings.profiles.slot_plan_sim_empty',
                                'Включите ручной план слотов и заполните классы');
                            return;
                        }
                        var prompt = (block.querySelector('[data-mp-slotplan-sim-prompt]') || {}).value || '0';
                        var maxOut = (block.querySelector('[data-mp-slotplan-sim-max]') || {}).value || '0';
                        var hint = (block.querySelector('[data-mp-slotplan-sim-class]') || {}).value || '';
                        var res = mpSlotPlanSimulate(plan3, prompt, maxOut, hint);
                        if (!res.ok) { result.textContent = res.error; return; }
                        result.textContent = [
                            tx('settings.profiles.slot_plan_sim_need', 'Нужно токенов: {need}', { need: res.need }),
                            tx('settings.profiles.slot_plan_sim_class', 'Класс: {class} (окно {ctx})', {
                                class: res.className, ctx: res.ctx
                            }),
                            res.spill
                                ? tx('settings.profiles.slot_plan_sim_spill', 'Если класс занят: может занять больший слот')
                                : tx('settings.profiles.slot_plan_sim_wait', 'Если класс занят: запрос будет ждать')
                        ].join(' · ');
                        return;
                    }
                });
            }

            function mpSlotPlanValidationError(root) {
                if (!root || typeof root.querySelector !== 'function') return '';
                var toggle = root.querySelector('[data-mp-slotplan-enabled]');
                if (!toggle || !toggle.checked) return '';
                var st = mpSlotPlanStats(mpSlotPlanRead(root));
                return st.ok ? '' : st.error;
            }

        return {
            mpSlotPlanDefault: mpSlotPlanDefault,
            mpSlotPlanStats: mpSlotPlanStats,
            mpSlotPlanSimulate: mpSlotPlanSimulate,
            mpSlotPlanRecommendR1114: mpSlotPlanRecommendR1114,
            mpSlotPlanFmtCtx: mpSlotPlanFmtCtx,
            mpSlotPlanBlockHtml: mpSlotPlanBlockHtml,
            mpSlotPlanClassHtml: mpSlotPlanClassHtml,
            mpSlotPlanRead: mpSlotPlanRead,
            mpSlotPlanRenderClasses: mpSlotPlanRenderClasses,
            mpSlotPlanUpdate: mpSlotPlanUpdate,
            mpSlotPlanPaint: mpSlotPlanPaint,
            mpSlotPlanBind: mpSlotPlanBind,
            mpSlotPlanValidationError: mpSlotPlanValidationError,
            mpSlotPlanKVPreview: mpSlotPlanKVPreview
        };
    }
    window.GgufSlotPlanEditor = { create: create };
})();
