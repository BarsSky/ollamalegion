// gguf-detail-models.js — R656 (2026-11-20): таб «Models» правой панели
// (GGUF) вынесен из gguf-renderer-detail-render.js (цель §5 — < 1500 строк).
//
// ЗАЧЕМ ВЫНЕСЕНО. Один связный слой: карточки моделей на диске, точный и
// эвристический план раскладки по слоям (R118), флаги загрузки, источники
// параметров (R119). Он СЧИТАЕТ, а не только рисует — причина меняться своя.
//
// ПОЧЕМУ ФАБРИКА. Слой берёт из основного модуля состояние (`M`, `state`),
// Utils и шесть хелперов/рендереров; список получен scripts/webui_extract_deps.js.
// `PARAM_SOURCE_LABELS/HINTS` объявлены ВНУТРИ слоя и возвращаются наружу: их
// читает редактор параметров (renderModelParamsEditor) в другом файле.
//
// ПОВЕДЕНИЕ НЕ МЕНЯЛОСЬ: тела перенесены как есть, отступ сохранён.
(function () {
    'use strict';

    window.GgufDetailModels = function (ctx) {
        var M = ctx.M;
        var _ = ctx._;
        // R1031: helper с fallback для строк, которые раньше были только
        // русскими литералами: тесты с I18N-заглушкой получают прежний текст,
        // а реальный английский интерфейс — перевод по ключу.
        function tx(key, fallback, vars) {
            var out = '';
            if (typeof window !== 'undefined' && window.I18N && typeof window.I18N.t === 'function') {
                out = window.I18N.t(key, vars);
                // Старые/тестовые i18n-заглушки трактуют второй аргумент как
                // fallback и могут вернуть объект vars — его переводом не считаем.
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
        var state = ctx.state;
        var Utils = ctx.Utils;
        var loadedHandleFor = ctx.loadedHandleFor;
        var renderInventoryNote = ctx.renderInventoryNote;
        var formatElapsedShort = ctx.formatElapsedShort;
        var isUnloadingHandle = ctx.isUnloadingHandle;
        var unloadingElapsedMs = ctx.unloadingElapsedMs;
        var unloadingItemFor = ctx.unloadingItemFor;
        var renderModelParamsEditor = ctx.renderModelParamsEditor;
        // R628/R909: loaded-карточки, loading/unloading-состояния и live-редактор
        // параметров перенесены сюда из renderer'а; зависимости приходят из ctx.
        var lookupRuntimeModel = ctx.lookupRuntimeModel;
        var renderUnloadingCard = ctx.renderUnloadingCard;
        var donorContributionHtml = ctx.donorContributionHtml;
        var loadedParamsFor = ctx.loadedParamsFor;
        // R674 (2026-11-21): ВТОРАЯ ПОЛОВИНА фикса. R672 добавил эти два ключа в
        // литерал вызывающего (gguf-renderer-detail-render.js:485-486), но фабрика
        // их не читала — тело продолжало видеть bare-имена, и таб «Модели» падал на
        // `ReferenceError: formatFileSize is not defined` (gguf-detail-models.js:56),
        // затем на `stripGGUF` (:68,74,79). Панель не перерисовывалась, а
        // `state.detailPane` уже был "models" — таб «залипал» на старой вкладке.
        // Без stripGGUF деградировали молча и обе ветки поиска значений профиля
        // (:532-534, :629-631) — в R692 они переведены на общее правило
        // window.GgufModelKey (см. profileEntryFor), но stripGGUF по-прежнему
        // нужен renderModelsPane для сравнения с загруженным инстансом.
        var stripGGUF = ctx.stripGGUF;
        var formatFileSize = ctx.formatFileSize;

        // R935: путь — авторитетный ключ связи «файл на диске ↔ загруженный
        // инстанс»; имя и basename — fallback второго уровня.
        function modelPathR935(p) {
            if (typeof window !== 'undefined' && window.GgufModelKey &&
                typeof window.GgufModelKey.path === 'function') {
                return window.GgufModelKey.path(p);
            }
            return String(p || '').trim().replace(/\\/g, '/').replace(/\/+/g, '/').replace(/\/$/, '');
        }

        function loadedInstanceForR935(m, name) {
            var list = state.loadedModels || [];
            var p = modelPathR935(m && m.path);
            if (p) {
                var byPath = list.find(function (lm) {
                    return lm && lm.path && modelPathR935(lm.path) === p;
                });
                if (byPath) return byPath;
            }
            var nameNoExt = stripGGUF(name);
            var rowBase = String(name || '').split(/[\\/]/).pop();
            return list.find(function (lm) {
                if (!lm) return false;
                var lmName = lm.model || lm.name || lm.handle || '';
                if (lmName && lmName === name) return true;
                if (lmName && stripGGUF(lmName) === nameNoExt) return true;
                if (lm.path) {
                    var lmBase = String(lm.path).split(/[\\/]/).pop();
                    if (lmBase === name || stripGGUF(lmBase) === nameNoExt) return true;
                    if (lmBase === rowBase || stripGGUF(lmBase) === stripGGUF(rowBase)) return true;
                }
                return false;
            }) || null;
        }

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
        if (String(m.kv_plan_source || '') !== 'plan') return null;

        var layers = kvPlanNumOf(m, ['kv_layers']);
        var globalLayers = kvPlanNumOf(m, ['kv_global_layers']);
        var swaLayers = kvPlanNumOf(m, ['kv_swa_layers']);
        var window = kvPlanNumOf(m, ['kv_swa_window']);
        if (layers <= 0 || globalLayers + swaLayers <= 0) return null;

        var globalDim = kvPlanNumOf(m, ['head_dim_k']);
        var globalDimV = kvPlanNumOf(m, ['head_dim_v']);
        if (globalDimV <= 0) globalDimV = globalDim;
        var globalHeads = kvPlanNumOf(m, ['n_kv_heads']);
        var swaDim = kvPlanNumOf(m, ['head_dim_swa']);
        if (swaDim <= 0) swaDim = globalDim;
        var swaDimV = kvPlanNumOf(m, ['head_dim_swa_v']);
        if (swaDimV <= 0) swaDimV = swaDim;
        var swaHeads = kvPlanNumOf(m, ['n_kv_heads_swa']);
        if (swaHeads <= 0) swaHeads = globalHeads;

        if (globalLayers > 0 && (globalDim <= 0 || globalDimV <= 0 || globalHeads <= 0)) return null;
        if (swaLayers > 0 && (swaDim <= 0 || swaDimV <= 0 || swaHeads <= 0)) return null;

        // f16: (K+V) элементов × KV-голов × 2 байта на слой на токен.
        var perToken = globalLayers * globalHeads * (globalDim + globalDimV) * 2 +
            swaLayers * swaHeads * (swaDim + swaDimV) * 2;

        return {
            layers: layers,
            globalLayers: globalLayers,
            swaLayers: swaLayers,
            window: window,
            globalDim: globalDim,
            swaDim: swaDim,
            perTokenBytes: perToken,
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

    // renderLocalModelCardParts — R909 follow-up: карточка диска разложена на
    // части. Legacy renderModelsPane собирает из них прежнюю разметку, а
    // modern detail shell получает info/actions/summary/editor отдельно и держит
    // редактор параметров в стабильном host-узле.
    function renderLocalModelCardParts(m, idx, donorBlocked) {
        const name = m.name || m.filename || m.path || '-';
        const size = m.size ? formatFileSize(m.size) : '-';
        const quant = m.quantization || m.quant || '-';
        // Round 24 (2026-08-04) Bug #2 fix: isLoaded check was unreliable.
        // Old check `(lm.model || lm.name) === name || lm.path === m.path` failed
        // when user loaded via API (e.g., balancer auto-warmup) with name without
        // .gguf extension: lm.name="Qwen3-Instruct-2507-q4km" vs
        // m.name="Qwen3-Instruct-2507-q4km.gguf" → no match → state shows
        // "Load" button for already-loaded model. Or reverse: stale loadedModels
        // after switch backends → "Unload" button for unloaded model.
        //
        // R935: сопоставление по нормализованному пути, имя — fallback.
        const loadedRow = loadedInstanceForR935(m, name);
        const isLoaded = !!loadedRow;
        const splitInfo = splitSetInfo(m);
        const splitBlocked = !!(splitInfo && !splitInfo.complete);
        const infoHtml = '<div class="gguf-local-name">' + Utils.escapeHtml(name) + '</div>' +
            '<div class="gguf-local-meta">' +
                '<span>' + _('gguf.model_size') + ': ' + size + '</span>' +
                '<span>' + _('gguf.quantization') + ': ' + quant + '</span>' +
                // R708: раскладка KV — в той же строке меты, что размер и
                // квантизация. Нет раскладки (старый воркер) — пусто.
                renderKVPlanLine(m) +
                // R881: возможности модели из GGUF (R879) — прямо в
                // карточке «Модели на диске». Оператор видит потолок
                // окна, архитектуру, reasoning и KV-слои ДО загрузки.
                renderModelCapsLine(m) +
                samplingRecommendationsLineR1092(name, m && m.path) +
                renderSplitSetLine(m) +
                (isLoaded ? '<span class="badge badge-success">' + _('gguf.tab_loaded') + '</span>' : '') +
                (m && m.missingOnDisk
                    ? '<span class="badge badge-warning" title="' +
                        Utils.escapeHtml(_('gguf.missing_on_disk_title', 'Загружены, но нет на диске')) + '">' +
                        Utils.escapeHtml(_('gguf.missing_on_disk_badge', 'нет на диске')) + '</span>'
                    : '') +
            '</div>';
        const unloadHandle = (m && m.loadedHandle) ||
            (loadedRow && (loadedRow.handle || loadedRow.model || loadedRow.name)) ||
            loadedHandleFor(name, m && m.path);
        const actionsHtml = (isLoaded
                ? (isUnloadingHandle(name)
                    // Идёт выгрузка: вместо кнопки — состояние с таймером,
                    // иначе клик по «Выгрузить» снова уходил бы в API и
                    // возвращал «model not found».
                    ? '<span class="gguf-local-unloading" style="display:flex;align-items:center;gap:6px;font-size:var(--font-size-xs);color:var(--warning, #e0a030);">' +
                        '<i class="fas fa-spinner fa-spin"></i>' +
                        Utils.escapeHtml(_('gguf.unloading', 'Выгружается…')) + ' ' +
                        formatElapsedShort(unloadingElapsedMs(unloadingItemFor(name))) +
                      '</span>'
                    : '<button class="btn btn-sm btn-danger gguf-unload-btn" data-admin-only data-handle="' + Utils.escapeHtml(unloadHandle) + '">' +
                        '<i class="fas fa-stop"></i> ' + _('gguf.unload_model') +
                      '</button>')
                : (donorBlocked
                    // R304: у донора вместо кнопки — причина. Кнопку не
                    // гасим «молча»: оператор должен прочитать, ПОЧЕМУ
                    // здесь нельзя грузить (VRAM отдана мастеру), и что
                    // делать (снять роль донора).
                    ? '<span class="gguf-donor-note" style="display:inline-flex;align-items:center;gap:6px;font-size:var(--font-size-xs);color:var(--warning, #e0a030);max-width:320px;">' +
                        '<i class="fas fa-shield-halved"></i>' +
                        Utils.escapeHtml(_('models.donor_load_blocked', 'Донор не поднимает свои копии моделей: его VRAM отдана мастеру через rpc-server.')) +
                      '</span>'
                    : (splitBlocked
                        ? '<span class="gguf-split-note" style="display:inline-flex;align-items:center;gap:6px;font-size:var(--font-size-xs);color:var(--danger, #d9534f);max-width:320px;">' +
                            '<i class="fas fa-triangle-exclamation"></i>' +
                            Utils.escapeHtml(_('gguf.split_load_blocked', {
                                present: String(splitInfo.present), parts: String(splitInfo.parts)
                            })) +
                          '</span>' +
                          '<button class="btn btn-sm btn-primary gguf-load-btn" data-admin-only data-idx="' + idx + '" disabled title="' +
                            Utils.escapeHtml(_('gguf.split_load_blocked', {
                                present: String(splitInfo.present), parts: String(splitInfo.parts)
                            })) + '">' +
                            '<i class="fas fa-play"></i> ' + _('gguf.load_model') +
                          '</button>'
                        : '<button class="btn btn-sm btn-primary gguf-load-btn" data-admin-only data-idx="' + idx + '">' +
                            '<i class="fas fa-play"></i> ' + _('gguf.load_model') +
                          '</button>'))) +
            '<button class="btn btn-sm btn-secondary gguf-delete-btn" data-admin-only data-idx="' + idx + '" title="' + _('gguf.delete_model') + '">' +
                '<i class="fas fa-trash"></i>' +
            '</button>' +
            // R89: перенос модели на другой бэкенд (второй машине не нужно
            // качать тот же файл из HuggingFace заново).
            '<button class="btn btn-sm btn-secondary gguf-share-btn" data-admin-only data-share-model="' +
                Utils.escapeHtml(name) + '" title="' + _('share.title', 'Поделиться моделью') + '">' +
                '<i class="fas fa-share-nodes"></i>' +
            '</button>';
        const summaryHtml = '<i class="fas fa-sliders"></i> ' +
            Utils.escapeHtml(_('gguf.mp_open_for_model', 'Параметры запуска этой модели'));
        // R1107: если локальная модель уже загружена, её «Параметры запуска»
        // показывают действующие значения (раньше здесь всегда был source:'disk',
        // поэтому загруженная карточка писала «модель не загружена», а значения
        // были пустыми). Профиль по-прежнему подставляется гидратацией.
        const rt = loadedRow
            ? lookupRuntimeModel(state.runtimeModels, loadedRow.model || loadedRow.name || name, loadedRow.path || m.path)
            : null;
        const editorHtml = loadedRow
            ? renderModelParamsEditor(name, loadedParamsFor(loadedRow, rt), {
                source: 'loaded', model: loadedRow, runtime: rt
            })
            : renderModelParamsEditor(name, {}, { source: 'disk' });
        const html = '<div class="gguf-local-card">' +
            '<div class="gguf-local-icon"><i class="fas fa-cube"></i></div>' +
            '<div class="gguf-local-info">' + infoHtml + '</div>' +
            '<div class="gguf-local-actions" style="display:flex;gap:6px;flex-wrap:wrap;">' + actionsHtml + '</div>' +
            // R126 (пункт 6): клик по имени модели раскрывает выбор параметров
            // запуска. Раньше параметры задавались только в отдельном блоке
            // настроек — «приходилось изгаляться в настройках отдельным полем».
            '<details class="gguf-mp-acc" data-model-acc="' + Utils.escapeHtml(name) + '">' +
                '<summary class="gguf-mp-summary">' + summaryHtml + '</summary>' +
                editorHtml +
            '</details>' +
        '</div>';
        return {
            key: name + '|' + String(m.path || ''),
            name: name,
            infoHtml: infoHtml,
            actionsHtml: actionsHtml,
            summaryHtml: summaryHtml,
            editorHtml: editorHtml,
            html: html,
        };
    }

    function renderModelsModernData() {
        const models = state.localModels || [];
        const inv = (state.diskInventory && state.selectedBackendId)
            ? state.diskInventory[state.selectedBackendId] : null;
        // R935: при недоступном/непроверенном инвентаре нельзя утверждать, что
        // файла нет на диске — показываем прежний общий список.
        const invTrusted = !!(inv && !inv.error && !inv.dirError);
        const missingEntries = [];
        const diskEntries = [];
        models.forEach(function (m, idx) {
            if (invTrusted && m && m.missingOnDisk) missingEntries.push({ m: m, idx: idx });
            else diskEntries.push({ m: m, idx: idx });
        });
        const orderedEntries = missingEntries.concat(diskEntries);
        const missingNoteHtml = missingEntries.length
            ? '<div class="gguf-missing-on-disk-block" data-missing-on-disk="1">' +
                '<div class="gguf-missing-on-disk-title">' +
                    Utils.escapeHtml(_('gguf.missing_on_disk_title', 'Загружены, но нет на диске')) +
                '</div>' +
                '<div class="gguf-missing-on-disk-hint">' +
                    Utils.escapeHtml(_('gguf.missing_on_disk_hint',
                        'Файл не найден в каталоге моделей, но инстанс загружен и может работать. Выгрузка уберёт его из списка.')) +
                '</div>' +
              '</div>'
            : '';
        const noteHtml = missingNoteHtml + renderInventoryNote(inv);
        const emptyHtml = (diskEntries.length === 0 && missingEntries.length === 0)
            ? renderModelsEmptyHtml(inv) : '';
        // R304: донор не поднимает свои копии — состояние берём ОДИН раз на
        // отрисовку списка (не внутри map и без нового запроса: см.
        // M.donorMarkFor, источник — уже загруженный список бэкендов).
        const donorBlocked = (typeof M.loadBlockedByDonor === 'function')
            ? M.loadBlockedByDonor(state.selectedBackendId)
            : false;
        return {
            noteHtml: noteHtml,
            emptyHtml: emptyHtml,
            cards: orderedEntries.map(function (e) {
                return renderLocalModelCardParts(e.m, e.idx, donorBlocked);
            }),
        };
    }

    function renderModelsPane() {
        const data = renderModelsModernData();
        if (data.emptyHtml) return data.emptyHtml + data.noteHtml;
        return data.noteHtml + data.cards.map(function (c) { return c.html; }).join('');
    }

    /**
     * renderModelCapsLine — R881 (2026-12-11): возможности модели в карточке диска.
     *
     * Источник — /api/models/files → files[].capabilities (R879): maxContext из
     * GGUF n_ctx_train, архитектура, число слоёв, KV-слои, поддержка reasoning.
     * Эти же факты — ЖЁСТКИЕ ограничения планирования (политика R881), поэтому
     * оператор обязан видеть их до загрузки. Нет capabilities (старый воркер
     * или битый header) — строка не рисуется: не выдумываем нули.
     */
    function renderModelCapsLine(m) {
        const c = m && m.capabilities;
        if (!c) { return ''; }
        const parts = [];
        if (c.maxContext > 0) {
            parts.push((_('gguf.caps_context', 'контекст') + ' ' + c.maxContext));
        }
        if (c.architecture) { parts.push(String(c.architecture)); }
        if (c.nLayers > 0) { parts.push(_('gguf.caps_layers', 'слоёв') + ' ' + c.nLayers); }
        if (c.kvLayers > 0) { parts.push('KV ' + c.kvLayers); }
        if (typeof c.reasoning === 'boolean') {
            parts.push('reasoning ' + (c.reasoning ? '✓' : '—'));
        }
        if (!parts.length) { return ''; }
        return '<span class="gguf-local-caps" title="' +
            Utils.escapeHtml(_('gguf.caps_title', 'Возможности модели из GGUF-метаданных')) + '">' +
            Utils.escapeHtml(parts.join(' · ')) + '</span>';
    }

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

    /**
     * buildLoadedFlags — R83/v67 (2026-10-02): строка состояния ЗАГРУЖЕННОЙ
     * модели со ВСЕМИ флагами, с которыми она реально работает.
     *
     * ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «не выводится информация о всех флагах в строке
     * состояния Загруженные у модели на странице GGUF Models». Раньше в строке
     * были только ctx_size и VRAM — по ней нельзя было понять, применились ли к
     * модели параллельность, kv-cache, flash attention и галочка «размышления»
     * (именно поэтому «флаг включён, а размышлений нет» выглядело необъяснимо).
     *
     * Источники — оба, с приоритетом runtime (cppworker отдаёт фактические
     * значения загрузки), а балансерный loadedModels дополняет тем, что знает
     * только он (parallel/maxSlots/kvCacheType/reasoningEnabled/context_per_seq).
     *
     * @param {Object} m  элемент state.loadedModels (ответ балансера)
     * @param {Object|null} rt runtime-параметры модели (cppworker config/runtime)
     * @returns {Array<{label:string,value:string,title:string,tone:string}>}
     */
    // R119 (2026-10-15, пункт 4): источники параметров загрузки.
    //
    // ЗАЧЕМ. Оператор видел только значения и не мог понять, какой слой их поставил
    // (явный запрос клиента / per-model профиль / «настройки по умолчанию» /
    // env cppworker), поэтому вопрос «настройки вообще применяются?» оставался
    // догадкой. Балансер считает источник при загрузке и отдаёт его в
    // loadedModels[].parameters: {"contextLength":{"value":8192,"source":"profile"}}.
    //
    // Функция чистая (без DOM) — её проверяет node-тест
    // gguf-param-sources-r119.test.js.
    var PARAM_SOURCE_LABELS = {
        request: tx('gguf.source.request', 'запрос'),
        profile: tx('gguf.source.profile', 'профиль'),
        default_profile: tx('gguf.source.default_profile', 'по умолчанию'),
        backend: tx('gguf.source.backend', 'cppworker')
    };

    // PARAM_SOURCE_HINTS — что означает источник (title для оператора).
    var PARAM_SOURCE_HINTS = {
        request: tx('gguf.source_hint.request', 'Значение пришло в самом запросе на загрузку (клиент/WebUI-форма)'),
        profile: tx('gguf.source_hint.profile', 'Значение взято из профиля этой модели'),
        default_profile: tx('gguf.source_hint.default_profile', 'Значение взято из «настроек по умолчанию для новых моделей»'),
        backend: tx('gguf.source_hint.backend', 'Никто не задавал — cppworker использует свой env/config-дефолт')
    };

    function buildParamSources(parameters, defaults) {
        if (!parameters || typeof parameters !== 'object') return [];
        const effective = (defaults && defaults.effective) || {};
        const defaultKeyFor = function (key) {
            if (key === 'gpuLayers') return 'numGpuLayers';
            if (key === 'contextPerSeq') return 'contextPerSlot';
            return key;
        };
        const order = ['contextLength', 'contextPerSeq', 'parallel', 'batchSize',
                       'gpuLayers', 'flashAttn', 'useMmap', 'kvCacheType', 'enableReasoning'];
        const keys = Object.keys(parameters).sort(function (a, b) {
            const ia = order.indexOf(a), ib = order.indexOf(b);
            return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib);
        });
        const out = [];
        keys.forEach(function (key) {
            const entry = parameters[key];
            if (!entry || typeof entry !== 'object') return;
            const source = String(entry.source || '');
            let value = entry.value;
            let resolvedDefault = '';
            if ((value === undefined || value === null || value === '') && source === 'backend') {
                const dv = effective[defaultKeyFor(key)];
                if (dv !== undefined && dv !== null && dv !== '') {
                    value = dv;
                    resolvedDefault = String(dv);
                }
            }
            if (value === undefined || value === null || value === '') {
                // nil = «никто не задал»: показываем прочерк, а не пустоту, иначе
                // строка выглядит как потерянное значение.
                value = '—';
            }
            let title = PARAM_SOURCE_HINTS[source] || '';
            if (resolvedDefault) {
                title += tx('gguf.source.effective_default', '; эффективный дефолт: {value}',
                    { value: resolvedDefault });
            }
            out.push({
                key: key,
                value: String(value),
                source: source,
                sourceLabel: PARAM_SOURCE_LABELS[source] || source || '?',
                title: title
            });
        });
        return out;
    }

    function renderParamSources(parameters, defaults) {
        const items = buildParamSources(parameters, defaults);
        if (items.length === 0) return '';
        const parts = items.map(function (it) {
            return '<span title="' + Utils.escapeHtml(it.key + ': ' + it.title) + '" ' +
                'style="white-space:nowrap;">' +
                Utils.escapeHtml(it.key) + '=' + Utils.escapeHtml(it.value) +
                '<span style="color:var(--text-muted);">←' + Utils.escapeHtml(it.sourceLabel) + '</span>' +
            '</span>';
        }).join('');
        return '<div class="gguf-loaded-model-info" style="margin-top:4px;display:flex;gap:10px;' +
            'flex-wrap:wrap;font-family:monospace;font-size:var(--font-size-xs);color:var(--text-secondary);">' +
            '<span style="color:var(--text-muted);">' +
            Utils.escapeHtml(_('gguf.param_sources') || 'источники') + ':</span>' + parts +
        '</div>';
    }

    // ----- R692: профиль модели — ОДНО правило (window.GgufModelKey) -----------
    //
    // ЖИВОЙ ДЕФЕКТ (замер на стенде r691, вкладка GGUF → «Модели»). Ключи
    // профилей балансера — без расширения (`gemma-4-E4B-it-Q4_K_M`), а карточка
    // модели на диске называет её именем файла (`gemma-4-E4B-it-Q4_K_M.gguf`).
    // Поиск «полное имя = ключ» не находил ничего: колонка «В профиле» была
    // «— не задано —» у ВСЕХ трёх моделей стенда при 21 существующем профиле.
    //
    // Нормализация живёт в ОДНОМ месте (js/modules/gguf-renderer-helpers.js →
    // window.GgufModelKey, зеркало balancer.NormalizeModelProfileKey). Здесь —
    // только вызов: своих списков ключей (`name`, `stripGGUF(name)`, basename…)
    // в этом файле больше нет, иначе правка одного правила не чинила бы другой
    // путь (класс R136/R674).
    //
    // ПОДСТРОК НЕТ намеренно. На стенде рядом лежат профили
    // `Qwen3-4B-Instruct-2507` И `Qwen3-4B-Instruct-2507-Q4_K_M`: «похожий»
    // профиль — это ЧУЖОЙ профиль, и подставлять его в карточку нельзя (лучше
    // честное «не задано»). Путь (`m.path`) — второй заход: он тоже может быть
    // тем именем, под которым профиль сохранён.
    var warnedNoModelKey = false;
    function profileEntryFor(name, path) {
        var K = (typeof window !== 'undefined') ? window.GgufModelKey : null;
        if (!K || typeof K.find !== 'function') {
            // Не тихая деградация: без нормализатора дефект снова выглядел бы как
            // «профилей нет». Причина названа в консоли один раз.
            if (!warnedNoModelKey && typeof console !== 'undefined' && console.warn) {
                warnedNoModelKey = true;
                console.warn('[gguf] window.GgufModelKey не загружен (js/modules/gguf-renderer-helpers.js): ' +
                    'значения профиля модели не будут найдены по имени файла');
            }
            return null;
        }
        var profs = (M.state && M.state.modelProfiles) || null;
        if (!profs || typeof profs !== 'object') return null;
        var entry = K.profile(profs, name);
        if (entry) return entry;
        return path ? K.profile(profs, path) : null;
    }

    function buildLoadedFlags(m, rt) {
        m = m || {};
        rt = rt || {};
        const pick = function () {
            for (let i = 0; i < arguments.length; i++) {
                const v = arguments[i];
                if (v !== undefined && v !== null && v !== '') return v;
            }
            return null;
        };
        // factOf — первое непустое поле ИЗ СПИСКА имён (факт воркера приходит
        // snake_case, балансер отдаёт и camelCase).
        const factOf = function (obj, keys) {
            if (!obj) return null;
            for (let i = 0; i < keys.length; i++) {
                const v = obj[keys[i]];
                if (v !== undefined && v !== null && v !== '') return v;
            }
            return null;
        };
        // R937: единый источник имён фактов (helpers); fallback — одно имя.
        const aliasFields = function (logical) {
            if (typeof window !== 'undefined' && window.GgufModelFields &&
                typeof window.GgufModelFields.fields === 'function') {
                return window.GgufModelFields.fields(logical);
            }
            return [logical];
        };
        // intentOf — ЧТО ПРОСИЛ ОПЕРАТОР (источники параметров R119):
        // m.parameters — параметры этой загрузки, rt.parameters — runtime-документ,
        // state.modelProfiles — профиль модели (R162: единственный доступный
        // источник намерения, когда загрузка шла по профилю).
        //
        // R692 (2026-11-23): профиль ищется ПРАВИЛОМ (window.GgufModelKey), а не
        // самодельным списком ключей. На стенде r691 имя здесь — имя файла
        // (`…Q4_K_M.gguf`), а ключ профиля — без расширения: список из
        // `stripGGUF`-вариантов находил его ТОЛЬКО когда helpers загружен, то
        // есть ровно в браузере и молча — никогда в тестовой обвязке. Одно
        // правило вместо двух: и расширение, и `.gguf` в ключе, и регистр.
        const intentOf = function (key) {
            const fromM = m.parameters && m.parameters[key] && typeof m.parameters[key].value === 'number'
                ? m.parameters[key].value : null;
            if (fromM !== null) return fromM;
            const fromRt = rt.parameters && rt.parameters[key] && typeof rt.parameters[key].value === 'number'
                ? rt.parameters[key].value : null;
            if (fromRt !== null) return fromRt;
            const entry = profileEntryFor(m.name || m.model || '', m.path);
            if (entry && typeof entry[key] === 'number') return entry[key];
            return null;
        };
        const flags = [];

        // ── ctx ─────────────────────────────────────────────────────────────
        // ФАКТ И НАМЕРЕНИЕ — РАЗНЫЕ ИСТОЧНИКИ, И ФАКТ ГЛАВНЕЕ (R162, 2026-10-17).
        //
        // ЖИВОЙ ДЕФЕКТ (нашёл инструмент, дошедший до чипов). Воркер сообщал
        // инстанс с окном 8192 и 38 слоями на GPU, а чип показывал 32768 и 19/42:
        // предпочтение отдавалось runtime-документу (state.runtimeModels), который
        // к тому моменту был устаревшим. Оператор видел в карточке числа, которых
        // в инстансе нет, — ровно та жалоба, ради которой карточка и делалась.
        //
        // Теперь: значение = ФАКТ инстанса; если runtime-документ расходится,
        // это НАЗЫВАЕТСЯ в чипе и подсказке, а не подменяет факт.
        const factCtx = factOf(m, aliasFields('contextLength'));
        const rtCtx = factOf(rt, aliasFields('contextLength'));
        const ctx = pick(factCtx, rtCtx);
        const perSeq = pick(factOf(m, aliasFields('contextPerSeq')), factOf(rt, aliasFields('contextPerSeq')));
        const ctxOverrideDiffers = factCtx !== null && rtCtx !== null && Number(rtCtx) !== Number(factCtx);
        if (ctx !== null) {
            // R155 (2026-10-16): окно могло быть ПОДНЯТО по запросу клиента.
            //
            // ЖИВОЙ СЛУЧАЙ: профиль оператора задаёт 8192 (4096 на слот), а инстанс
            // работает с 65536 (32768 на слот) — балансер увеличивает окно под
            // требовательный запрос клиента. Оператор узнавал об этом только по логу
            // воркера: карточка показывала факт без объяснения, а профиль рядом
            // показывал другое число. Теперь видно прямо в чипе: стрелка и
            // предупреждающий тон, а в подсказке — оба числа и причина.
            const intended = intentOf('contextLength');
            const actual = Number(factCtx);
            const grew = intended !== null && Number.isFinite(actual) && actual > intended;
            let title;
            let tone = 'normal';
            if (grew) {
                title = tx('gguf.ctx.grew_title',
                    'Окно БОЛЬШЕ заданного оператором: {actual} вместо {intended}. ' +
                    'Так бывает, когда балансер поднимает окно под требовательный запрос клиента, ' +
                    'либо модель поднимали с другими параметрами. Профиль не менялся; вернуть ' +
                    'своё значение можно повторным применением параметров.',
                    { actual: actual, intended: intended });
                tone = 'warn';
            } else if (ctxOverrideDiffers) {
                title = tx('gguf.ctx.runtime_mismatch_title',
                    'Фактическое окно инстанса: {fact}. В runtime-документе записано {rt} — ' +
                    'расхождение: документ не описывает текущий инстанс (после перезагрузки с ' +
                    'другими параметрами он обновляется отдельно). Показываем ФАКТ.',
                    { fact: factCtx, rt: rtCtx });
                tone = 'warn';
            } else {
                title = tx('gguf.ctx.title', 'Суммарное окно контекста') +
                    (perSeq !== null
                        ? tx('gguf.ctx.per_slot_suffix', '; на один слот (клиента): {per}', { per: perSeq })
                        : '');
            }
            flags.push({
                label: 'ctx',
                value: String(ctx) +
                    (perSeq !== null && String(perSeq) !== String(ctx) ? ' (' + perSeq + '/slot)' : '') +
                    (grew ? ' ↑' : '') +
                    (ctxOverrideDiffers ? ' (runtime ' + rtCtx + ')' : ''),
                title: title,
                tone: tone
            });
        }

        const parallel = pick(m.parallel, m.maxSlots, rt.parallel);
        const maxSlots = pick(factOf(m, aliasFields('maxSlots')), factOf(rt, aliasFields('maxSlots')));
        const batched = pick(factOf(m, aliasFields('batchedParallel')), factOf(rt, aliasFields('batchedParallel')));
        // R1101: ручной план слотов — фактическая occupancy классов из /api/models.
        const slotClasses = pick(m.slot_classes, m.slotClasses, rt.slot_classes, rt.slotClasses);
        if (Array.isArray(slotClasses) && slotClasses.length > 0) {
            const slotsLabel = slotClasses.map(function (c) {
                const active = Number(c.active || 0);
                const waiting = Number(c.waiting || 0);
                return String(c.name || '?') + ' ' + active + '/' + Number(c.count || 0) +
                    '@' + Number(c.ctx || 0) + (waiting > 0 ? ' wait ' + waiting : '');
            }).join('; ');
            flags.push({
                label: 'classes',
                value: slotsLabel,
                title: tx('gguf.slot_plan.title',
                    'R1101: ручной план слотов разных окон. Формат: класс занято/всего@окно; wait — очередь.'),
                tone: 'normal'
            });
        }
        const profileEntry = profileEntryFor(m.name || m.model || '', m.path);
        const profileParallel = (profileEntry && Number(profileEntry.parallel) > 0)
            ? Number(profileEntry.parallel) : null;
        if (parallel !== null) {
            let parallelValue = String(parallel) + (maxSlots !== null ? ' (max ' + maxSlots + ')' : '');
            let parallelTone = 'normal';
            let parallelTitle = tx('gguf.parallel.title',
                'Слоты загруженной модели (llama.cpp n_parallel). Это физический предел воркера: ' +
                'он задаётся в профиле модели (parallel) и меняется только перезагрузкой ' +
                '(«Применить (reload)»). Лимит балансера ниже этого числа показывается отдельным ' +
                'чипом admission.');
            if (profileParallel !== null && Number(parallel) !== profileParallel) {
                parallelTone = 'warn';
                parallelValue += tx('gguf.parallel.value_profile',
                    ' (профиль {profile} → нужен reload)', { profile: profileParallel });
                parallelTitle = tx('gguf.parallel.profile_title',
                    'Профиль модели задаёт parallel={profile}, а загруженная модель работает с ' +
                    'parallel={parallel}. Сохранение профиля не меняет уже загруженную модель: ' +
                    'нажмите «Применить (reload)» (или перезагрузите модель).',
                    { profile: profileParallel, parallel: parallel });
            }
            flags.push({
                label: 'parallel',
                value: parallelValue,
                title: parallelTitle,
                tone: parallelTone
            });
        }
        // R927: «слотов по конфигу / обслуживается одновременно». max_slots
        // меньше parallel — это не ошибка загрузки: так выглядит выключенный
        // batched-планировщик (R119). Оператор должен видеть оба числа рядом.
        if (parallel !== null && maxSlots !== null) {
            const configured = Number(parallel);
            const serving = Number(maxSlots);
            let slotsTitle = tx('gguf.slots.title',
                'Слотов по конфигу / обслуживается одновременно: {configured} / {serving}.',
                { configured: configured, serving: serving });
            if (batched === false || serving < configured) {
                slotsTitle += tx('gguf.slots.warn_suffix',
                    ' max_slots меньше parallel: batched-планировщик выключен или не подтвердил ' +
                    'параллельный декод; запросы к модели могут сериализоваться, даже если слоты ' +
                    'заведены.');
            }
            flags.push({
                label: 'slots',
                value: configured + '/' + serving,
                title: slotsTitle,
                tone: (batched === false || serving < configured) ? 'warn' : 'normal'
            });
        }
        // R906.3: отдельный чип допуска балансера. Он НЕ равен parallel: это
        // число запросов, которое балансер реально пропускает (effective), а
        // parallel — физические слоты воркера. Лимит допуска применяется сразу
        // (PUT /limits), без перезагрузки модели; слоты требуют reload.
        const selectedBackend = (state.registeredBackends || []).find(function (b) {
            return b && b.id === state.selectedBackendId;
        });
        if (selectedBackend) {
            const admitted = Number(
                selectedBackend.effectiveMaxConcurrentRequests ||
                selectedBackend.maxConcurrentReqs ||
                selectedBackend.maxConcurrentRequests || 0);
            const slots = Number(selectedBackend.runtimeModelSlots || parallel || 0);
            if (admitted > 0) {
                const limited = slots > 0 && admitted < slots;
                flags.push({
                    label: 'admission',
                    value: slots > 0 ? admitted + '/' + slots : String(admitted),
                    tone: limited ? 'warn' : 'normal',
                    title: (limited
                        ? tx('gguf.admission.title_limited',
                            'Балансер пропускает {admitted} запрос(ов), хотя модель держит {slots} ' +
                            'слота: потенциал раскрыт не полностью. ',
                            { admitted: admitted, slots: slots })
                        : tx('gguf.admission.title', 'Балансер пропускает {admitted} запрос(ов)',
                            { admitted: admitted })) +
                        tx('gguf.admission.title_suffix',
                            '; модель держит {slots} слотов. Лимит допуска применяется сразу, без ' +
                            'перезагрузки модели; слоты модели задаются профилем (parallel) и ' +
                            'требуют «Применить (reload)».',
                            { slots: slots || '?' })
                });
            }
        }

        // ── kv ──────────────────────────────────────────────────────────────
        // R213 (2026-10-21). Раньше здесь стояло `value: kv !== null ? kv : 'f16'`
        // — и это была ДОГАДКА, напечатанная как факт. Живая жалоба оператора:
        // «в настройках стоит q4_0, а в отображении загруженных параметров f16».
        // Причина была не в модели, а в этом рендере: /api/v1/gguf/backends
        // отдавал только name/status/contextSize, kv_cache_type в карточку не
        // приезжал вовсе, и карточка молча подставляла f16.
        //
        // Теперь: (1) балансер присылает факт kv_cache_type (R213), (2) если
        // факта всё же нет — показываем значение ПРОФИЛЯ с явной пометкой
        // «профиль», (3) если и профиля нет — честный прочерк, а не f16.
        const kvFact = pick(factOf(m, aliasFields('kvCacheType')), factOf(rt, aliasFields('kvCacheType')));
        // R692: профиль по ОДНОМУ правилу (см. profileEntryFor) — до правки здесь
        // был второй самодельный список ключей, и он не находил профиль у модели,
        // названной именем файла.
        const kvProfile = (function () {
            const entry = profileEntryFor(m.name || m.model || '', m.path);
            if (!entry) return null;
            const v = entry.kvCacheType || entry.kv_cache_type;
            return v ? String(v) : null;
        })();
        let kvValue = '—';
        let kvTone = 'warn';
        let kvTitle = tx('gguf.kv.unknown_title',
            'Воркер не сообщил тип KV-cache этого инстанса, и в профиле он не задан: действует ' +
            'умолчание llama.cpp (f16). Задайте тип в блоке «можно задать» ниже — он применится ' +
            'при следующей загрузке/перезагрузке.');
        if (kvFact !== null) {
            kvValue = String(kvFact);
            kvTone = 'normal';
            kvTitle = tx('gguf.kv.fact_title', 'Тип KV-cache загруженного инстанса (факт из воркера)');
        } else if (kvProfile) {
            kvValue = tx('gguf.kv.profile_value', '{profile} (профиль)', { profile: kvProfile });
            kvTone = 'warn';
            kvTitle = tx('gguf.kv.profile_title',
                'Воркер не сообщил тип KV-cache инстанса. Показано значение ПРОФИЛЯ {profile}: ' +
                'оно применится при следующей загрузке/перезагрузке модели. Если инстанс ' +
                'поднимался до появления профиля, фактически может быть f16.',
                { profile: kvProfile });
        }
        flags.push({
            label: 'kv',
            value: kvValue,
            title: kvTitle,
            tone: kvTone
        });

        // R162 (2026-10-17): слои и n_layers берём у ИНСТАНСА, runtime-документ —
        // только запасной источник (см. разбор у ctx).
        //
        // ПРО device_layers_exact. Воркер отдаёт ТОЧНУЮ раскладку по устройствам
        // (device_layers_exact: [{device:'CUDA0',count:42},{device:'CPU',count:1}]),
        // и она ГЛАВНЕЕ полей gpu_layers/numGpuLayers: наблюдалось, что чип показывал
        // «gpu_layers=0/42 — модель целиком на CPU» при фактических 42/42 на GPU
        // (живой стенд 2026-10-17). Такое предупреждение — ложь, которая отправляет
        // оператора искать несуществующую проблему.
        const gpuFromDevices = (function () {
            const arr = factOf(m, aliasFields('deviceLayersExact'));
            if (!arr || !arr.length) return null;
            let sum = 0;
            for (let i = 0; i < arr.length; i++) {
                const d = arr[i] || {};
                const dev = String(d.device || '');
                if (!dev || dev.toUpperCase() === 'CPU') continue;
                sum += Number(d.count) || 0;
            }
            return sum > 0 ? sum : null;
        })();
        const gpu = pick(gpuFromDevices, factOf(m, aliasFields('gpuLayers')), factOf(rt, aliasFields('gpuLayers')));
        const layers = pick(factOf(m, aliasFields('nLayers')), factOf(rt, aliasFields('nLayers')));
        if (gpu !== null) {
            const gpuNum = Number(gpu);
            const layersNum = layers !== null ? Number(layers) : 0;
            let tone = 'normal';
            if (gpuNum === 0) tone = 'warn';
            else if (layersNum > 0 && gpuNum > 0 && gpuNum < layersNum) tone = 'warn';
            // R158 (2026-10-16): ЯВНАЯ подпись частичной выгрузки.
            //
            // Живой факт: карточка просит numGpuLayers=-1 («все слои»), а memfit
            // поднимает модель частично — наблюдалось 19 из 42 и 10 из 42. Чип показывал
            // только «19/42» с предупреждающим тоном, и оператор не видел, ЧТО осталось
            // в RAM и почему. Теперь это сказано словами.
            const partial = layersNum > 0 && gpuNum > 0 && gpuNum < layersNum;
            const inRam = partial ? (layersNum - gpuNum) : 0;
            flags.push({
                label: 'gpu_layers',
                value: layersNum > 0
                    ? gpuNum + '/' + layersNum +
                      (partial ? tx('gguf.gpu_layers.ram_suffix', ' (в RAM {n})', { n: inRam }) : '')
                    : String(gpuNum),
                title: gpuNum === 0
                    ? tx('gguf.gpu_layers.cpu_title', 'Модель целиком на CPU — генерация будет очень медленной')
                    : (partial
                        ? tx('gguf.gpu_layers.partial_title',
                            'Частичная выгрузка: на GPU {gpu} слоёв из {layers}, остальные {ram} — ' +
                            'в RAM. Так memfit подгоняет модель под свободную память: numGpuLayers ' +
                            'задаёт НАМЕРЕНИЕ, а фактическое число слоёв зависит от памяти.',
                            { gpu: gpuNum, layers: layersNum, ram: inRam })
                        : tx('gguf.gpu_layers.title', 'Сколько слоёв модели на GPU (из общего числа слоёв)')),
                tone: tone
            });
        }

        const fa = pick(factOf(m, aliasFields('flashAttn')), factOf(rt, aliasFields('flashAttn')));
        if (fa !== null) {
            const faNum = Number(fa);
            flags.push({
                label: 'flash_attn',
                value: faNum === 1 ? 'on' : (faNum === 0 ? 'off' : 'auto'),
                title: tx('gguf.flash_attn.title', 'Flash attention: auto = решает llama.cpp по архитектуре GPU'),
                tone: 'normal'
            });
        }

        const mmap = pick(factOf(m, aliasFields('useMmap')), factOf(rt, aliasFields('useMmap')));
        if (mmap !== null) {
            flags.push({
                label: 'mmap',
                value: mmap ? 'on' : 'off',
                title: tx('gguf.mmap.title', 'use_mmap: отображение весов файла в память'),
                tone: 'normal'
            });
        }

        // reasoning_enabled — то самое поле, которое показывает, «применилась ли
        // галочка размышлений» из профиля/WebUI (см. /api/models на cppworker).
        // R933: раскладка/блокировка как факт загрузки. Раньше split_mode и
        // main_gpu были только НАМЕРЕНИЕМ в форме настроек бэкенда, а
        // tensor_split не показывался нигде; разбор «RPC-узел не поехал»
        // приходилось делать по docker logs.
        const splitMode = pick(factOf(m, aliasFields('splitMode')), factOf(rt, aliasFields('splitMode')));
        if (splitMode !== null) {
            const sm = Number(splitMode);
            const smLabel = sm === -1 ? 'default (LAYER)'
                : (sm === 0 ? 'NONE' : (sm === 1 ? 'LAYER' : (sm === 2 ? 'ROW' : (sm === 3 ? 'TENSOR' : String(splitMode)))));
            flags.push({
                label: 'split_mode',
                value: smLabel,
                title: tx('gguf.split_mode.title', 'llama.cpp split_mode: -1=default (LAYER), 0=NONE, 1=LAYER, 2=ROW, 3=TENSOR'),
                tone: 'normal'
            });
        }
        const mainGpu = pick(factOf(m, aliasFields('mainGpu')), factOf(rt, aliasFields('mainGpu')));
        if (mainGpu !== null) {
            flags.push({
                label: 'main_gpu',
                value: String(mainGpu),
                title: tx('gguf.main_gpu.title', 'Главное устройство раскладки (main_gpu)'),
                tone: 'normal'
            });
        }
        const mlock = pick(factOf(m, aliasFields('useMlock')), factOf(rt, aliasFields('useMlock')));
        if (mlock !== null) {
            flags.push({
                label: 'mlock',
                value: mlock ? 'on' : 'off',
                title: tx('gguf.mlock.title', 'use_mlock: блокировка страниц весов в RAM'),
                tone: 'normal'
            });
        }
        const tensorSplit = pick(factOf(m, aliasFields('tensorSplit')), factOf(rt, aliasFields('tensorSplit')));
        if (tensorSplit !== null) {
            const tsValue = Array.isArray(tensorSplit) ? tensorSplit.join(', ') : String(tensorSplit);
            flags.push({
                label: 'tensor_split',
                value: tsValue,
                title: tx('gguf.tensor_split.title', 'Доли tensor_split по устройствам раскладки'),
                tone: 'normal'
            });
        }

        const reasoning = pick(m.reasoningEnabled, rt.reasoning_enabled,
            (m.capabilities ? m.capabilities.reasoning : null));
        if (reasoning !== null && reasoning !== undefined) {
            const on = reasoning === true || reasoning === 'true';
            flags.push({
                label: 'reasoning',
                value: on ? 'on' : 'off',
                title: on
                    ? tx('gguf.reasoning.on_title',
                        'Размышления включены: промпт получает thinking-инструкцию, рассуждение отделяется от ответа')
                    : tx('gguf.reasoning.off_title',
                        'Размышления выключены (галочка «Enable reasoning» в настройках модели снята)'),
                tone: on ? 'ok' : 'off'
            });
        }

        if (batched !== null) {
            flags.push({
                label: 'batched',
                value: batched ? 'on' : 'off',
                title: tx('gguf.batched.title', 'Один llama_decode на несколько сессий (true parallel inference)'),
                tone: batched ? 'ok' : 'off'
            });
        }

        // R463-R465 (2026-11-06): сколько токенов ответа реально разрешено ЭТОЙ
        // модели, если клиент не прислал num_predict, и до какого потолка воркер
        // может поднять бюджет сам.
        //
        // ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «num_predict в env выставлен, а в WebUI его
        // значения не увидеть». До этой правки число не доезжало: воркер отдаёт
        // default_num_predict/output_budget_ceiling в runtime, балансер декодирует
        // ответ в свою структуру и пересобирает его для WebUI — без этих полей
        // они терялись (ровно класс R134).
        const npDefault = pick(factOf(rt, aliasFields('defaultNumPredict')),
            factOf(m, aliasFields('defaultNumPredict')));
        const npCeiling = pick(factOf(rt, aliasFields('outputBudgetCeiling')),
            factOf(m, aliasFields('outputBudgetCeiling')));
        if (npDefault !== null || npCeiling !== null) {
            const npValue = (npDefault !== null ? String(npDefault) : '?') +
                (npCeiling !== null
                    ? tx('gguf.num_predict.ceiling_suffix', ' (потолок {ceiling})', { ceiling: npCeiling })
                    : '');
            flags.push({
                label: 'num_predict',
                value: npValue,
                title: tx('gguf.num_predict.title',
                    'Бюджет ответа без клиентского num_predict/max_tokens: {default}{ceiling}. ' +
                    'Клиентский num_predict важнее и не понижается; явный max_output_tokens может ' +
                    'поднять бюджет до потолка.',
                    {
                        default: npDefault !== null
                            ? tx('gguf.num_predict.default_known', '{value} токенов', { value: npDefault })
                            : tx('gguf.num_predict.default_unknown', 'неизвестен'),
                        ceiling: npCeiling !== null
                            ? tx('gguf.num_predict.ceiling_clause',
                                '; выше {ceiling} воркер не поднимает (CPPWORKER_MAX_N_PREDICT)',
                                { ceiling: npCeiling })
                            : ''
                    }),
                tone: 'normal'
            });
        }

        const quant = pick(m.quantization);
        if (quant !== null) {
            flags.push({label: 'quant', value: String(quant),
                title: tx('gguf.quant.title', 'Квантование весов'), tone: 'normal'});
        }

        // R118: пометки раскладки слоёв (узел-донор, слои по устройствам, канал).
        buildLayoutFlags(m, state.rpcLayout).forEach(function (f) { flags.push(f); });

        // R182 (2026-10-19): РАСКЛАДКА НЕ ПРИМЕНИЛАСЬ - отдельный чип.
        //
        // ЗАЧЕМ. Воркер отдаёт факт сверки «переданные серверы vs фактическая
        // раскладка слоёв» (layout_degraded + причина, R176). До этой правки факт
        // жил только в API и логах: оператор видел «gpu_layers=42/43» на одной карте,
        // не понимал, почему вторая машина простаивает, и узнавал о деградации по
        // скорости. Причина приходит с сервера, поэтому и подпись берём оттуда.
        const degraded = factOf(m, aliasFields('layoutDegraded')) === true
            || factOf(rt, aliasFields('layoutDegraded')) === true;
        if (degraded) {
            const why = pick(factOf(m, aliasFields('layoutDegradedReason')),
                factOf(rt, aliasFields('layoutDegradedReason')));
            flags.push({
                label: _('gguf.layout_degraded', 'раскладка'),
                value: _('gguf.layout_degraded_value', 'НЕ применена'),
                title: why || _('gguf.layout_degraded_hint',
                    'Узлы раскладки переданы в загрузку, но ни один не стал устройством ' +
                    'модели: слои остались на локальных устройствах. Проверьте доступность ' +
                    'узла и повторите применение профиля.'),
                tone: 'warn'
            });
        }

        return flags;
    }

    function renderLoadingCard(lm) {
        // R395: у ошибки время уже не идёт — растущий счётчик выглядел как
        // бесконечная загрузка (жалоба: счётчик висит после загрузки модели).
        const isError = lm.state === 'error';
        const startedAt = lm.loadingStartedAt ? new Date(lm.loadingStartedAt).getTime() : Date.now();
        const elapsedMs = (lm.elapsedMs && lm.elapsedMs > 0) ? lm.elapsedMs : (Date.now() - startedAt);
        const elapsedSec = Math.max(0, Math.floor(elapsedMs / 1000));
        const elapsedLabel = elapsedSec < 60
            ? elapsedSec + 's'
            : Math.floor(elapsedSec / 60) + 'm ' + (elapsedSec % 60) + 's';
        // R936: реальный процент чтения весов от llama.cpp (0..100, -1 =
        // неизвестно). Раньше парсер gguf-load-progress выбрасывал поле, и
        // оператор видел только растущее время.
        const pctNum = Number(lm.loadingProgressPct);
        const pctLabel = (!isError && lm.loadingProgressPct !== undefined && lm.loadingProgressPct !== null &&
            isFinite(pctNum) && pctNum >= 0)
            ? '<span class="gguf-loading-pct" style="margin-left:12px;font-weight:600;">' +
                Utils.escapeHtml(Math.round(pctNum) + '%') + '</span>'
            : '';
        let stateIcon, stateColor, stateText;
        if (isError) {
            stateIcon = 'fa-times-circle';
            stateColor = 'var(--danger, #d9534f)';
            stateText = (_('gguf.load_error_short') || 'Load error');
        } else {
            stateIcon = 'fa-spinner fa-spin';
            stateColor = 'var(--accent, #4a9eff)';
            stateText = (_('gguf.loading_indicator') || 'Loading');
        }
        return '<div class="gguf-loaded-model-item gguf-loaded-model-loading" style="border-left:3px solid ' + stateColor + ';">' +
            '<div class="gguf-loaded-model-name">' +
                '<i class="fas ' + stateIcon + '" style="color:' + stateColor + ';margin-right:6px;"></i>' +
                Utils.escapeHtml(lm.name) +
            '</div>' +
            '<div class="gguf-loaded-model-info">' +
                '<span style="color:' + stateColor + ';">' + stateText + '</span>' +
                (isError ? '' : '<span style="margin-left:12px;">' + (_('gguf.elapsed') || 'Elapsed') + ': ' + elapsedLabel + '</span>') +
                pctLabel +
            '</div>' +
            (lm.error ? '<div class="gguf-loaded-model-info" style="color:var(--danger,#d9534f);font-size:var(--font-size-xs);">' +
                '<i class="fas fa-exclamation-triangle"></i> ' + Utils.escapeHtml(lm.error) +
            '</div>' : '') +
        '</div>';
    }

    // renderLoadedModelCardParts — R909 follow-up: загруженная карточка
    // раскладывается на body (всё до <details>) и стабильный редактор. Modern
    // shell рендерит body в display:contents-обёртке, чтобы сохранить flex-
    // раскладку .gguf-loaded-model-item, а редактор держит в постоянном host.
    function renderLoadedModelCardParts(m) {
        const unloadingArr = (state.selectedBackendId && state.unloadingModels && state.unloadingModels[state.selectedBackendId]) || [];
        const name = m.model || m.name || m.path || '-';
        // Ищем runtime-параметры (n_ctx, gpu_layers) этой модели.
        // Ключ ищем по имени или по path, потому что cppworker может вернуть
        // «gemma-4.gguf» а loadedModels — «gemma-4» (без расширения).
        //
        // R66d (2026-09-23): добавлен поиск без расширения .gguf и по basename,
        // потому что карта runtimeModels приходит из
        // /api/v1/cppworker/config/runtime с ключом m.name (без .gguf), а
        // список загруженных моделей балансера может содержать имя файла.
        const rt = lookupRuntimeModel(state.runtimeModels, name, m.path);
        // R83/v67: contextLength — поле, которое реально отдаёт балансер в
        // loadedModels (раньше здесь были только ctxSize/contextSize, поэтому
        // в строке состояния показывался прочерк «ctx_size: -»).
        const ctx = m.ctxSize || m.contextSize || m.contextLength || (rt && rt.context_size) || '-';
        const vram = m.vramBytes ? formatFileSize(m.vramBytes) : (m.vramUsage ? m.vramUsage + ' MB' : '-');
        // Runtime-блок (показываем рядом с default если rt есть).
        // Поля из cppworker: context_size, gpu_layers, batch_size, flash_attn_type,
        // gguf_context_length, n_layers, n_embd, state.
        let rtHtml = '';
        if (rt) {
            const rtCtx = rt.context_size || 0;
            const rtGpu = (rt.gpu_layers !== undefined) ? rt.gpu_layers : null;
            const rtLayers = rt.n_layers || 0;
            const meta = [];
            // R83/v67 (2026-10-02): ctx/gpu_layers/batch/flash_attn/layers/mmap
            // переехали в строку флагов (buildLoadedFlags) — раньше они были
            // здесь, но без kv-cache, параллельности и reasoning, и по строке
            // нельзя было понять, применились ли настройки модели.
            if (rt.gguf_context_length && rt.gguf_context_length !== rtCtx) {
                meta.push('<span title="Max n_ctx per GGUF metadata">gguf_max=' + Utils.escapeHtml(String(rt.gguf_context_length)) + '</span>');
            }
            // R66d: CPU-offload — прямая причина «модель работает медленно,
            // хотя VRAM свободна». cppworker в auto-режиме (gpu_layers=-2)
            // сам уменьшает число слоёв на GPU, если не хватает VRAM под
            // KV-cache. В UI это было не видно: показывались только
            // запрошенные/default-значения, поэтому пользователь не понимал,
            // почему генерация медленная.
            let offloadBadge = '';
            if (rtGpu !== null && rtGpu !== undefined && rtLayers > 0) {
                if (rtGpu === 0) {
                    offloadBadge = '<span class="badge" style="background:rgba(217,83,79,0.2);color:#ff7b76;margin-left:6px;" ' +
                        'title="' + Utils.escapeHtml(_('gguf.cpu_only_title') || 'Модель загружена целиком на CPU (gpu_layers=0) — генерация будет очень медленной') + '">' +
                        (Utils.escapeHtml(_('gguf.cpu_only') || 'CPU only')) + '</span>';
                } else if (rtGpu > 0 && rtGpu < rtLayers) {
                    offloadBadge = '<span class="badge" style="background:rgba(240,173,78,0.2);color:#f0ad4e;margin-left:6px;" ' +
                        'title="' + Utils.escapeHtml(_('gguf.partial_offload_title') || 'Часть слоёв на CPU: слотов на GPU не хватило под выбранный n_ctx/VRAM. Уменьшите n_ctx или kv-cache, чтобы ускорить генерацию') + '">' +
                        (Utils.escapeHtml(_('gguf.partial_offload') || 'CPU offload')) + ': ' + rtGpu + '/' + rtLayers + '</span>';
                }
            }
            if (meta.length > 0 || offloadBadge) {
                rtHtml = '<div class="gguf-loaded-model-info" style="margin-top:4px;display:flex;gap:12px;flex-wrap:wrap;font-family:monospace;font-size:var(--font-size-xs);">' +
                    meta.join('') + offloadBadge +
                    '</div>';
            }
        }
        // Round 26 v0.5.13: busy badge. Если activeQueries > 0, показываем
        // "🔴 Generating (N active)" inline рядом с именем модели.
        const activeCount = (state.activeQueries && state.activeQueries[name]) || 0;
        const busyBadge = activeCount > 0
            ? '<span class="gguf-loaded-busy-badge" style="display:inline-flex;align-items:center;gap:6px;margin-left:8px;padding:2px 8px;background:rgba(217,83,79,0.15);color:#ff7b76;border-radius:10px;font-size:var(--font-size-xs);font-weight:600;" title="' + (_('gguf.busy_badge_title') || 'Active generations') + '">' +
                '<span style="display:inline-block;width:6px;height:6px;background:#ff7b76;border-radius:50%;animation:gguf-pulse 1.2s infinite;"></span>' +
                (_('gguf.busy_badge') || 'Generating') + ' (' + activeCount + ' ' + (_('gguf.active_short') || 'active') + ')' +
                '<button class="btn btn-xs gguf-cancel-gen-btn" data-model-name="' + Utils.escapeHtml(name) + '" ' +
                        'style="margin-left:4px;padding:1px 8px;font-size:var(--font-size-xs);line-height:1.4;background:#d9534f;color:#fff;border:none;border-radius:8px;cursor:pointer;" ' +
                        'title="' + (_('gguf.cancel_generation') || 'Cancel active generation') + '">' +
                    '<i class="fas fa-times"></i> ' + (_('common.cancel') || 'Cancel') +
                '</button>' +
              '</span>'
            : '';
        // R927: окно на клиента меньше 1024 токенов — почти всегда ошибка
        // «contextLength и есть окно на клиента». Раньше предупреждение жило
        // только в настройках по умолчанию; в карточке его не было.
        const perSeqVal = (m && m.context_per_seq !== undefined && m.context_per_seq !== null && m.context_per_seq !== '')
            ? m.context_per_seq
            : ((m && m.contextPerSeq !== undefined && m.contextPerSeq !== null && m.contextPerSeq !== '')
                ? m.contextPerSeq
                : ((rt && rt.context_per_seq !== undefined && rt.context_per_seq !== null && rt.context_per_seq !== '')
                    ? rt.context_per_seq : null));
        const perSeqNum = Number(perSeqVal);
        const lowPerSlotHtml = (perSeqVal !== null && isFinite(perSeqNum) && perSeqNum > 0 && perSeqNum < 1024)
            ? '<div class="gguf-low-per-slot" style="margin-top:4px;font-size:var(--font-size-xs);color:var(--warning,#d29922);">' +
                Utils.escapeHtml(_('settings.load_defaults.low_per_slot',
                    'Внимание: на каждого клиента приходится меньше 1024 токенов — это окно делится между слотами (n_ctx / параллельные слоты). Чтобы дать 16K каждому при 2 слотах, задайте суммарное окно 32768 или укажите «окно на клиента».')) +
              '</div>'
            : '';
        // R83/v67 (2026-10-02): строка состояния со ВСЕМИ флагами модели.
        const flags = buildLoadedFlags(m, rt);
        const flagsHtml = flags.length > 0
            ? '<div class="gguf-loaded-model-flags" style="margin-top:4px;display:flex;gap:8px;flex-wrap:wrap;font-family:monospace;font-size:var(--font-size-xs);">' +
                flags.map(function (f) {
                    const color = f.tone === 'ok' ? '#5cb85c'
                        : (f.tone === 'warn' ? '#f0ad4e'
                        : (f.tone === 'off' ? 'var(--text-muted)' : 'var(--text-secondary)'));
                    return '<span class="gguf-flag" style="color:' + color + ';padding:1px 6px;background:var(--bg-tertiary);border-radius:6px;" ' +
                        'title="' + Utils.escapeHtml(f.title) + '">' +
                        Utils.escapeHtml(f.label) + '=' + Utils.escapeHtml(f.value) + '</span>';
                }).join('') +
              '</div>'
            : '';
        const unloading = unloadingArr.some(function(item) {
            const want = String(item.handle || item.name || '');
            return want && (want === String(m.handle || '') || want === name);
        });
        // R119 (пункт 4): рядом со значениями показываем ИСТОЧНИК каждого
        // параметра загрузки — иначе «настройки применились?» остаётся догадкой.
        const sourcesHtml = renderParamSources(m.parameters || (rt && rt.parameters), state.loadDefaults);
        const bodyHtml = '<div class="gguf-loaded-model-name">' + Utils.escapeHtml(name) + busyBadge + '</div>' +
            '<div class="gguf-loaded-model-info">' +
                '<span>' + _('gguf.ctx_size') + ': ' + ctx + '</span>' +
                '<span style="margin-left:12px;">VRAM: ' + vram + '</span>' +
            '</div>' +
            flagsHtml +
            lowPerSlotHtml +
            sourcesHtml +
            '<div class="gguf-loaded-sampling-recs">' + samplingRecommendationsLineR1092(name, m && m.path) + '</div>' +
            rtHtml +
            // Выгружается: кнопка «Выгрузить» заменяется на состояние с
            // таймером. Так оператор видит, что команда принята и работа
            // идёт, а не нажимает кнопку повторно (второй unload вернул бы
            // «model not found»).
            (unloading
                ? '<div class="gguf-loaded-model-unloading-inline" style="display:flex;align-items:center;gap:8px;margin-top:6px;font-size:var(--font-size-xs);color:var(--warning, #e0a030);">' +
                    '<i class="fas fa-spinner fa-spin"></i>' +
                    '<span>' + Utils.escapeHtml(_('gguf.unloading', 'Выгружается…')) + '</span>' +
                    '<span style="color:var(--text-muted);">' + Utils.escapeHtml(_('gguf.elapsed', 'Прошло')) + ': ' +
                        formatElapsedShort(unloadingElapsedMs(unloadingArr.filter(function(item) {
                            const want = String(item.handle || item.name || '');
                            return want === String(m.handle || '') || want === name;
                        })[0])) + '</span>' +
                  '</div>'
                : '<button class="btn btn-sm btn-danger gguf-unload-btn" data-admin-only data-handle="' + Utils.escapeHtml(m.handle || name) + '">' +
                    '<i class="fas fa-stop"></i> ' + _('gguf.unload_model') +
                  '</button>') +
            donorContributionHtml(m);
        const summaryHtml = '<i class="fas fa-sliders"></i> ' +
            Utils.escapeHtml(_('gguf.mp_open_loaded', 'Параметры модели — изменить и применить'));
        const editorHtml = renderModelParamsEditor(name, loadedParamsFor(m, rt), {
            source: 'loaded', model: m, runtime: rt,
        });
        const html = '<div class="gguf-loaded-model-item">' + bodyHtml +
            // R126 (пункт 5): параметры загруженной модели можно раскрыть,
            // изменить и применить — модель уйдёт в перезагрузку. Значения
            // предзаполняем тем, что известно о загруженном инстансе.
            '<details class="gguf-mp-acc" data-model-acc="' + Utils.escapeHtml(name) + '">' +
                '<summary class="gguf-mp-summary">' + summaryHtml + '</summary>' +
                editorHtml +
            '</details>' +
        '</div>';
        return {
            key: name + '|' + String(m.handle || m.path || ''),
            name: name,
            bodyHtml: bodyHtml,
            summaryHtml: summaryHtml,
            editorHtml: editorHtml,
            html: html,
        };
    }

    function renderLoadedModernData() {
        const models = state.loadedModels || [];
        const loadingArr = (state.selectedBackendId && state.loadingModels && state.loadingModels[state.selectedBackendId]) || [];
        const unloadingArr = (state.selectedBackendId && state.unloadingModels && state.unloadingModels[state.selectedBackendId]) || [];
        // Выгружаемые, которых УЖЕ нет в списке загруженных: cppworker удаляет
        // запись из реестра в начале выгрузки, поэтому карточка нужна отдельно —
        // иначе в момент самой долгой операции (FreeModel) на экране не было бы
        // вообще ничего.
        const unloadingStandalone = unloadingArr.filter(function(item) {
            const want = String(item.handle || item.name || '');
            return !models.some(function(m) {
                return String(m.handle || m.model || m.name || '') === want;
            });
        });
        if (models.length === 0 && loadingArr.length === 0 && unloadingArr.length === 0) {
            return {
                emptyHtml: '<div class="gguf-empty-state">' +
                    '<div class="empty-icon"><i class="fas fa-brain"></i></div>' +
                    '<div>' + _('gguf.no_loaded_models') + '</div>' +
                '</div>',
                unloadingHtml: '',
                loadingHtml: '',
                cards: [],
            };
        }
        const loadingHtml = loadingArr.map(renderLoadingCard).join('');
        const unloadingHtml = unloadingStandalone.map(function(item) { return renderUnloadingCard(item); }).join('');
        return {
            emptyHtml: '',
            unloadingHtml: unloadingHtml ? '<div class="gguf-loaded-unloading-block">' + unloadingHtml + '</div>' : '',
            loadingHtml: loadingHtml ? '<div class="gguf-loaded-loading-block">' + loadingHtml + '</div>' : '',
            cards: models.map(renderLoadedModelCardParts),
        };
    }

    function renderLoadedPane() {
        const data = renderLoadedModernData();
        if (data.emptyHtml) return data.emptyHtml;
        return data.unloadingHtml + data.loadingHtml + data.cards.map(function (c) { return c.html; }).join('');
    }


        return {
            renderModelsPane: renderModelsPane,
            renderModelsModernData: renderModelsModernData,
            // R628/R909: ключ панели loaded остаётся в detail-render; сама
            // отрисовка карточек/состояний — здесь, рядом с models.
            renderLoadedPane: renderLoadedPane,
            renderLoadedModernData: renderLoadedModernData,
            renderLocalModelCardParts: renderLocalModelCardParts,
            samplingRecommendationsLineR1092: samplingRecommendationsLineR1092,
            exactLayerPlanJS: exactLayerPlanJS,
            deriveLayerPlanJS: deriveLayerPlanJS,
            firstLayerFrom: firstLayerFrom,
            buildLayoutFlags: buildLayoutFlags,
            buildParamSources: buildParamSources,
            renderParamSources: renderParamSources,
            buildLoadedFlags: buildLoadedFlags,
            // R708: раскладка KV в карточке модели на диске (чистые функции —
            // их проверяет node-тест webui/tests/gguf-kv-plan-r708.test.js).
            kvPlanFacts: kvPlanFacts,
            kvPlanLineText: kvPlanLineText,
            kvPlanLineTitle: kvPlanLineTitle,
            renderKVPlanLine: renderKVPlanLine,
            PARAM_SOURCE_LABELS: PARAM_SOURCE_LABELS,
            PARAM_SOURCE_HINTS: PARAM_SOURCE_HINTS
        };
    };
})();
