/**
 * cppworker-params.js — Per-Model Profile manager для настроек llama.cpp
 * OllamaLegion WebUI (Session 15 — Q3 W3-4 «Models tab gaps» sub-task «Model profiles UI»)
 *
 * Возможности:
 *  - GET    /api/v1/cppworker/model-profiles         — список всех профилей
 *  - GET    /api/v1/cppworker/model-profiles/{name}  — профиль одной модели
 *  - PUT    /api/v1/cppworker/model-profiles/{name}  — создать/обновить
 *  - DELETE /api/v1/cppworker/model-profiles/{name}  — удалить
 *  - POST   /api/v1/cppworker/model-profiles/{name}/apply — save + reload
 *
 * UI:
 *  - список профилей с метаданными (modelName, contextLength, notes, reasoning)
 *  - wizard с пресетами 4K/8K/16K/32K/64K/128K/256K/Custom
 *  - slider 256..262144 (для gemma-4 — 256K)
 *  - advanced секция: flash_attn / numa / use_mmap (флажки с 3 состояниями inherit/on/off)
 *  - per-model timeouts УБРАНЫ из формы (R106c): работа идёт по состоянию
 *  - reload progress modal с шагами и результатом по бэкендам
 *  - refresh button рядом со списком
 *
 * Использует:
 *   - window.Api.cppworkerModelProfiles — для HTTP (Q3 W3-4 Session 15)
 *   - window.I18N.t — для переводов (fallback на ru-текст)
 *   - window.showToast — для уведомлений (если есть, иначе alert)
 */
