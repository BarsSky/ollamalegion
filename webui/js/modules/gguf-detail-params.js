// gguf-detail-params.js — R658 (2026-11-20): редактор параметров модели и
// связанные чистые функции вынесены из gguf-detail-settings.js (цель §5 — < 1500).
//
// ЗАЧЕМ ВЫНЕСЕНО. Это отдельная тема внутри таба Settings: спецификация параметров
// (MODEL_PARAM_SPECS), значения по умолчанию/наследование (R126/R134/R229),
// «чем ограничено окно» (R319), ввод и гидратация редакторов, применение к модели.
// Слой ВАЛИДИРУЕТ и приводит значения, а не только рисует.
//
// ПОЧЕМУ ФАБРИКА. Слой берёт M/state, Utils, PARAM_SOURCE_LABELS, MODEL_PARAM_SPECS,
// paramFact, collapseSections (список посчитан scripts/webui_extract_deps.js).
// showToast резолвится лениво — он глобальный (M.showToast/window.showToast).
//
// ПОВЕДЕНИЕ НЕ МЕНЯЛОСЬ: тела перенесены как есть, отступ сохранён.
(function () {
    'use strict';

    window.GgufDetailParams = function (ctx) {
        var M = ctx.M;
        var state = ctx.state;
        var _ = ctx._;
        // R1036: fallback-preserving перевод для строк окна; тестовые
        // I18N-заглушки с сигнатурой (key, fallback) не ломаются.
        function tx(key, fallback, vars) {
            var out = '';
            if (typeof window !== 'undefined' && window.I18N && typeof window.I18N.t === 'function') {
                out = window.I18N.t(key, vars);
                if (typeof out === 'string' && out && out !== key) return out;
            }
            var text = String(fallback === undefined || fallback === null ? key : fallback);
            if (vars && typeof vars === 'object') {
                text = text.replace(/\{(\w+)\}/g, function (m, name) {
                    return vars[name] !== undefined ? String(vars[name]) : m;
                });
            }
            return text;
        }
        var Utils = ctx.Utils;
        var PARAM_SOURCE_LABELS = ctx.PARAM_SOURCE_LABELS;
        var MODEL_PARAM_SPECS = ctx.MODEL_PARAM_SPECS;
        var ADVANCED_VIEW_SPECS = ctx.ADVANCED_VIEW_SPECS || [];
        var paramFact = ctx.paramFact;
        var diffParam = ctx.diffParam || function () { return false; };
        var collapseSections = ctx.collapseSections;
        var showToast = function () {
            var t = ctx.showToast
                || (M && M.showToast)
                || (typeof window !== 'undefined' && window.showToast)
                || (typeof globalThis !== 'undefined' && globalThis.showToast);
            if (typeof t === 'function') return t.apply(null, arguments);
        };

    function paramOrigin(spec, m, rt) {
        var prov = (m && m.parameters) || (rt && rt.parameters) || {};
        var keys = [spec.loadKey, spec.field].concat(spec.factKeys || []);
        for (var i = 0; i < keys.length; i++) {
            var entry = prov[keys[i]];
            if (entry && typeof entry === 'object') {
                return { value: entry.value, source: entry.source || '' };
            }
        }
        return null;
    }

    // loadedParamsFor — предварительные значения формы для ЗАГРУЖЕННОЙ модели (R126/R134).
    //
    // Приоритет: происхождение (кто поставил значение) → факт воркера. Профиль
    // подгружается отдельно (hydrateModelParamEditors) и, если он есть, заменяет
    // предзаполнение: форма редактирует ПРОФИЛЬ, а не текущий инстанс.
    function loadedParamsFor(m, rt) {
        m = m || {};
        rt = rt || {};
        var out = {};
        MODEL_PARAM_SPECS.forEach(function (spec) {
            var origin = paramOrigin(spec, m, rt);
            var value = (origin && origin.value !== undefined && origin.value !== null)
                ? origin.value
                : paramFact(spec, m, rt);
            if (value !== undefined && value !== null && value !== '') out[spec.field] = value;
        });
        // Совместимость с прежним именем поля (R126 отдавал gpuLayers): форма
        // теперь читает numGpuLayers, но старые вызовы не должны терять значение.
        if (out.gpuLayers !== undefined && out.numGpuLayers === undefined) {
            out.numGpuLayers = out.gpuLayers;
        }
        return out;
    }

    // formatParamValue — человекочитаемое значение для таблицы «действующие».
    function formatParamValue(spec, value) {
        if (value === null || value === undefined || value === '') return null;
        if (spec.type === 'bool') {
            // Flash Attention у воркера ТРЁХЗНАЧНЫЙ: -1 = авто, 0 = выкл, 1 = вкл.
            // Печатать -1 как «выключено» нельзя: оператор видит выключенным то,
            // что работает в автоматическом режиме (находка R136).
            if (spec.field === 'flashAttn' && typeof value === 'number') {
                if (value < 0) return _('gguf.mp_auto', 'авто');
                return value === 0 ? _('gguf.mp_off', 'выключено') : _('gguf.mp_on', 'включено');
            }
            var on = value === true || value === 'true' || value === 1 || value === '1';
            return on ? _('gguf.mp_on', 'включено') : _('gguf.mp_off', 'выключено');
        }
        if (spec.type === 'list') {
            return Array.isArray(value) ? value.join(', ') : String(value);
        }
        return String(value);
    }

    // paramInput — элемент управления для таблицы «можно задать».
    //
    // Пустое значение = «наследуется»: в профиль пустое поле не попадёт
    // (collectModelParams), поэтому форма не может молча отключить наследование.
    //
    // R134 (доп., 2026-10-16): БУЛЕВЫ ПАРАМЕТРЫ — ТРЁХЗНАЧНЫЕ. Раньше это была
    // галочка, а collectModelParams записывал `!!checked` ВСЕГДА — то есть
    // «Применить», не тронув ни одной галочки, клал в профиль flashAttn=false,
    // useMmap=false и enableReasoning=false. Следствие ровно то, на что жаловался
    // оператор: у модели с включёнными размышлениями после открытия карточки и
    // применения профиль начинал говорить «выключено», и строка модели расходилась
    // с карточкой. Теперь у bool три состояния: наследуется / включено / выключено.
    // ===== R229 (2026-10-22): «наследуется» показывает РЕАЛЬНОЕ значение =====
    //
    // ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: поле «наследуется» не говорило, ЧТО именно
    // унаследуется, и приходилось угадывать («в профиле пусто — наверное,
    // выключено»). Ответ у балансера уже есть: GET /api/v1/cppworker/load-defaults
    // отдаёт effective (что применится) и source (default_profile / env воркера).
    // Теперь метка наследования несёт фактическое значение.
    //
    // Правило преобразования — ОДНА функция на все три места показа (bool-селект,
    // enum-селект, placeholder числового поля): иначе «включено/1/on» разъедутся,
    // как это уже было с трёхзначными флажками в R134.
    function inheritedValueOf(spec, effective) {
        if (!spec || !effective) return null;
        var key = spec.defaultKey;
        if (!key || !Object.prototype.hasOwnProperty.call(effective, key)) return null;
        var raw = effective[key];
        if (raw === null || raw === undefined || raw === '') return null;
        if (spec.type === 'bool') {
            if (raw === true || raw === 1 || raw === '1' || raw === 'true') return true;
            if (raw === false || raw === -1 || raw === '0' || raw === 'false') return false;
            return null;
        }
        if (spec.type === 'int') {
            var n = Number(raw);
            return isFinite(n) ? n : null;
        }
        return String(raw);
    }

    // inheritedLabel — текст метки наследования. Если фактическое значение
    // неизвестно (воркер недоступен), остаётся честное «наследуется»: пустая
    // скобка вводила бы в заблуждение сильнее.
    function inheritedLabel(spec, effective) {
        var v = inheritedValueOf(spec, effective);
        if (v === null) return _('gguf.mp_inherit', 'наследуется');
        var shown = spec.type === 'bool'
            ? (v ? _('gguf.mp_on', 'включено') : _('gguf.mp_off', 'выключено'))
            : String(v);
        return _('gguf.mp_inherit', 'наследуется') + ' (' + shown + ')';
    }

    // applyInheritedLabels — обновить метки в уже отрисованной форме (значения по
    // умолчанию приходят отдельным запросом, после первой отрисовки).
    function applyInheritedLabels(editorEl, effective) {
        if (!editorEl || !effective || typeof editorEl.querySelector !== 'function') return;
        MODEL_PARAM_SPECS.forEach(function (spec) {
            var input = editorEl.querySelector('.gguf-mp-field[data-field="' + spec.field + '"]');
            if (!input) return;
            var text = inheritedLabel(spec, effective);
            if (input.options || input.tagName === 'SELECT') {
                var opt = (typeof input.querySelector === 'function')
                    ? input.querySelector('option[value=""]') : null;
                if (opt) opt.textContent = text;
            } else if ('placeholder' in input) {
                input.placeholder = text;
            }
        });
    }

    function paramInput(spec, idBase, value, effective) {
        var id = idBase + '_' + spec.field;
        var common = 'id="' + id + '" class="form-control form-control-sm gguf-mp-field" data-field="' + spec.field + '"';
        if (spec.type === 'bool') {
            var cur = (value === undefined || value === null || value === '') ? ''
                : ((value === true || value === 'true') ? 'true' : 'false');
            var boolOpts = [
                { v: '', t: inheritedLabel(spec, effective) },
                { v: 'true', t: _('gguf.mp_on', 'включено') },
                { v: 'false', t: _('gguf.mp_off', 'выключено') }
            ].map(function (o) {
                return '<option value="' + o.v + '"' + (o.v === cur ? ' selected' : '') + '>' +
                    Utils.escapeHtml(o.t) + '</option>';
            }).join('');
            return '<select ' + common + ' data-type="bool">' + boolOpts + '</select>';
        }
        if (spec.type === 'enum') {
            var cur = (value === undefined || value === null) ? '' : String(value);
            var opts = ['<option value=""' + (cur === '' ? ' selected' : '') + '>' +
                Utils.escapeHtml(inheritedLabel(spec, effective)) + '</option>'];
            (spec.options || []).forEach(function (o) {
                opts.push('<option value="' + Utils.escapeHtml(o) + '"' + (cur === o ? ' selected' : '') + '>' +
                    Utils.escapeHtml(o) + '</option>');
            });
            return '<select ' + common + '>' + opts.join('') + '</select>';
        }
        var v = (value === undefined || value === null) ? '' : String(value);
        if (spec.type === 'list') {
            return '<input type="text" ' + common + ' value="' + Utils.escapeHtml(v) +
                '" placeholder="' + Utils.escapeHtml(_('gguf.mp_list_placeholder', 'через запятую')) + '">';
        }
        return '<input type="number" ' + common + ' value="' + Utils.escapeHtml(v) +
            '" min="' + spec.min + '" max="' + spec.max + '" step="' + (spec.step || 1) +
            '" placeholder="' + Utils.escapeHtml(inheritedLabel(spec, effective)) + '">';
    }

    // R1092: recommended request-time sampling, separate from launch parameters.
    // Values are stored in profile.recommendedSampling; this block saves via PUT
    // only and never calls the reload/apply path.
    var SAMPLING_REC_FIELDS_R1092 = [
        { field: 'temperature', label: 'temperature', step: '0.01' },
        { field: 'topP', label: 'top_p', step: '0.01' },
        { field: 'topK', label: 'top_k', step: '1' }
    ];

    function samplingInputHtmlR1092(safeName, spec) {
        return '<input type="number" step="' + spec.step + '" class="form-control form-control-sm gguf-mp-sampling-field" ' +
            'data-sampling-field="' + spec.field + '" id="' + Utils.escapeHtml(safeName + '_rec_' + spec.field) + '" ' +
            'placeholder="' + Utils.escapeHtml(_('gguf.mp_not_in_profile', '— не задано —')) + '">';
    }

    function samplingRecommendationBlockHtmlR1092(safeName) {
        var rows = SAMPLING_REC_FIELDS_R1092.map(function (spec) {
            return '<tr><td><code>' + Utils.escapeHtml(spec.label) + '</code></td>' +
                '<td class="gguf-mp-input">' + samplingInputHtmlR1092(safeName, spec) + '</td></tr>';
        }).join('');
        return '<div class="gguf-mp-block" data-mp-block="sampling-recs" data-sampling-recs="1">' +
            '<div class="gguf-mp-title">' +
                Utils.escapeHtml(tx('gguf.mp_sampling_recs', 'Рекомендации сэмплинга')) +
                '<span class="gguf-mp-sub">' +
                    Utils.escapeHtml(tx('gguf.mp_sampling_recs_hint',
                        'Применяются к запросам, где клиент не задал параметр явно. Модель не перезагружается; пусто = рекомендации нет, 0 = явный ноль.')) +
                '</span>' +
            '</div>' +
            '<table class="gguf-mp-table gguf-mp-sampling-table"><thead><tr>' +
                '<th>' + Utils.escapeHtml(_('gguf.mp_col_param', 'Параметр')) + '</th>' +
                '<th>' + Utils.escapeHtml(_('gguf.mp_col_set', 'Задать')) + '</th>' +
            '</tr></thead><tbody>' + rows + '</tbody></table>' +
            '<button class="btn btn-secondary btn-sm gguf-mp-sampling-save" data-admin-only data-model-sampling-save="' +
                Utils.escapeHtml(safeName) + '">' +
                '<i class="fas fa-save"></i> ' + Utils.escapeHtml(tx('gguf.mp_sampling_save', 'Сохранить рекомендации (без перезагрузки)')) +
            '</button>' +
            '<small class="form-text">' +
                Utils.escapeHtml(tx('gguf.mp_sampling_no_reload', 'Сохранение рекомендаций не перезагружает модель и не прерывает активные запросы.')) +
            '</small>' +
            '</div>';
    }

    function collectSamplingRecommendationsR1092(modelName) {
        var root = document.querySelector('.gguf-mp-editor[data-model="' +
            String(modelName).replace(/"/g, '\\"') + '"]');
        if (!root) return null;
        var inputs = root.querySelectorAll('.gguf-mp-sampling-field');
        var rec = null;
        for (var i = 0; i < inputs.length; i++) {
            var el = inputs[i];
            var field = el.getAttribute('data-sampling-field');
            if (!field) continue;
            var raw = String(el.value || '').trim();
            if (raw === '') continue;
            var num = Number(raw);
            if (!isFinite(num)) {
                return { error: tx('gguf.mp_sampling_invalid', 'Некорректное значение рекомендации:') + ' ' + field };
            }
            if (!rec) rec = {};
            rec[field] = num;
        }
        return { value: rec };
    }

    function refreshSamplingRecommendationLinesR1092() {
        try {
            if (typeof document === 'undefined' || typeof document.querySelectorAll !== 'function' ||
                !M || typeof M.samplingRecommendationsLineR1092 !== 'function') return;
            var lines = document.querySelectorAll('[data-sampling-recs-for]');
            for (var i = 0; i < lines.length; i++) {
                var node = lines[i];
                var name = node.getAttribute('data-sampling-recs-for');
                if (!name) continue;
                var path = node.getAttribute('data-sampling-recs-path') || null;
                var html = M.samplingRecommendationsLineR1092(name, path);
                if (html && typeof node.outerHTML === 'string') node.outerHTML = html;
            }
        } catch (e) { /* card refresh is best-effort */ }
    }

    async function saveSamplingRecommendationsR1092(modelName) {
        var collected = collectSamplingRecommendationsR1092(modelName);
        if (collected === null) {
            showToast(_('gguf.mp_no_editor', 'Форма параметров модели не найдена'), 'error');
            return false;
        }
        if (collected.error) {
            showToast(collected.error, 'error');
            return false;
        }
        if (!(window.Api && window.Api.cppworkerModelProfiles &&
              typeof window.Api.cppworkerModelProfiles.upsert === 'function')) {
            showToast(tx('gguf.mp_api_missing', 'Модуль профилей моделей не загружен — сохранить параметры нельзя'), 'error');
            return false;
        }
        try {
            var res = await window.Api.cppworkerModelProfiles.upsert(modelName, {
                recommendedSampling: collected.value
            });
            if (res && res.profile) {
                if (state) state.modelProfiles = Object.assign({}, state.modelProfiles || {});
                var key = modelName;
                if (window.GgufModelKey && typeof window.GgufModelKey.key === 'function') {
                    key = window.GgufModelKey.key(modelName) || modelName;
                }
                if (state) {
                    state.modelProfiles[key] = res.profile;
                    if (key !== modelName) delete state.modelProfiles[modelName];
                }
                if (M.state) {
                    M.state.modelProfiles = state ? state.modelProfiles : M.state.modelProfiles;
                }
            }
        } catch (e) {
            showToast(tx('gguf.mp_save_failed', 'Не удалось сохранить профиль') + ': ' +
                (e && e.message ? e.message : e), 'error');
            return false;
        }
        // Update card recommendation lines in place so the operator sees the
        // saved values without a reload/refresh. If the renderer helper is not
        // loaded (unit-test harness), this is a harmless no-op.
        refreshSamplingRecommendationLinesR1092();
        showToast(tx('gguf.mp_sampling_saved',
            'Рекомендации сэмплинга сохранены; перезагрузка модели не требуется.'), 'success');
        return true;
    }

    function fillSamplingRecommendationsR1092(editorEl, profile) {
        if (!editorEl || typeof editorEl.querySelector !== 'function') return;
        var rec = (profile && profile.recommendedSampling) || null;
        var inputs = editorEl.querySelectorAll('.gguf-mp-sampling-field');
        for (var i = 0; i < inputs.length; i++) {
            var el = inputs[i];
            var field = el.getAttribute('data-sampling-field');
            if (!field) continue;
            var v = rec ? rec[field] : null;
            el.value = (v === undefined || v === null) ? '' : String(v);
        }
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

    function mpSlotPlanFmtCtx(v) {
        var n = parseInt(v, 10) || 0;
        if (n >= 1024 && n % 1024 === 0) return (n / 1024) + 'K';
        return String(n);
    }

    function mpSlotPlanBlockHtml(defaultTotal) {
        var esc = Utils.escapeHtml;
        var fallbackTotal = parseInt(defaultTotal, 10) || 16384;
        return '<div class="gguf-mp-block gguf-mp-slotplan" data-mp-block="slotplan" data-default-total="' + fallbackTotal + '">' +
            '<div class="gguf-mp-title">' +
                esc(_('gguf.mp_slotplan_title', 'Ручной план слотов (разные окна)')) +
                '<span class="gguf-mp-sub">' + esc(_('gguf.mp_slotplan_optional', 'необязательно')) + '</span>' +
            '</div>' +
            '<div class="gguf-mp-hint">' +
                esc(_('gguf.mp_slotplan_help', 'Один общий пул контекста, разбитый на классы логических слотов. Малый запрос попадает в минимально подходящий класс и не занимает большой слот без разрешения spill. Включайте, только если нужны разные окна; иначе оставьте выключенным. План сам задаёт n_ctx, parallel и contextPerSeq.')) +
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
        var usedPct = st.total > 0 ? Math.min(100, Math.round((st.sum / st.total) * 100)) : 0;
        var reservePct = st.total > 0 ? Math.min(100 - usedPct, Math.round((st.reserve / st.total) * 100)) : 0;
        summary.innerHTML = '<div>' + Utils.escapeHtml(text) + '</div>' +
            '<div class="gguf-mp-slot-bar" title="' + Utils.escapeHtml(text) + '">' +
                '<span style="width:' + usedPct + '%;background:var(--accent,#4a9eff);"></span>' +
                '<span style="width:' + reservePct + '%;background:var(--warning,#d29922);"></span>' +
            '</div>';
    }

    function mpSlotPlanPaint(editorEl, profile) {
        var block = editorEl && editorEl.querySelector
            ? editorEl.querySelector('[data-mp-block="slotplan"]') : null;
        if (!block) return;
        profile = profile || {};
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
            if (t && t.closest && t.closest('[data-mp-slotplan-body]')) update();
        });
        block.addEventListener('input', function (ev) {
            var t = ev && ev.target;
            if (t && t.closest && t.closest('[data-mp-slotplan-body]')) update();
        });
        block.addEventListener('click', function (ev) {
            var t = ev && ev.target;
            if (!t || !t.closest) return;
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

    // renderModelParamsEditor — ДВЕ таблицы параметров модели (R134).
    //
    // ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «параметры разбросаны по области — неудобно, и если
    // их будет больше, воспринимать неудобно; лучше два списка-таблицы: активные и
    // отдельно те, что можно задать для загрузки/перезагрузки; и параметры должны
    // быть одинаковы и в едином стиле для моделей на диске и для загруженных».
    //
    //   Таблица 1 «Действующие значения» — ФАКТ: что реально у модели сейчас (от
    //     воркера) и кто это поставил (request / profile / default_profile /
    //     backend). Только чтение: правка идёт в профиль, а не в живой инстанс.
    //   Таблица 2 «Задать для загрузки / перезагрузки» — ПРОФИЛЬ: значения, которые
    //     применятся при следующей загрузке. Пусто = «наследуется».
    //
    // Один и тот же компонент рисуется и для модели на диске, и для загруженной:
    // разный только набор известных фактов (у модели на диске их нет).
    function renderModelParamsEditor(modelName, values, opts) {
        values = values || {};
        opts = opts || {};
        var safeName = String(modelName == null ? '' : modelName);
        var idBase = 'ggufMp_' + safeName.replace(/[^A-Za-z0-9_.-]/g, '_');
        var isLoaded = opts.source === 'loaded';
        var model = opts.model || {};
        var runtime = opts.runtime || {};
        // R229: значения по умолчанию («что унаследует пустое поле») — карта effective
        // из GET /api/v1/cppworker/load-defaults (обёртка defaults.effective).
        var defaultsEffective = (opts.defaults && opts.defaults.effective) ||
            ((state && state.loadDefaults && state.loadDefaults.effective) || null);

        // R926: сверка «запрошено ≠ факт» — только для загруженной модели.
        var diffOpts = null;
        if (isLoaded) {
            var parallelFact = paramFact({ factKeys: ['parallel', 'max_slots', 'maxSlots'] }, model, runtime);
            var perSeqFact = paramFact({ factKeys: ['context_per_seq', 'contextPerSeq'] }, model, runtime);
            diffOpts = { parallel: Number(parallelFact) || 0, contextPerSeq: perSeqFact };
        }
        var diffCount = 0;
        if (isLoaded) {
            MODEL_PARAM_SPECS.filter(function (s) { return !s.advanced; }).forEach(function (spec) {
                var origin = paramOrigin(spec, model, runtime);
                var requested = origin && origin.value !== undefined && origin.value !== null ? origin.value : null;
                if (diffParam(spec, requested, paramFact(spec, model, runtime), diffOpts)) {
                    diffCount++;
                }
            });
        }

        var activeSource = isLoaded;
        var rowsHtml = function (specs, active) {
            return specs.map(function (spec) {
                var impactText = (spec.impact || []).map(function (key) {
                    return _('gguf.meta.impact_' + key, key);
                }).filter(Boolean).join(' · ');
                var impactHtml = impactText
                    ? ' <span class="gguf-mp-impact" title="' + Utils.escapeHtml(_('gguf.meta.profile_effect', {
                        impact: impactText
                    })) + '">' + Utils.escapeHtml(impactText) + '</span>'
                    : '';
                var label = Utils.escapeHtml(_(spec.label, spec.field)) + impactHtml;
                var hint = spec.hint
                    ? '<div class="gguf-mp-hint">' + Utils.escapeHtml(_(spec.hint, '')) + '</div>'
                    : '';
                if (active) {
                    var fact = paramFact(spec, model, runtime);
                    var origin = paramOrigin(spec, model, runtime);
                    var shown = formatParamValue(spec, fact !== null ? fact : (origin ? origin.value : null));
                    var requested = origin && origin.value !== undefined && origin.value !== null ? origin.value : null;
                    var diffBadge = '';
                    if (diffParam(spec, requested, fact, diffOpts)) {
                        var reqShown = formatParamValue(spec, requested);
                        var factShown = formatParamValue(spec, fact);
                        diffBadge = ' <span class="badge badge-warning gguf-mp-diff" title="' +
                            Utils.escapeHtml(_('gguf.mp_diff_title', {
                                requested: reqShown === null ? '—' : String(reqShown),
                                fact: factShown === null ? '—' : String(factShown)
                            })) + '">' +
                            Utils.escapeHtml(_('gguf.mp_diff_badge', '≠')) + '</span>';
                    }
                    // Подписи источников — те же, что в блоке происхождения R119
                    // (PARAM_SOURCE_LABELS): один словарь на страницу, без второй копии.
                    var src = (origin && PARAM_SOURCE_LABELS[origin.source]) || _('gguf.mp_src_unknown', '—');
                    var srcTitle = '';
                    // R939: origin.source=backend раньше ничего не раскрывал.
                    // Показываем конкретный эффективный дефолт (load-defaults),
                    // если он уже загружен; при отсутствии — честный «cppworker».
                    if (origin && origin.source === 'backend' && defaultsEffective) {
                        var defKey = spec.defaultKey || spec.field;
                        var defVal = defaultsEffective[defKey];
                        if (defVal !== undefined && defVal !== null && defVal !== '') {
                            var defShown = formatParamValue(spec, defVal);
                            if (defShown !== null && defShown !== undefined) {
                                src += ' (' + String(defShown) + ')';
                                srcTitle = _('gguf.mp_src_backend_default', { value: String(defShown) });
                            }
                        }
                    }
                    return '<tr>' +
                        '<td>' + label + hint + '</td>' +
                        '<td class="gguf-mp-val">' + (shown === null
                            ? '<span class="gguf-mp-none">' + Utils.escapeHtml(_('gguf.mp_unknown', '—')) + '</span>'
                            : Utils.escapeHtml(shown)) + diffBadge + '</td>' +
                        '<td class="gguf-mp-src"' + (srcTitle ? ' title="' + Utils.escapeHtml(srcTitle) + '"' : '') + '>' +
                            Utils.escapeHtml(src) + '</td>' +
                    '</tr>';
                }
                // ФАКТ РЯДОМ С ФОРМОЙ. Форма редактирует ПРОФИЛЬ, и до R136 оператор
                // видел только его: «в профиле не задано» читалось как «выключено»,
                // хотя у загруженной модели размышления работали. Теперь под контролом
                // видно, что действует СЕЙЧАС (источник — факт воркера).
                var nowHint = '';
                if (activeSource && spec.type !== 'list') {
                    var nowVal = formatParamValue(spec, paramFact(spec, model, runtime));
                    if (nowVal !== null) {
                        nowHint = '<div class="gguf-mp-fact">' +
                            Utils.escapeHtml(_('gguf.mp_now', 'сейчас')) + ': ' + Utils.escapeHtml(nowVal) + '</div>';
                    }
                }
                return '<tr' + (spec.advanced ? ' class="gguf-mp-adv-row"' : '') + '>' +
                    '<td>' + label + hint + '</td>' +
                    '<td class="gguf-mp-profile" data-profile-field="' + spec.field + '">' +
                        '<span class="gguf-mp-none">' + Utils.escapeHtml(_('gguf.mp_not_in_profile', '— не задано —')) + '</span>' +
                    '</td>' +
                    '<td class="gguf-mp-input">' + paramInput(spec, idBase, values[spec.field], defaultsEffective) + nowHint + '</td>' +
                '</tr>';
            }).join('');
        };

        var mainSpecs = MODEL_PARAM_SPECS.filter(function (s) { return !s.advanced; });
        var advSpecs = MODEL_PARAM_SPECS.filter(function (s) { return s.advanced; });
        // P0 #1/#2: advanced-параметры видны, но подписаны «запрошено»: воркер
        // отдаёт их в ModelInfo.advanced как ЗАПРОШЕННЫЕ, а не как факт llama.cpp.
        // Источник берём из provenance (если балансер его посчитал).
        var advancedViewHtml = '';
        if (isLoaded && ADVANCED_VIEW_SPECS.length) {
            advancedViewHtml = '<div class="gguf-mp-block" data-mp-block="advanced" data-advanced-requested="1">' +
                '<div class="gguf-mp-title">' + Utils.escapeHtml(_('gguf.mp_advanced_view', 'Расширенные параметры (запрошено)')) +
                    '<span class="gguf-mp-sub">' + Utils.escapeHtml(_('gguf.mp_advanced_view_hint',
                        'Значение из профиля/запроса и его источник. llama.cpp не отдаёт обратно фактически применённые n_ubatch/load_mode/rope_*: это «запрошено», а не «действует».')) + '</span></div>' +
                '<table class="gguf-mp-table"><thead><tr>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_param', 'Параметр')) + '</th>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_requested', 'Запрошено')) + '</th>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_source', 'Источник')) + '</th>' +
                '</tr></thead><tbody>' + ADVANCED_VIEW_SPECS.map(function (spec) {
                    var fact = paramFact(spec, model, runtime);
                    var origin = paramOrigin(spec, model, runtime);
                    var shown = fact !== null ? fact : (origin ? origin.value : null);
                    var src = (origin && PARAM_SOURCE_LABELS[origin.source]) || _('gguf.mp_src_unknown', '—');
                    return '<tr data-advanced-field="' + Utils.escapeHtml(spec.field) + '">' +
                        '<td><code>' + Utils.escapeHtml(spec.label || spec.field) + '</code></td>' +
                        '<td class="gguf-mp-val">' + (shown === null || shown === undefined
                            ? '<span class="gguf-mp-none">' + Utils.escapeHtml(_('gguf.mp_unknown', '—')) + '</span>'
                            : Utils.escapeHtml(String(shown))) + '</td>' +
                        '<td class="gguf-mp-src">' + Utils.escapeHtml(src) + '</td>' +
                    '</tr>';
                }).join('') + '</tbody></table>' +
            '</div>';
        }
        var activeHint = isLoaded
            ? _('gguf.mp_active_hint_loaded', 'Что реально действует у загруженной модели и кто это поставил.')
            : _('gguf.mp_active_hint_disk', 'Модель не загружена — действующих значений нет. Ниже задайте параметры для следующей загрузки.');
        var diffSummary = (isLoaded && diffCount > 0)
            ? '<div class="gguf-mp-diff-summary">' +
                Utils.escapeHtml(_('gguf.mp_diff_summary', { count: String(diffCount) })) + '</div>'
            : '';

        return '<div class="gguf-mp-editor" data-model="' + Utils.escapeHtml(safeName) + '" data-source="' + (isLoaded ? 'loaded' : 'disk') + '">' +
            '<div class="gguf-mp-block" data-mp-block="active">' +
                '<div class="gguf-mp-title">' + Utils.escapeHtml(_('gguf.mp_table_active', 'Действующие значения')) +
                    '<span class="gguf-mp-sub">' + Utils.escapeHtml(activeHint) + '</span></div>' +
                '<table class="gguf-mp-table"><thead><tr>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_param', 'Параметр')) + '</th>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_value', 'Значение')) + '</th>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_source', 'Источник')) + '</th>' +
                '</tr></thead><tbody>' + rowsHtml(mainSpecs, true) + '</tbody></table>' +
                diffSummary +
            '</div>' +
            advancedViewHtml +
            mpSlotPlanBlockHtml((values && values.contextLength) ||
                (defaultsEffective && defaultsEffective.contextLength) || 16384) +
            '<div class="gguf-mp-block" data-mp-block="form">' +
                '<div class="gguf-mp-title">' + Utils.escapeHtml(_('gguf.mp_table_set', 'Задать для загрузки / перезагрузки')) +
                    '<span class="gguf-mp-sub">' + Utils.escapeHtml(_('gguf.mp_set_hint',
                        'Пустое поле = наследуется (профиль модели → настройки по умолчанию → окружение контейнера). Применение перезагрузит модель.')) + '</span></div>' +
                '<table class="gguf-mp-table"><thead><tr>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_param', 'Параметр')) + '</th>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_profile', 'В профиле')) + '</th>' +
                    '<th>' + Utils.escapeHtml(_('gguf.mp_col_set', 'Задать')) + '</th>' +
                '</tr></thead><tbody>' + rowsHtml(mainSpecs, false) +
                '<tr class="gguf-mp-adv-head"><td colspan="3">' +
                    Utils.escapeHtml(_('gguf.mp_advanced', 'Дополнительно: per-tensor override для MoE-моделей')) + '</td></tr>' +
                rowsHtml(advSpecs, false) + '</tbody></table>' +
            '</div>' +
            samplingRecommendationBlockHtmlR1092(safeName) +
            '<div class="gguf-mp-preview-slot" data-mp-block="preview"></div>' +
            '<div class="gguf-mp-adv-profile-slot" data-mp-block="adv-profile"></div>' +
            '<div class="gguf-mp-actions" data-mp-block="actions">' +
                '<button class="btn btn-primary btn-sm gguf-mp-apply" data-admin-only data-model-params-apply="' + Utils.escapeHtml(safeName) + '">' +
                    '<i class="fas fa-rotate"></i> ' + Utils.escapeHtml(_('gguf.mp_apply', 'Применить и перезагрузить')) +
                '</button>' +
                '<small class="form-text gguf-mp-warn">' + Utils.escapeHtml(_('gguf.mp_apply_hint',
                    'Применение сохранит профиль модели и перезагрузит её: текущая сессия прервётся, загрузка займёт время.')) + '</small>' +
            '</div>' +
        '</div>';
    }

    // hydrateModelParamEditors — подставить в формы значения ПРОФИЛЯ (R134).
    //
    // ЗАЧЕМ ОТДЕЛЬНЫМ ШАГОМ. Карточка рисуется синхронно, а профиль приходит
    // запросом. Из-за этого модель на диске открывалась с пустыми полями
    // («не задано»), хотя значения в профиле были, — и оператор не мог понять, что
    // же применится при загрузке. Профили запрашиваются ОДНИМ списком и раздаются
    // всем формам на странице.
    //
    // R691 (2026-11-23): ГИДРАТАЦИЯ ПЕРЕЖИВАЕТ ПЕРЕСБОРКУ ПАНЕЛИ. Пересборка
    // уничтожает разметку редактора, а `data-hydrated` у нового узла нет; повторный
    // клик по карточке — единственное, что запускало гидратацию, поэтому после
    // пересборки карточка оставалась пустой, а «предел окна» (R319) исчезал вовсе
    // (живой замер r690: 3 пометки → 0, и через 4 с без клика не возвращались).
    // Теперь каждый успешный ответ кладётся в кэш страницы по МОДЕЛИ (ключ —
    // страница+бэкенд+вкладка+модель), и при пересборке значения подставляются из
    // него сразу, а фоновое обновление догружает свежие.
    function hydrateModelParamEditors() {
        if (typeof document === 'undefined' || !document.querySelectorAll) return;
        var editors = document.querySelectorAll('.gguf-mp-editor[data-model]:not([data-hydrated="1"])');
        if (!editors || !editors.length) return;
        var api = (typeof window !== 'undefined') && (window.Api || window.BalancerApi);
        var C = asyncCache();
        // Немедленно подставляем последнее отрисованное (если оно есть): до ответа
        // сети редактор уже показывает значения профиля, а не «не задано».
        if (C) {
            Array.prototype.forEach.call(editors, function (el) {
                var cached = cachedEditorPayload(el);
                if (cached !== undefined) { paintModelEditor(el, cached); }
            });
        }
        if (!api || !api.cppworkerModelProfiles || typeof api.cppworkerModelProfiles.list !== 'function') return;
        // Один запрос на все формы; второй вызов, пока ответ не пришёл, тикет не
        // получит и останется при кэше (R691: дубли запросов не плодим).
        var ticket = C ? C.begin('modelProfiles', {}) : null;
        if (C && !ticket) return;
        Array.prototype.forEach.call(editors, function (el) { el.setAttribute('data-hydrated', '1'); });
        api.cppworkerModelProfiles.list().then(function (res) {
            var profiles = (res && (res.models || res.profiles)) || {};
            // R162 (2026-10-17): кладём профили в state — это ЕДИНСТВЕННЫЙ
            // источник НАМЕРЕНИЯ ОПЕРАТОРА (contextLength и т.п.) для чипов
            // карточки загруженной модели. Без него R155 («окно ПОДНЯТО по
            // запросу клиента») не срабатывал вообще: сравнивать фактическое окно
            // инстанса было не с чем, и стрелка не появлялась никогда.
            if (M.state && typeof M.state === 'object') {
                M.state.modelProfiles = profiles;
                // R319 (2026-10-30): причина ограничения окна. Бэкендер УЖЕ
                // считал её (R267) и клал в этот же ответ, но фронт забирал
                // только models — `effectiveContext` уходил в корзину, а
                // `nctxCeiling` (потолок без привязки к профилю) не запрашивался
                // вовсе. Оператор видел в форме своё число и не видел ни одного
                // места, где сказано, что окно режет env.
                M.state.modelEffectiveWindow = (res && res.effectiveContext) || {};
                M.state.nctxCeiling = (res && res.nctxCeiling) || null;
            }
            // R1092: профили пришли после первой отрисовки карточек — обновить
            // строки рекомендаций на уже нарисованных карточках.
            refreshSamplingRecommendationLinesR1092();
            // R691: ответ устарел (кэш инвалидировали / начался новый запрос) —
            // не пишем его ни в кэш, ни в DOM: свежий ответ уже в пути.
            if (C && ticket && !C.commit(ticket, res)) return;
            // Панель могла пересобраться, пока шёл ответ: старые узлы уже
            // выброшены, поэтому раздаём данные ЖИВЫМ редакторам (и только им).
            // Без этого ответ, начатый до пересборки, попадал в мёртвые узлы —
            // карточки оставались с содержимым из кэша.
            var live = liveEditors();
            var targets = live.length ? live : Array.prototype.slice.call(editors);
            var painted = [];
            targets.forEach(function (el) {
                if (hasFocusInside(el)) { return; } // оператор печатает — не трогаем
                var model = el.getAttribute('data-model') || '';
                var payload = editorPayload(model, profiles, res);
                if (C) { C.write('modelProfile', payload, { model: model }); }
                paintModelEditor(el, payload);
                painted.push(el);
            });
            // R229 (2026-10-22): подписать «наследуется» РЕАЛЬНЫМ значением.
            if (painted.length) { applyInheritedDefaults(painted); }
        }).catch(function () {
            // Профили не получены: формы остаются с тем, что уже известно.
            if (C && ticket) C.abort(ticket);
        });
    }

    // ----- R691: кэш «параметров модели» --------------------------------------

    function asyncCache() {
        return (typeof window !== 'undefined' && window.GgufAsyncCache) || null;
    }

    // ----- R692: поиск профиля модели — ОДНО правило на всю страницу ----------
    //
    // ЖИВОЙ ДЕФЕКТ (замер r691): «В профиле» показывало «— не задано —» у всех
    // моделей на диске, потому что профиль искался ПОЛНЫМ именем файла
    // (`…Q4_K_M.gguf`) в карте, где ключи балансера — без расширения. Правило
    // нормализации живёт в одном месте (js/modules/gguf-renderer-helpers.js →
    // window.GgufModelKey, зеркало balancer.NormalizeModelProfileKey), здесь
    // только его вызов: своих сравнений имени с ключом больше нет.
    //
    // Если модуль почему-то не загружен — это НЕ тихая деградация (класс R674):
    // возвращаем null и ГОВОРИМ об этом в консоль один раз, иначе дефект снова
    // выглядел бы как «профилей нет».
    var warnedNoModelKey = false;
    function modelKeyLib() {
        var K = (typeof window !== 'undefined') ? window.GgufModelKey : null;
        if (K && typeof K.find === 'function') return K;
        if (!warnedNoModelKey && typeof console !== 'undefined' && console.warn) {
            warnedNoModelKey = true;
            console.warn('[gguf] window.GgufModelKey не загружен (js/modules/gguf-renderer-helpers.js): ' +
                'профиль модели не будет найден — колонка «В профиле» останется «не задано»');
        }
        return null;
    }

    /** profileOf — профиль модели по её имени (файл/модель/путь) либо null. */
    function profileOf(profiles, modelName) {
        var K = modelKeyLib();
        if (!K || !profiles || typeof profiles !== 'object') return null;
        return K.profile(profiles, modelName);
    }

    /**
     * editorPayload — всё, что нужно, чтобы нарисовать редактор БЕЗ запроса.
     *
     * Хранится ПО МОДЕЛИ: значения профиля, «предел окна» (effective) и значения
     * по умолчанию (что именно унаследует пустое поле). Так пересборка панели
     * возвращает ровно то, что оператор уже видел, а не пустую форму.
     */
    function editorPayload(model, profiles, res) {
        var effective = (res && res.effectiveContext) || {};
        return {
            model: String(model || ''),
            // R692: профиль ищется ПРАВИЛОМ (GgufModelKey), а не точным ключом:
            // ключи балансера — без `.gguf`, карточка диска зовёт модель именем
            // файла. До R692 здесь стоял `profiles[model]`, и КАЖДАЯ модель на
            // диске показывала «— не задано —» при существующем профиле.
            profile: profileOf(profiles, model),
            effective: modelEffectiveEntry(model, effective),
            ceiling: (res && res.nctxCeiling) || null,
            defaults: (M.state && M.state.loadDefaults) || null
        };
    }

    /** cachedEditorPayload — последнее отрисованное содержимое редактора. */
    function cachedEditorPayload(editorEl) {
        var C = asyncCache();
        if (!C || !editorEl) return undefined;
        var model = editorEl.getAttribute('data-model') || '';
        var data = C.read('modelProfile', { model: model });
        if (data !== undefined) return data;
        return C.read('modelProfile', { model: model }, { allowStale: true });
    }

    /** liveEditors — редакторы, которые СЕЙЧАС в документе (после пересборки — новые). */
    function liveEditors() {
        if (typeof document === 'undefined' || !document.querySelectorAll) return [];
        var list = document.querySelectorAll('.gguf-mp-editor[data-model]');
        return list ? Array.prototype.slice.call(list) : [];
    }

    /** hasFocusInside — оператор печатает внутри узла: фоновую подстановку откладываем. */
    function hasFocusInside(el) {
        if (typeof document === 'undefined' || !document.activeElement || !el) return false;
        return typeof el.contains === 'function' && el.contains(document.activeElement);
    }

    /**
     * paintModelEditor — разложить сохранённое содержимое по форме редактора.
     *
     * Вызывается и после ответа API, и при восстановлении из кэша — один и тот же
     * путь, поэтому второе не может разойтись с первым.
     */
    function paintModelEditor(editorEl, payload) {
        if (!editorEl) return false;
        payload = payload || {};
        fillModelParamEditor(editorEl, payload.profile || null);
        paintWindowLimitNote(editorEl, payload.effective || null, payload.ceiling || null);
        if (payload.defaults && payload.defaults.effective) {
            applyInheritedLabels(editorEl, payload.defaults.effective);
        }
        editorEl.setAttribute('data-hydrated', '1');
        return true;
    }

    /**
     * refreshModelParamEditors — заново запросить профили для всех редакторов.
     *
     * Фоновое обновление после пересборки панели: снимаем отметку «уже
     * гидратировано» и повторяем гидратацию (один запрос на все формы). Ошибка не
     * стирает показанное: редакторы остаются с данными из кэша.
     */
    function refreshModelParamEditors() {
        if (typeof document === 'undefined' || !document.querySelectorAll) return false;
        var editors = document.querySelectorAll('.gguf-mp-editor[data-model]');
        if (!editors || !editors.length) return false;
        Array.prototype.forEach.call(editors, function (el) { el.removeAttribute('data-hydrated'); });
        hydrateModelParamEditors();
        return true;
    }

    // windowLimitNote — R319 (2026-10-30): ОДНО место, которое объясняет, ЧЕМ
    // ограничено окно модели, и делает это ТОЛЬКО из того, что сказал балансер.
    //
    // ЗАЧЕМ. Живая жалоба повторялась: «модель обучена на 131072, VRAM даёт
    // 131072 — почему окно 32768?». В интерфейсе были два первых числа
    // (feasible/GGUF, R83) и ни одного упоминания третьего — потолка авто-роста
    // LB_NCTX_RELOAD_MAX_N_CTX. Бэкендер отдаёт причину в GET model-profiles
    // (`effectiveContext[<модель>].limitReason` + `nctxCeiling`), поэтому текст
    // берём из ответа, а не сочиняем: если причина не пришла — это видно по
    // тексту, а не подменяется догадкой.
    //
    // Параметры:
    //   entry    — effectiveContext[<модель>] или null/undefined;
    //   ceiling  — nctxCeiling из того же ответа или null.
    // Возвращает { tone: 'normal'|'warn', text }.
    function windowLimitNote(entry, ceiling) {
        var envCeil = ceiling && typeof ceiling.envCeiling === 'number' ? ceiling.envCeiling : 0;
        if (entry && typeof entry === 'object' && entry.effectiveContextLength !== undefined) {
            var reason = entry.limitReason ? String(entry.limitReason) : '';
            var byEnv = entry.limitedBy === 'env';
            var title = byEnv
                ? tx('gguf.window_limit.by_env', 'Ограничивает env (LB_NCTX_RELOAD_MAX_N_CTX={ceiling})',
                    { ceiling: envCeil > 0 ? envCeil : '?' })
                : tx('gguf.window_limit.by_profile', 'Ограничивает профиль модели');
            var text = tx('gguf.window_limit.text', 'Предел окна: {limit}. {title}',
                { limit: entry.effectiveContextLength, title: title });
            if (reason) text += '. ' + reason;
            return { tone: byEnv ? 'warn' : 'normal', text: text };
        }
        if (envCeil > 0) {
            return {
                tone: 'normal',
                text: tx('gguf.window_limit.env_text',
                    'Предел окна: {ceiling} (env LB_NCTX_RELOAD_MAX_N_CTX). {reason}', {
                        ceiling: envCeil,
                        reason: (ceiling && ceiling.reason) ||
                            tx('gguf.window_limit.env_reason', 'Профиля у модели нет — действует потолок авто-роста.')
                    })
            };
        }
        return {
            tone: 'normal',
            text: (ceiling && ceiling.reason) ||
                tx('gguf.window_limit.no_limit',
                    'Предел окна не задан: профиля нет и LB_NCTX_RELOAD_MAX_N_CTX пуст — ' +
                    'предел проверит загрузка (VRAM/GGUF).')
        };
    }

    // modelEffectiveEntry — найти запись effectiveContext для модели.
    //
    // Ключ карты — имя модели балансера, а карточка может держать имя файла
    // (`X.gguf`) или путь: ищем ТЕМ ЖЕ правилом, что и профиль (R692 →
    // window.GgufModelKey), иначе причина ограничения молча не находилась бы
    // ровно у имени файла — самого частого написания.
    //
    // R692 (2026-11-23): ЗДЕСЬ БОЛЬШЕ НЕТ ЛОКАЛЬНОЙ КОПИИ ПРАВИЛА. До R692
    // функция снимала `.gguf` своим `noExt` «чтобы работала без helpers»; в
    // результате на странице жили ДВА правила (это и `stripGGUF`), и починка
    // одного не чинила другой. Единственный нормализатор — GgufModelKey;
    // тест/страница грузят его так же, как боевая страница (index.html).
    function modelEffectiveEntry(modelName, effectiveMap) {
        var K = modelKeyLib();
        if (!K) return null;
        return K.profile(effectiveMap, modelName);
    }

    // paintWindowLimit — R319: подписать форму «чем ограничено окно».
    //
    // Данные приходят асинхронно ПОСЛЕ отрисовки формы (hydrateModelParamEditors),
    // поэтому элемент создаётся здесь, а не в шаблоне. Несколько форм на странице
    // — у каждой свой data-model, поэтому ищем строго внутри своей формы.
    //
    // R691 (2026-11-23): тело вынесено в paintWindowLimitNote(editorEl, entry,
    // ceiling) — тот же рисунок нужен и при восстановлении из кэша, где entry/
    // ceiling берутся из последнего ответа, а не из state (state при смене
    // модели/бэкенда уже описывает другое).
    function paintWindowLimit(editorEl) {
        var state = (M.state && typeof M.state === 'object') ? M.state : null;
        if (!state || (!state.modelEffectiveWindow && !state.nctxCeiling)) return false;
        var modelName = (editorEl && editorEl.getAttribute) ? (editorEl.getAttribute('data-model') || '') : '';
        return paintWindowLimitNote(editorEl,
            modelEffectiveEntry(modelName, state.modelEffectiveWindow),
            state.nctxCeiling || null);
    }

    /**
     * paintWindowLimitNote — нарисовать «предел окна» из ГОТОВЫХ entry/ceiling.
     *
     * null/undefined в обоих аргументах означает «данных не было» — тогда блок не
     * создаётся вовсе (пустая плашка «предел окна не задан» на каждой карточке
     * была бы шумом, а не фактом).
     */
    function paintWindowLimitNote(editorEl, entry, ceiling) {
        if (!editorEl || typeof document === 'undefined') return false;
        if (!entry && !ceiling) return false;
        var modelName = (editorEl.getAttribute) ? (editorEl.getAttribute('data-model') || '') : '';
        var note = windowLimitNote(entry || null, ceiling || null);
        var box = editorEl.querySelector('.gguf-mp-limit');
        if (!box) {
            box = document.createElement('div');
            box.className = 'gguf-mp-limit';
            var actions = editorEl.querySelector('.gguf-mp-actions');
            if (actions && actions.parentNode === editorEl) {
                editorEl.insertBefore(box, actions);
            } else {
                editorEl.appendChild(box);
            }
        }
        box.className = 'gguf-mp-limit' + (note.tone === 'warn' ? ' gguf-mp-limit-warn' : '');
        box.setAttribute('data-nctx-limit', modelName);
        box.setAttribute('title', note.text);
        box.textContent = note.text;
        return true;
    }

    // applyInheritedDefaults — R229: значения по умолчанию (что именно унаследует
    // пустое поле) приходят отдельным запросом GET /api/v1/cppworker/load-defaults:
    // effective — фактические значения, source — кто их поставил (default_profile
    // или env воркера). Кэшируем в состоянии страницы: один запрос на все открытые
    // формы. Недоступность не критична — остаётся честное «наследуется» без скобки.
    function applyInheritedDefaults(editors) {
        if (!editors || !editors.length) return;
        var api = (typeof window !== 'undefined') && (window.Api || window.BalancerApi);
        var cached = (M.state && M.state.loadDefaults) || null;
        var paint = function (d) {
            var effective = d && d.effective ? d.effective : null;
            if (!effective) return;
            Array.prototype.forEach.call(editors, function (el) {
                applyInheritedLabels(el, effective);
            });
        };
        if (cached && cached.effective) {
            paint(cached);
            return;
        }
        if (!api || !api.cppworkerLoadDefaults || typeof api.cppworkerLoadDefaults.get !== 'function') return;
        api.cppworkerLoadDefaults.get().then(function (d) {
            if (M.state && typeof M.state === 'object') M.state.loadDefaults = d || null;
            paint(d);
        }).catch(function () {
            // Значения по умолчанию не получены — метки остаются без значений.
        });
    }

    // R940: advanced-параметры профиля видны в карточке отдельной свёрнутой
    // секцией. Схема не дублируется: подписи/подсказки берутся из
    // CppWorkerAdvanced.FIELDS; «Снять» сохраняет профиль без одного поля
    // (остальные поля профиля не трогаются). Применение к загруженной модели
    // остаётся отдельным действием — тем же «Применить и перезагрузить».
    function renderAdvancedProfileSectionR940(editorEl, profile) {
        if (!editorEl || !editorEl.querySelector) return;
        var slot = editorEl.querySelector('.gguf-mp-adv-profile-slot');
        if (!slot) return;
        var adv = profile && profile.advanced;
        if (!adv || typeof adv !== 'object' || Array.isArray(adv)) {
            slot.innerHTML = '';
            return;
        }
        var schema = (typeof window !== 'undefined' && window.CppWorkerAdvanced &&
            Array.isArray(window.CppWorkerAdvanced.FIELDS)) ? window.CppWorkerAdvanced.FIELDS : [];
        var labels = {};
        var helps = {};
        schema.forEach(function (f) {
            if (f && f.key) {
                labels[f.key] = f.label || f.key;
                helps[f.key] = f.help || '';
            }
        });
        var keys = [];
        schema.forEach(function (f) {
            if (f && Object.prototype.hasOwnProperty.call(adv, f.key) && adv[f.key] !== null &&
                adv[f.key] !== undefined && adv[f.key] !== '') keys.push(f.key);
        });
        Object.keys(adv).forEach(function (k) {
            if (schema.every(function (f) { return f.key !== k; }) && adv[k] !== null &&
                adv[k] !== undefined && adv[k] !== '') keys.push(k);
        });
        if (!keys.length) {
            slot.innerHTML = '';
            return;
        }
        var modelName = editorEl.getAttribute ? (editorEl.getAttribute('data-model') || '') : '';
        var rows = keys.map(function (k) {
            var v = adv[k];
            var shown = Array.isArray(v) ? v.join(', ') : (typeof v === 'boolean' ? (v ? 'on' : 'off') : String(v));
            return '<div class="gguf-mp-adv-profile-row" data-adv-profile-row="' + Utils.escapeHtml(k) + '">' +
                '<span class="gguf-mp-adv-profile-name" title="' + Utils.escapeHtml(helps[k] || '') + '">' +
                    Utils.escapeHtml(labels[k] || k) + '</span>' +
                '<span class="gguf-mp-adv-profile-value">' + Utils.escapeHtml(shown) + '</span>' +
                '<button type="button" class="btn btn-xs btn-secondary gguf-mp-adv-clear" data-admin-only ' +
                    'data-adv-profile-clear="' + Utils.escapeHtml(modelName) + '" ' +
                    'data-adv-profile-field="' + Utils.escapeHtml(k) + '">' +
                    Utils.escapeHtml(_('gguf.mp_adv_clear', 'Снять')) + '</button>' +
            '</div>';
        }).join('');
        slot.innerHTML = '<details class="gguf-mp-adv-profile">' +
            '<summary class="gguf-mp-summary">' + Utils.escapeHtml(_('gguf.mp_adv_profile_title', 'Расширенные (из профиля)')) +
                ' · ' + keys.length + '</summary>' +
            '<div class="gguf-mp-adv-profile-list">' + rows + '</div>' +
        '</details>';
    }

    async function clearAdvancedProfileFieldR940(modelName, field) {
        var api = (typeof window !== 'undefined') && (window.Api || window.BalancerApi);
        if (!api || !api.cppworkerModelProfiles || typeof api.cppworkerModelProfiles.upsert !== 'function') {
            showToast(_('gguf.mp_api_missing', 'Модуль профилей моделей не загружен'), 'error');
            return false;
        }
        var cached = (M.state && M.state.modelProfiles) || {};
        var entry = profileOf(cached, modelName) || cached[modelName] || null;
        if ((!entry || !entry.advanced) && typeof api.cppworkerModelProfiles.get === 'function') {
            try {
                var got = await api.cppworkerModelProfiles.get(modelName);
                entry = (got && got.profile) || entry;
            } catch (e) { /* оставляем как было */ }
        }
        if (!entry || !entry.advanced || typeof entry.advanced !== 'object') {
            showToast(_('gguf.mp_adv_clear_missing', 'Параметр не найден в профиле'), 'info');
            return false;
        }
        if (!Object.prototype.hasOwnProperty.call(entry.advanced, field)) {
            showToast(_('gguf.mp_adv_clear_missing', 'Параметр не найден в профиле'), 'info');
            return false;
        }
        var adv = Object.assign({}, entry.advanced);
        delete adv[field];
        try {
            await api.cppworkerModelProfiles.upsert(modelName, { advanced: adv });
        } catch (e) {
            showToast(_('gguf.mp_adv_clear_failed', 'Не удалось снять расширенный параметр') +
                ': ' + (e && e.message ? e.message : e), 'error');
            return false;
        }
        // Обновляем локальный профиль, чтобы «Снять» сразу отразилось в форме;
        // на загруженную модель изменение профиля попадёт после reload.
        var cachedEntry = profileOf(cached, modelName) || cached[modelName] || entry;
        if (Object.keys(adv).length > 0) cachedEntry.advanced = adv;
        else delete cachedEntry.advanced;
        showToast(_('gguf.mp_adv_cleared',
            'Расширенный параметр снят из профиля. Для загруженной модели перезагрузите её.'), 'success');
        if (typeof M.refreshModelParamEditors === 'function') M.refreshModelParamEditors();
        return true;
    }

    // hydrateOnOpen — подтянуть профиль при раскрытии карточки параметров.
    //
    // Значения профиля могли измениться (их правит и эта же форма), поэтому при
    // каждом раскрытии снимаем отметку «уже подставлено» и запрашиваем список
    // заново: список профилей — один недорогой запрос на все открытые формы.
    function hydrateOnOpen(target) {
        var box = (target && target.closest) ? target.closest('.gguf-mp-acc') : null;
        var scope = box || (typeof document !== 'undefined' ? document : null);
        if (scope && scope.querySelectorAll) {
            var editors = scope.querySelectorAll('.gguf-mp-editor[data-model]');
            Array.prototype.forEach.call(editors, function (el) { el.removeAttribute('data-hydrated'); });
        }
        hydrateModelParamEditors();
    }

    // fillModelParamEditor — разложить значения профиля по форме и по колонке
    // «В профиле». Пустое значение профиля остаётся «не задано» (наследуется).
    //
    // R909 follow-up: значения записывает ПРОГРАММА (гидратация профиля), а не
    // оператор. Keyed-редактор сам держит input-узлы; legacy SafeForm.markBase
    // больше не нужен.
    function fillModelParamEditor(editorEl, profile) {
        if (!editorEl) return;
        profile = profile || {};
        editorEl._ggufMpProfileR1107 = profile;
        var C = asyncCache();
        MODEL_PARAM_SPECS.forEach(function (spec) {
            var raw = profile[spec.field];
            var cell = editorEl.querySelector('[data-profile-field="' + spec.field + '"]');
            var input = editorEl.querySelector('.gguf-mp-field[data-field="' + spec.field + '"]');
            var known = !(raw === undefined || raw === null || raw === '');
            if (cell) {
                var cellHtml = known
                    ? Utils.escapeHtml(formatParamValue(spec, raw) || String(raw))
                    : '<span class="gguf-mp-none">' + Utils.escapeHtml(_('gguf.mp_not_in_profile', '— не задано —')) + '</span>';
                // R691: ячейка «В профиле» обновляется только при реальном
                // изменении значения. Иначе фоновое обновление (тот же ответ)
                // пересоздавало бы содержимое ячейки — лишняя подмена DOM ровно
                // там, где оператор читает значение.
                if (C && typeof C.setRendered === 'function') {
                    C.setRendered(cell, function (node) { node.innerHTML = cellHtml; });
                } else {
                    cell.innerHTML = cellHtml;
                }
            }
            if (!input) return;
            if (input.type === 'checkbox') {
                input.checked = known && (raw === true || raw === 'true');
            } else if (known) {
                input.value = Array.isArray(raw) ? raw.join(', ') : String(raw);
            } else {
                input.value = '';
            }
        });
        fillSamplingRecommendationsR1092(editorEl, profile);
        renderAdvancedProfileSectionR940(editorEl, profile);
        mpSlotPlanPaint(editorEl, profile);
        mpSlotPlanBind(editorEl);
    }

    // collectModelParams — собрать значения ИЗ формы редактора (R126).
    //
    // Пустое поле = «не задано» и в профиль НЕ попадает: иначе мы записали бы в
    // профиль модели пустоту и отключили наследование (профиль → настройки по
    // умолчанию → env), то есть «применить» ухудшило бы конфигурацию.
    function collectModelParams(modelName) {
        var root = document.querySelector('.gguf-mp-editor[data-model="' + String(modelName).replace(/"/g, '\\"') + '"]');
        if (!root) return null;
        var out = {};
        var fields = root.querySelectorAll('.gguf-mp-field');
        for (var i = 0; i < fields.length; i++) {
            var el = fields[i];
            var field = el.getAttribute('data-field');
            if (!field) continue;
            // R134 (доп.): bool — ТРЁХЗНАЧНЫЙ выбор ("" / "true" / "false").
            // Пустое значение означает «наследуется» и в профиль НЕ попадает:
            // иначе применение формы молча выключало бы параметр, которого
            // оператор не касался (живой класс жалобы «в карточке выключено,
            // хотя модель работает с включённым»).
            var dtype = el.getAttribute('data-type') || '';
            if (dtype === 'bool') {
                var braw = String(el.value || '').trim();
                if (braw === '') continue;
                out[field] = (braw === 'true');
                continue;
            }
            if (el.type === 'checkbox') {
                // Совместимость: старые чекбоксы (если где-то остались) собираем
                // только отмеченными — «не отмечено» больше не значит «выключить».
                if (el.checked) out[field] = true;
                continue;
            }
            var raw = String(el.value || '').trim();
            if (raw === '') continue; // не задано → не фиксируем
            // Строковые значения (enum) определяем по data-type, а НЕ по tagName:
            // иначе любой select сохранялся бы строкой, в том числе числовой.
            if (dtype === 'enum' || field === 'kvCacheType') {
                out[field] = raw;
            } else {
                var num = Number(raw);
                if (Number.isFinite(num)) out[field] = num;
            }
        }
        // R1107: план слотов — отдельное необязательное поле. При включении
        // legacy-поля выводятся из плана (как в мастере профиля), при
        // выключении — явный null, чтобы снять ранее сохранённый план.
        var slotBlock = root && typeof root.querySelector === 'function'
            ? root.querySelector('[data-mp-block="slotplan"]') : null;
        var slotToggle = slotBlock ? slotBlock.querySelector('[data-mp-slotplan-enabled]') : null;
        if (slotToggle) {
            if (slotToggle.checked) {
                var plan = mpSlotPlanRead(root);
                if (plan) {
                    out.slotPlan = plan;
                    var st = mpSlotPlanStats(plan);
                    if (st.ok) {
                        out.contextLength = st.total;
                        out.parallel = st.slots;
                        out.contextPerSeq = st.maxCtx;
                        out.contextLengthAuto = false;
                        out.contextLengthMax = 0;
                        var prev = root._ggufMpProfileR1107 || {};
                        var adv = Object.assign({}, prev.advanced || {});
                        adv.kv_unified = true;
                        out.advanced = adv;
                    }
                }
            } else {
                out.slotPlan = null;
            }
        }
        return out;
    }

    // R932: сводка «что именно уйдёт в llama.cpp» перед применением.
    // Берём ТЕКУЩИЕ значения формы, а пустые поля резолвим через загруженные
    // load-defaults: иначе оператор снова гадает, какое значение унаследуется.
    function activeQueryCountR932() {
        var aq = (state && state.activeQueries) || {};
        return Object.keys(aq).reduce(function (sum, k) {
            return sum + (Number(aq[k]) || 0);
        }, 0);
    }

    function applyPreviewSourceLabelR932(src) {
        if (src === 'defaultProfile') return _('settings.load_defaults.source_default', 'настройки по умолчанию');
        if (src === 'cppworker-env') return _('settings.load_defaults.source_env', 'env контейнера');
        return _('gguf.mp_src_unknown', '—');
    }

    function applyPreviewDataR932(body) {
        var defaults = (state && state.loadDefaults) || {};
        var effective = defaults.effective || {};
        var sources = defaults.source || {};
        var rows = [];
        var envOverrides = 0;
        MODEL_PARAM_SPECS.forEach(function (spec) {
            var hasBody = Object.prototype.hasOwnProperty.call(body, spec.field) &&
                body[spec.field] !== undefined && body[spec.field] !== null && body[spec.field] !== '';
            var value = null;
            var sourceLabel = '';
            if (hasBody) {
                value = body[spec.field];
                sourceLabel = PARAM_SOURCE_LABELS.profile || _('gguf.mp_src_profile', 'профиль');
                if (spec.defaultKey && sources[spec.defaultKey] === 'cppworker-env') envOverrides++;
            } else if (spec.defaultKey && effective[spec.defaultKey] !== undefined &&
                effective[spec.defaultKey] !== null && effective[spec.defaultKey] !== '') {
                value = effective[spec.defaultKey];
                sourceLabel = applyPreviewSourceLabelR932(sources[spec.defaultKey] || '');
            } else {
                return;
            }
            rows.push({
                label: _(spec.label, spec.field),
                value: formatParamValue(spec, value) || String(value),
                source: sourceLabel
            });
        });
        return { rows: rows, envOverrides: envOverrides };
    }

    function applyPreviewHtmlR932(modelName, body) {
        var data = applyPreviewDataR932(body || {});
        var active = activeQueryCountR932();
        var hints = _('gguf.mp_apply_preview_hint', { active: String(active) });
        if (data.envOverrides > 0) {
            hints += ' ' + _('gguf.mp_apply_preview_env', { count: String(data.envOverrides) });
        }
        var rowsHtml = data.rows.length ? data.rows.map(function (r) {
            return '<tr><td>' + Utils.escapeHtml(r.label) + '</td><td>' +
                Utils.escapeHtml(r.value) + '</td><td>' + Utils.escapeHtml(r.source) + '</td></tr>';
        }).join('') : '<tr><td colspan="3">' +
            Utils.escapeHtml(_('gguf.mp_apply_preview_empty', 'Значений для применения нет')) + '</td></tr>';
        return '<div class="gguf-mp-apply-preview" data-gguf-mp-preview="' + Utils.escapeHtml(modelName) + '">' +
            '<div class="gguf-mp-title">' + Utils.escapeHtml(_('gguf.mp_apply_preview_title', 'Перед применением')) + '</div>' +
            '<table class="gguf-mp-table"><thead><tr>' +
                '<th>' + Utils.escapeHtml(_('gguf.mp_col_param', 'Параметр')) + '</th>' +
                '<th>' + Utils.escapeHtml(_('gguf.mp_col_set', 'Задать')) + '</th>' +
                '<th>' + Utils.escapeHtml(_('gguf.mp_col_source', 'Источник')) + '</th>' +
            '</tr></thead><tbody>' + rowsHtml + '</tbody></table>' +
            '<div class="gguf-mp-hint">' + Utils.escapeHtml(hints) + '</div>' +
            '<div class="form-actions">' +
                '<button class="btn btn-primary btn-sm" data-model-params-confirm="' +
                    Utils.escapeHtml(modelName) + '">' +
                    Utils.escapeHtml(_('gguf.mp_apply_confirm', 'Подтвердить и перезагрузить')) + '</button> ' +
                '<button class="btn btn-secondary btn-sm" data-model-params-preview-cancel="' +
                    Utils.escapeHtml(modelName) + '">' +
                    Utils.escapeHtml(_('gguf.mp_apply_cancel', 'Отмена')) + '</button>' +
            '</div>' +
        '</div>';
    }

    function previewModelParams(modelName) {
        var root = document.querySelector('.gguf-mp-editor[data-model="' +
            String(modelName).replace(/"/g, '\\"') + '"]');
        if (!root) return false;
        var slotErr = mpSlotPlanValidationError(root);
        if (slotErr) {
            showToast(_('gguf.mp_slotplan_invalid', 'План слотов: ') + slotErr, 'error');
            return false;
        }
        var body = collectModelParams(modelName);
        if (body === null) return false;
        var slot = root.querySelector('.gguf-mp-preview-slot');
        if (!slot) return false;
        slot.innerHTML = applyPreviewHtmlR932(modelName, body);
        return true;
    }

    // applyModelParams — сохранить профиль модели и перезагрузить её (R126).
    //
    // Порядок ровно как у существующего пути применения профилей:
    //   PUT  .../model-profiles/{name}       — сохранить значения
    //   POST .../model-profiles/{name}/apply — save+reload (с прогрессом)
    // Второй шаг делегируем window.CppWorkerParams.applyProfileWithProgress, если
    // он доступен: там уже есть модалка прогресса и SSE-обновления. Если модуль
    // не загружен — говорим об этом честно, а не делаем вид, что применили.
    async function applyModelParams(modelName) {
        var backend = M.currentBackend();
        if (!backend) {
            showToast(_('gguf.mp_no_backend', 'Бэкенд не выбран'), 'error');
            return false;
        }
        var body = collectModelParams(modelName);
        if (body === null) {
            showToast(_('gguf.mp_no_editor', 'Форма параметров модели не найдена'), 'error');
            return false;
        }
        // R932: применение началось — убираем сводку, чтобы повторный клик по
        // подтверждению не выглядел как «ещё не применили».
        var editorRoot = document.querySelector('.gguf-mp-editor[data-model="' +
            String(modelName).replace(/"/g, '\\"') + '"]');
        var slotErr = mpSlotPlanValidationError(editorRoot);
        if (slotErr) {
            showToast(_('gguf.mp_slotplan_invalid', 'План слотов: ') + slotErr, 'error');
            return false;
        }
        var previewSlot = editorRoot && editorRoot.querySelector
            ? editorRoot.querySelector('.gguf-mp-preview-slot') : null;
        if (previewSlot) previewSlot.innerHTML = '';
        try {
            // ПРОФИЛИ МОДЕЛЕЙ ЖИВУТ НА БАЛАНСЕРЕ, а не в воркере: живая проверка
            // показала 404 на прокси-путь через бэкенд (cppworker такой ручки не
            // имеет вовсе), а на балансере PUT /api/v1/cppworker/model-profiles/{name}
            // отвечает 200. Поэтому используем документированный модуль
            // Api.cppworkerModelProfiles (webui/js/modules/api.js).
            if (!(window.Api && window.Api.cppworkerModelProfiles &&
                  typeof window.Api.cppworkerModelProfiles.upsert === 'function')) {
                showToast(_('gguf.mp_api_missing',
                    'Модуль профилей моделей не загружен — сохранить параметры нельзя'), 'error');
                return false;
            }
            await window.Api.cppworkerModelProfiles.upsert(modelName, body);
            // R688: профиль сохранён — защита формы снимается штатно (как после
            // «Сохранить» в параметрах бэкенда): значения оператора больше не
            // считаются незавершённой правкой, авто-обновление снова управляет
            // панелью и подставит свежий профиль.
            var G = (typeof window !== 'undefined' && window.GgufFormDraftsR909) || null;
            if (G && typeof G.noteSaved === 'function') {
                G.noteSaved(document.getElementById('ggufDetailContent') ||
                    document.getElementById('ggufDetailPanel') || 'gguf-page');
            }
        } catch (e) {
            showToast(_('gguf.mp_save_failed', 'Не удалось сохранить профиль') + ': ' +
                (e && e.message ? e.message : e), 'error');
            return false;
        }
        if (window.CppWorkerParams && typeof window.CppWorkerParams.applyProfileWithProgress === 'function') {
            // applyProfileWithProgress сам показывает прогресс и результат перезагрузки.
            // R228: применяем ТОЛЬКО к выбранному бэкенду, а не ко всем, где модель загружена.
            await window.CppWorkerParams.applyProfileWithProgress(modelName, backend.id);
            return true;
        }
        showToast(_('gguf.mp_apply_manual',
            'Профиль сохранён. Применение с перезагрузкой недоступно: модуль прогресса не загружен — перезагрузите модель вручную.'),
            'warning');
        return false;
    }

        // ----- R691 (2026-11-23): блок «параметры модели» в кэше страницы -----
        //
        // РЕДАКТОР — ТОЖЕ АСИНХРОННЫЙ БЛОК. Карточка рисуется сразу, а значения
        // профиля и «предел окна» приходят ответом GET model-profiles. До R691
        // пересборка панели уничтожала и то и другое, а повторная гидратация
        // запускалась только кликом по карточке: живой замер r690 — после
        // пересборки 3 пометки «предел окна» → 0, и через 4 с без клика они не
        // возвращались. Регистрируем блок с ключом ПО МОДЕЛИ (контекст кэша —
        // страница+бэкенд+вкладка+модель): чужие значения не подставятся, а после
        // пересборки последнее отрисованное вернётся сразу.
        (function registerModelParamsBlock() {
            var C = asyncCache();
            if (!C || typeof C.register !== 'function') return;
            C.register({
                kind: 'modelProfile',
                pane: '*',
                scope: 'model',
                selector: '.gguf-mp-editor[data-model]',
                modelOf: function (el) { return el.getAttribute('data-model') || ''; },
                render: function (el, data) { paintModelEditor(el, data); },
                revalidate: function () { refreshModelParamEditors(); }
            });
        })();

        return {
            paramOrigin: paramOrigin,
            loadedParamsFor: loadedParamsFor,
            formatParamValue: formatParamValue,
            inheritedValueOf: inheritedValueOf,
            inheritedLabel: inheritedLabel,
            applyInheritedLabels: applyInheritedLabels,
            paramInput: paramInput,
            renderModelParamsEditor: renderModelParamsEditor,
            hydrateModelParamEditors: hydrateModelParamEditors,
            windowLimitNote: windowLimitNote,
            modelEffectiveEntry: modelEffectiveEntry,
            // R692: поиск профиля модели единым правилом (тест проверяет
            // «файл ↔ ключ без расширения», «ключ с .gguf», «чужой не подставить»).
            profileOf: profileOf,
            paintWindowLimit: paintWindowLimit,
            paintWindowLimitNote: paintWindowLimitNote,
            applyInheritedDefaults: applyInheritedDefaults,
            hydrateOnOpen: hydrateOnOpen,
            fillModelParamEditor: fillModelParamEditor,
            collectModelParams: collectModelParams,
            collectSamplingRecommendationsR1092: collectSamplingRecommendationsR1092,
            saveSamplingRecommendationsR1092: saveSamplingRecommendationsR1092,
            previewModelParams: previewModelParams,
            clearAdvancedProfileField: clearAdvancedProfileFieldR940,
            applyModelParams: applyModelParams,
            // R691: восстановление из кэша и фоновое обновление редакторов.
            paintModelEditor: paintModelEditor,
            refreshModelParamEditors: refreshModelParamEditors
        };
    };
})();
