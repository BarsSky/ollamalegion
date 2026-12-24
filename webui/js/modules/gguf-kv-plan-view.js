/**
 * gguf-kv-plan-view.js — чистые функции раскладки KV для карточек GGUF.
 * Вынесены из gguf-detail-models.js (R1111), чтобы models оставался ниже
 * порога R628. Зависимости — только _ и Utils, переданные фабрикой.
 */
(function () {
    'use strict';
    function create(deps) {
        var _ = deps._;
        var Utils = deps.Utils;
        var profileEntryFor = deps.profileEntryFor;
        var tx = deps.tx;
            // ----- R708: раскладка KV в карточке модели ------------------------------
            //
            // ЗАЧЕМ. Воркер публикует раскладку KV (R707 в /api/models, R708 в
            // /api/models/files): сколько слоёв держат кэш, сколько из них глобальные
            // (растут с окном) и сколько живут в скользящем окне (после окна не растут),
            // и ширина головы K/V у каждого класса. Без этого карточка модели на диске
            // показывала «24 слоя» рядом с 42 блоками и не давала понять, почему KV на
            // 32768 токенов — 532 MiB, а не 3 GiB по формуле «все слои × одна ширина».
            //
            // ПРАВИЛА (все проверены тестом gguf-kv-plan-r708.test.js):
            //   * строка рисуется ТОЛЬКО когда раскладка есть (kv_plan_source == "plan").
            //     flat/пусто — не «—», а НИЧЕГО: у старого воркера раскладки нет, и
            //     выдумывать её нельзя (это ровно тот дефект, что R213 с f16);
            //   * Б/токен считается по f16 — наибольшему KV (тип из профиля может его
            //     уменьшить: q8_0 = 34/32, q4_0 = 18/32 байта на элемент). Число
            //     подписано через ~ и тип назван в подсказке, а не выдан за факт;
            //   * оконные слои считаются окном, а не контекстом — иначе для gemma-4
            //     число снова завышается в разы (20 оконных слоёв шириной 256);
            //   * неполная раскладка (нет ширины/голов) — строку НЕ рисуем: посчитать
            //     «примерно» здесь значит соврать в сторону меньшего KV.
            function kvPlanNumOf(obj, keys) {
                if (!obj) return 0;
                for (var i = 0; i < keys.length; i++) {
                    var v = obj[keys[i]];
                    if (v === undefined || v === null || v === '') continue;
                    var n = Number(v);
                    if (isFinite(n) && n > 0) return n;
                }
                return 0;
            }

            /**
             * kvPlanFacts — раскладка строки карточки модели либо null.
             *
             * Возвращает {layers, globalLayers, swaLayers, window, globalDim,
             * swaDim, perTokenBytes, exact}. null = раскладки нет/она неполна.
             *
             * @param {Object} m элемент state.localModels (ответ /api/models/files)
             */
            function kvPlanFacts(m) {
                if (!m || typeof m !== 'object') return null;
                // "flat" — это прежняя формула «все слои × одна ширина»: раскладки нет,
                // объяснять в карточке нечего (и «почему не все слои» было бы ложью).
                if (String(m.kv_plan_source || m.kvPlanSource || '') !== 'plan') return null;

                var layers = kvPlanNumOf(m, ['kv_layers', 'kvLayers']);
                var globalLayers = kvPlanNumOf(m, ['kv_global_layers', 'kvGlobalLayers']);
                var swaLayers = kvPlanNumOf(m, ['kv_swa_layers', 'kvSwaLayers']);
                var window = kvPlanNumOf(m, ['kv_swa_window', 'kvSwaWindow']);
                if (layers <= 0 || globalLayers + swaLayers <= 0) return null;

                var globalDim = kvPlanNumOf(m, ['head_dim_k', 'headDimK']);
                var globalDimV = kvPlanNumOf(m, ['head_dim_v', 'headDimV']);
                if (globalDimV <= 0) globalDimV = globalDim;
                var globalHeads = kvPlanNumOf(m, ['n_kv_heads', 'nKvHeads']);
                var swaDim = kvPlanNumOf(m, ['head_dim_swa', 'headDimSwa']);
                if (swaDim <= 0) swaDim = globalDim;
                var swaDimV = kvPlanNumOf(m, ['head_dim_swa_v', 'headDimSwaV']);
                if (swaDimV <= 0) swaDimV = swaDim;
                var swaHeads = kvPlanNumOf(m, ['n_kv_heads_swa', 'nKvHeadsSwa']);
                if (swaHeads <= 0) swaHeads = globalHeads;

                if (globalLayers > 0 && (globalDim <= 0 || globalDimV <= 0 || globalHeads <= 0)) return null;
                if (swaLayers > 0 && (swaDim <= 0 || swaDimV <= 0 || swaHeads <= 0)) return null;

                // f16: (K+V) элементов × KV-голов × 2 байта на слой на токен.
                var globalPerToken = globalLayers * globalHeads * (globalDim + globalDimV) * 2;
                var swaPerToken = swaLayers * swaHeads * (swaDim + swaDimV) * 2;
                var perToken = globalPerToken + swaPerToken;

                return {
                    layers: layers,
                    globalLayers: globalLayers,
                    swaLayers: swaLayers,
                    window: window,
                    globalDim: globalDim,
                    swaDim: swaDim,
                    perTokenBytes: perToken,
                    globalPerTokenBytes: globalPerToken,
                    swaPerTokenBytes: swaPerToken,
                    exact: m.kv_plan_exact === true,
                    // Совместимость с ответом старых воркеров: поля могли прийти как
                    // camelCase (балансер), но раскладка опубликована только воркером.
                    source: 'plan'
                };
            }

            // kvPlanLayerWord — «24 слоя» / «8 слоёв» без отдельного правила в каждом
            // переводе: форма выбирается по числу, слово приходит из i18n (ru), в
            // английском one/layers.
            function kvPlanLayerWord(n) {
                var n10 = n % 10, n100 = n % 100, form = 'many';
                if (n10 === 1 && n100 !== 11) form = 'one';
                else if (n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14)) form = 'few';
                return _('gguf.kv_plan.layer_' + form);
            }

            // kvPlanGrouped — «57344» → «57 344». Разряды разделяем пробелом в обеих
            // локалях: число здесь читают глазами и сравнивают с логом воркера, а
            // locale-зависимый разделитель (запятая/точка) путался бы с десятичным.
            function kvPlanGrouped(n) {
                var s = String(Math.round(Number(n) || 0));
                return s.replace(/\B(?=(\d{3})+(?!\d))/g, ' ');
            }

            // kvPlanClassesText — «4 глобальных × 512, 20 SWA × 256».
            function kvPlanClassesText(f) {
                var parts = [];
                if (f.globalLayers > 0) {
                    parts.push(_('gguf.kv_plan.global_part', { layers: f.globalLayers, dim: f.globalDim }));
                }
                if (f.swaLayers > 0) {
                    parts.push(_('gguf.kv_plan.swa_part', { layers: f.swaLayers, dim: f.swaDim }));
                }
                return parts.join(', ');
            }

            /**
             * kvPlanLineText — текст строки: «KV: 24 слоя (4 глобальных × 512,
             * 20 SWA × 256, окно 512) · по плану · ~57 344 Б/токен».
             */
            function kvPlanLineText(f) {
                var params = {
                    layers: f.layers,
                    layer_word: kvPlanLayerWord(f.layers),
                    classes: kvPlanClassesText(f),
                    source: f.exact ? _('gguf.kv_plan.source_plan')
                        : _('gguf.kv_plan.source_plan_upper'),
                    bytes: kvPlanGrouped(f.perTokenBytes)
                };
                if (f.swaLayers > 0 && f.window > 0) {
                    params.window = f.window;
                    return _('gguf.kv_plan.line_window', params);
                }
                return _('gguf.kv_plan.line', params);
            }

            /**
             * kvPlanLineTitle — подсказка: ПОЧЕМУ не «все слои × ширина» и откуда
             * Б/токен. Без неё строка с числами снова стала бы «магической».
             */
            function kvPlanLineTitle(f) {
                var params = {
                    layers: f.layers,
                    classes: kvPlanClassesText(f),
                    window: f.window
                };
                var title = (f.swaLayers > 0 && f.window > 0)
                    ? _('gguf.kv_plan.title_window', params)
                    : _('gguf.kv_plan.title', params);
                if (!f.exact) {
                    title += ' ' + _('gguf.kv_plan.title_upper_note');
                }
                return title;
            }

            /**
             * renderKVPlanLine — HTML строки раскладки KV для карточки модели на диске.
             *
             * Пустая строка, если раскладки нет — карточка тогда выглядит ровно как до
             * R708 (никакого «—»: отсутствие данных не значение).
             */
            function renderKVPlanLine(m) {
                var f = kvPlanFacts(m);
                if (!f) return '';
                return '<span class="gguf-local-kv" title="' +
                    Utils.escapeHtml(kvPlanLineTitle(f)) + '">' +
                    Utils.escapeHtml(kvPlanLineText(f)) + '</span>';
            }

            // splitSetInfo — R860/R924: split-набор воркер присылает одной карточкой.
            // SplitComplete=false сериализуется с omitempty, поэтому «нет поля» — это
            // неполный набор, а не «неизвестно» и не «полный».
            function splitSetInfo(m) {
                const parts = Number(m && m.splitParts) || 0;
                if (parts <= 1) return null;
                const present = Math.max(0, Number(m && m.splitPartsPresent) || 0);
                const paths = (m && Array.isArray(m.splitPartPaths)) ? m.splitPartPaths : [];
                return { parts: parts, present: present, complete: !!(m && m.splitComplete === true), paths: paths };
            }

            function renderSplitSetLine(m) {
                const info = splitSetInfo(m);
                if (!info) return '';
                const text = info.complete
                    ? _('gguf.split_set_complete', { present: String(info.present), parts: String(info.parts) })
                    : _('gguf.split_set_incomplete', { present: String(info.present), parts: String(info.parts) });
                const title = info.paths.length
                    ? _('gguf.split_set_paths', { paths: info.paths.join(', ') })
                    : text;
                return '<span class="badge ' + (info.complete ? 'badge-success' : 'badge-danger') + '" title="' +
                    Utils.escapeHtml(title) + '">' + Utils.escapeHtml(text) + '</span>';
            }

            function renderModelsEmptyHtml(inv) {
                // R93: пустой список обязан объяснять причину. «Каталог недоступен»
                // (удалённый bind-mount, отвалившийся том) — это не «моделей нет».
                const hint = (inv && inv.dirError)
                    ? '<p style="font-size:var(--font-size-xs);margin-top:8px;color:var(--danger);">' +
                        Utils.escapeHtml(_('gguf.inventory_dir_error', { error: inv.dirError })) + '</p>'
                    : '<p style="font-size:var(--font-size-xs);margin-top:8px;">' + _('gguf.no_models_on_disk_hint') + '</p>';
                return '<div class="gguf-empty-state">' +
                    '<div class="empty-icon"><i class="fas fa-folder-open"></i></div>' +
                    '<div>' + _('gguf.no_local_models') + '</div>' +
                    hint +
                '</div>';
            }

            // R1092: compact sampling-recommendation line for model cards. The values
            // are operator/model-card defaults from profile.recommendedSampling; they do
            // not trigger a reload and are shown even when empty ("не заданы").
            function samplingRecommendationsLineR1092(name, path) {
                var profile = profileEntryFor(name, path);
                var rec = profile && profile.recommendedSampling;
                var parts = [];
                if (rec && rec.temperature !== undefined && rec.temperature !== null) {
                    parts.push('temperature=' + String(rec.temperature));
                }
                if (rec && rec.topP !== undefined && rec.topP !== null) {
                    parts.push('top_p=' + String(rec.topP));
                }
                if (rec && rec.topK !== undefined && rec.topK !== null) {
                    parts.push('top_k=' + String(rec.topK));
                }
                var text = parts.length
                    ? tx('gguf.sampling_recs_values', 'рекомендации сэмплинга: ') + parts.join(' · ')
                    : tx('gguf.sampling_recs_none', 'рекомендации сэмплинга: не заданы');
                var title = tx('gguf.sampling_recs_title',
                    'Применяются к запросам, где клиент не задал параметр явно. Сохранение рекомендаций не перезагружает модель.');
                return '<span class="gguf-sampling-recs" data-sampling-recs-for="' +
                    Utils.escapeHtml(String(name || '')) + '" data-sampling-recs-path="' +
                    Utils.escapeHtml(String(path || '')) + '" title="' + Utils.escapeHtml(title) + '">' +
                    Utils.escapeHtml(text) + '</span>';
            }

        return {
            kvPlanFacts: kvPlanFacts,
            kvPlanLineText: kvPlanLineText,
            kvPlanLineTitle: kvPlanLineTitle,
            renderKVPlanLine: renderKVPlanLine,
            splitSetInfo: splitSetInfo,
            renderSplitSetLine: renderSplitSetLine,
            renderModelsEmptyHtml: renderModelsEmptyHtml,
            samplingRecommendationsLineR1092: samplingRecommendationsLineR1092
        };
    }
    window.GgufKvPlanView = { create: create };
})();