(function () {
    'use strict';

    const PROFILES = window.Api && window.Api.cppworkerModelProfiles;
    // R83 (2026-09-30): «доступные настройки загрузки» + список моделей в папке.
    const LOAD_DEFAULTS = window.Api && window.Api.cppworkerLoadDefaults;
    const ACTIVE_QUERIES = window.Api && window.Api.cppworkerActiveQueries;
    const APPLY_PROGRESS = window.Api && window.Api.cppworkerApplyProgress;
    const I18N = window.I18N || { t: (k, def) => def || k };
    // R1103: I18N.t в этом WebUI принимает (key, params), а старый стиль
    // модуля — (key, fallback). Для новых строк с {vars} нужен явный helper:
    // сначала перевод с параметрами, при отсутствии ключа — fallback с подстановкой.
    function translate(key, fallback, vars) {
        var out = '';
        try {
            out = I18N && typeof I18N.t === 'function' ? I18N.t(key, vars) : '';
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

    // Пресеты contextLength (в токенах)
    const CTX_PRESETS = [
        { label: '4K',   value: 4096 },
        { label: '8K',   value: 8192 },
        { label: '16K',  value: 16384 },
        { label: '32K',  value: 32768 },
        { label: '64K',  value: 65536 },
        { label: '128K', value: 131072 },
        { label: '256K', value: 262144 },
        { label: 'Custom', value: 0 }
    ];
    const CTX_MIN = 256;
    const CTX_MAX = 262144; // 256K — для gemma-4

    // R909 follow-up: черновик мастера per-model профиля по ключу сущности
    // (модель или '__new__'). Поля читаются/пишутся generic-обходом по id,
    // включая поля advanced-секции (wizAdv_*). Сохранение/отмена чистят черновик.
    const WIZARD_DRAFT_PREFIX = 'cppWorker.profileWizardDraft.';

    function wizardDraftKey(isNew, name) {
        return WIZARD_DRAFT_PREFIX + (isNew ? '__new__' : String(name || ''));
    }

    function wizardDraftUI() {
        return (typeof window !== 'undefined' && window.UIState) || null;
    }

    function collectWizardDraft(overlay) {
        const fields = {};
        if (!overlay || typeof overlay.querySelectorAll !== 'function') return fields;
        const nodes = overlay.querySelectorAll('input[id],select[id],textarea[id]');
        Array.prototype.forEach.call(nodes || [], function (el) {
            if (!el || !el.id) return;
            if (el.type === 'checkbox' || el.type === 'radio') fields[el.id] = !!el.checked;
            else fields[el.id] = el.value === null || el.value === undefined ? '' : String(el.value);
        });
        return fields;
    }

    function saveWizardDraft(overlay, key) {
        const ui = wizardDraftUI();
        if (!ui || typeof ui.setJSON !== 'function') return;
        try { ui.setJSON(key, collectWizardDraft(overlay)); } catch (e) { /* UI-state не критичен */ }
    }

    function restoreWizardDraft(overlay, key) {
        const ui = wizardDraftUI();
        if (!ui || typeof ui.getJSON !== 'function' || !overlay) return false;
        let draft = null;
        try { draft = ui.getJSON(key, null); } catch (e) { return false; }
        if (!draft || typeof draft !== 'object' || Array.isArray(draft)) return false;
        const nodes = overlay.querySelectorAll('input[id],select[id],textarea[id]');
        let changed = false;
        Array.prototype.forEach.call(nodes || [], function (el) {
            if (!el || !el.id || !Object.prototype.hasOwnProperty.call(draft, el.id)) return;
            const value = draft[el.id];
            if (el.type === 'checkbox' || el.type === 'radio') {
                const checked = !!value;
                if (!!el.checked !== checked) { el.checked = checked; changed = true; }
                return;
            }
            const next = value === null || value === undefined ? '' : String(value);
            if (el.tagName === 'SELECT' && el.options && el.options.length) {
                const exists = Array.prototype.some.call(el.options, function (o) {
                    return String(o.value) === next;
                });
                if (!exists) return;
            }
            if (String(el.value) !== next) { el.value = next; changed = true; }
        });
        return changed;
    }

    function clearWizardDraft(key) {
        const ui = wizardDraftUI();
        if (!ui || typeof ui.remove !== 'function') return;
        try { ui.remove(key); } catch (e) { /* ignore */ }
    }

    // R106c (2026-10-12): ЗДЕСЬ БЫЛИ функции estimateStreamTimeoutGB /
    // estimateIdleTimeoutGB / getModelSizeBytesForName и константы TIMEOUT_MIN/MAX.
    // Они существовали только для подсказок и автозаполнения per-model ТАЙМАУТОВ,
    // а сами поля таймаутов убраны из формы по договорённости с оператором:
    // работа идёт ПО СОСТОЯНИЮ (загрузка → готово → ошибка), а не по «эфимерному
    // времени». Таймаут ничего не гарантирует, зато молча обрывает длинную
    // генерацию; при ошибке UI реагирует сразу, а не ждёт N секунд.

    // Max gpu layers (верхний предел для slider/number).
    // -2 = AUTO (Round 23, 2026-08-04): cppworker auto-рассчитывает на основе
    //      modelSize, availableVRAM, requestedNCtx. Подробнее cmd/cppworker/inference.go.
    // -1 = все слои на GPU (требует больше VRAM)
    //  0 = CPU-only (модель целиком в RAM через mmap, медленно)
    //  N = явное число слоёв на GPU (1..200)
    const GPU_LAYERS_MIN = -2;
    const GPU_LAYERS_MAX = 200;
    const BATCH_SIZE_MIN = 0;
    const BATCH_SIZE_MAX = 4096;

    /**
     * Загрузить список профилей и отрендерить в #cppProfilesList.
     *
     * R83 (2026-09-30): вместе с профилями рисуем два новых блока —
     *   * #cppLoadDefaults  — «настройки по умолчанию для новых моделей»
     *     (редактируемый конфиг инициализации + источник каждого значения);
     *   * #cppModelCatalog  — модели, лежащие в папке (в том числе ещё не
     *     загруженные) с эффективными настройками и кнопкой «Настроить».
     */
    async function loadAndRender() {
        // R691: сначала возвращаем последнее отрисованное (пересборка панели не
        // должна показывать заглушку), затем догружаем свежее.
        paintCachedBlocks();
        const listEl = document.getElementById('cppProfilesList');
        if (!listEl) return;

        const C = asyncCache();
        const ticket = C ? C.begin('cppProfiles', {}) : null;
        if (C && !ticket) {
            // Список профилей уже запрашивается. Блоки дефолтов/каталога всё
            // равно догружаем: у них свои тикеты.
            loadAndRenderDefaults();
            loadAndRenderCatalog();
            return;
        }
        if (cacheRead('cppProfiles') === undefined) {
            listEl.innerHTML = '<div class="loading">' + (I18N.t('common.loading', 'Загрузка...')) + '</div>';
        }

        try {
            const data = await PROFILES.list();
            if (C) {
                if (ticket ? !C.commit(ticket, data) : false) return; // ответ устарел
                if (!ticket) C.write('cppProfiles', data);
                if (!stillCurrent(C, ticket, 'cppProfiles')) return; // сменился контекст
            }
            // R691: тот же «не моргать» — если ответ не изменил разметку, DOM
            // списка не пересоздаётся (проверено замером: лишняя подмена при
            // неизменном ответе давала «моргание» кнопок профилей).
            paintInto(listEl, data, function (node, d) {
                renderProfiles((d && d.models) || {}, node);
            });
        } catch (e) {
            if (C && ticket) C.abort(ticket);
            // Есть что показать — ошибка не затирает последнюю картинку, но
            // блоки дефолтов/каталога всё равно догружаются (у них свои ошибки).
            if (cacheRead('cppProfiles') === undefined) {
                listEl.innerHTML = '<div class="cpp-profiles-empty">' + escapeHtml(e.message || String(e)) + '</div>';
            }
        }

        // Блоки ниже независимы: их падение не должно ломать список профилей.
        loadAndRenderDefaults();
        loadAndRenderCatalog();
    }

    // ----- Настройки по умолчанию для новых моделей -----

    // R106b (2026-10-12): блок ищется и по id (страница «Настройки»), и по
    // data-role. ЗАЧЕМ: те же блоки нужны на странице GGUF во вкладке настроек
    // бэкенда (там оператор и настраивает загрузку). Дублировать id нельзя —
    // document.getElementById вернул бы первый (скрытый) и блок молча не
    // отрисовался бы; поэтому второе размещение помечается data-role.
    function findTargets(id, role) {
        const out = [];
        const byId = document.getElementById(id);
        if (byId) out.push(byId);
        if (document.querySelectorAll) {
            const list = document.querySelectorAll('[data-role="' + role + '"]') || [];
            for (let i = 0; i < list.length; i++) {
                if (list[i] && out.indexOf(list[i]) === -1) out.push(list[i]);
            }
        }
        return out;
    }

    // ----- R691 (2026-11-23): блоки переживают пересборку панели ---------------
    //
    // ЖИВАЯ ЖАЛОБА (из отчёта R689, подтверждена замером на r690): при реальном
    // изменении данных правая панель GGUF пересобирается, и ТРИ блока этого
    // модуля снова оказываются заглушкой «Загрузка…» — потому что рисуются они
    // ПОСЛЕ панели по ответам API, а пересборка их разметку уничтожает.
    // Замер ДО правки: 2 блока в заглушке сразу после пересборки, 0 фоновых
    // запросов за 20 с, содержимое не вернулось; высота панели 4268 → 1935 px.
    //
    // ЧТО ИЗМЕНЕНО. Последний успешно отрисованный ОТВЕТ каждого блока кладётся
    // в общий кэш страницы (js/modules/gguf-async-cache.js) и подставляется
    // обратно из него сразу после пересборки. Заглушка ставится только если в
    // этом контексте (страница+бэкенд+вкладка) данных ещё не было — требование
    // «Загрузка… только там, где данных ни разу не было». Устаревший ответ не
    // применяется: перед запросом берётся тикет (`begin`), после ответа —
    // `commit`; если пока запрос шёл, кэш инвалидировали или начался новый
    // запрос, ответ отбрасывается.
    function asyncCache() {
        return (typeof window !== 'undefined' && window.GgufAsyncCache) || null;
    }

    /** cacheRead — последнее содержимое блока (мост: и помеченное устаревшим). */
    function cacheRead(kind) {
        const C = asyncCache();
        if (!C || typeof C.read !== 'function') return undefined;
        const fresh = C.read(kind, {});
        if (fresh !== undefined) return fresh;
        return C.read(kind, {}, { allowStale: true });
    }

    /**
     * paintInto — нарисовать блок из данных, не трогая DOM, если разметка та же.
     *
     * Сравнение делает setRendered: рендерер блока навешивает обработчики на
     * СВОИ узлы, поэтому нельзя рисовать «в никуда» и вставлять готовый HTML —
     * кнопки «Изменить»/«Настроить» перестали бы работать. Два прохода
     * (detached div → сравнение → живой узел) стоят дешевле одного мигания.
     */
    function paintInto(el, data, renderFn) {
        const C = asyncCache();
        if (!el || typeof renderFn !== 'function') return false;
        if (C && typeof C.setRendered === 'function') {
            return C.setRendered(el, function (node) { renderFn(node, data); });
        }
        renderFn(el, data);
        return true;
    }

    /**
     * paintCachedBlocks — мгновенно вернуть содержимое всех трёх блоков из кэша.
     *
     * Вызывается и после пересборки панели (через restore в refresh-модуле), и
     * перед каждой перезагрузкой данных: пока идёт сеть, оператор видит
     * последнее отрисованное, а не заглушку.
     *
     * @returns {number} сколько блоков получило содержимое.
     */
    function paintCachedBlocks() {
        const C = asyncCache();
        if (!C || typeof C.read !== 'function') return 0;
        let painted = 0;
        const profiles = cacheRead('cppProfiles');
        const listEl = document.getElementById('cppProfilesList');
        if (profiles !== undefined && listEl) {
            paintInto(listEl, profiles, function (node, d) {
                renderProfiles((d && d.models) || {}, node);
            });
            painted++;
        }
        const defaults = cacheRead('cppLoadDefaults');
        if (defaults !== undefined) {
            findTargets('cppLoadDefaults', 'cpp-load-defaults').forEach(function (t) {
                paintInto(t, defaults, function (node, d) { renderLoadDefaults(d || {}, node); });
            });
            painted++;
        }
        const catalog = cacheRead('cppModelCatalog');
        if (catalog !== undefined) {
            findTargets('cppModelCatalog', 'cpp-model-catalog').forEach(function (t) {
                paintInto(t, catalog, function (node, d) { renderModelCatalog(d || {}, node); });
            });
            painted++;
        }
        return painted;
    }

    /**
     * invalidateCachedBlocks — после записи данных кэш блоков больше не свежий.
     *
     * R691: «сохранил» значит «показанное устарело». Помечаем записи устаревшими
     * (не стираем): содержимое остаётся на экране, пока идёт запрос, — заглушка
     * на месте только что показанных данных была бы регрессом того же дефекта.
     * Первый же успешный ответ заменяет запись и перерисовывает блок.
     */
    function invalidateCachedBlocks(reason, kinds) {
        const C = asyncCache();
        if (!C || typeof C.invalidate !== 'function') return 0;
        return C.invalidate(reason || 'saved', kinds ? { kinds: kinds } : undefined);
    }

    /**
     * stillCurrent — контекст блока не сменился, пока шёл ответ.
     *
     * ЗАЧЕМ. Оператор мог переключить бэкенд/вкладку, пока запрос был в полёте.
     * commit() отвергает устаревший ответ, но ответ, пришедший в ДРУГОЙ контекст
     * (например, сразу после смены бэкенда), нельзя рисовать в текущую панель:
     * данные описывают другой бэкенд. Рисуем только когда ключ контекста совпадает
     * с тем, в котором запрос начинался.
     */
    function stillCurrent(C, ticket, kind) {
        if (!C || !ticket || typeof C.keyOf !== 'function') return true;
        return C.keyOf(kind, {}) === ticket.key;
    }

    async function loadAndRenderDefaults() {
        const targets = findTargets('cppLoadDefaults', 'cpp-load-defaults');
        if (targets.length === 0) return;
        if (!LOAD_DEFAULTS) {
            targets.forEach(function (t) { t.innerHTML = ''; });
            return;
        }
        const C = asyncCache();
        const ticket = C ? C.begin('cppLoadDefaults', {}) : null;
        if (C && !ticket) return; // уже запрашивается — дубль не нужен
        // Заглушка — ТОЛЬКО если данных ещё ни разу не было (R691).
        if (cacheRead('cppLoadDefaults') === undefined) {
            const loading = '<div class="loading">' + escapeHtml(I18N.t('common.loading', 'Загрузка...')) + '</div>';
            targets.forEach(function (t) { t.innerHTML = loading; });
        }
        try {
            const data = await LOAD_DEFAULTS.get();
            if (C) {
                if (ticket ? !C.commit(ticket, data) : false) return; // ответ устарел
                if (!ticket) C.write('cppLoadDefaults', data);
                if (!stillCurrent(C, ticket, 'cppLoadDefaults')) return; // сменился контекст
            }
            targets.forEach(function (t) {
                paintInto(t, data || {}, function (node, d) { renderLoadDefaults(d, node); });
            });
        } catch (e) {
            if (C && ticket) C.abort(ticket);
            // Есть что показать — ошибка не должна затирать последнюю картинку.
            if (cacheRead('cppLoadDefaults') !== undefined) return;
            const msg = '<div class="cpp-profiles-empty">' + escapeHtml(e.message || String(e)) + '</div>';
            targets.forEach(function (t) { t.innerHTML = msg; });
        }
    }

    function sourceBadge(src) {
        const map = {
            defaultProfile: ['is-default', I18N.t('settings.load_defaults.source_default', 'настройки по умолчанию')],
            'cppworker-env': ['is-env', I18N.t('settings.load_defaults.source_env', 'env контейнера')],
            none: ['is-none', I18N.t('settings.load_defaults.source_none', 'не задано')]
        };
        const [cls, label] = map[src] || map.none;
        return '<span class="cpp-source-badge ' + cls + '">' + escapeHtml(label) + '</span>';
    }

    function fmtValue(key, v) {
        if (v === null || v === undefined || v === '') return '—';
        if (key === 'numGpuLayers') {
            if (v === -2) return 'AUTO';
            if (v === -1) return I18N.t('settings.load_defaults.all_layers', 'все слои');
            if (v === 0) return 'CPU';
        }
        if (key === 'flashAttn') {
            if (v === -1) return 'auto';
            if (v === 0) return 'off';
            if (v === 1) return 'on';
        }
        // R106b (2026-10-12): для reasoning — слова, а не «on/off»: это то
        // значение, которое оператор искал в списке и не находил («галочка не
        // применяется»). Для mmap оставляем прежний компактный on/off.
        if (key === 'enableReasoning') {
            return v ? I18N.t('settings.load_defaults.reasoning_on', 'включено')
                     : I18N.t('settings.load_defaults.reasoning_off', 'выключено');
        }
        if (key === 'useMmap') return v ? 'on' : 'off';
        return String(v);
    }

    const DEFAULTS_FIELDS = [
        ['contextLength', 'settings.load_defaults.field_context_length', 'n_ctx (окно контекста, СУММАРНОЕ)'],
        ['contextPerSlot', 'settings.load_defaults.field_context_per_slot', 'n_ctx на клиента (llama.cpp: n_ctx / слоты)'],
        ['batchSize', 'settings.load_defaults.field_batch_size', 'batch size'],
        ['numGpuLayers', 'settings.load_defaults.field_gpu_layers', 'слоёв на GPU (-1 = все, -2 = AUTO)'],
        ['kvCacheType', 'settings.load_defaults.field_kv_cache', 'KV-cache (f16/q8_0/q4_0)'],
        ['parallel', 'settings.load_defaults.field_parallel', 'параллельных слотов'],
        ['flashAttn', 'settings.load_defaults.field_flash_attn', 'flash attention (-1 = auto)'],
        ['useMmap', 'settings.load_defaults.field_mmap', 'mmap'],
        ['enableReasoning', 'settings.load_defaults.field_reasoning', 'reasoning по умолчанию'],
        // R465 (2026-11-06): бюджет вывода. Раньше оператор не видел его в UI:
        // значение живёт в ENV воркера, а не в Config, поэтому поле показывало 0.
        ['numPredictReasoning', 'settings.load_defaults.field_num_predict_reasoning', 'num_predict по умолчанию (reasoning-модели)'],
        ['numPredictCeiling', 'settings.load_defaults.field_num_predict_ceiling', 'потолок num_predict (предохранитель)']
    ];

    // lowPerSlotWarning — R83 (2026-09-30): окно на клиента < 1024 — почти всегда
    // ошибка оператора (он думал, что contextLength и есть окно на клиента).
    function lowPerSlotWarning(eff) {
        const per = eff && eff.contextPerSlot;
        if (!per || per >= 1024) return '';
        return '<div class="cpp-profiles-hint" style="color:var(--warning,#d29922);">' +
            escapeHtml(I18N.t('settings.load_defaults.low_per_slot',
                'Внимание: на каждого клиента приходится меньше 1024 токенов — это окно делится между слотами (n_ctx / параллельные слоты). Чтобы дать 16K каждому при 2 слотах, задайте суммарное окно 32768 или укажите «окно на клиента».')) +
            '</div>';
    }

    function renderLoadDefaults(data, el) {
        let eff = data.effective || {};
        let src = data.source || {};
        const cw = data.cppworker || {};
        const prof = data.defaultModelProfile || null;

        // R106b (2026-10-12): страховка по reasoning. Сервер (до обновления
        // 0.7.67) строил effective.enableReasoning ТОЛЬКО из env контейнера и не
        // читал одноимённое поле профиля. Тогда сразу после сохранения «включено»
        // список показывал «off (env контейнера)» — оператор справедливо считал,
        // что галочка не применяется (живая жалоба). Значение самого профиля
        // приходит в ответе всегда, поэтому показываем его как источник
        // «настройки по умолчанию», а не врём про env.
        if (prof && typeof prof.enableReasoning === 'boolean' && src.enableReasoning !== 'defaultProfile') {
            eff = Object.assign({}, eff, { enableReasoning: prof.enableReasoning });
            src = Object.assign({}, src, { enableReasoning: 'defaultProfile' });
        }

        const rows = DEFAULTS_FIELDS.map(([key, labelKey, label]) => {
            return '<tr>' +
                '<td>' + escapeHtml(I18N.t(labelKey, label)) + '</td>' +
                '<td class="cpp-defaults-value">' + escapeHtml(fmtValue(key, eff[key])) + '</td>' +
                '<td>' + sourceBadge(src[key]) + '</td>' +
                '</tr>';
        }).join('');

        const cwState = cw.available
            ? '<span class="cpp-source-badge is-env">' + escapeHtml(cw.backendId || '') + '</span>'
            : '<span class="cpp-source-badge is-none">' + escapeHtml(cw.error || I18N.t('settings.load_defaults.cppworker_unavailable', 'недоступен')) + '</span>';

        // ignoreDefaults на дефолтном профиле = «ничего не подставлять, пусть
        // решает env контейнера» — тот же принцип, что у per-model профилей.
        const ignored = !!(prof && prof.ignoreDefaults);
        const ignoredNote = ignored
            ? '<div class="cpp-profiles-hint"><span class="cpp-source-badge is-env">' +
              escapeHtml(I18N.t('settings.load_defaults.ignored', 'настройки по умолчанию отключены (ignoreDefaults) — значения берутся из env контейнера')) +
              '</span></div>'
            : '';

        el.innerHTML = `
            <div class="cpp-defaults-head">
                <div>
                    <strong>${escapeHtml(I18N.t('settings.load_defaults.title', 'Настройки по умолчанию для новых моделей'))}</strong>
                    <div class="cpp-profiles-hint">${escapeHtml(I18N.t('settings.load_defaults.hint',
                        'Применяются к модели, у которой нет своего профиля. Профиль модели всегда важнее; если ничего не задано — берётся env контейнера cppworker.'))}</div>
                    <div class="cpp-profiles-hint">${escapeHtml(I18N.t('settings.load_defaults.cppworker_label', 'env cppworker:'))} ${cwState}</div>
                    ${ignoredNote}
                    ${lowPerSlotWarning(eff)}
                </div>
                <div>
                    <button class="btn btn-primary" id="cppDefaultsEditBtn">${escapeHtml(I18N.t('common.edit', 'Изменить'))}</button>
                </div>
            </div>
            <table class="cpp-defaults-table"><tbody>${rows}</tbody></table>
            <div class="cpp-defaults-form-host" data-role="cpp-defaults-form"></div>
        `;

        const btn = el.querySelector('#cppDefaultsEditBtn');
        if (btn) btn.addEventListener('click', () => openDefaultsForm(data, el));
    }

    // openDefaultsForm — компактная форма правки конфига инициализации.
    // Пустое поле = «не задавать» (тогда работает env cppworker).
    //
    // R106b: hostEl — контейнер блока (у блока может быть несколько размещений:
    // страница «Настройки» и вкладка настроек бэкенда на странице GGUF).
    // Форма ищется ВНУТРИ своего контейнера, поэтому id не конфликтуют.
    function openDefaultsForm(data, hostEl) {
        const box = hostEl
            ? hostEl.querySelector('[data-role="cpp-defaults-form"]')
            : document.getElementById('cppDefaultsForm');
        if (!box) return;
        const prof = data.defaultModelProfile || {};
        const eff = data.effective || {};
        const num = (v) => (v === null || v === undefined) ? '' : String(v);
        const field = (id, label, value, attrs) =>
            '<label class="cpp-defaults-field"><span>' + escapeHtml(label) + '</span>' +
            '<input class="form-control" id="' + id + '" type="number" value="' + escapeHtml(num(value)) + '" ' + (attrs || '') + '></label>';
        // R106b (2026-10-12): reasoning — единственное поле настроек, которое
        // имеет три состояния, а не число: «не задавать» / «включено» /
        // «выключено». Раньше его в форме не было ВООБЩЕ, поэтому оператор не мог
        // включить размышления для новых моделей (жалоба «не дало поменять
        // параметры размышления с выключенного на включенный»). Значение читаем из
        // профиля (там *bool), а не из effective — иначе «не задавать» нельзя
        // было бы отличить от «выключено».
        const reasoningState = (prof.enableReasoning === true) ? 'on'
            : (prof.enableReasoning === false ? 'off' : '');
        const reasoningSelect =
            '<label class="cpp-defaults-field"><span>' +
                escapeHtml(I18N.t('settings.load_defaults.reasoning', 'размышления (reasoning/thinking)')) +
            '</span>' +
            '<select class="form-control" id="cppDefReasoning">' +
                '<option value=""' + (reasoningState === '' ? ' selected' : '') + '>' +
                    escapeHtml(I18N.t('settings.load_defaults.reasoning_inherit', '— не задавать (решит env контейнера) —')) + '</option>' +
                '<option value="on"' + (reasoningState === 'on' ? ' selected' : '') + '>' +
                    escapeHtml(I18N.t('settings.load_defaults.reasoning_on', 'включено')) + '</option>' +
                '<option value="off"' + (reasoningState === 'off' ? ' selected' : '') + '>' +
                    escapeHtml(I18N.t('settings.load_defaults.reasoning_off', 'выключено')) + '</option>' +
            '</select>' +
            '<span class="cpp-defaults-hint">' +
                escapeHtml(I18N.t('settings.load_defaults.reasoning_help',
                    'Применяется к новым моделям БЕЗ своего профиля. У модели со своим профилем значение берётся из него (секция «Профили моделей»), поэтому для конкретной модели правьте её профиль.')) +
            '</span></label>';

        box.innerHTML = `
            <div class="cpp-defaults-form">
                <div class="cpp-defaults-grid">
                    ${field('cppDefCtx', 'n_ctx суммарное (слоты делят его)', prof.contextLength !== undefined ? prof.contextLength : eff.contextLength, 'min="256" max="262144"')}
                    ${field('cppDefPerSeq', 'окно НА КЛИЕНТА (0 = не задавать)', prof.contextPerSeq, 'min="0" max="262144"')}
                    ${field('cppDefBatch', 'batch size', prof.batchSize !== undefined ? prof.batchSize : eff.batchSize, 'min="0" max="4096"')}
                    ${field('cppDefGpuLayers', 'слоёв на GPU', prof.numGpuLayers, 'min="-2" max="200"')}
                    ${field('cppDefParallel', 'параллельных слотов', prof.parallel !== undefined ? prof.parallel : eff.parallel, 'min="0" max="8"')}
                    <label class="cpp-defaults-field"><span>KV-cache</span>
                        <select class="form-control" id="cppDefKv">
                            <option value=""${!prof.kvCacheType ? ' selected' : ''}>— не задавать (env) —</option>
                            <option value="f16"${prof.kvCacheType === 'f16' ? ' selected' : ''}>f16</option>
                            <option value="q8_0"${prof.kvCacheType === 'q8_0' ? ' selected' : ''}>q8_0</option>
                            <option value="q4_0"${prof.kvCacheType === 'q4_0' ? ' selected' : ''}>q4_0</option>
                        </select>
                    </label>
                    ${field('cppDefFlash', 'flash attention (-1 auto, 0 off, 1 on)', prof.flashAttn === true ? 1 : (prof.flashAttn === false ? 0 : ''), 'min="-1" max="1"')}
                    ${reasoningSelect}
                </div>
                <div class="cpp-profiles-hint">${escapeHtml(I18N.t('settings.load_defaults.form_hint',
                    'Пустое поле = не задавать (тогда значение берётся из env контейнера cppworker). Сохранение пишет значения в конфиг балансера.'))}</div>
                <div class="cpp-profiles-hint">${escapeHtml(I18N.t('settings.load_defaults.perslot_hint',
                    'n_ctx — СУММАРНОЕ окно: llama.cpp делит его между слотами (n_ctx_seq = n_ctx / слоты). Чтобы каждый клиент получил, например, 16K при 2 слотах, задайте суммарное 32768 или впишите 16384 в «окно НА КЛИЕНТА» — тогда суммарное посчитается само (16384 × 2 = 32768).'))}</div>
                <label class="cpp-defaults-field" style="flex-direction:row; align-items:center; gap:8px; margin-top:8px;">
                    <input type="checkbox" id="cppDefIgnore"${prof.ignoreDefaults ? ' checked' : ''}>
                    <span>${escapeHtml(I18N.t('settings.load_defaults.ignore_defaults',
                        'Не подставлять эти значения (ignoreDefaults) — всё берётся из env контейнера cppworker'))}</span>
                </label>
                <div class="cpp-defaults-actions">
                    <button class="btn btn-primary" id="cppDefaultsSave">${escapeHtml(I18N.t('common.save', 'Сохранить'))}</button>
                    <button class="btn btn-secondary" id="cppDefaultsCancel">${escapeHtml(I18N.t('common.cancel', 'Отмена'))}</button>
                </div>
            </div>
        `;

        box.querySelector('#cppDefaultsCancel').addEventListener('click', () => { box.innerHTML = ''; });
        box.querySelector('#cppDefaultsSave').addEventListener('click', async () => {
            const body = {};
            const intOrSkip = (id, key) => {
                const raw = (box.querySelector('#' + id).value || '').trim();
                if (raw === '') return;
                const n = parseInt(raw, 10);
                if (!isNaN(n)) body[key] = n;
            };
            intOrSkip('cppDefCtx', 'contextLength');
            // R83 (2026-09-30): окно НА КЛИЕНТА — 0/пусто = не задавать
            // (тогда contextLength трактуется как суммарное).
            const perRaw = (box.querySelector('#cppDefPerSeq').value || '').trim();
            const perVal = perRaw === '' ? 0 : parseInt(perRaw, 10);
            if (!isNaN(perVal) && perVal > 0) body.contextPerSeq = perVal;
            intOrSkip('cppDefBatch', 'batchSize');
            intOrSkip('cppDefGpuLayers', 'numGpuLayers');
            intOrSkip('cppDefParallel', 'parallel');
            const kv = box.querySelector('#cppDefKv').value;
            if (kv) body.kvCacheType = kv;
            const fa = (box.querySelector('#cppDefFlash').value || '').trim();
            if (fa !== '') body.flashAttn = (parseInt(fa, 10) === 1);
            // R106b (2026-10-12): reasoning — три состояния. Пустая строка =
            // «не задавать» (ключ не отправляем, сервер оставит прежнее значение).
            // «выключено» отправляем ЯВНЫМ false: сервер различает «не прислали» и
            // «прислали false» (profilePresence), иначе выключить было бы нельзя.
            const rsn = (box.querySelector('#cppDefReasoning') || {}).value || '';
            if (rsn === 'on') body.enableReasoning = true;
            else if (rsn === 'off') body.enableReasoning = false;
            const ignoreEl = box.querySelector('#cppDefIgnore');
            if (ignoreEl) body.ignoreDefaults = !!ignoreEl.checked;

            if (body.contextLength === undefined && !data.defaultModelProfile && !body.contextPerSeq) {
                showToast('error', I18N.t('settings.load_defaults.ctx_required',
                    'Укажите n_ctx (суммарное) или «окно на клиента»: иначе настройки по умолчанию ничего не задают'));
                return;
            }
            try {
                await LOAD_DEFAULTS.save(body);
                showToast('success', I18N.t('settings.load_defaults.saved',
                    'Настройки по умолчанию сохранены'));
                box.innerHTML = '';
                // R691: значение записано — показанное в блоках устарело.
                invalidateCachedBlocks('saved', ['cppLoadDefaults', 'cppModelCatalog']);
                await loadAndRenderDefaults();
            } catch (err) {
                showToast('error', err.message || String(err));
            }
        });
    }

    // ----- Модели в папке -----

    async function loadAndRenderCatalog() {
        const targets = findTargets('cppModelCatalog', 'cpp-model-catalog');
        if (targets.length === 0) return;
        if (!LOAD_DEFAULTS || !LOAD_DEFAULTS.catalog) {
            targets.forEach(function (t) { t.innerHTML = ''; });
            return;
        }
        const C = asyncCache();
        const ticket = C ? C.begin('cppModelCatalog', {}) : null;
        if (C && !ticket) return; // уже запрашивается
        if (cacheRead('cppModelCatalog') === undefined) {
            const loading = '<div class="loading">' + escapeHtml(I18N.t('common.loading', 'Загрузка...')) + '</div>';
            targets.forEach(function (t) { t.innerHTML = loading; });
        }
        try {
            const data = await LOAD_DEFAULTS.catalog();
            if (C) {
                if (ticket ? !C.commit(ticket, data) : false) return; // ответ устарел
                if (!ticket) C.write('cppModelCatalog', data);
                if (!stillCurrent(C, ticket, 'cppModelCatalog')) return; // сменился контекст
            }
            targets.forEach(function (t) {
                paintInto(t, data || {}, function (node, d) { renderModelCatalog(d, node); });
            });
        } catch (e) {
            if (C && ticket) C.abort(ticket);
            if (cacheRead('cppModelCatalog') !== undefined) return;
            const msg = '<div class="cpp-profiles-empty">' + escapeHtml(e.message || String(e)) + '</div>';
            targets.forEach(function (t) { t.innerHTML = msg; });
        }
    }

    function fmtBytes(b) {
        if (!b || b <= 0) return '—';
        const gb = b / (1024 * 1024 * 1024);
        return gb >= 1 ? gb.toFixed(2) + ' GB' : (b / (1024 * 1024)).toFixed(0) + ' MB';
    }

    function renderModelCatalog(data, el) {
        const files = data.files || [];
        if (files.length === 0) {
            el.innerHTML = '<div class="cpp-profiles-empty">' +
                escapeHtml(I18N.t('settings.catalog.empty', 'В папке моделей нет GGUF-файлов (или cppworker недоступен).')) +
                '</div>';
            return;
        }
        const rows = files.map((f) => {
            const eff = f.effective || {};
            const src = f.source || {};
            const loadedBadge = f.loaded
                ? '<span class="cpp-source-badge is-default">' + escapeHtml(I18N.t('settings.catalog.loaded', 'загружена')) + (f.loadedContextSize ? ' ' + escapeHtml(formatCtx(f.loadedContextSize)) : '') + '</span>'
                : '<span class="cpp-source-badge is-none">' + escapeHtml(I18N.t('settings.catalog.not_loaded', 'не загружена')) + '</span>';
            const profBadge = f.hasProfile
                ? (f.profileIgnored
                    // R106b (2026-10-12): смысл флага уточнён. Профиль модели
                    // применяется ВСЕГДА (это настройки оператора); ignoreDefaults
                    // означает лишь «для этой модели не подставлять общие
                    // настройки по умолчанию». Прежняя подпись «профиль отключён»
                    // вводила в заблуждение — оператор думал, что его настройки не
                    // действуют, хотя грузится именно профиль.
                    ? '<span class="cpp-source-badge is-default">' + escapeHtml(I18N.t('settings.catalog.profile_ignored', 'свой профиль (общие настройки для неё отключены)')) + '</span>'
                    : '<span class="cpp-source-badge is-default">' + escapeHtml(I18N.t('settings.catalog.has_profile', 'свой профиль')) + '</span>')
                : '<span class="cpp-source-badge is-env">' + escapeHtml(I18N.t('settings.catalog.no_profile', 'по умолчанию')) + '</span>';
            const perSlot = eff.contextPerSlot || 0;
            const settings = [
                'n_ctx=' + fmtValue('contextLength', eff.contextLength) + ' суммарно (' + (src.contextLength || '—') + ')',
                perSlot ? 'на клиента=' + fmtValue('contextLength', perSlot) : null,
                eff.parallel ? 'parallel=' + eff.parallel + ' (' + (src.parallel || '—') + ')' : 'parallel=1',
                // R213 (2026-10-21): «kv=f16» при отсутствии значения было
                // догадкой, напечатанной как факт (та же жалоба оператора, что и
                // в карточке модели: «в настройках q4_0, а тут f16»). Если
                // эффективное значение не посчитано — показываем прочерк.
                eff.kvCacheType ? 'kv=' + eff.kvCacheType + ' (' + (src.kvCacheType || '—') + ')' : 'kv=—',
                // R106b: reasoning — то значение, которое оператор искал и не
                // находил в карточке («модель грузится не с теми параметрами»).
                'reasoning=' + fmtValue('enableReasoning', eff.enableReasoning === true) + ' (' + (src.enableReasoning || '—') + ')'
            ].filter(Boolean).join(' · ');
            return `
                <div class="cpp-profile-item" data-file="${escapeHtml(f.name)}">
                    <div class="cpp-profile-info">
                        <div class="cpp-profile-name">
                            ${escapeHtml(f.name)}
                            ${loadedBadge}
                            ${profBadge}
                        </div>
                        <div class="cpp-profile-meta">${escapeHtml(fmtBytes(f.sizeBytes))}${f.quantization ? ' · ' + escapeHtml(f.quantization) : ''} · ${escapeHtml(settings)}</div>
                    </div>
                    <div class="cpp-profile-actions">
                        ${f.loaded ? '' : `<button class="btn btn-primary btn-sm" data-action="catalog-load" data-name="${escapeHtml(f.name)}" title="${escapeHtml(I18N.t('gguf.load_model', 'Загрузить модель'))}">
                            <i class="fas fa-play"></i> ${escapeHtml(I18N.t('gguf.load_model', 'Загрузить модель'))}
                        </button>`}
                        <button class="btn btn-secondary btn-sm" data-action="catalog-edit" data-name="${escapeHtml(f.name)}" title="${escapeHtml(I18N.t('settings.catalog.assign', 'Настроить профиль и слоты'))}">
                            <i class="fas fa-sliders"></i> ${escapeHtml(I18N.t('settings.catalog.assign', 'Настроить профиль и слоты'))}
                        </button>
                    </div>
                </div>
            `;
        }).join('');

        el.innerHTML = `
            <div class="cpp-defaults-head">
                <div>
                    <strong>${escapeHtml(I18N.t('settings.catalog.title', 'Модели в папке'))}</strong>
                    <div class="cpp-profiles-hint">${escapeHtml(I18N.t('settings.catalog.hint',
                        'Файлы, доступные для загрузки. «Настроить» создаёт профиль модели — он применяется при следующей загрузке и по кнопке «Применить (reload)».'))}</div>
                </div>
            </div>
            ${rows}
        `;

        el.querySelectorAll('[data-action="catalog-load"]').forEach(btn => {
            btn.addEventListener('click', () => {
                const name = btn.dataset.name;
                const file = files.find(x => x.name === name);
                if (!file) return;
                const gm = (typeof window !== 'undefined') ? window.GgufModule : null;
                if (gm && typeof gm.loadOnSelectedBackend === 'function') {
                    gm.loadOnSelectedBackend({ name: file.name, path: file.path || '' });
                }
            });
        });
        el.querySelectorAll('[data-action="catalog-edit"]').forEach(btn => {
            btn.addEventListener('click', async () => {
                const name = btn.dataset.name;
                // R692: имя файла → КЛЮЧ профиля по ОДНОМУ правилу
                // (window.GgufModelKey, зеркало балансера). До R692 здесь была
                // своя регулярка `.replace(/\.gguf$/i, '')` — третья копия
                // правила на странице; она не знала ни basename пути, ни
                // регистра, ни ключа, реально сохранённого с `.gguf`.
                const K = (typeof window !== 'undefined') ? window.GgufModelKey : null;
                const base = (K && typeof K.key === 'function') ? K.key(name) : name;
                let profile = null;
                // Ключа может не быть (база ответила 404) — тогда профиль ещё не
                // создан и форма предзаполняется действующими значениями.
                try {
                    const r = await PROFILES.get(base);
                    profile = r.profile;
                } catch (e) {
                    try {
                        const r2 = await PROFILES.get(name);
                        profile = r2.profile;
                    } catch (e2) {
                        // профиля ещё нет — предзаполним текущими эффективными
                        const file = files.find(x => x.name === name);
                        if (file) {
                            profile = {
                                contextLength: file.effective.contextLength || 0,
                                batchSize: file.effective.batchSize || 0,
                                numGpuLayers: file.effective.numGpuLayers || 0,
                                parallel: file.effective.parallel || 0,
                                kvCacheType: file.effective.kvCacheType || ''
                            };
                        }
                    }
                }
                openWizard(base, profile);
            });
        });
    }

    // R909 stage 3: один делегированный обработчик на список профилей. Он
    // переживает keyed-перерисовку карточек и не плодит дубли на кнопках.
    function ensureProfileDelegation(container) {
        if (!container || container._cppProfilesDelegated) return;
        container._cppProfilesDelegated = true;
        container.addEventListener('click', function (ev) {
            var btn = (ev.target && ev.target.closest) ? ev.target.closest('[data-action]') : null;
            if (!btn) return;
            if (ev.preventDefault) ev.preventDefault();
            onProfileAction({ currentTarget: btn });
        });
    }

    function renderProfilesEmptyHtml() {
        return '<div class="cpp-profiles-empty" data-i18n="settings.profiles.empty">' +
            escapeHtml(I18N.t('settings.profiles.empty', 'Нет профилей моделей. Нажмите «Добавить профиль…», выберите модель и включите «Ручной план слотов (разные окна)», чтобы задать разные окна.')) +
            '</div>';
    }

    function renderProfiles(models, container) {
        const keys = Object.keys(models).sort();
        ensureProfileDelegation(container);
        // R909 stage 3: keyed-остров владеет карточками профилей; legacy
        // innerHTML остаётся fallback'ом без ModernUI.
        if (window.ModernUI && window.ModernUI.cppProfiles &&
            typeof window.ModernUI.cppProfiles.setModels === 'function') {
            if (typeof window.ModernUI.cppProfiles.mount === 'function') {
                window.ModernUI.cppProfiles.mount(container);
            }
            window.ModernUI.cppProfiles.setModels(models || {});
            return;
        }
        if (keys.length === 0) {
            container.innerHTML = renderProfilesEmptyHtml();
            return;
        }
        container.innerHTML = keys.map(name => renderProfileItem(name, models[name])).join('');
    }

    function renderProfileItem(name, profile) {
        const ctxFormatted = formatCtx(profile.contextLength);
        const meta = [];
        meta.push('n_ctx=' + ctxFormatted);
        if (profile.batchSize && profile.batchSize > 0) meta.push('batch=' + profile.batchSize);
        if (profile.numGpuLayers !== 0 && profile.numGpuLayers !== undefined) {
            // Round 23 (2026-08-04): -2 = AUTO (auto-рассчёт gpu_layers по modelSize+VRAM+ctx)
            let gpuDisplay;
            if (profile.numGpuLayers === -1) gpuDisplay = 'all';
            else if (profile.numGpuLayers === -2) gpuDisplay = 'AUTO';
            else gpuDisplay = profile.numGpuLayers;
            meta.push('gpuLayers=' + gpuDisplay);
        }
        // Boolean overrides (3-state)
        const flags = [];
        if (profile.flashAttn !== null && profile.flashAttn !== undefined) {
            flags.push('flash=' + (profile.flashAttn ? 'on' : 'off'));
        }
        if (profile.numa !== null && profile.numa !== undefined) {
            flags.push('numa=' + (profile.numa ? 'on' : 'off'));
        }
        if (profile.useMmap !== null && profile.useMmap !== undefined) {
            flags.push('mmap=' + (profile.useMmap ? 'on' : 'off'));
        }
        if (flags.length > 0) meta.push('[' + flags.join(' · ') + ']');
        // Session 16 (2026-06-27): Parallel + KVCacheType (advanced fields).
        if (profile.parallel && profile.parallel > 0) meta.push('parallel=' + profile.parallel);
        // R1101: видимый итог ручного плана слотов (полная occupancy — в API).
        if (profile.slotPlan && Array.isArray(profile.slotPlan.classes)) {
            const ps = slotPlanStats(profile.slotPlan);
            if (ps.ok) meta.push('slots=' + ps.slots + ' (' + ps.sum + ')' + ' [' + profile.slotPlan.classes.map(c => c.name + '×' + c.count + '@' + c.ctx).join(', ') + ']');
        }
        if (profile.kvCacheType && profile.kvCacheType !== '') meta.push('kv=' + profile.kvCacheType);
        if (profile.placementPolicy && profile.placementPolicy !== 'auto' && profile.placementPolicy !== '') {
            meta.push('placement=' + profile.placementPolicy);
        }
        // R106c (2026-10-12): per-model timeouts больше не показываем — из формы
        // они убраны (работа идёт по состоянию). Значения, оставшиеся в старых
        // профилях, сервер продолжает применять, но в UI они не выставляются.
        if (profile.enableReasoning !== null && profile.enableReasoning !== undefined) {
            meta.push('reasoning=' + (profile.enableReasoning ? 'on' : 'off'));
        }
        const notes = profile.notes ? ' • ' + escapeHtml(profile.notes) : '';
        return `
            <div class="cpp-profile-item" data-name="${escapeHtml(name)}">
                <div class="cpp-profile-info">
                    <div class="cpp-profile-name">
                        ${escapeHtml(name)}
                        <span class="badge">${ctxFormatted}</span>
                    </div>
                    <div class="cpp-profile-meta">${meta.join(' · ')}${notes}</div>
                </div>
                <div class="cpp-profile-actions">
                    <button class="btn btn-secondary" data-action="edit" data-name="${escapeHtml(name)}" title="${escapeHtml(I18N.t('settings.profiles.edit', 'Редактировать профиль'))}">
                        <i class="fas fa-pen"></i>
                    </button>
                    <button class="btn btn-secondary" data-action="apply" data-name="${escapeHtml(name)}" title="${escapeHtml(I18N.t('settings.profiles.applying', 'Применить (reload)'))}">
                        <i class="fas fa-rotate"></i>
                    </button>
                    <button class="btn btn-danger" data-action="delete" data-name="${escapeHtml(name)}" title="${escapeHtml(I18N.t('common.delete', 'Удалить'))}">
                        <i class="fas fa-trash"></i>
                    </button>
                </div>
            </div>
        `;
    }

    function formatCtx(n) {
        if (!n || n < 0) return '0';
        if (n >= 1024) {
            const k = n / 1024;
            return (k % 1 === 0) ? (k + 'K') : (k.toFixed(1) + 'K');
        }
        return String(n);
    }

    // R400 (2026-11-05): окно и «максимальный контекст» — разные поля, и максимум
    // не может быть НИЖЕ окна.
    //
    // ЖИВАЯ ЖАЛОБА: оператор поднял окно в карточке до 262144, а поле «максимум»
    // осталось 131072 (это верхняя граница АВТО-роста, а не окно). Балансер брал
    // потолок только из максимума и отвечал «модель поддерживает 131072» — со
    // стороны оператора это «зашитый блок 131072». Теперь при сохранении максимум
    // поднимается до окна, и в форме это видно до нажатия «Сохранить».
    function ctxMaxEffective(windowCtx, maxCtx) {
        const w = parseInt(windowCtx, 10) || 0;
        const m = parseInt(maxCtx, 10) || 0;
        if (m > 0 && w > m) return w;
        return m;
    }

    function ctxMaxHintText(windowCtx, maxCtx) {
        const w = parseInt(windowCtx, 10) || 0;
        const m = parseInt(maxCtx, 10) || 0;
        if (m > 0 && w > m) {
            return I18N.t('settings.profiles.ctx_max_raised',
                'Окно больше максимума: максимум будет поднят до окна. Максимум ограничивает только авто-рост и не должен быть ниже самого окна.');
        }
        return I18N.t('settings.profiles.ctx_max_help',
            'Работает вместе с авто-адаптацией: верхняя граница (политика оператора). 0 = без ограничения, вплоть до максимума GGUF. Не может быть ниже окна.');
    }

    async function onProfileAction(e) {
        const btn = e.currentTarget;
        const action = btn.dataset.action;
        const name = btn.dataset.name;
        if (!action || !name) return;

        try {
            if (action === 'edit') {
                const data = await PROFILES.get(name);
                openWizard(data.model, data.profile);
            } else if (action === 'delete') {
                if (!confirm(I18N.t('settings.profiles.confirm_delete', 'Удалить профиль для') + ' "' + name + '"?')) {
                    return;
                }
                await PROFILES.remove(name);
                showToast('success', I18N.t('settings.profiles.deleted', 'Профиль удалён'));
                // R691: профиль удалён — кэш списка и параметров модели устарел.
                invalidateCachedBlocks('saved', ['cppProfiles', 'modelProfile']);
                await loadAndRender();
            } else if (action === 'apply') {
                await applyProfileWithProgress(name);
            }
        } catch (err) {
            showToast('error', err.message || String(err));
        }
    }

    // ----- Wizard -----

    /**
     * Преобразование профиля из API в payload для UI и обратно.
     * API контракт: {contextLength, batchSize, numGpuLayers, flashAttn?, numa?, useMmap?, notes?,
     *                parallel?, kvCacheType?, enableReasoning?}.
     * flashAttn/numa/useMmap/enableReasoning могут быть null (наследовать) или boolean.
     * R106c: per-model таймауты из UI не отправляются (поля убраны).
     * flashAttn/numa/useMmap могут быть null (наследовать) или boolean.
     */
    function profileToWizardState(profile) {
        return {
            contextLength: profile.contextLength || 16384,
            batchSize: profile.batchSize || 0,
            numGpuLayers: (profile.numGpuLayers === undefined || profile.numGpuLayers === null) ? 0 : profile.numGpuLayers,
            flashAttn: (profile.flashAttn === null || profile.flashAttn === undefined) ? '' : (profile.flashAttn ? 'on' : 'off'),
            numa: (profile.numa === null || profile.numa === undefined) ? '' : (profile.numa ? 'on' : 'off'),
            useMmap: (profile.useMmap === null || profile.useMmap === undefined) ? '' : (profile.useMmap ? 'on' : 'off'),
            // Session 16 (2026-06-27): Parallel + KVCacheType.
            // parallel — int [0..8], 0 = наследовать cppworker default (1).
            // kvCacheType — "f16"/"q8_0"/"q4_0", "" = наследовать default (F16).
            parallel: (profile.parallel === undefined || profile.parallel === null) ? 0 : profile.parallel,
            kvCacheType: profile.kvCacheType || '',
            // R906.1: политика размещения модели. Пустое значение = auto.
            placementPolicy: profile.placementPolicy || 'auto',
            // R106b (2026-10-12): reasoning/thinking ДЛЯ ЭТОЙ МОДЕЛИ.
            // Три состояния: '' = наследовать (настройки по умолчанию → env
            // контейнера), 'on' = включено, 'off' = выключено.
            //
            // ПОЧЕМУ ПОЯВИЛОСЬ: поля не было ни в одной форме WebUI — оператор
            // не мог ни включить размышления конкретной модели, ни выключить их
            // (жалоба «не дало поменять параметры размышления с выключенного на
            // включенный»). Поле профиля (types.LlamaCppModelProfile.EnableReasoning)
            // и presence-мерж на сервере поддерживают его с R83/v62 — не хватало
            // только органа управления.
            enableReasoning: (profile.enableReasoning === null || profile.enableReasoning === undefined)
                ? '' : (profile.enableReasoning ? 'on' : 'off'),
            // R901: шаблон (false) не применяется к автозагрузкам; закреплённый
            // профиль применяется и не перебивается клиентом.
            pinned: !!profile.pinned,
            notes: profile.notes || '',
            // R106c (2026-10-12): per-model ТАЙМАУТЫ УБРАНЫ из UI.
            //
            // Договорённость оператора: работа идёт ПО СОСТОЯНИЮ (загрузка/ошибка/
            // готовность), а не по «эфимерному времени»: таймаут ничего не
            // гарантирует, зато молча обрывает длинную генерацию. Поля больше не
            // показываются и не отправляются; серверные значения (0 = авто/
            // глобальные) остаются как были.
            // R67a: потолок n_ctx. Раньше эти поля не переносились и не
            // отправлялись — сохранение профиля из UI теряло авто-режим, и
            // профиль превращался в жёсткий потолок contextLength (32768).
            contextLengthAuto: !!profile.contextLengthAuto,
            contextLengthMax: profile.contextLengthMax || 0,
            // R861 (2026-12-07): расширенные параметры llama.cpp (объект
            // snake_case из профиля: n_ubatch, load_mode, kv_unified, rope/yarn…).
            // null/undefined = не заданы; форма в этом случае показывает
            // «не задано» и не отправляет ключи.
            advanced: (profile.advanced && typeof profile.advanced === 'object') ? profile.advanced : null,
            // R1101: ручной план слотов разных окон.
            slotPlanEnabled: !!(profile.slotPlan && typeof profile.slotPlan === 'object'),
            slotPlan: (profile.slotPlan && typeof profile.slotPlan === 'object')
                ? JSON.parse(JSON.stringify(profile.slotPlan)) : null
            // R401 (2026-11-05): primary из профиля больше не читается — флаг
            // отключён на сервере и снимается при сохранении (см. readWizardState).
        };
    }

    // R1101: мини-редактор плана слотов. Сам план задаёт только оператор;
    // клиентский запрос его не присылает. Поля контекста/parallel при
    // сохранении выводятся из плана и отправляются согласованными, иначе
    // сервер отвергнет конфликт (как и должно быть).
    function slotPlanDefault(ctx) {
        const c = Math.max(256, (parseInt(ctx, 10) || 16384));
        return {
            version: 1,
            total_ctx: c,
            reserve: 0,
            policy: 'best_fit_no_spill',
            classes: [{ name: 'chat', count: 1, ctx: c, priority: 0, allow_spill: false }]
        };
    }

    function slotPlanStats(plan) {
        if (!plan || typeof plan !== 'object') return { ok: false, error: 'план не задан' };
        const total = parseInt(plan.total_ctx, 10) || 0;
        const reserve = parseInt(plan.reserve, 10) || 0;
        const classes = Array.isArray(plan.classes) ? plan.classes : [];
        if (total <= 0 || total % 256 !== 0) return { ok: false, error: 'Общий пул контекста должен быть положительным и кратным 256' };
        if (reserve < 0 || reserve % 256 !== 0) return { ok: false, error: 'Резерв пула должен быть >= 0 и кратным 256' };
        if (!classes.length) return { ok: false, error: 'Нужен хотя бы один класс слота' };
        let sum = 0, slots = 0, maxCtx = 0;
        const names = {};
        for (let i = 0; i < classes.length; i++) {
            const c = classes[i] || {};
            const name = String(c.name || '').trim();
            const count = parseInt(c.count, 10) || 0;
            const ctx = parseInt(c.ctx, 10) || 0;
            if (!name) return { ok: false, error: 'У класса пустое имя' };
            if (names[name]) return { ok: false, error: 'Класс повторяется: ' + name };
            names[name] = true;
            if (count <= 0) return { ok: false, error: 'Класс ' + name + ': число слотов должно быть > 0' };
            if (ctx <= 0 || ctx % 256 !== 0) return { ok: false, error: 'Класс ' + name + ': окно должно быть положительным и кратным 256' };
            sum += count * ctx;
            slots += count;
            if (ctx > maxCtx) maxCtx = ctx;
        }
        if (slots > 256) return { ok: false, error: 'Число слотов больше предела движка (256)' };
        if (sum + reserve > total) return { ok: false, error: 'Сумма окон классов + резерв больше общего пула' };
        return { ok: true, total: total, reserve: reserve, slots: slots, maxCtx: maxCtx, sum: sum };
    }

    // R1103: предпросмотр выбора класса для запроса. Повторяет need =
    // prompt + max_tokens + 1 и best-fit/no-spill из slotplan.Manager, но ничего
    // не резервирует и не общается с воркером.
    function slotPlanSimulate(plan, promptTokens, maxTokens, classHint) {
        const st = slotPlanStats(plan);
        if (!st.ok) return { ok: false, error: '⚠ ' + st.error };
        const prompt = Math.max(0, parseInt(promptTokens, 10) || 0);
        const maxOut = Math.max(0, parseInt(maxTokens, 10) || 0);
        const need = prompt + maxOut + 1;
        const classes = Array.isArray(plan.classes) ? plan.classes : [];
        if (classHint) {
            const cl = classes.find(c => String(c.name || '') === String(classHint));
            if (!cl) {
                return { ok: false, error: translate('settings.profiles.slot_plan_sim_unknown',
                    'Класс «{class}» не описан в плане', { class: classHint }) };
            }
            if (parseInt(cl.ctx, 10) < need) {
                return { ok: false, error: translate('settings.profiles.slot_plan_sim_no_fit',
                    'Ни один слот не вмещает {need} токенов (выбранный класс: {ctx})', { need: need, ctx: parseInt(cl.ctx, 10) || 0 }) };
            }
            return { ok: true, need: need, className: cl.name, ctx: parseInt(cl.ctx, 10) || 0, spill: !!cl.allow_spill };
        }
        let minCap = 0;
        let names = [];
        let allowSpill = false;
        for (let i = 0; i < classes.length; i++) {
            const c = classes[i] || {};
            const ctx = parseInt(c.ctx, 10) || 0;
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
            return { ok: false, error: translate('settings.profiles.slot_plan_sim_no_fit_auto',
                'Ни один слот не вмещает {need} токенов (максимум в плане: {max})', {
                    need: need, max: st.maxCtx
                }) };
        }
        return { ok: true, need: need, className: names.join(' / '), ctx: minCap, spill: allowSpill };
    }

    function renderSlotPlanRows(overlay, plan) {
        const tbody = overlay.querySelector('#wizSlotPlanRows');
        if (!tbody) return;
        const classes = (plan && Array.isArray(plan.classes)) ? plan.classes : [];
        tbody.innerHTML = classes.map((c, i) => `
            <tr data-slot-row="${i}">
                <td><input type="text" data-slot-field="name" value="${escapeHtml(String(c.name || ''))}" placeholder="agent"></td>
                <td><input type="number" data-slot-field="count" min="1" step="1" value="${parseInt(c.count, 10) || 1}"></td>
                <td><input type="number" data-slot-field="ctx" min="256" step="256" value="${parseInt(c.ctx, 10) || 16384}"></td>
                <td><input type="number" data-slot-field="priority" step="1" value="${parseInt(c.priority, 10) || 0}"></td>
                <td style="text-align:center;"><input type="checkbox" data-slot-field="allow_spill"${c.allow_spill ? ' checked' : ''}></td>
                <td><button type="button" class="btn btn-secondary" data-slot-remove="${i}">×</button></td>
            </tr>`).join('');
    }

    function readSlotPlanFromOverlay(overlay) {
        const enabled = overlay.querySelector('#wizSlotPlanEnabled');
        if (!enabled || !enabled.checked) return null;
        const total = parseInt((overlay.querySelector('#wizSlotPlanTotal') || {}).value, 10) || 0;
        const reserve = parseInt((overlay.querySelector('#wizSlotPlanReserve') || {}).value, 10) || 0;
        const rows = Array.from(overlay.querySelectorAll('#wizSlotPlanRows tr'));
        const classes = rows.map(tr => {
            const get = (field) => tr.querySelector('[data-slot-field="' + field + '"]');
            const spill = get('allow_spill');
            return {
                name: String((get('name') || {}).value || '').trim(),
                count: parseInt((get('count') || {}).value, 10) || 0,
                ctx: parseInt((get('ctx') || {}).value, 10) || 0,
                priority: parseInt((get('priority') || {}).value, 10) || 0,
                allow_spill: !!(spill && spill.checked)
            };
        });
        return { version: 1, total_ctx: total, reserve: reserve, policy: 'best_fit_no_spill', classes: classes };
    }

    function updateSlotPlanSummary(overlay) {
        const out = overlay.querySelector('#wizSlotPlanSummary');
        if (!out) return;
        const plan = readSlotPlanFromOverlay(overlay);
        const simClass = overlay.querySelector('#wizSlotPlanSimClass');
        if (simClass) {
            const current = simClass.value || '';
            const names = plan && Array.isArray(plan.classes)
                ? plan.classes.map(c => String(c.name || '').trim()).filter(Boolean) : [];
            simClass.innerHTML = '<option value="">' +
                escapeHtml(I18N.t('settings.profiles.slot_plan_sim_class_auto', 'Авто (минимальный подходящий)')) +
                '</option>' + names.map(name =>
                    '<option value="' + escapeHtml(name) + '"' + (name === current ? ' selected' : '') + '>' +
                    escapeHtml(name) + '</option>').join('');
        }
        if (!plan) { out.textContent = ''; return; }
        const st = slotPlanStats(plan);
        if (!st.ok) { out.textContent = '⚠ ' + st.error; return; }
        const summaryText = translate('settings.profiles.slot_plan_summary',
            'Слотов: {slots} · сумма окон: {sum} · общий пул: {total} · резерв: {reserve}', {
                slots: st.slots, sum: formatCtx(st.sum), total: formatCtx(st.total), reserve: formatCtx(st.reserve)
            });
        const usedPct = st.total > 0 ? Math.min(100, Math.round((st.sum / st.total) * 100)) : 0;
        const reservePct = st.total > 0 ? Math.min(100 - usedPct, Math.round((st.reserve / st.total) * 100)) : 0;
        out.innerHTML = '<div>' + escapeHtml(summaryText) + '</div>' +
            '<div title="' + escapeHtml(summaryText) + '" style="height:6px;margin-top:6px;border-radius:3px;overflow:hidden;background:var(--bg-tertiary);display:flex;">' +
                '<span style="display:block;width:' + usedPct + '%;background:var(--accent,#4a9eff);"></span>' +
                '<span style="display:block;width:' + reservePct + '%;background:var(--warning,#d29922);"></span>' +
            '</div>';
        const simResult = overlay.querySelector('#wizSlotPlanSimResult');
        if (simResult) simResult.textContent = '';
    }

    function setupSlotPlanUI(overlay, state) {
        const enabled = overlay.querySelector('#wizSlotPlanEnabled');
        const body = overlay.querySelector('#wizSlotPlanBody');
        if (!enabled || !body) return;
        const initial = state.slotPlan || slotPlanDefault(state.contextLength);
        overlay.querySelector('#wizSlotPlanTotal').value = initial.total_ctx || state.contextLength || 16384;
        overlay.querySelector('#wizSlotPlanReserve').value = initial.reserve || 0;
        renderSlotPlanRows(overlay, initial);
        const toggle = () => {
            body.style.display = enabled.checked ? '' : 'none';
            // При плане legacy-поля выводятся из него; не даём оператору
            // редактировать их как независимые и получить конфликт на сервере.
            ['wizCtxSlider', 'wizCtxMax', 'wizCtxAuto', 'wizParallel'].forEach(id => {
                const el = overlay.querySelector('#' + id);
                if (el) el.disabled = !!enabled.checked;
            });
            updateSlotPlanSummary(overlay);
        };
        enabled.addEventListener('change', toggle);
        overlay.querySelector('#wizSlotPlanAdd').addEventListener('click', () => {
            const current = readSlotPlanFromOverlay(overlay) || { classes: [] };
            current.classes = Array.isArray(current.classes) ? current.classes : [];
            const total = parseInt((overlay.querySelector('#wizSlotPlanTotal') || {}).value, 10) || state.contextLength || 16384;
            const reserve = parseInt((overlay.querySelector('#wizSlotPlanReserve') || {}).value, 10) || 0;
            const used = current.classes.reduce((sum, c) => sum + ((parseInt(c.count, 10) || 0) * (parseInt(c.ctx, 10) || 0)), 0);
            const remaining = Math.max(0, total - used - reserve);
            const base = current.classes.length ? (parseInt(current.classes[0].ctx, 10) || Math.floor(total / 2)) : Math.floor(total / 2);
            let newCtx = Math.min(base, remaining || base);
            newCtx = Math.max(256, Math.floor(newCtx / 256) * 256);
            const taken = {};
            current.classes.forEach(c => { taken[String(c.name || '').trim()] = true; });
            let n = current.classes.length + 1;
            while (taken['class' + n]) n++;
            current.classes.push({ name: 'class' + n, count: 1, ctx: newCtx, priority: 0, allow_spill: false });
            renderSlotPlanRows(overlay, current);
            updateSlotPlanSummary(overlay);
        });
        body.addEventListener('click', (ev) => {
            const btn = ev.target && ev.target.closest ? ev.target.closest('[data-slot-remove]') : null;
            if (!btn) return;
            const current = readSlotPlanFromOverlay(overlay);
            if (!current || !Array.isArray(current.classes)) return;
            current.classes.splice(parseInt(btn.getAttribute('data-slot-remove'), 10) || 0, 1);
            renderSlotPlanRows(overlay, current);
            updateSlotPlanSummary(overlay);
        });
        body.addEventListener('input', () => updateSlotPlanSummary(overlay));
        body.addEventListener('change', () => updateSlotPlanSummary(overlay));
        const simRun = overlay.querySelector('#wizSlotPlanSimRun');
        if (simRun) {
            simRun.addEventListener('click', () => {
                const result = overlay.querySelector('#wizSlotPlanSimResult');
                if (!result) return;
                const plan = readSlotPlanFromOverlay(overlay);
                if (!plan) {
                    result.textContent = translate('settings.profiles.slot_plan_sim_empty', 'Включите ручной план слотов и заполните классы');
                    return;
                }
                const prompt = (overlay.querySelector('#wizSlotPlanSimPrompt') || {}).value || '0';
                const maxOut = (overlay.querySelector('#wizSlotPlanSimMax') || {}).value || '0';
                const hint = (overlay.querySelector('#wizSlotPlanSimClass') || {}).value || '';
                const res = slotPlanSimulate(plan, prompt, maxOut, hint);
                if (!res.ok) { result.textContent = res.error; return; }
                const parts = [
                    translate('settings.profiles.slot_plan_sim_need', 'Нужно токенов: {need}', { need: res.need }),
                    translate('settings.profiles.slot_plan_sim_class', 'Класс: {class} (окно {ctx})', {
                        class: res.className, ctx: res.ctx
                    }),
                    res.spill
                        ? translate('settings.profiles.slot_plan_sim_spill', 'Если класс занят: может занять больший слот')
                        : translate('settings.profiles.slot_plan_sim_wait', 'Если класс занят: запрос будет ждать')
                ];
                result.textContent = parts.join(' · ');
            });
        }
        toggle();
    }

    function wizardStateToProfileBody(state) {
        const body = {
            contextLength: state.contextLength,
            batchSize: state.batchSize,
            numGpuLayers: state.numGpuLayers,
            notes: state.notes || ''
        };
        // Bool 3-state: '' = inherit (omit key), 'on' = true, 'off' = false
        if (state.flashAttn === 'on') body.flashAttn = true;
        else if (state.flashAttn === 'off') body.flashAttn = false;
        if (state.numa === 'on') body.numa = true;
        else if (state.numa === 'off') body.numa = false;
        if (state.useMmap === 'on') body.useMmap = true;
        else if (state.useMmap === 'off') body.useMmap = false;
        // Session 16 (2026-06-27): Parallel + KVCacheType.
        // Оба поля опциональные (omit = inherit). Если >0 / != "" — пробрасываем в API.
        if (state.parallel > 0) body.parallel = state.parallel;
        if (state.kvCacheType && state.kvCacheType !== '') body.kvCacheType = state.kvCacheType;
        // R906.1: всегда отправляем, чтобы auto мог снять прежнюю require_full_vram.
        body.placementPolicy = state.placementPolicy || 'auto';
        // R106b (2026-10-12): reasoning — 3 состояния. '' = ключ НЕ отправляем
        // (тогда сервер оставляет прежнее значение: мерж-семантика профиля).
        // Сервер различает «не прислали» и «прислали false» через profilePresence,
        // поэтому явное «выключено» доезжает и не подменяется наследованием.
        if (state.enableReasoning === 'on') body.enableReasoning = true;
        else if (state.enableReasoning === 'off') body.enableReasoning = false;
        // R901: явный false снимает pin; шаблон не применяется автоматически.
        body.pinned = !!state.pinned;
        // R106c: таймауты больше не отправляются из UI (см. комментарий выше).
        // R67a: auto/max отправляем ВСЕГДА (в т.ч. false/0) — сервер применяет их
        // по факту передачи, поэтому явное «выключить авто» и «снять потолок»
        // работают, а частичные обновления больше не обнуляют остальные поля.
        body.contextLengthAuto = !!state.contextLengthAuto;
        // R400: максимум не может быть ниже окна — иначе балансер возьмёт
        // потолок из максимума и урежет окно, которое оператор только что задал.
        body.contextLengthMax = ctxMaxEffective(state.contextLength, state.contextLengthMax);
        // R401 (2026-11-05): primary отключён и не показывается в форме.
        // Отправляем false, чтобы старый флаг снимался при сохранении
        // (мерж-семантика: отсутствие поля = «не менять»).
        body.primary = false;
        // R861 (2026-12-07): расширенные параметры llama.cpp. Отправляем ВСЕГДА,
        // когда элемент формы был на странице: {} = «снять настройки» (вернуть
        // дефолты), непустой объект = заменить целиком. Так настройку можно и
        // задать, и убрать — раньше снять её через UI было нельзя.
        if (state.advanced !== null && state.advanced !== undefined) {
            body.advanced = state.advanced;
        }
        // R1101: план слотов заменяет legacy-поля; явный null снимает план.
        if (state.slotPlanEnabled && state.slotPlan) {
            const plan = state.slotPlan;
            const st = slotPlanStats(plan);
            if (st.ok) {
                body.slotPlan = JSON.parse(JSON.stringify(plan));
                body.contextLength = st.total;
                body.parallel = st.slots;
                body.contextPerSeq = st.maxCtx;
                body.contextLengthAuto = false;
                body.contextLengthMax = 0;
                body.advanced = body.advanced || {};
                body.advanced.kv_unified = true;
            }
        } else {
            body.slotPlan = null;
        }
        return body;
    }

    function openWizard(modelName, profile) {
        const isNew = !profile;
        const state = profileToWizardState(profile || {});
        const draftKey = wizardDraftKey(isNew, modelName);

        // R106c (2026-10-12): расчёты «эвристических таймаутов» удалены вместе с
        // полями: UI больше не предлагает выставлять время на работу модели.
        // Резолвер таймаутов на сервере остался (0 = авто), но оператор им не
        // управляет из формы: состояние важнее часов.

        const overlay = document.createElement('div');
        overlay.className = 'mode-wizard-overlay cpp-profile-wizard';
        overlay.innerHTML = `
            <div class="mode-wizard-modal">
                <div class="wizard-header">
                    <h3>${isNew ? I18N.t('settings.profiles.add', 'Добавить профиль…') : I18N.t('settings.profiles.edit', 'Редактировать профиль')}</h3>
                </div>
                <div class="wizard-desc">
                    ${escapeHtml(I18N.t('settings.profiles.wizard_desc', 'Per-model profile переопределяет n_ctx для конкретной GGUF-модели. Применяется в 3-tier резолвере между body и per-backend default. После сохранения можно применить (reload) на бэкенды через кнопку «Применить» в списке.'))}
                </div>
                <div class="wizard-fields">
                    <div class="wizard-field">
                        <label>${escapeHtml(I18N.t('settings.profiles.model_name', 'Имя модели'))} *</label>
                        <input type="text" id="wizModelName" value="${escapeHtml(modelName || '')}" ${isNew ? '' : 'readonly'} placeholder="gemma-4-E4B-it-Q4_K_M">
                    </div>
                    <div class="wizard-field">
                        <label>${escapeHtml(I18N.t('settings.profiles.n_ctx', 'Context Length (n_ctx)'))} *</label>
                        <div class="ctx-presets" id="wizPresets">
                            ${CTX_PRESETS.map(p => `<button type="button" class="ctx-preset" data-value="${p.value}">${p.label}</button>`).join('')}
                        </div>
                        <div class="ctx-slider-row">
                            <input type="range" id="wizCtxSlider" min="${CTX_MIN}" max="${CTX_MAX}" step="256" value="${state.contextLength}">
                            <span class="ctx-value" id="wizCtxValue">${formatCtx(state.contextLength)}</span>
                        </div>
                        <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.ctx_help', 'От 256 до 262144 (256K). 256K = gemma-4 max context.'))}</div>
                    </div>
                    <!-- R67a (2026-09-23): управление потолком n_ctx.
                         Без contextLengthAuto профиль — ЖЁСТКИЙ потолок: клиент с
                         num_ctx больше этого значения получает ровно contextLength
                         независимо от свободной VRAM (жалоба «жёстко 32768 на A10»). -->
                    <div class="wizard-field">
                        <label>
                            <input type="checkbox" id="wizCtxAuto" ${state.contextLengthAuto ? 'checked' : ''}>
                            ${escapeHtml(I18N.t('settings.profiles.ctx_auto', 'Авто-адаптация контекста (не ограничивать профилем)'))}
                        </label>
                        <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.ctx_auto_help', 'Включено: n_ctx подбирается по свободной VRAM/GGUF (профиль — подсказка). Выключено: contextLength становится ЖЁСТКИМ потолком (например 32768), и больший контекст клиент не получит даже при свободной VRAM.'))}</div>
                    </div>
                    <div class="wizard-field">
                        <label>${escapeHtml(I18N.t('settings.profiles.ctx_max', 'Максимальный контекст, токенов (0 = до предела GGUF)'))}</label>
                        <input type="number" id="wizCtxMax" value="${state.contextLengthMax || 0}" min="0" max="${CTX_MAX}" step="1024" placeholder="0 = unlimited (до GGUF max)">
                        <div class="ctx-help" id="wizCtxMaxHint">${escapeHtml(ctxMaxHintText(state.contextLength, state.contextLengthMax))}</div>
                    </div>
                    <div class="wizard-field" id="wizSlotPlanField">
                        <label style="display:flex;gap:6px;align-items:center;">
                            <input type="checkbox" id="wizSlotPlanEnabled" ${state.slotPlanEnabled ? 'checked' : ''}>
                            ${escapeHtml(I18N.t('settings.profiles.slot_plan', 'Ручной план слотов (разные окна)'))}
                        </label>
                        <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.slot_plan_help', 'Классы слотов с окнами и количеством. Малый запрос занимает минимально достаточный класс и не отнимает большой без разрешения spill. Применяется после reload; при плане contextLength/parallel выводятся из него.'))}</div>
                        <div id="wizSlotPlanBody">
                            <div style="display:flex;gap:8px;flex-wrap:wrap;margin:6px 0;">
                                <label style="font-size:var(--font-size-xs);">${escapeHtml(I18N.t('settings.profiles.slot_plan_total', 'Общий пул контекста (токенов)'))}
                                    <input type="number" id="wizSlotPlanTotal" min="256" step="256" style="width:150px;">
                                </label>
                                <label style="font-size:var(--font-size-xs);">${escapeHtml(I18N.t('settings.profiles.slot_plan_reserve', 'Резерв пула (токенов)'))}
                                    <input type="number" id="wizSlotPlanReserve" min="0" step="256" style="width:140px;">
                                </label>
                            </div>
                            <table style="width:100%;font-size:var(--font-size-xs);">
                                <thead><tr><th>${escapeHtml(I18N.t('settings.profiles.slot_plan_col_class', 'Класс слота'))}</th><th>${escapeHtml(I18N.t('settings.profiles.slot_plan_col_slots', 'Слотов'))}</th><th>${escapeHtml(I18N.t('settings.profiles.slot_plan_col_ctx', 'Окно, токенов'))}</th><th>${escapeHtml(I18N.t('settings.profiles.slot_plan_col_priority', 'Приоритет очереди'))}</th><th>${escapeHtml(I18N.t('settings.profiles.slot_plan_col_spill', 'Занять больший'))}</th><th></th></tr></thead>
                                <tbody id="wizSlotPlanRows"></tbody>
                            </table>
                            <button type="button" class="btn btn-secondary" id="wizSlotPlanAdd" style="margin-top:4px;">${escapeHtml(I18N.t('settings.profiles.slot_plan_add', '+ класс'))}</button>
                            <div class="ctx-help" id="wizSlotPlanSummary" style="margin-top:4px;"></div>
                            <div style="margin-top:10px;padding-top:8px;border-top:1px dashed var(--border-color,#2a3441);">
                                <div style="font-weight:600;font-size:var(--font-size-xs);margin-bottom:6px;">${escapeHtml(I18N.t('settings.profiles.slot_plan_sim_title', 'Проверить запрос'))}</div>
                                <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:flex-end;">
                                    <label style="font-size:var(--font-size-xs);">${escapeHtml(I18N.t('settings.profiles.slot_plan_sim_prompt', 'Prompt, токенов'))}
                                        <input type="number" id="wizSlotPlanSimPrompt" min="0" step="1" value="0" style="width:100px;">
                                    </label>
                                    <label style="font-size:var(--font-size-xs);">${escapeHtml(I18N.t('settings.profiles.slot_plan_sim_max', 'Ответ, токенов'))}
                                        <input type="number" id="wizSlotPlanSimMax" min="0" step="1" value="2048" style="width:100px;">
                                    </label>
                                    <label style="font-size:var(--font-size-xs);">${escapeHtml(I18N.t('settings.profiles.slot_plan_sim_class_label', 'Класс'))}
                                        <select id="wizSlotPlanSimClass" class="form-control" style="width:auto;min-width:170px;"><option value="">${escapeHtml(I18N.t('settings.profiles.slot_plan_sim_class_auto', 'Авто (минимальный подходящий)'))}</option></select>
                                    </label>
                                    <button type="button" class="btn btn-secondary btn-sm" id="wizSlotPlanSimRun">${escapeHtml(I18N.t('settings.profiles.slot_plan_sim_run', 'Проверить'))}</button>
                                </div>
                                <div class="ctx-help" id="wizSlotPlanSimResult" style="margin-top:4px;" aria-live="polite"></div>
                            </div>
                        </div>
                    </div>
                    <div class="wizard-field">
                        <label>${escapeHtml(I18N.t('settings.profiles.batch_size', 'Batch Size (опционально)'))}</label>
                        <input type="number" id="wizBatchSize" value="${state.batchSize}" min="${BATCH_SIZE_MIN}" max="${BATCH_SIZE_MAX}" placeholder="0 = не задано">
                    </div>
                    <div class="wizard-field">
                        <label>${escapeHtml(I18N.t('settings.profiles.num_gpu_layers', 'Num GPU Layers (опционально)'))}
                            <span id="wizNumGpuLayersBadge" class="gpu-layers-badge is-auto">AUTO</span>
                        </label>
                        <input type="number" id="wizNumGpuLayers" value="${state.numGpuLayers}" min="${GPU_LAYERS_MIN}" max="${GPU_LAYERS_MAX}"
                               placeholder="-2=AUTO, -1=все, 0=CPU only"
                               oninput="Utils.updateGpuLayersBadge('wizNumGpuLayers','wizNumGpuLayersBadge')">
                        <div class="gpu-layers-quick-row">
                            <button type="button" class="btn btn-secondary" data-gpu-value="-2"
                                    onclick="Utils.setGpuLayers(-2,'wizNumGpuLayers','wizNumGpuLayersBadge')">AUTO (-2)</button>
                            <button type="button" class="btn btn-secondary" data-gpu-value="-1"
                                    onclick="Utils.setGpuLayers(-1,'wizNumGpuLayers','wizNumGpuLayersBadge')">All (-1)</button>
                            <button type="button" class="btn btn-secondary" data-gpu-value="0"
                                    onclick="Utils.setGpuLayers(0,'wizNumGpuLayers','wizNumGpuLayersBadge')">CPU (0)</button>
                        </div>
                    </div>
                    <div class="wizard-field">
                        <label>${escapeHtml(I18N.t('settings.profiles.placement_policy', 'Политика размещения'))}</label>
                        <select id="wizPlacementPolicy">
                            <option value="auto"${state.placementPolicy === 'auto' ? ' selected' : ''}>${escapeHtml(I18N.t('settings.profiles.placement_auto', 'auto — VRAM → локальная RAM → RAM доноров'))}</option>
                            <option value="require_full_vram"${state.placementPolicy === 'require_full_vram' ? ' selected' : ''}>${escapeHtml(I18N.t('settings.profiles.placement_require_full_vram', 'require_full_vram — только целиком в VRAM'))}</option>
                            <option value="allow_partial_offload"${state.placementPolicy === 'allow_partial_offload' ? ' selected' : ''}>${escapeHtml(I18N.t('settings.profiles.placement_allow_partial_offload', 'allow_partial_offload — частичный offload разрешён'))}</option>
                        </select>
                        <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.placement_policy_help', 'require_full_vram запрещает RAM и частичный offload: если веса и KV не помещаются в VRAM, загрузка отклоняется с числами. auto и allow_partial_offload сохраняют приоритет VRAM → локальная RAM → RAM доноров. Политика применяется при загрузке/перезагрузке по профилю.'))}</div>
                    </div>
                    <div class="wizard-field">
                        <label>${escapeHtml(I18N.t('settings.profiles.notes', 'Заметки'))}</label>
                        <textarea id="wizNotes" rows="2" placeholder="${escapeHtml(I18N.t('settings.profiles.notes', 'Например: 256K для gemma-4'))}">${escapeHtml(state.notes)}</textarea>
                        <label style="display:flex;gap:6px;align-items:center;margin-top:6px;">
                            <input type="checkbox" id="wizPinned" ${state.pinned ? 'checked' : ''}>
                            ${escapeHtml(I18N.t('settings.profiles.pinned', 'Закрепить профиль (не шаблон)'))}
                        </label>
                        <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.pinned_help', 'Шаблон не применяется автоматически. Закреплённый профиль применяется к автозагрузкам и ручным загрузкам. При автозагрузке по запросу клиента явные параметры запроса имеют приоритет; профиль заполняет только незаданные поля.'))}</div>
                        <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.notes_help', 'Свободное описание (назначение, особенности производительности).'))}</div>
                    </div>
                    <div class="wizard-field">
                        <button type="button" class="btn btn-secondary advanced-toggle" id="wizAdvancedToggle">
                            <i class="fas fa-cog"></i> ${escapeHtml(I18N.t('settings.profiles.advanced_toggle_show', 'Показать расширенные'))}
                        </button>
                    </div>
                    <div class="wizard-advanced" id="wizAdvancedSection" style="display:none;">
                        <div class="wizard-field">
                            <label>${escapeHtml(I18N.t('settings.profiles.advanced_section', 'Дополнительно (опциональные override)'))}</label>
                            <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.advanced_section', 'Дополнительно (опциональные override)'))}</div>
                        </div>
                        <div class="wizard-field">
                            <label>${escapeHtml(I18N.t('settings.profiles.flash_attn', 'Flash Attention'))}</label>
                            <select id="wizFlashAttn">
                                <option value="" ${state.flashAttn === '' ? 'selected' : ''}>— inherit —</option>
                                <option value="on" ${state.flashAttn === 'on' ? 'selected' : ''}>on</option>
                                <option value="off" ${state.flashAttn === 'off' ? 'selected' : ''}>off</option>
                            </select>
                            <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.flash_attn_help', 'Включить Flash Attention для KV-cache. nil = наследовать дефолт cppworker\'а.'))}</div>
                        </div>
                        <div class="wizard-field">
                            <label>${escapeHtml(I18N.t('settings.profiles.numa', 'NUMA'))}</label>
                            <select id="wizNUMA">
                                <option value="" ${state.numa === '' ? 'selected' : ''}>— inherit —</option>
                                <option value="on" ${state.numa === 'on' ? 'selected' : ''}>on</option>
                                <option value="off" ${state.numa === 'off' ? 'selected' : ''}>off</option>
                            </select>
                            <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.numa_help', 'NUMA-aware аллокации. Полезно на multi-socket серверах с partial offload.'))}</div>
                        </div>
                        <div class="wizard-field">
                            <label>${escapeHtml(I18N.t('settings.profiles.use_mmap', 'Использовать mmap'))}</label>
                            <select id="wizUseMmap">
                                <option value="" ${state.useMmap === '' ? 'selected' : ''}>— inherit —</option>
                                <option value="on" ${state.useMmap === 'on' ? 'selected' : ''}>on</option>
                                <option value="off" ${state.useMmap === 'off' ? 'selected' : ''}>off</option>
                            </select>
                            <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.use_mmap_help', 'Memory-map файла модели. false = полностью читать в RAM. nil = наследовать.'))}</div>
                        </div>
                        <div class="wizard-field">
                            <label>${escapeHtml(I18N.t('settings.profiles.parallel', 'Параллельные sequences'))}</label>
                            <input type="number" id="wizParallel" value="${state.parallel}" min="0" max="8" placeholder="0 = default (1)">
                            <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.parallel_help', 'Число параллельных sequences (batched generation). > 1 требует больше VRAM (KV-cache × parallel). 0 = оставить дефолт cppworker (1).'))}</div>
                        </div>
                        <div class="wizard-field">
                            <label>${escapeHtml(I18N.t('settings.profiles.kv_cache_type', 'KV-cache quantization'))}</label>
                            <select id="wizKVCacheType">
                                <option value="" ${state.kvCacheType === '' ? 'selected' : ''}>— inherit (F16) —</option>
                                <option value="f16" ${state.kvCacheType === 'f16' ? 'selected' : ''}>f16 (default)</option>
                                <option value="q8_0" ${state.kvCacheType === 'q8_0' ? 'selected' : ''}>q8_0 (-50% VRAM)</option>
                                <option value="q4_0" ${state.kvCacheType === 'q4_0' ? 'selected' : ''}>q4_0 (-75% VRAM)</option>
                            </select>
                            <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.kv_cache_type_help', "Тип квантизации KV-cache. q8_0 экономит ~50% VRAM с минимальной потерей качества. q4_0 экономит ~75%, но заметная потеря на длинных контекстах. '' = default (F16)."))}</div>
                        </div>
                        <div class="wizard-field">
                            <label>${escapeHtml(I18N.t('settings.profiles.enable_reasoning', 'Размышления (reasoning/thinking)'))}</label>
                            <select id="wizEnableReasoning">
                                <option value="" ${state.enableReasoning === '' ? 'selected' : ''}>— наследовать (настройки по умолчанию → env) —</option>
                                <option value="on" ${state.enableReasoning === 'on' ? 'selected' : ''}>включено</option>
                                <option value="off" ${state.enableReasoning === 'off' ? 'selected' : ''}>выключено</option>
                            </select>
                            <div class="ctx-help">${escapeHtml(I18N.t('settings.profiles.enable_reasoning_help', 'Включает soft+native thinking для этой модели (gemma-4, deepseek-r1, qwen3-thinking). «Наследовать» = взять из «настроек по умолчанию для новых моделей», а если и там не задано — из env контейнера cppworker. Значение применяется при следующей загрузке и по кнопке «Применить (reload)».'))}</div>
                        </div>
                        <!-- R861 (2026-12-07): расширенные параметры llama.cpp.
                             Поля рисует cppworker-advanced.js (одна схема на UI и
                             сервер): n_ubatch, load_mode, offload_kqv, op_offload,
                             kv_unified, swa_full, no_perf, n_rs_seq, ctx_type,
                             pooling_type, rope/yarn. До R861 их можно было
                             поменять только правкой config.json/пересборкой образа. -->
                        <div id="wizAdvancedLlama"></div>
                        <!-- R106c (2026-10-12): per-model ТАЙМАУТЫ УБРАНЫ.
                             Договорённость оператора: работа идёт ПО СОСТОЯНИЮ
                             (загрузка/ошибка/готовность), а не по «эфимерному
                             времени» — таймаут ничего не гарантирует, зато молча
                             обрывает длинную генерацию. Вместе с полями убран и
                             переключатель «Reasoning mode (×3 таймаут)»: он
                             существовал только ради этих множителей.
                             Серверные значения (0 = авто) остаются как были. -->
                    </div>
                </div>
                <div class="wizard-footer">
                    <button class="btn btn-secondary" id="wizCancel">${escapeHtml(I18N.t('common.cancel', 'Отмена'))}</button>
                    <button class="btn btn-primary" id="wizSave">${escapeHtml(I18N.t('common.save', 'Сохранить'))}</button>
                </div>
            </div>
        `;
        document.body.appendChild(overlay);
        setupSlotPlanUI(overlay, state);
        // Round 35c+ (2026-08-13): init gpu_layers live badge в wizard.
        // Без этого badge показывает "AUTO" (HTML default) даже если state.numGpuLayers = 0.
        if (typeof Utils !== 'undefined' && Utils.updateGpuLayersBadge) {
            Utils.updateGpuLayersBadge('wizNumGpuLayers', 'wizNumGpuLayersBadge');
        }
        // R861: поля расширенных параметров llama.cpp рисует отдельный модуль
        // (cppworker-advanced.js) — одна схема для UI и сервера. Если модуль не
        // загрузился (кэш старой страницы), форма остаётся работоспособной:
        // просто без дополнительных полей, а advanced не отправляется.
        const advContainer = overlay.querySelector('#wizAdvancedLlama');
        if (advContainer && window.CppWorkerAdvanced) {
            window.CppWorkerAdvanced.render(advContainer, state.advanced);
        } else if (advContainer) {
            advContainer.innerHTML = '<div class="ctx-help">' +
                escapeHtml(I18N.t('settings.profiles.advanced_module_missing',
                    'Модуль расширенных настроек не загрузился — обновите страницу (Ctrl+F5).')) +
                '</div>';
        }
        // Закрытие по клику на оверлей (отмена редактирования — черновик не
        // должен всплыть при следующем открытии).
        overlay.addEventListener('click', e => {
            if (e.target === overlay) {
                clearWizardDraft(draftKey);
                closeWizard();
            }
        });

        // Элементы
        const modelNameInput = overlay.querySelector('#wizModelName');
        const slider = overlay.querySelector('#wizCtxSlider');
        const valueEl = overlay.querySelector('#wizCtxValue');
        const presets = overlay.querySelectorAll('.ctx-preset');
        const maxInput = overlay.querySelector('#wizCtxMax');
        const maxHint = overlay.querySelector('#wizCtxMaxHint');
        const advancedToggle = overlay.querySelector('#wizAdvancedToggle');
        const advancedSection = overlay.querySelector('#wizAdvancedSection');

        // R400: держим максимум не ниже окна прямо в форме, чтобы оператор видел
        // результат до сохранения (а не получал потом отказ по 131072).
        function syncCtxMax() {
            if (!maxInput) return;
            const w = parseInt(slider.value, 10) || 0;
            const m = parseInt(maxInput.value, 10) || 0;
            if (m > 0 && w > m) {
                maxInput.value = String(w);
            }
            if (maxHint) {
                maxHint.textContent = ctxMaxHintText(w, maxInput.value);
            }
        }

        function updatePresets() {
            const v = parseInt(slider.value, 10);
            presets.forEach(btn => {
                const pv = parseInt(btn.dataset.value, 10);
                btn.classList.toggle('active', pv === v);
            });
            valueEl.textContent = formatCtx(v);
            syncCtxMax();
        }
        slider.addEventListener('input', updatePresets);
        if (maxInput) maxInput.addEventListener('input', syncCtxMax);
        presets.forEach(btn => {
            btn.addEventListener('click', () => {
                const v = parseInt(btn.dataset.value, 10);
                if (v === 0) {
                    // Custom — фокус на slider, ничего не делаем
                    slider.focus();
                } else {
                    slider.value = v;
                    updatePresets();
                }
            });
        });
        updatePresets();

        // Advanced toggle (запоминаем состояние)
        advancedToggle.addEventListener('click', () => {
            const isShown = advancedSection.style.display !== 'none';
            advancedSection.style.display = isShown ? 'none' : '';
            advancedToggle.innerHTML = '<i class="fas fa-cog"></i> ' + escapeHtml(
                isShown
                    ? I18N.t('settings.profiles.advanced_toggle_show', 'Показать расширенные')
                    : I18N.t('settings.profiles.advanced_toggle_hide', 'Скрыть расширенные')
            );
        });

        // Handlers кнопок
        overlay.querySelector('#wizCancel').addEventListener('click', () => {
            clearWizardDraft(draftKey);
            closeWizard();
        });
        overlay.querySelector('#wizSave').addEventListener('click', () => onWizardSave(overlay, isNew));

        // R106c (2026-10-12): обработчики «Reasoning mode (×3 таймаут)» и
        // автозаполнения таймаутов удалены вместе с полями. Работа идёт по
        // состоянию: пока модель грузится/генерирует — UI показывает состояние,
        // при ошибке — сразу ошибку (см. gguf-load-progress/preflight), а не
        // «подождём N секунд».

        // Сохранение по Enter
        overlay.addEventListener('keydown', e => {
            if (e.key === 'Enter' && e.target.tagName !== 'BUTTON' && e.target.tagName !== 'SELECT' && e.target.tagName !== 'TEXTAREA') {
                e.preventDefault();
                onWizardSave(overlay, isNew);
            }
        });

        // R909 follow-up: восстановить черновик после advanced-рендера и
        // штатных обработчиков, затем пересчитать зависимые подписи (ctx/GPU).
        // Слушатели ввода вешаем после восстановления, чтобы программная
        // синхронизация не считалась правкой оператора.
        restoreWizardDraft(overlay, draftKey);
        const restoredSlotPlan = overlay.querySelector('#wizSlotPlanEnabled');
        if (restoredSlotPlan && typeof restoredSlotPlan.dispatchEvent === 'function' && typeof Event === 'function') {
            restoredSlotPlan.dispatchEvent(new Event('change'));
        }
        updatePresets();
        if (typeof Utils !== 'undefined' && Utils.updateGpuLayersBadge) {
            Utils.updateGpuLayersBadge('wizNumGpuLayers', 'wizNumGpuLayersBadge');
        }
        overlay.addEventListener('input', () => saveWizardDraft(overlay, draftKey));
        overlay.addEventListener('change', () => saveWizardDraft(overlay, draftKey));

        // Фокус на первое поле
        if (isNew) {
            modelNameInput.focus();
        } else {
            slider.focus();
        }
    }

    function closeWizard() {
        const overlay = document.querySelector('.cpp-profile-wizard');
        if (overlay) overlay.remove();
    }

    function readWizardState(overlay) {
        return {
            contextLength: parseInt(overlay.querySelector('#wizCtxSlider').value, 10),
            batchSize: parseInt(overlay.querySelector('#wizBatchSize').value, 10) || 0,
            numGpuLayers: parseInt(overlay.querySelector('#wizNumGpuLayers').value, 10) || 0,
            flashAttn: overlay.querySelector('#wizFlashAttn').value,
            numa: overlay.querySelector('#wizNUMA').value,
            useMmap: overlay.querySelector('#wizUseMmap').value,
            // Session 16 (2026-06-27): Parallel + KVCacheType (advanced fields).
            parallel: parseInt(overlay.querySelector('#wizParallel').value, 10) || 0,
            kvCacheType: overlay.querySelector('#wizKVCacheType').value,
            // R906.1: политика размещения модели.
            placementPolicy: ((overlay.querySelector('#wizPlacementPolicy') || {}).value || 'auto'),
            // R106b (2026-10-12): reasoning для конкретной модели (3 состояния).
            enableReasoning: ((overlay.querySelector('#wizEnableReasoning') || {}).value || ''),
            pinned: !!(overlay.querySelector('#wizPinned') && overlay.querySelector('#wizPinned').checked),
            notes: (overlay.querySelector('#wizNotes').value || '').trim(),
            // R67a: потолок n_ctx (авто-режим + максимум).
            contextLengthAuto: !!(overlay.querySelector('#wizCtxAuto') && overlay.querySelector('#wizCtxAuto').checked),
            // R400: максимум не может быть ниже окна (см. ctxMaxEffective).
            contextLengthMax: ctxMaxEffective(
                overlay.querySelector('#wizCtxSlider').value,
                (overlay.querySelector('#wizCtxMax') || {}).value),
            // R401 (2026-11-05): primary отключён. Галочки в форме больше нет,
            // поэтому при сохранении флаг всегда снимается — старые профили
            // очищаются при первом же редактировании.
            primary: false,
            // R861: расширенные параметры llama.cpp из формы. Пустой объект =
            // «все поля пусты» → снять настройки (сервер поймёт {} именно так).
            advanced: (window.CppWorkerAdvanced && overlay.querySelector('#wizAdvancedLlama'))
                ? window.CppWorkerAdvanced.read(overlay)
                : null,
            // R1101: план слотов (null = выключен/снять).
            slotPlanEnabled: !!(overlay.querySelector('#wizSlotPlanEnabled') && overlay.querySelector('#wizSlotPlanEnabled').checked),
            slotPlan: readSlotPlanFromOverlay(overlay)
        };
    }

    function validateWizardState(state, name) {
        if (!name) {
            showToast('error', I18N.t('settings.profiles.model_name_required', 'Имя модели обязательно'));
            return false;
        }
        if (state.slotPlanEnabled) {
            const st = slotPlanStats(state.slotPlan);
            if (!st.ok) {
                showToast('error', 'План слотов: ' + st.error);
                return false;
            }
            // План — источник n_ctx/parallel/contextPerSeq; legacy-поля формы
            // приводим к нему до отправки, иначе сервер отвергнет конфликт.
            state.contextLength = st.total;
            state.parallel = st.slots;
        } else if (!state.contextLength || state.contextLength < CTX_MIN || state.contextLength > CTX_MAX) {
            showToast('error', I18N.t('settings.profiles.invalid_n_ctx', 'n_ctx должен быть в [256, 262144]'));
            return false;
        }
        if (state.batchSize < BATCH_SIZE_MIN || state.batchSize > BATCH_SIZE_MAX) {
            showToast('error', 'batchSize должен быть в [0, ' + BATCH_SIZE_MAX + ']');
            return false;
        }
        if (state.numGpuLayers < GPU_LAYERS_MIN || state.numGpuLayers > GPU_LAYERS_MAX) {
            showToast('error', 'numGpuLayers должен быть в [' + GPU_LAYERS_MIN + ', ' + GPU_LAYERS_MAX + ']');
            return false;
        }
        // Session 16 (2026-06-27): Parallel [0..8] + KVCacheType валидация.
        // R1101: при плане число слотов задаёт план (в т.ч. >8), не поле формы.
        if (!state.slotPlanEnabled && (state.parallel < 0 || state.parallel > 8)) {
            showToast('error', 'parallel должен быть в [0, 8]');
            return false;
        }
        const allowedKV = ['', 'f16', 'q8_0', 'q4_0'];
        if (allowedKV.indexOf(state.kvCacheType) === -1) {
            showToast('error', "kvCacheType должен быть одним из ['', 'f16', 'q8_0', 'q4_0']");
            return false;
        }
        // R106b: reasoning — 3 состояния (наследовать / вкл / выкл).
        const allowedReasoning = ['', 'on', 'off'];
        if (allowedReasoning.indexOf(state.enableReasoning) === -1) {
            showToast('error', "enableReasoning должен быть одним из ['', 'on', 'off']");
            return false;
        }
        const allowedPlacement = ['auto', 'require_full_vram', 'allow_partial_offload'];
        if (allowedPlacement.indexOf(state.placementPolicy) === -1) {
            showToast('error', "placementPolicy должен быть одним из ['auto', 'require_full_vram', 'allow_partial_offload']");
            return false;
        }
        // R106c (2026-10-12): валидация таймаутов удалена вместе с полями
        // (в форме их больше нет — работа идёт по состоянию, а не по времени).
        // R861: расширенные параметры llama.cpp — та же валидация, что на
        // сервере (pkg/types.LlamaAdvanced.Validate). Ошибку показываем до
        // отправки: иначе сервер ответит 400 и профиль не сохранится.
        if (state.advanced && window.CppWorkerAdvanced) {
            const advCheck = window.CppWorkerAdvanced.validate(state.advanced);
            if (!advCheck.ok) {
                showToast('error', I18N.t('settings.profiles.advanced_invalid', 'Расширенные параметры: ') + advCheck.error);
                return false;
            }
        }
        return true;
    }

    async function onWizardSave(overlay, isNew) {
        const name = (overlay.querySelector('#wizModelName').value || '').trim();
        const state = readWizardState(overlay);

        if (!validateWizardState(state, name)) {
            return;
        }

        const body = wizardStateToProfileBody(state);
        try {
            await PROFILES.upsert(name, body);
            clearWizardDraft(wizardDraftKey(isNew, name));
            closeWizard();
            // R691: профиль записан — кэш списка профилей, каталога и параметров
            // моделей больше не свежий (заглушки не будет: последнее содержимое
            // остаётся, пока идёт ответ).
            invalidateCachedBlocks('saved', ['cppProfiles', 'cppModelCatalog', 'modelProfile']);
            await loadAndRender();

            // R83 (2026-09-29): «нажал Сохранить — ничего не изменилось».
            //
            // PUT профиля ТОЛЬКО сохраняет настройки. Уже загруженная модель
            // продолжает работать со СТАРЫМИ параметрами, пока профиль не
            // применён (reload): оператор сохранял n_ctx/parallel/kvCacheType,
            // видел «Профиль сохранён» и ждал эффекта, которого не было.
            // Теперь говорим прямо, что дальше, и предлагаем применить сразу.
            const isLoaded = isModelLoadedNow(name);
            if (isLoaded) {
                const applyNow = confirm(I18N.t('settings.profiles.saved_needs_apply_confirm',
                    'Профиль сохранён. Загруженная модель пока работает со СТАРЫМИ настройками.\n\n' +
                    'Применить сейчас? Модель будет перезагружена (несколько секунд/минут, ' +
                    'активные запросы к ней прервутся).\n\n' +
                    '«Отмена» — настройки применятся при следующей загрузке модели.'));
                if (applyNow) {
                    await applyProfileWithProgress(name);
                } else {
                    showToast('warning', I18N.t('settings.profiles.saved_not_applied',
                        'Профиль сохранён. Модель работает со старыми настройками — ' +
                        'изменения применятся при следующей загрузке или по кнопке «Применить (reload)».'));
                }
            } else {
                showToast('success', isNew
                    ? I18N.t('settings.profiles.created', 'Профиль создан')
                    : I18N.t('settings.profiles.updated', 'Профиль обновлён'));
            }
        } catch (err) {
            showToast('error', err.message || String(err));
        }
    }

    // isModelLoadedNow — загружена ли модель прямо сейчас (по данным последнего
    // опроса /api/v1/cluster/models/loaded, который кладёт app.js в
    // window.CPPWORKER_LOADED_MODELS). Имя может быть как именем модели, так и
    // именем файла — сравниваем в обе стороны, как это делает профиль-резолвер
    // балансера.
    function isModelLoadedNow(name) {
        try {
            const models = (window.CPPWORKER_LOADED_MODELS && window.CPPWORKER_LOADED_MODELS.models) || [];
            if (!models.length) return false;
            const target = String(name || '').toLowerCase();
            return models.some(function (m) {
                const n = String(m.name || '').toLowerCase();
                const p = String(m.path || '').toLowerCase();
                return n === target || p.indexOf(target) >= 0 || (target && target.indexOf(n) >= 0);
            });
        } catch (e) {
            return false;
        }
    }

    // ----- Текст модалки прогресса: СКОУП применения (R826) -----
    //
    // ЖИВАЯ ЖАЛОБА: «перезагрузка на одном бэкенде параметров модели помечается
    // как перезагрузка этой модели на всех бэкендах — это опечатка в окне или
    // реально модель перезагружается на всех бэкендах?»
    //
    // ФАКТ: применение из карточки бэкенда идёт с `?backend=<id>` (R228) и
    // перезагружает ТОЛЬКО выбранный бэкенд (sync- и async-путь фильтруют состав
    // одним matchesBackendFilter). А окно говорило «Reload модели на бэкендах…» —
    // множественным числом. Оператор читал это как «трогает все», и правильно:
    // текст обязан называть фактический скоуп.
    function scopeReloadText(backendID) {
        if (backendID) {
            return I18N.t('settings.profiles.step_reload_one', { backend: String(backendID) });
        }
        return I18N.t('settings.profiles.step_reload', 'Reload модели на бэкендах…');
    }

    // scopeAppliedText — итоговый тост с тем же скоупом.
    function scopeAppliedText(backendID, hasErrors) {
        if (backendID) {
            return hasErrors
                ? I18N.t('settings.profiles.applied_one_with_errors', { backend: String(backendID) })
                : I18N.t('settings.profiles.applied_one', { backend: String(backendID) });
        }
        return hasErrors
            ? I18N.t('settings.profiles.applied_with_errors', 'Профиль применён с ошибками на нескольких бэкендах')
            : I18N.t('settings.profiles.applied', 'Профиль применён');
    }

    // ----- Apply with progress modal (Round 26 v0.5.13) -----
    // Async path: detect busy → 202 + SSE progress → terminal state.
    // Sync path: 200 + final backends list → close modal.
    //
    // R493 (2026-11-17): третий аргумент `applier` — ТОЧКА ПОДКЛЮЧЕНИЯ для
    // страницы «Справка и шаблоны» (reference-page.js). Применение шаблона на
    // сервере — это тот же путь профилей (мерж + validateModelProfile + reload
    // через существующий apply, design §3.4), но HTTP-ручка у него своя:
    // POST /api/v1/reference/templates/{id}/apply. Чтобы не заводить второй
    // механизм прогресса/SSE (это прямо запрещено, design §7 п.11), модалка
    // принимает функцию применения и работает с её ответом как обычно:
    // 200 — синхронный финал, 202 + applyId — существующий SSE/polling.
    // Без аргумента поведение прежнее (PROFILES.apply) — остальные вызовы не
    // затронуты.
    async function applyProfileWithProgress(modelName, backendID, applier) {
        const applyFn = (typeof applier === 'function')
            ? applier
            : function () { return PROFILES.apply(modelName, undefined, backendID); };
        // R691: применение профиля меняет эффективные значения модели — кэш
        // параметров модели (и каталога, где видно «свой профиль») устарел.
        invalidateCachedBlocks('saved', ['modelProfile', 'cppModelCatalog']);
        // Создаём modal
        const overlay = document.createElement('div');
        overlay.className = 'mode-wizard-overlay';
        overlay.innerHTML = `
            <div class="mode-wizard-modal" style="max-width:520px;">
                <div class="wizard-header">
                    <h3>${escapeHtml(I18N.t('settings.profiles.applying', 'Применение профиля…'))}</h3>
                </div>
                <div class="wizard-desc cpp-reload-progress" id="reloadProgressBody">
                    <div class="reload-step pending" data-step="save">
                        <span class="reload-step-icon">⏵</span>
                        <span class="reload-step-text">${escapeHtml(I18N.t('settings.profiles.step_save', 'Сохранение профиля…'))}</span>
                    </div>
                    <div class="reload-step pending" data-step="reload">
                        <span class="reload-step-icon">⏵</span>
                        <span class="reload-step-text">${escapeHtml(scopeReloadText(backendID))}</span>
                    </div>
                    <div class="reload-step pending" data-step="busy" id="busyStep" style="display:none;">
                        <span class="reload-step-icon">⏵</span>
                        <span class="reload-step-text">${escapeHtml(I18N.t('settings.profiles.step_busy', 'Ожидание завершения активных генераций…'))}</span>
                    </div>
                    <div class="reload-progress-bar"><div class="reload-progress-fill" id="reloadProgressFill"></div></div>
                </div>
                <div class="wizard-footer">
                    <button class="btn btn-secondary" id="reloadClose" disabled>${escapeHtml(I18N.t('common.close', 'Закрыть'))}</button>
                </div>
            </div>
        `;
        document.body.appendChild(overlay);

        const closeBtn = overlay.querySelector('#reloadClose');
        const fillEl = overlay.querySelector('#reloadProgressFill');
        const steps = {
            save: overlay.querySelector('[data-step="save"]'),
            reload: overlay.querySelector('[data-step="reload"]'),
            busy: overlay.querySelector('[data-step="busy"]')
        };

        function setStep(name, state) {
            const el = steps[name];
            if (!el) return;
            el.style.display = '';
            el.classList.remove('pending', 'running', 'done', 'error');
            el.classList.add(state);
            const icon = el.querySelector('.reload-step-icon');
            if (state === 'running') icon.textContent = '⟳';
            else if (state === 'done') icon.textContent = '✓';
            else if (state === 'error') icon.textContent = '✗';
            else icon.textContent = '⏵';
        }

        function renderBackendResults(backends) {
            const body = overlay.querySelector('#reloadProgressBody');
            const details = (backends || []).map(b => {
                let icon = '·';
                let cls = 'pending';
                if (b.status === 'reloaded') { icon = '✓'; cls = 'done'; }
                else if (b.status === 'skipped') { icon = '⤳'; cls = 'pending'; }
                else if (b.status === 'error') { icon = '✗'; cls = 'error'; }
                const msg = b.message ? ' — ' + escapeHtml(b.message) : '';
                return `<div class="reload-step ${cls}"><span class="reload-step-icon">${icon}</span><span class="reload-step-text">${escapeHtml(b.backendId)}${msg}</span></div>`;
            }).join('');
            if (details) {
                body.insertAdjacentHTML('beforeend', details);
            } else {
                body.insertAdjacentHTML('beforeend', '<div class="reload-step pending"><span class="reload-step-icon">·</span><span class="reload-step-text">No llama.cpp backends registered</span></div>');
            }
        }

        try {
            // Шаг 1: save+reload в одном вызове
            setStep('save', 'running');
            fillEl.style.width = '20%';

            const resp = await applyFn();
            // R493: имя для progress/status берём из ОТВЕТА, если сервер его
            // вернул — он нормализован на границе API профилей (снят `.gguf`,
            // NormalizeModelProfileKey). Иначе остаёмся на переданном имени.
            const progressModel = (resp && resp.model) ? resp.model : modelName;

            setStep('save', 'done');

            // Если 202 — async path (buggy бэкенд был занят).
            // Используем SSE для live прогресса.
            if (resp._status === 202 && resp.applyId && APPLY_PROGRESS) {
                fillEl.style.width = '30%';
                setStep('busy', 'running');
                steps.busy.querySelector('.reload-step-text').textContent =
                    // Параметры передаём ОБЪЕКТОМ: i18n/index.js.t(key, params) —
                    // второй аргумент это подстановки, а не текст fallback. Раньше
                    // сюда шла готовая строка, поэтому при наличии перевода с
                    // {count} число не подставлялось бы вовсе.
                    I18N.t('settings.profiles.step_busy_with_count',
                        { count: resp.initialActiveQueries || 0 });

                // Попробуем EventSource (SSE), fallback на polling
                const useSSE = typeof EventSource !== 'undefined';
                if (useSSE) {
                    const es = APPLY_PROGRESS.streamProgress(progressModel, resp.applyId, {
                        onProgress: (data) => {
                            if (data.state === 'reloading') {
                                setStep('busy', 'done');
                                setStep('reload', 'running');
                                fillEl.style.width = '70%';
                            }
                            // Update per-backend status
                            if (data.backends) {
                                Object.keys(data.backends).forEach(bid => {
                                    const b = data.backends[bid];
                                    // Find or add a step for this backend
                                    let stepEl = overlay.querySelector('[data-backend-id="' + bid + '"]');
                                    if (!stepEl) {
                                        const html = `<div class="reload-step pending" data-backend-id="${escapeHtml(bid)}">
                                            <span class="reload-step-icon">·</span>
                                            <span class="reload-step-text">${escapeHtml(bid)}</span>
                                        </div>`;
                                        overlay.querySelector('#reloadProgressBody').insertAdjacentHTML('beforeend', html);
                                        stepEl = overlay.querySelector('[data-backend-id="' + bid + '"]');
                                    }
                                    stepEl.classList.remove('pending', 'running', 'done', 'error');
                                    let cls = 'pending';
                                    if (b.status === 'reloaded') cls = 'done';
                                    else if (b.status === 'error') cls = 'error';
                                    else if (b.status === 'pending') cls = 'running';
                                    stepEl.classList.add(cls);
                                    const icon = stepEl.querySelector('.reload-step-icon');
                                    if (b.status === 'reloaded') icon.textContent = '✓';
                                    else if (b.status === 'error') icon.textContent = '✗';
                                    else if (b.status === 'pending') icon.textContent = '⟳';
                                    else icon.textContent = '⏵';
                                    const txt = stepEl.querySelector('.reload-step-text');
                                    txt.textContent = bid + (b.message ? ' — ' + b.message : '');
                                });
                            }
                        },
                        onComplete: (data) => {
                            // Финализация
                            setStep('reload', 'done');
                            fillEl.style.width = '100%';
                            // Replace per-backend steps with final results
                            const body = overlay.querySelector('#reloadProgressBody');
                            body.querySelectorAll('[data-backend-id]').forEach(el => el.remove());
                            renderBackendResults(data.result && data.result.backends);

                            const errors = (data.result && data.result.backends || []).filter(b => b.status === 'error');
                            if (errors.length > 0) {
                                showToast('warning', scopeAppliedText(backendID, true));
                            } else {
                                showToast('success', scopeAppliedText(backendID, false));
                            }
                            closeBtn.disabled = false;
                        },
                        onError: () => {
                            // SSE упал — fallback на polling
                            pollUntilDone(progressModel, resp.applyId, overlay, setStep, fillEl, renderBackendResults, closeBtn, backendID);
                        }
                    });
                    // Cleanup: close EventSource when overlay closed
                    closeBtn.addEventListener('click', () => { try { es.close(); } catch (_) {} overlay.remove(); });
                } else {
                    // Polling fallback
                    pollUntilDone(progressModel, resp.applyId, overlay, setStep, fillEl, renderBackendResults, closeBtn, backendID);
                    closeBtn.addEventListener('click', () => overlay.remove());
                }
                return; // async path, close button enabled by callbacks
            }

            // Sync path (200) — все бэкенды были idle, reload сделался в момент запроса
            setStep('reload', 'running');
            fillEl.style.width = '70%';

            renderBackendResults(resp.backends);

            setStep('reload', 'done');
            fillEl.style.width = '100%';

            const errors = (resp.backends || []).filter(b => b.status === 'error');
            if (errors.length > 0) {
                showToast('warning', scopeAppliedText(backendID, true));
            } else {
                showToast('success', scopeAppliedText(backendID, false));
            }
        } catch (err) {
            setStep('save', 'error');
            setStep('reload', 'error');
            showToast('error', err.message || String(err));
        } finally {
            closeBtn.disabled = false;
        }

        closeBtn.addEventListener('click', () => overlay.remove());
    }

    /**
     * Polling fallback если EventSource не работает.
     * Опрос /status каждые 1s пока terminal.
     */
    async function pollUntilDone(modelName, applyId, overlay, setStep, fillEl, renderBackendResults, closeBtn, backendID) {
        try {
            const final = await APPLY_PROGRESS.pollStatus(modelName, applyId, 300000);
            setStep('reload', 'done');
            fillEl.style.width = '100%';
            const body = overlay.querySelector('#reloadProgressBody');
            body.querySelectorAll('[data-backend-id]').forEach(el => el.remove());
            renderBackendResults(final.result && final.result.backends);

            const errors = (final.result && final.result.backends || []).filter(b => b.status === 'error');
            if (errors.length > 0) {
                showToast('warning', scopeAppliedText(backendID, true));
            } else {
                showToast('success', scopeAppliedText(backendID, false));
            }
        } catch (err) {
            showToast('error', 'Polling failed: ' + (err.message || err));
        } finally {
            closeBtn.disabled = false;
        }
    }

    // ----- Helpers -----

    function escapeHtml(s) {
        if (s == null) return '';
        return String(s)
            .replace(/&/g, '&')
            .replace(/</g, '<')
            .replace(/>/g, '>')
            .replace(/"/g, '"')
            .replace(/'/g, '&#39;');
    }

    function showToast(kind, message) {
        if (typeof window.showToast === 'function') {
            window.showToast(kind, message);
            return;
        }
        if (kind === 'error') console.error(message);
        else console.log(message);
        // Fallback
        const container = document.getElementById('toastContainer');
        if (!container) return;
        const t = document.createElement('div');
        t.className = 'toast ' + kind;
        t.textContent = message;
        container.appendChild(t);
        setTimeout(() => t.remove(), 5000);
    }

    // ----- Init -----

    function init() {
        const addBtn = document.getElementById('cppProfileAddBtn');
        if (addBtn && !addBtn._ggufBound) {
            addBtn.addEventListener('click', () => openWizard('', null));
        }
        // Загружаем при заходе на секцию (когда settings открывается)
        const section = document.getElementById('section-llama-cpp');
        if (section) {
            // Mutation observer на display — перезагружаем список при показе
            const observer = new MutationObserver(() => {
                if (section.style.display !== 'none') {
                    loadAndRender();
                }
            });
            observer.observe(section, { attributes: true, attributeFilter: ['style'] });
            // Первичная загрузка, если секция уже видима
            if (section.style.display !== 'none') {
                loadAndRender();
            }
        }
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    // ----- R691: регистрация блоков в кэше страницы ---------------------------

    // Регистрируем ОДИН раз на страницу (register идемпотентен по kind). Блоки
    // живут на вкладке «Настройки» правой панели GGUF; selector намеренно
    // включает и id (страница «Настройки»), и data-role (вкладка GGUF), потому
    // что restore() ищет их ТОЛЬКО внутри пересобранной панели.
    //
    // revalidate — заново запросить данные блока. Вызывается после пересборки
    // панели: кэш подставил последнее содержимое, ответ заменит его свежим.
    (function registerAsyncBlocks() {
        const C = asyncCache();
        if (!C || typeof C.register !== 'function') return;
        C.register({
            kind: 'cppProfiles',
            pane: 'profiles',
            selector: '#cppProfilesList',
            render: function (el, data) {
                renderProfiles((data && data.models) || {}, el);
            },
            revalidate: function () { loadAndRender(); }
        });
        C.register({
            kind: 'cppLoadDefaults',
            pane: 'profiles',
            selector: '[data-role="cpp-load-defaults"], #cppLoadDefaults',
            render: function (el, data) {
                renderLoadDefaults(data || {}, el);
            },
            revalidate: function () { loadAndRenderDefaults(); }
        });
        C.register({
            kind: 'cppModelCatalog',
            pane: 'profiles',
            selector: '[data-role="cpp-model-catalog"], #cppModelCatalog',
            render: function (el, data) {
                renderModelCatalog(data || {}, el);
            },
            revalidate: function () { loadAndRenderCatalog(); }
        });
    })();

    // Экспорт для тестов и debugging
    window.CppWorkerParams = {
        loadAndRender,
        // R1103: чистые функции плана слотов для тестов и диагностики.
        slotPlanStats,
        slotPlanSimulate,
        // R909 stage 3: разметка карточки/пустого состояния для keyed-острова.
        renderProfileItem,
        renderProfilesEmptyHtml,
        // R691: содержимое блоков из кэша (без сети) и пометка «устарело».
        paintCachedBlocks,
        invalidateCachedBlocks,
        openWizard,
        applyProfileWithProgress,
        // R826: текст окна прогресса называет ФАКТИЧЕСКИЙ скоуп применения
        // (выбранный бэкенд / все, где модель загружена).
        scopeReloadText,
        scopeAppliedText,
        profileToWizardState,
        wizardStateToProfileBody,
        CTX_PRESETS,
        CTX_MIN,
        CTX_MAX
    };
})();
