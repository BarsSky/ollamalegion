/**
 * image-page.js — R-Image Phase 9 (2026-10-03): страница «Image-модели».
 *
 * Что делает (табы «Модели на диске», «Загруженные», «Настройки»):
 *   1. Выбор image-бэкенда и модели в шапке страницы.
 *   2. Управление image-моделями (bundle): список, load / unload, прогресс загрузки.
 *   3. Монтирование редактора профилей (window.ImageProfiles.mount).
 *
 * ЧЕГО ЗДЕСЬ БОЛЬШЕ НЕТ (Phase 9): загрузки bundle с HuggingFace. Она переехала
 * в таб-модуль image-models-hf.js вместе со своими шагами (поиск репозитория →
 * выбор файлов с предложенными ролями → bundle-загрузка → история загрузок).
 * Причина: ручная форма «строка = repo + filename + роль» требовала от оператора
 * знать имена файлов в репозитории заранее, а поля вводились вслепую; стиль
 * страницы «GGUF модели» (поиск → файлы → отметки) эту работу убирает. Держать
 * обе реализации — значит однажды починить одну и забыть другую, поэтому старый
 * код удалён, а не «оставлен на всякий случай».
 *
 * ПОЧЕМУ БОЛЬШЕ НЕТ ГЕНЕРАЦИИ, РЕЗУЛЬТАТА И ГАЛЕРЕИ (Phase 9):
 *   WebUI — панель настройки балансера и понимания состояния системы: какие
 *   image-бэкенды есть, какие модели лежат на диске, что загружено, как идёт
 *   скачивание с HF. Показ сгенерированных картинок — задача клиентов
 *   (OpenAI/A1111 на :18079): у клиента есть и превью, и своя история, и правка
 *   результата. Дублирование этого в WebUI тянуло за собой форму генерации,
 *   разбор ответа воркера, localStorage-историю с бюджетом в 5 МБ и галерею —
 *   то есть вторую страницу, которая повторяла клиента и для настройки была не
 *   нужна. Проверка «движок отвечает» осталась отдельной кнопкой «Проверка
 *   бэкенда» (image-models-page.js): она шлёт 1 шаг 64x64 и НЕ рисует картинку.
 *
 * ПОЧЕМУ свой мини-клиент, а не GgufApi.requestViaBackend:
 *   - путь прокси другой: /api/v1/image/backends/{id}/proxy (у GGUF —
 *     /api/v1/gguf/backends/{id}/proxy);
 *   - HF-путям нужен заголовок X-HF-Token, а ветку GGUF-клиента трогать нельзя.
 *   Контрольные вызовы ограничены 15 с: загрузку модели и скачивание файлов
 *   выполняет воркер фоном, UI только запускает их и опрашивает прогресс.
 *
 * Зависимости (уже загружены, см. webui/index.html): window.I18N, window.Api,
 * window.ImageProfiles (редактор профилей, грузится до этого файла).
 * Экспорт: window.ImagePage.
 */
(function () {
    'use strict';

    // ---- Ключи localStorage ----
    // (HF-токен и его ключ живут теперь в image-models-hf.js: он единственный,
    // кто ходит в /api/hf/*. Ключ там ТОТ ЖЕ — 'ollamalegion_hf_token', общий с
    // GgufApi, чтобы оператор не вводил токен дважды на трёх страницах.)

    // ---- Таймауты и интервалы ----
    var TIMEOUT_CONTROL_MS = 15000;
    // R768: перечитывание реестра моделей на воркере — это обход каталога с
    // чтением заголовков файлов (на диске стенда десятки гигабайт), поэтому
    // потолок выше обычного управляющего запроса, но всё же есть: без него
    // зависший воркер держал бы кнопку в вечном «перечитываю».
    var TIMEOUT_RESCAN_MS = 60000;
    var LOAD_POLL_MS = 1500;

    // ---- Пути воркера (контракт плана §5.3, проксируются балансером) ----
    var PATH_MODELS = '/api/image/models';
    var PATH_MODEL_LOAD = '/api/image/models/load';
    var PATH_MODEL_UNLOAD = '/api/image/models/unload';
    var PATH_MODEL_DELETE = '/api/image/models/delete';
    var PATH_LOAD_PROGRESS = '/api/image/models/load/progress';
    // SSE-вариант того же прогресса: приходит push-обновлениями, а не опросом
    // (cmd/sdworker/router.go: /api/image/models/load/progress/stream).
    var PATH_LOAD_PROGRESS_STREAM = '/api/image/models/load/progress/stream';

    // =====================================================================
    // Pure helpers — не трогают DOM, поэтому покрыты юнит-тестами
    // (webui/js/modules/image-page.test.js, запуск: node <файл>).
    // =====================================================================

    /**
     * Экранирование HTML без document.createElement — чтобы модуль можно было
     * прогонять в node без DOM (Utils.escapeHtml требует document).
     */
    function escapeHtml(text) {
        if (text === null || text === undefined) return '';
        return String(text)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#39;');
    }

    /**
     * Байты → человекочитаемо. 1024-базная шкала (как Utils.formatMB), но с
     * полным набором единиц: размеры image-бандлов от 300 МБ до 12 ГБ.
     */
    function formatBytes(n) {
        if (n === null || n === undefined || n === '' || isNaN(Number(n))) return '-';
        var v = Number(n);
        if (v <= 0) return '0 B';
        var units = ['B', 'KB', 'MB', 'GB', 'TB'];
        var i = 0;
        while (v >= 1024 && i < units.length - 1) { v = v / 1024; i++; }
        return (i === 0 ? String(Math.round(v)) : v.toFixed(v >= 100 ? 0 : 1)) + ' ' + units[i];
    }

    /** Длительность: 12s / 1m 05s / 1h 02m. */
    function formatDuration(ms) {
        if (!ms || ms < 0 || isNaN(Number(ms))) return '0s';
        var sec = Math.floor(Number(ms) / 1000);
        if (sec < 60) return sec + 's';
        var min = Math.floor(sec / 60);
        var s = sec % 60;
        if (min < 60) return min + 'm ' + (s < 10 ? '0' + s : s) + 's';
        var h = Math.floor(min / 60);
        var m = min % 60;
        return h + 'h ' + (m < 10 ? '0' + m : m) + 'm';
    }

    /**
     * Разбор ошибки: OpenAI-конверт {error:{message,type,code}} (его отдаёт
     * ImageRouter для /v1/*, image_router.go:144-153), плоский
     * {error,message} (остальные пути) либо сырой текст/HTML.
     */
    function parseOpenAIError(body, status) {
        var fallback = 'HTTP ' + (status || '?');
        if (body === null || body === undefined || body === '') return fallback;
        if (typeof body === 'string') {
            var text = body.trim();
            if (!text) return fallback;
            if (text.charAt(0) === '{' || text.charAt(0) === '[') {
                try { return parseOpenAIError(JSON.parse(text), status); } catch (e) { /* не JSON */ }
            }
            return text.length > 400 ? text.slice(0, 400) + '...' : text;
        }
        if (typeof body === 'object') {
            var err = body.error;
            if (typeof err === 'string' && err) return err;
            if (err && typeof err === 'object') {
                var msg = err.message || err.code || '';
                if (msg && err.code && err.message) return msg + ' (' + err.code + ')';
                if (msg) return String(msg);
            }
            if (body.message) return String(body.message);
            if (body.detail) return String(body.detail);
        }
        return fallback;
    }

    /**
     * Состав bundle → короткая строка ролей для таблицы («diffusion, vae, clip_l»).
     *
     * ЗАЧЕМ: без состава таблица отвечает «модель есть», но не отвечает на вопрос
     * оператора «а VAE в ней есть?» — а именно из-за отсутствующего VAE sd-server
     * падает при загрузке FLUX/SD3 (pkg/types/image_model.go:260). Роли приходят
     * с сервера (types.ImageModelFile.Role), в JS ничего не выводится из имён.
     */
    function rolesSummary(files) {
        var list = Array.isArray(files) ? files : [];
        var seen = [];
        list.forEach(function (f) {
            var role = String((f && (f.role || f.Role)) || '').trim();
            if (role && seen.indexOf(role) === -1) seen.push(role);
        });
        return seen;
    }

    /** GET /api/image/models → нормализованный список моделей. */
    function normalizeModels(data) {
        var arr = [];
        if (Array.isArray(data)) arr = data;
        else if (data && Array.isArray(data.models)) arr = data.models;
        return arr.map(function (m) {
            m = m || {};
            var d = m.defaults || {};
            var files = Array.isArray(m.files) ? m.files : [];
            return {
                name: m.name || m.id || '',
                state: String(m.state || 'not_loaded'),
                size_bytes: Number(m.size_bytes || m.sizeBytes || 0),
                family: m.family || '',
                active_queries: Number(m.active_queries || m.activeQueries || 0),
                vram_estimate_mb: Number(m.vram_estimate_mb || m.vramEstimateMB || m.vramEstimateMb || 0),
                // Дефолты профиля (steps/cfgScale/sampler/scheduler/width/height/negativePrompt).
                // Форму генерации из WebUI убрали, но сервер их отдаёт, а список
                // моделей - это ещё и обзор состава профиля.
                defaults: d,
                // Состав bundle: роли файлов + признак применённого профиля.
                roles: rolesSummary(files),
                files_count: files.length,
                // R751: состав с фактическим состоянием диска нужен панели
                // управления файлами группы (докачать/перекачать/удалить), а
                // вердикт compat - кнопкам «чего не хватает». Раньше оба поля
                // отбрасывались здесь, поэтому таблица «Модели на диске» никогда
                // не показывала вердикт и кнопки компонентов R710.
                files: files.map(function (f) {
                    f = f || {};
                    return {
                        role: String(f.role || ''),
                        repo: String(f.repo || ''),
                        filename: String(f.filename || ''),
                        revision: String(f.revision || ''),
                        sizeBytes: Number(f.size_bytes || f.sizeBytes || 0),
                        localPath: String(f.localPath || f.local_path || ''),
                        // present отсутствует у старого воркера: «не сообщено» и
                        // «нет файла» - разные состояния, их нельзя склеивать.
                        present: (f.present === true || f.present === false) ? f.present : null,
                        diskSizeBytes: Number(f.diskSizeBytes || f.disk_size_bytes || 0),
                        partialBytes: Number(f.partialBytes || f.partial_bytes || 0),
                        unregistered: !!f.unregistered
                    };
                }),
                compat: m.compat || null,
                notes: String(m.notes || ''),
                bundle_path: m.bundle_path || m.bundlePath || '',
                loaded_at: m.loaded_at || m.loadedAt || '',
                disabled: !!m.disabled
            };
        }).filter(function (m) { return !!m.name; });
    }

    /**
     * Список бэкендов → нормализованный вид.
     * @param {*} data ответ /api/v1/image/backends или /api/v1/backends
     * @param {boolean} onlyImageType true для /api/v1/backends: там лежат ВСЕ
     *        типы, и image-бэкенды надо отфильтровать по type/backendType/engine.
     */
    function normalizeBackends(data, onlyImageType) {
        var arr = [];
        if (Array.isArray(data)) arr = data;
        else if (data && Array.isArray(data.backends)) arr = data.backends;
        return arr.map(function (b) {
            b = b || {};
            var rawType = String(b.type || b.backendType || b.backend_type || b.engine || '').toLowerCase();
            return {
                id: b.id || b.ID || '',
                name: b.name || b.id || '',
                host: b.host || '',
                // imagePort — поле конфига image-бэкенда (Backend.ImagePort,
                // fallback EffectiveImagePort() на сервере); image_port — на случай
                // snake_case-сериализации в чужих хендлерах.
                imagePort: Number(b.imagePort || b.image_port || 0),
                status: b.status || '',
                type: rawType
            };
        }).filter(function (b) {
            if (!b.id) return false;
            if (!onlyImageType) return true;
            return b.type === 'image_cpp' || b.type === 'sd_cpp' || b.type === 'sdcpp';
        });
    }

    /** Состояние модели → ключ i18n (переиспользуем gguf.model_state_*). */
    function stateLabelKey(st) {
        var s = String(st || '').toLowerCase();
        if (s === 'loaded') return 'gguf.model_state_loaded';
        if (s === 'loading') return 'gguf.model_state_loading';
        if (s === 'error' || s === 'failed') return 'gguf.model_state_error';
        return 'gguf.model_state_unloaded';
    }

    /**
     * Нормализация ответа /api/image/models/load/progress к одному снимку.
     *
     * Формы ответа, которые надо поддержать:
     *   - image-воркер (cmd/sdworker/handlers_model.go:318-338):
     *     { progress: {state, model, stage, elapsed_ms, error, events}, state, model, pid };
     *   - зеркало cppworker-контракта: { models: [{name, state, loadingStartedAt, ...}] };
     *   - одиночный объект {name|model, state, error}.
     *
     * Возвращает {state, stage, elapsedMs, error, model} либо null, если запись
     * про запрошенную модель отсутствует (значит, загрузка уже завершилась и
     * трекер её не помнит).
     */
    function normalizeLoadProgress(data, name) {
        var p = data || {};
        var arr = [];
        if (Array.isArray(p)) arr = p;
        else if (Array.isArray(p.models)) arr = p.models;
        else if (p.progress && typeof p.progress === 'object') arr = [p.progress];
        else if (p.name || p.model || p.state) arr = [p];
        if (!arr.length) return null;
        var entry = null;
        for (var i = 0; i < arr.length; i++) {
            var n = arr[i].name || arr[i].model || '';
            if (!name || n === name || n === '') { entry = arr[i]; break; }
        }
        if (!entry) return null;
        return {
            state: String(entry.state || ''),
            stage: String(entry.stage || ''),
            // elapsed_ms — формат image-воркера, elapsedMs — зеркало cppworker.
            elapsedMs: Number(entry.elapsed_ms || entry.elapsedMs || 0),
            // progressPct обычно отсутствует (sd-server процента не отдаёт) —
            // оставляем NaN, чтобы UI не рисовал выдуманную полосу.
            progressPct: entry.progressPct !== undefined ? Number(entry.progressPct) : NaN,
            error: entry.error || '',
            model: entry.name || entry.model || ''
        };
    }

    /**
     * backendHostCounts — R-MultiHost (2026-10-07): сколько бэкендов объявили
     * каждый host. Имя хоста идентичностью НЕ является: на двух машинах с
     * одинаковым compose контейнеры называются одинаково, и тогда URL одного из
     * бэкендов ведёт на чужую машину.
     */
    function backendHostCounts(backends) {
        var counts = {};
        (backends || []).forEach(function (b) {
            if (b && b.host) counts[b.host] = (counts[b.host] || 0) + 1;
        });
        return counts;
    }

    /**
     * backendOptionLabel — подпись бэкенда в селекте {label, ambiguous}.
     * ambiguous=true, когда такой же host есть ещё у кого-то: в этом случае
     * список моделей и скачивание могут относиться к соседней машине.
     */
    function backendOptionLabel(b, hostCounts) {
        var label = (b && (b.name || b.id)) || '';
        if (b && b.host) {
            label += ' (' + b.host + (b.imagePort ? ':' + b.imagePort : '') + ')';
        }
        var ambiguous = !!(b && b.host && hostCounts && hostCounts[b.host] > 1);
        if (ambiguous) label = '\u26a0 ' + label;
        return { label: label, ambiguous: ambiguous };
    }

    var pure = {
        escapeHtml: escapeHtml,        formatBytes: formatBytes,
        formatDuration: formatDuration,
        parseOpenAIError: parseOpenAIError,
        normalizeModels: normalizeModels,
        normalizeBackends: normalizeBackends,
        rolesSummary: rolesSummary,
        stateLabelKey: stateLabelKey,
        normalizeLoadProgress: normalizeLoadProgress,
        backendHostCounts: backendHostCounts,
        backendOptionLabel: backendOptionLabel
    };

    // =====================================================================
    // Состояние страницы
    // =====================================================================

    var state = {
        bound: false,
        inited: false,
        backends: [],
        selectedBackendId: '',
        models: [],
        // R751: имя модели, у которой РАСКРЫТА панель файлов группы. Пусто =
        // панель закрыта; раскрыта всегда максимум одна (как карточка файлов на
        // вкладке HF), иначе таблица превращалась бы в список простыней.
        openFilesModel: '',
        loadPoll: null,         // { timer, name }
        // R800: снимок прогресса загрузки (state/stage/elapsed/error) и время его
        // получения — по ним строка таблицы и панель показывают «идёт N с»,
        // даже если загрузку запустил другой оператор или страницу перезагрузили.
        loadSnap: null,
        loadSnapAt: 0,
        // loadSeenAt — когда МЫ впервые увидели state=loading у модели: запасной
        // отсчёт, если воркер старее и прогресса ещё нет.
        loadSeenAt: null,
        // loadTick — секундный таймер, обновляющий «N с» в строке и в панели.
        loadTick: null,
        // loadError — последняя ошибка движка из списка моделей (/api/image/models).
        loadError: '',
        notifiedApiMissing: false,
        // R710: каталог компонентов по семейству (family → ответ API) и флаги
        // «идёт загрузка каталога». Кэш на страницу: каталог — статические
        // данные, повторно его не тянем (он нужен на каждый рендер таблицы).
        componentCatalogs: {},
        componentCatalogsBusy: {},
        // componentNotes — предупреждения «добавлено по умолчанию, проверьте
        // лицензию» по имени модели (показываются в карточке после установки).
        componentNotes: {}
    };

    // =====================================================================
    // i18n / toast / DOM хелперы
    // =====================================================================

    function t(key, fallback, vars) {
        if (window.I18N && I18N.t) {
            var s = I18N.t(key, vars);
            if (s !== key) return s;
        }
        var base = fallback !== undefined ? fallback : key;
        if (vars) {
            Object.keys(vars).forEach(function (k) {
                base = String(base).replace('{' + k + '}', vars[k]);
            });
        }
        return base;
    }

    function toast(msg, type) {
        if (typeof window.showToast === 'function') { window.showToast(msg, type); return; }
        if (window.App && typeof window.App.showToast === 'function') { window.App.showToast(msg, type); return; }
        if (window.console) console.warn('[ImagePage]', msg);
    }

    function el(id) { return document.getElementById(id); }
    function val(id) { var e = el(id); return e ? e.value : ''; }
    function setText(id, text) { var e = el(id); if (e) e.textContent = text; }
    function show(id, visible, displayValue) {
        var e = el(id);
        if (!e) return;
        e.style.display = visible ? (displayValue || '') : 'none';
    }

    // =====================================================================
    // Сеть
    // =====================================================================

    function apiBase() {
        var cfg = window.WEBUI_CONFIG || {};
        var base = cfg.API_BASE_URL || cfg.API_BASE ||
            (typeof window !== 'undefined' && window.location && window.location.origin) || '';
        return String(base).replace(/\/+$/, '');
    }

    function apiToken() {
        var cfg = window.WEBUI_CONFIG || {};
        if (cfg.API_TOKEN) return cfg.API_TOKEN;
        try { return localStorage.getItem('apiToken') || ''; } catch (e) { return ''; }
    }

    /**
     * Заголовки запроса. Базовый набор берём у Api.getAuthHeaders() — это общий
     * хелпер проекта (api.js:651-662, R59.5), чтобы токен и Content-Type не
     * разъезжались между модулями.
     */
    function authHeaders(extra) {
        var headers = (window.Api && typeof window.Api.getAuthHeaders === 'function')
            ? window.Api.getAuthHeaders()
            : { 'Content-Type': 'application/json' };
        if (extra) {
            Object.keys(extra).forEach(function (k) { headers[k] = extra[k]; });
        }
        // Api.getAuthHeaders() читает токен только из WEBUI_CONFIG.API_TOKEN; в dev
        // (без entrypoint.sh) его там нет, поэтому добавляем тот же fallback на
        // localStorage, что и backend-type-filter.js:70-71.
        if (!headers['X-API-Token']) {
            var tk = apiToken();
            if (tk) headers['X-API-Token'] = tk;
        }
        return headers;
    }

    /**
     * URL прокси к image-воркеру через балансер.
     * Зеркало GgufApi.buildBackendProxyUrl (gguf-api.js:857-876):
     * ?token= дублируем в query, потому что заголовок X-API-Token не умеют
     * EventSource/скачивание по прямой ссылке (AuthMiddleware принимает оба).
     */
    function buildProxyUrl(backendId, path) {
        var url = apiBase() + '/api/v1/image/backends/' + encodeURIComponent(backendId) + '/proxy' + path;
        var tk = apiToken();
        if (tk && url.indexOf('token=') === -1) {
            url += (url.indexOf('?') === -1 ? '?' : '&') + 'token=' + encodeURIComponent(tk);
        }
        return url;
    }

    /** fetch + JSON + разбор конверта ошибки (бросает Error со status/body). */
    function requestJson(url, opts) {
        opts = opts || {};
        // R88: timeoutMs=0 — осознанное «без капа» (доктрина: работу не рвём);
        // поэтому именно undefined/null, а не `||` (0 || 15000 = 15000).
        var timeoutMs = (opts.timeoutMs === undefined || opts.timeoutMs === null)
            ? TIMEOUT_CONTROL_MS
            : opts.timeoutMs;
        var ctrl = (typeof AbortController !== 'undefined') ? new AbortController() : null;
        var timer = null;
        if (ctrl && timeoutMs > 0) {
            timer = setTimeout(function () { ctrl.abort(); }, timeoutMs);
        }
        var init = { method: opts.method || 'GET', headers: authHeaders(opts.headers) };
        if (ctrl) init.signal = ctrl.signal;
        if (opts.body !== undefined) init.body = opts.body;
        return fetch(url, init).then(function (resp) {
            if (timer) clearTimeout(timer);
            return resp.text().then(function (text) {
                var parsed = null;
                if (text) {
                    try { parsed = JSON.parse(text); } catch (e) { parsed = text; }
                }
                if (!resp.ok) {
                    var err = new Error(parseOpenAIError(parsed, resp.status));
                    err.status = resp.status;
                    err.body = parsed;
                    if (resp.status === 429 && resp.headers && resp.headers.get) {
                        var ra = resp.headers.get('Retry-After');
                        if (ra) err.message += ' (retry after ' + ra + 's)';
                    }
                    throw err;
                }
                return parsed;
            });
        }).catch(function (err) {
            if (timer) clearTimeout(timer);
            if (err && err.name === 'AbortError') {
                var e2 = new Error('timeout after ' + Math.round(timeoutMs / 1000) + 's');
                e2.code = 'timeout';
                throw e2;
            }
            throw err;
        });
    }

    /** Запрос к управляющей плоскости балансера (18081). */
    function requestControl(path, opts) {
        opts = opts || {};
        return requestJson(apiBase() + path, opts);
    }

    /**
     * Запрос к image-воркеру через прокси балансера.
     *
     * HF-ветки здесь больше нет: /api/hf/* целиком принадлежит
     * image-models-hf.js (вместе с заголовком X-HF-Token). Эта функция ходит
     * только в нативные /api/image/* ручки воркера.
     */
    function requestBackend(backendId, path, opts) {
        opts = opts || {};
        var o = {
            method: opts.method,
            body: opts.body,
            timeoutMs: opts.timeoutMs || TIMEOUT_CONTROL_MS,
            headers: opts.headers
        };
        return requestJson(buildProxyUrl(backendId, path), o);
    }

    function isMissingEndpoint(err) {
        return !!err && (err.status === 404 || err.status === 405 || err.status === 501);
    }

    // =====================================================================
    // Бэкенды / модели
    // =====================================================================

    function setNotice(html) {
        var box = el('imgNotice');
        if (!box) return;
        if (!html) { box.style.display = 'none'; box.innerHTML = ''; return; }
        box.innerHTML = html;
        box.style.display = '';
    }

    /**
     * setModelsNotice — плашка таба «Модели на диске» (#imgModelsNotice).
     *
     * Зачем отдельная от setNotice: у таблицы моделей своя плашка в собственной
     * карточке (index.html), а общая #imgNotice живёт выше вкладок и на табе
     * моделей не видна. До R768 в #imgModelsNotice никто не писал — элемент был
     * в разметке, но всегда пустой, и результат «Пересканировать» некуда было
     * положить рядом с кнопкой.
     */
    function setModelsNotice(html) {
        var box = el('imgModelsNotice');
        if (!box) { setNotice(html); return; }
        if (!html) { box.style.display = 'none'; box.innerHTML = ''; return; }
        box.innerHTML = html;
        box.style.display = '';
    }

    async function loadBackends() {
        var list = [];
        try {
            var data = await requestControl('/api/v1/image/backends', { timeoutMs: TIMEOUT_CONTROL_MS });
            list = normalizeBackends(data, false);
        } catch (e) {
            // Эндпоинт /api/v1/image/backends — часть параллельной бэкенд-работы.
            // Если его ещё нет, не показываем пустую страницу: берём
            // GET /api/v1/backends (он есть всегда) и фильтруем по типу сами.
            if (isMissingEndpoint(e) || e.code === 'timeout') {
                var all = await requestControl('/api/v1/backends', { timeoutMs: TIMEOUT_CONTROL_MS });
                list = normalizeBackends(all, true);
            } else {
                throw e;
            }
        }
        state.backends = list;
        var keep = state.selectedBackendId;
        var stillThere = list.some(function (b) { return b.id === keep; });
        state.selectedBackendId = stillThere ? keep : (list.length ? list[0].id : '');
        renderBackendSelect();
        if (!list.length) {
            setNotice(t('image.no_backends', 'No image backend registered. Add a backend with type image.cpp on the Backends page.'));
        }
        return list;
    }

    async function loadModels() {
        var backendId = state.selectedBackendId;
        if (!backendId) {
            state.models = [];
            renderModelSelect();
            renderModelsTable();
            return;
        }
        try {
            var data = await requestBackend(backendId, PATH_MODELS, { timeoutMs: TIMEOUT_CONTROL_MS });
            state.models = normalizeModels(data);
            // R800: «идёт ли загрузка и чем кончилась» приходит ВМЕСТЕ со списком.
            // Раньше снимок прогресса опрашивался только после нажатия «Загрузить»
            // в этой сессии: после F5 или при загрузке, запущенной другим
            // оператором/балансером, строка показывала только state=loading, а
            // ошибка движка была не видна вовсе.
            state.loadError = String((data && data.load_error) || '');
            var snapFromList = data && data.load_progress;
            if (snapFromList && typeof snapFromList === 'object') {
                var seeded = normalizeLoadProgress({ progress: snapFromList }, snapFromList.model || '');
                // R800: сеем снимок только пока загрузка идёт или уже упала —
                // «loaded» из прошлой загрузки не должен держать панель вечно.
                if (seeded && (isLoadInProgress(seeded.state) || seeded.state === 'error' || seeded.state === 'failed')) {
                    state.loadSnap = seeded;
                    state.loadSnapAt = Date.now();
                }
            }
            syncLoadObserver();
            if (!state.backends.length) setNotice(t('image.no_backends', 'No image backend registered.'));
            else setNotice('');
        } catch (e) {
            state.models = [];
            var msg = (e && e.message) || String(e);
            if (isMissingEndpoint(e)) {
                // Воркер ещё не реализовал image-эндпоинты — это ожидаемое
                // состояние на момент Phase 5, поэтому не «ошибка», а подсказка.
                setNotice(escapeHtml(t('image.api_unavailable', 'Image worker API is not available yet ({error}).', { error: msg })));
                if (!state.notifiedApiMissing) {
                    state.notifiedApiMissing = true;
                    toast(t('image.api_unavailable', 'Image worker API is not available yet ({error}).', { error: msg }), 'warn');
                }
            } else {
                setNotice(escapeHtml(t('image.backend_unavailable', 'Image backend is unreachable: {error}', { error: msg })));
            }
        }
        renderModelSelect();
        renderModelsTable();
        // Сводка параметров бэкенда на табе «Настройки» зависит от выбранного
        // бэкенда и списка бэкендов, а не от моделей — но обновлять её дешевле
        // всего здесь: это единственная точка, где страница узнаёт свежие данные.
        renderBackendParamsState();
    }

    /**
     * onRescanModels — R768 (2026-11-26): кнопка «Проверить диск» на табе
     * «Модели на диске».
     *
     * ЗАЧЕМ ОТДЕЛЬНОЕ ДЕЙСТВИЕ, ЕСЛИ ЕСТЬ «ОБНОВИТЬ». Общая кнопка в шапке и
     * провайдер страницы делают refresh() → loadModels(), а это обычный
     * GET /api/image/models. Воркер перечитывает каталог только когда изменился
     * НАБОР подкаталогов (sdbackend.RefreshIfChanged): запись manifest.json/
     * profile.json в УЖЕ существующий каталог отпечаток набора не меняет.
     * Следствие на стенде: группа, собранная сервисом ре-экспорта или докачанная
     * в существующий каталог, в панели не появлялась, пока воркер не
     * перезапускали, — «на диске есть, в списке нет». Кнопка зовёт ручку воркера
     * POST /api/image/models/scan (принудительное перечитывание реестра) и сразу
     * перечитывает список.
     *
     * ЧТО ПОКАЗЫВАЕМ: сколько групп доступно ПОСЛЕ пересканирования (число из
     * ответа воркера) и путь, каким оно получено. Во время активных загрузок
     * воркер честно отказывает 409 downloads_in_progress: перечитывание в этот
     * момент синтезировало бы «пустую» модель, поэтому каталог не сканируется —
     * это переводим в понятный текст, а не в «HTTP 409».
     */
    async function onRescanModels() {
        var backendId = state.selectedBackendId;
        if (!backendId) {
            toast(t('image.no_backend_selected', 'Select an image backend first'), 'warn');
            return false;
        }
        var btn = el('imModelsRescan');
        if (btn) btn.disabled = true;
        // Плашка таба «Модели на диске» (#imgModelsNotice), а не общая страничная:
        // результат проверки диска принадлежит этой таблице, а общая плашка живёт
        // в шапке вкладки «Обзор» и здесь была бы не рядом с нажатой кнопкой.
        setModelsNotice('<i class="fas fa-circle-notch fa-spin"></i> ' +
            escapeHtml(t('imageModels.disk_rescan_running', 'Перечитываю каталог моделей на воркере…')));
        try {
            var resp = await requestBackend(backendId, '/api/image/models/scan', {
                method: 'POST',
                timeoutMs: TIMEOUT_RESCAN_MS
            });
            var list = (resp && Array.isArray(resp.models)) ? resp.models : null;
            var count = list ? list.length : null;
            var text = count === null
                ? t('imageModels.disk_rescan_done', 'Каталог перечитан')
                : t('imageModels.disk_rescan_done_n', 'Каталог перечитан: групп доступно {n}',
                    { n: String(count) });
            // Список — из свежего GET: он берёт тот реестр, который только что
            // перечитан, и заодно обновляет компоненты/вердикты строк.
            // Плашку таба ставим ПОСЛЕ loadModels: на успехе она очищает общую
            // #imgNotice, а #imgModelsNotice не трогает — но порядок важен, если
            // ошибка чтения списка перезапишет плашку своим текстом.
            await loadModels();
            setModelsNotice(escapeHtml(text));
            toast(text, 'success');
            return true;
        } catch (e) {
            var status = (e && e.status) || 0;
            var body = (e && e.body) || null;
            var code = String((body && (body.error || body.code)) || '');
            var msg;
            if (status === 409 && code.indexOf('downloads_in_progress') !== -1) {
                msg = t('imageModels.disk_rescan_busy',
                    'Пересканирование недоступно во время загрузки bundle — дождитесь окончания загрузки');
            } else if (isMissingEndpoint(e)) {
                // Старый образ воркера: ручки /scan нет. Не объявляем поломку —
                // перечитываем список как раньше и честно говорим, чего не хватает.
                msg = t('imageModels.disk_rescan_unsupported',
                    'Воркер не поддерживает принудительное пересканирование — обновите образ воркера (POST /api/image/models/scan)');
            } else {
                msg = t('imageModels.disk_rescan_failed', 'Не удалось перечитать каталог: {error}',
                    { error: (e && e.message) || String(e) });
            }
            setModelsNotice(escapeHtml(msg));
            toast(msg, status === 409 ? 'warn' : 'error');
            if (isMissingEndpoint(e)) await loadModels();
            return false;
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    /** Полный refresh данных страницы (вызывается при входе и по кнопке). */
    async function refresh() {
        try {
            await loadBackends();
        } catch (e) {
            setNotice(escapeHtml(t('image.backend_unavailable', 'Image backend is unreachable: {error}', { error: (e && e.message) || String(e) })));
            return;
        }
        // Модели грузим после бэкендов: нужен выбранный backendId.
        await loadModels();
    }

    // =====================================================================
    // Рендер: селекты бэкенда/модели
    // =====================================================================

    function renderBackendSelect() {
        var sel = el('imgBackendSelect');
        if (!sel) return;
        if (!state.backends.length) {
            sel.innerHTML = '<option value="">' + escapeHtml(t('image.unknown', 'unknown')) + '</option>';
            return;
        }
        // R-MultiHost (2026-10-07): имя хоста - не идентичность. Если у двух
        // бэкендов один host (на двух машинах с одинаковым compose контейнеры
        // называются одинаково), URL одного из них ведёт на чужую машину, и
        // список моделей читается у соседа: «модели на диске есть», хотя у этого
        // воркера их нет. Помечаем такие варианты, чтобы оператор не гадал.
        var hostCounts = backendHostCounts(state.backends);
        var dupWarning = t('image.duplicate_host_warning',
            'Another backend uses the same host - requests for one of them will go to the wrong machine. Set BACKEND_HOST on that machine and recreate its worker.');
        sel.innerHTML = state.backends.map(function (b) {
            var info = backendOptionLabel(b, hostCounts);
            return '<option value="' + escapeHtml(b.id) + '"' +
                (info.ambiguous ? ' title="' + escapeHtml(dupWarning) + '"' : '') +
                (b.id === state.selectedBackendId ? ' selected' : '') + '>' +
                escapeHtml(info.label) + '</option>';
        }).join('');
        // R747: левый список — то же состояние, что селект.
        renderBackendList();
    }

    /**
     * renderBackendList — ЛЕВЫЙ список бэкендов (мастер-панель, R747).
     *
     * ЗАЧЕМ. На странице GGUF бэкенды выбираются списком слева, а справа — табы
     * выбранного узла; здесь выбор жил в селекте шапки, и было непонятно, к какому
     * бэкенду относятся «Модели на диске», «Загрузки» и «Настройки». Список —
     * ПРЕДСТАВЛЕНИЕ того же выбора: клик пишет в скрытый #imgBackendSelect и в
     * state.selectedBackendId, поэтому остальные модули не меняются.
     */
    function renderBackendList() {
        var box = el('imBackendList');
        if (!box) return;
        if (!state.backends.length) {
            box.innerHTML = '<div class="im-backend-empty">' +
                escapeHtml(t('imageModels.no_backends', 'Нет image-бэкендов')) + '</div>';
            return;
        }
        var hostCounts = backendHostCounts(state.backends);
        box.innerHTML = state.backends.map(function (b) {
            var active = b.id === state.selectedBackendId;
            var status = String(b.status || '');
            var dotClass = status === 'healthy' ? 'ok' : (status ? 'bad' : 'unknown');
            var info = backendOptionLabel(b, hostCounts);
            var host = String(b.host || '') + (b.imagePort || b.port ? ':' + (b.imagePort || b.port) : '');
            var vram = '';
            if (b.gpuMemory && b.gpuMemory.totalMB) {
                vram = t('imageModels.backend_vram_tpl', { free: Math.round(b.gpuMemory.freeMB || 0), total: Math.round(b.gpuMemory.totalMB) });
            }
            var modelsCount = Array.isArray(b.models) ? b.models.length : 0;
            return '<button type="button" class="im-backend-item' + (active ? ' active' : '') + '"' +
                ' data-im-backend-id="' + escapeHtml(b.id) + '"' +
                (info.ambiguous ? ' title="' + escapeHtml(t('image.duplicate_host_warning', 'Another backend uses the same host')) + '"' : '') + '>' +
                '<span class="im-backend-item-head">' +
                    '<span class="im-backend-dot ' + dotClass + '" aria-hidden="true"></span>' +
                    '<span class="im-backend-name">' + escapeHtml(b.name || b.id) + '</span>' +
                '</span>' +
                '<span class="im-backend-meta">' + escapeHtml(host) + (status ? ' · ' + escapeHtml(status) : '') + '</span>' +
                (vram || modelsCount
                    ? '<span class="im-backend-meta">' + escapeHtml(vram) +
                        (modelsCount ? (vram ? ' · ' : '') + escapeHtml(String(modelsCount)) + ' ' + escapeHtml(t('imageModels.backend_models', 'моделей')) : '') +
                      '</span>'
                    : '') +
            '</button>';
        }).join('');
    }

    function renderModelSelect() {
        var sel = el('imgModelSelect');
        if (!sel) return;
        if (!state.models.length) {
            sel.innerHTML = '<option value="">' + escapeHtml(t('image.select_model', 'Select a model')) + '</option>';
            return;
        }
        var current = sel.value;
        sel.innerHTML = state.models.map(function (m) {
            var suffix = (m.state && m.state !== 'not_loaded') ? ' [' + m.state + ']' : '';
            return '<option value="' + escapeHtml(m.name) + '">' + escapeHtml(m.name + suffix) + '</option>';
        }).join('');
        // Сохраняем выбор пользователя, если модель ещё в списке.
        if (current && state.models.some(function (m) { return m.name === current; })) {
            sel.value = current;
        }
    }

    // =====================================================================
    // R710 (2026-11-24): недостающие компоненты набора в таблице моделей
    // =====================================================================
    //
    // ЗАЧЕМ. Вердикт в этой таблице давно говорит «не хватает: VAE, text
    // encoder (LLM)», но исправить это со страницы было нечем: единственным
    // путём было вернуться на вкладку HF и искать файл вручную. Теперь рядом с
    // вердиктом стоят кнопки «Добавить VAE (по умолчанию)» и «Выбрать из
    // другого репозитория…» (см. window.ImageComponents в image-models-hf.js —
    // каталог, подтверждение и установка живут там, здесь только отрисовка).
    //
    // ВАЖНО ПРО НЕАКТИВНЫЕ СОСТОЯНИЯ: у загруженной модели кнопок нет — движок
    // держит веса открытыми, и добавлять файлы в каталог работающей модели
    // бессмысленно (SDL-сервер прочитает состав только при следующей загрузке).

    /** missingComponentRolesOf — роли, которых не хватает (через общий модуль). */
    function missingComponentRolesOf(model) {
        var api = window.ImageComponents;
        if (!api || typeof api.missingRoles !== 'function') return [];
        return api.missingRoles(model && model.compat) || [];
    }

    /** familyOfModel — семейство для каталога (профиль → вердикт → other). */
    function familyOfModel(model) {
        var fam = String((model && model.family) || (model && model.compat && model.compat.family) || '');
        return fam || 'other';
    }

    /**
     * componentButtonsFor — HTML кнопок добавления компонентов для строки модели.
     *
     * Каталог тянется ЛЕНИВО и один раз на семейство: пока его нет, рисуем
     * «ищу стандартные компоненты», а не пустое место (иначе кнопка «Добавить
     * VAE (по умолчанию)» появлялась бы с задержкой без объяснения).
     */
    function componentButtonsFor(model) {
        var api = window.ImageComponents;
        if (!api || !model || !model.compat) return '';
        var missing = missingComponentRolesOf(model);
        if (!missing.length) return '';
        var family = familyOfModel(model);
        var catalog = state.componentCatalogs[family];
        if (!catalog && !state.componentCatalogsBusy[family]) {
            state.componentCatalogsBusy[family] = true;
            Promise.resolve(api.loadCatalog(family, missing)).then(function (data) {
                state.componentCatalogs[family] = data || { known: false, components: [] };
                state.componentCatalogsBusy[family] = false;
                renderModelsTable();
            }).catch(function () {
                state.componentCatalogsBusy[family] = false;
                renderModelsTable();
            });
        }
        var html = '';
        if (!catalog) {
            if (state.componentCatalogsBusy[family]) {
                html += '<div class="imh-verdict-reason" style="margin-top:6px;">' +
                    '<i class="fas fa-spinner fa-spin"></i> ' +
                    escapeHtml(t('imageModels.component_catalog_loading',
                        'Ищу стандартные компоненты для семейства «{family}»…', { family: family })) + '</div>';
            }
            return html;
        }
        html += api.buttonsHtml(missing, {
            catalog: catalog, family: family, mode: 'bundle', model: model.name
        });
        var note = state.componentNotes[model.name] || api.noteFor(model.name) || '';
        if (note) {
            html += '<div class="imh-verdict-reason" style="margin-top:6px;color:var(--warning, #e0a030);">' +
                '<i class="fas fa-triangle-exclamation"></i> ' + escapeHtml(note) + '</div>';
        }
        html += api.busyHtml(model.name) || '';
        return html;
    }

    /**
     * onAddDefaultComponent — кнопка «Добавить VAE (по умолчанию)».
     *
     * Подтверждение с числами и установка — в ImageComponents.installBundle:
     * здесь только контекст (какой бэкенд выбран и какая модель в строке).
     */
    function onAddDefaultComponent(modelName, role) {
        var api = window.ImageComponents;
        if (!api || typeof api.installBundle !== 'function') {
            toast(t('imageModels.component_module_missing', 'Модуль компонентов не загружен'), 'error');
            return false;
        }
        var model = (state.models || []).filter(function (m) { return m && m.name === modelName; })[0];
        if (!model) return false;
        var family = familyOfModel(model);
        var comp = api.defaultFor(state.componentCatalogs[family] || null, family, role);
        if (!comp) {
            toast(t('imageModels.component_nothing_default',
                'Для этого семейства нет стандартного компонента — укажите репозиторий вручную'), 'warn');
            return false;
        }
        return api.installBundle({
            backendId: state.selectedBackendId,
            model: modelName,
            family: family,
            comp: comp,
            onProgress: function () { renderModelsTable(); },
            onDone: function () {
                state.componentNotes[modelName] = api.noteFor(modelName) || '';
                loadModels();
            }
        });
    }

    /**
     * onManualComponent — «Выбрать из другого репозитория…» на странице моделей.
     *
     * Полная форма (репозиторий + список файлов с ролями) живёт на вкладке HF;
     * здесь — компактный путь через prompt(): так ручной способ работает и там,
     * где каталог семейства неизвестен, без второй копии разметки.
     */
    async function onManualComponent(modelName) {
        var api = window.ImageComponents;
        if (!api || typeof api.installBundle !== 'function' || typeof window.prompt !== 'function') {
            toast(t('imageModels.component_module_missing', 'Модуль компонентов не загружен'), 'error');
            return false;
        }
        var model = (state.models || []).filter(function (m) { return m && m.name === modelName; })[0];
        if (!model) return false;
        var family = familyOfModel(model);
        var repo = window.prompt(t('imageModels.component_manual_repo',
            'Репозиторий HF'), '');
        repo = String(repo || '').trim();
        if (!repo) return false;
        var files = [];
        try {
            // Файлы чужого репозитория просим у модуля компонентов: обработка
            // HF-путей живёт в image-models-hf.js, здесь её быть не должно
            // (тест image-page-dom прямо запрещает '/api/hf/' в этом файле).
            files = await api.listRepoFiles(state.selectedBackendId, repo);
        } catch (e) {
            toast(t('imageModels.hf_files_failed', 'Не удалось прочитать файлы репозитория') + ': ' +
                ((e && e.message) || String(e)), 'error');
            return false;
        }
        if (!files.length) {
            toast(t('imageModels.hf_no_files', 'В этом репозитории нет файлов для скачивания'), 'warn');
            return false;
        }
        var list = files.map(function (f, i) {
            var path = String(f.path || f.rfilename || f.filename || '');
            return (i + 1) + ') ' + path + ' [' + String(f.suggestedRole || '') + ']';
        }).join('\n');
        var answer = window.prompt(t('imageModels.component_manual_pick',
            'Выберите файл по номеру:\n{list}', { list: list }), '1');
        var idx = parseInt(String(answer || ''), 10) - 1;
        if (!(idx >= 0 && idx < files.length)) return false;
        var picked = files[idx];
        var path = String(picked.path || picked.rfilename || picked.filename || '');
        var role = String(picked.suggestedRole || 'vae');
        var comp = api.normalize({
            role: role, repo: repo, files: [path],
            sizeMb: Math.ceil(Number(picked.sizeBytes || picked.size || 0) / (1024 * 1024))
        }, family);
        return api.installBundle({
            backendId: state.selectedBackendId,
            model: modelName,
            family: family,
            comp: comp,
            onProgress: function () { renderModelsTable(); },
            onDone: function () {
                state.componentNotes[modelName] = '';
                loadModels();
            }
        });
    }

    // =====================================================================
    // Рендер: таблица моделей
    // =====================================================================

    // =====================================================================
    // R800: наблюдение за загрузкой модели (общее для таблицы и панели)
    // =====================================================================

    // isLoadInProgress — стадии, в которых загрузка ещё идёт.
    function isLoadInProgress(st) {
        var s = String(st || '').toLowerCase();
        return s === 'loading' || s === 'starting' || s === 'warming' || s === 'pending';
    }

    // loadElapsedMs — сколько идёт загрузка: из снимка воркера (+время с момента
    // получения) либо от первого наблюдения state=loading (старый воркер без
    // снимка). Панель и строка таблицы считают ОДНОЙ функцией, иначе числа
    // расходились бы.
    function loadElapsedMs(name) {
        var snap = state.loadSnap;
        if (snap && (!name || !snap.model || snap.model === name) && snap.elapsedMs > 0) {
            var ms = snap.elapsedMs;
            if (isLoadInProgress(snap.state) && state.loadSnapAt > 0) {
                ms += Date.now() - state.loadSnapAt;
            }
            return ms;
        }
        if (state.loadSeenAt && (!name || state.loadSeenAt.name === name)) {
            return Date.now() - state.loadSeenAt.at;
        }
        return 0;
    }

    function loadElapsedLabel(name) {
        var ms = loadElapsedMs(name);
        return ms > 0 ? formatDuration(ms) : '';
    }

    // loadErrorFor — текст ошибки загрузки для строки модели: из снимка прогресса,
    // затем из поля load_error списка (воркер отдаёт последнюю ошибку движка).
    function loadErrorFor(name) {
        var snap = state.loadSnap;
        if (snap && (!snap.model || snap.model === name) && snap.error) return String(snap.error);
        if (state.loadError) return String(state.loadError);
        return '';
    }

    // syncLoadObserver — привести наблюдение к состоянию списка: есть loading —
    // слушаем прогресс и тикаем время; нет — останавливаем таймеры.
    function syncLoadObserver() {
        var loading = null;
        state.models.forEach(function (m) { if (!loading && isLoadInProgress(m.state)) loading = m; });
        if (loading) {
            if (!state.loadSeenAt || state.loadSeenAt.name !== loading.name) {
                state.loadSeenAt = { name: loading.name, at: Date.now() };
            }
            startLoadTick();
            if (!state.loadPoll || state.loadPoll.name !== loading.name) startLoadPolling(loading.name);
            return;
        }
        stopLoadTick();
        if (state.loadPoll) stopLoadPolling();
    }

    function startLoadTick() {
        if (state.loadTick) return;
        state.loadTick = setInterval(function () {
            var nodes = document.querySelectorAll ? document.querySelectorAll('[data-load-elapsed]') : [];
            for (var i = 0; i < nodes.length; i++) {
                nodes[i].textContent = loadElapsedLabel(nodes[i].getAttribute('data-load-elapsed'));
            }
            if (state.loadSnap) renderLoadProgress(state.loadSnap);
        }, 1000);
    }

    function stopLoadTick() {
        if (state.loadTick) { clearInterval(state.loadTick); state.loadTick = null; }
    }

    function renderModelsTable() {
        var body = el('imgModelsBody');
        if (!body) return;
        // colspan = число колонок в #imgModelsTable (index.html): 8.
        if (!state.selectedBackendId) {
            body.innerHTML = '<tr><td colspan="8" class="loading-cell">' + escapeHtml(t('image.no_backend_selected', 'Select an image backend first')) + '</td></tr>';
            return;
        }
        if (!state.models.length) {
            body.innerHTML = '<tr><td colspan="8" class="loading-cell">' + escapeHtml(t('image.no_models', 'No image models on this backend.')) + '</td></tr>';
            return;
        }
        body.innerHTML = state.models.map(function (m) {
            var isLoaded = m.state === 'loaded';
            var isBusy = isLoadInProgress(m.state);
            // R800: ошибка загрузки видна В СТРОКЕ, а не только в тосте на момент
            // падения: после F5 оператор видел state=error без причины.
            var loadErr = isLoadInProgress(m.state) ? '' : loadErrorFor(m.name);
            var loadErrHtml = '';
            if ((m.state === 'error' || m.state === 'failed') && loadErr) {
                loadErrHtml = '<div class="img-model-error" style="margin-top:4px;font-size:var(--font-size-xs);color:var(--danger,#d9534f);white-space:normal;max-width:520px;" ' +
                    'title="' + escapeHtml(loadErr) + '"><i class="fas fa-triangle-exclamation"></i> ' +
                    escapeHtml(t('imageModels.load_error_short', 'ошибка загрузки')) + ': ' + escapeHtml(loadErr) + '</div>';
            }
            // R696: вердикт «сможет ли imageworker загрузить этот набор» приходит
            // от воркера (compat) и показывается ДО нажатия «Загрузить». Живой
            // дефект: оператор видел только «модель не загрузилась», а причина
            // (скачан текстовый энкодер вместо diffusion) была в логе движка.
            var compat = m.compat || null;
            var compatHtml = '';
            var force = !!(compat && compat.runnable === false);
            var compatTip = '';
            if (compat) {
                var reason = String(compat.reason || '');
                var ok = compat.runnable !== false;
                var icon = ok ? 'fa-circle-check' : (compat.verdict === 'unknown' ? 'fa-circle-question' : 'fa-circle-xmark');
                var color = ok ? 'var(--success, #5cb85c)'
                    : (compat.verdict === 'unknown' ? 'var(--text-muted)' : 'var(--danger, #d9534f)');
                var label = ok
                    ? t('imageModels.compat_verdict_yes', 'сможет загрузить: да')
                    : t('imageModels.compat_verdict_no', 'НЕ сможет загрузить');
                var missing = (compat.missing && compat.missing.length)
                    ? ' · ' + t('imageModels.compat_verdict_missing', 'не хватает: {roles}', { roles: compat.missing.join(', ') })
                    : '';
                compatTip = label + (reason ? ': ' + reason : '') + missing;
                compatHtml = '<div class="img-model-compat" data-compat-verdict="' + escapeHtml(String(compat.verdict || '')) + '"' +
                    ' style="margin-top:4px;font-size:var(--font-size-xs);color:' + color + ';white-space:normal;max-width:520px;"' +
                    ' title="' + escapeHtml(compatTip) + '">' +
                    '<i class="fas ' + icon + '"></i> ' + escapeHtml(label) +
                    (reason ? ' — ' + escapeHtml(reason) : '') + escapeHtml(missing) + '</div>';
                // R710: кнопки «чем починить набор» — только у НЕзагруженной модели.
                if (missing) compatHtml += componentButtonsFor(m);
            }
            var actions = '';
            // R751: панель файлов группы доступна в любом состоянии модели:
            // смотреть состав и состояние диска можно и у загруженной (менять
            // файлы ей всё равно не даст сервер, но кнопки подтверждения это
            // объясняют), а «не хватает VAE» видно именно до загрузки.
            actions = '<button class="btn btn-secondary btn-sm" data-img-action="model-files" data-model="' +
                escapeHtml(m.name) + '" title="' +
                escapeHtml(t('imageModels.files_open_tip', 'Файлы группы: что лежит на узле, докачать/перекачать/удалить')) + '">' +
                '<i class="fas fa-folder-tree"></i> ' +
                escapeHtml(t('imageModels.files_open', 'Файлы')) +
                (state.openFilesModel === m.name ? ' ▴' : '') + '</button>';
            if (isBusy) {
                var busyStage = '';
                if (state.loadSnap && (!state.loadSnap.model || state.loadSnap.model === m.name) && state.loadSnap.stage) {
                    busyStage = ' · ' + String(state.loadSnap.stage);
                }
                actions += ' <span style="font-size:var(--font-size-xs);color:var(--text-muted);"><i class="fas fa-circle-notch fa-spin"></i> ' +
                    escapeHtml(t('gguf.loading_indicator', 'Loading')) +
                    ' <span data-load-elapsed="' + escapeHtml(m.name) + '">' + escapeHtml(loadElapsedLabel(m.name)) + '</span>' +
                    escapeHtml(busyStage) + '</span>';
            } else if (isLoaded) {
                actions += ' <button class="btn btn-secondary btn-sm" data-img-action="unload-model" data-model="' + escapeHtml(m.name) + '">' +
                    escapeHtml(t('gguf.unload_model', 'Unload')) + '</button>';
            } else {
                actions += ' <button class="btn btn-primary btn-sm" data-img-action="load-model" data-model="' + escapeHtml(m.name) + '"' +
                    (force ? ' data-force="1" title="' + escapeHtml(t('imageModels.compat_force_tip',
                        'imageworker считает набор несовместимым: {reason}. Нажмите, чтобы попробовать всё равно.',
                        { reason: compatTip })) + '"' : '') + '>' +
                    escapeHtml(force ? t('imageModels.compat_force', 'Загрузить всё равно') : t('common.load', 'Load')) + '</button>' +
                    // Удаление с диска — только у НЕзагруженной модели: сервер
                    // всё равно ответит 409 (движок держит веса открытыми), но
                    // кнопка, которая гарантированно даёт ошибку, — плохой UI.
                    ' <button class="btn btn-danger btn-sm" data-img-action="delete-model" data-model="' + escapeHtml(m.name) + '" ' +
                    'title="' + escapeHtml(t('gguf.delete_from_disk', 'Delete downloaded files from disk')) + '">' +
                    '<i class="fas fa-trash"></i></button>' +
                    // R89: поделиться bundle с другим image-бэкендом.
                    ' <button class="btn btn-secondary btn-sm" data-img-action="share-model" data-model="' + escapeHtml(m.name) + '" ' +
                    'title="' + escapeHtml(t('share.title', 'Поделиться моделью')) + '">' +
                    '<i class="fas fa-share-nodes"></i></button>';
            }
            var roles = (m.roles && m.roles.length)
                ? m.roles.map(function (r) { return escapeHtml(t('imageModels.role_' + r, r)); }).join(', ')
                : escapeHtml(t('imageModels.roles_unknown', 'нет данных'));
            var row = '<tr>' +
                '<td><strong>' + escapeHtml(m.name) + '</strong>' + (m.disabled ? ' <span class="badge">disabled</span>' : '') +
                    compatHtml + loadErrHtml + '</td>' +
                '<td>' + escapeHtml(t(stateLabelKey(m.state), m.state)) + '</td>' +
                '<td>' + escapeHtml(formatBytes(m.size_bytes)) + '</td>' +
                '<td>' + escapeHtml(m.family || '-') + '</td>' +
                '<td style="font-size:var(--font-size-xs);">' + roles + '</td>' +
                '<td>' + escapeHtml(String(m.active_queries || 0)) + '</td>' +
                '<td>' + (m.vram_estimate_mb ? escapeHtml(formatBytes(m.vram_estimate_mb * 1024 * 1024)) : '-') + '</td>' +
                '<td>' + actions + '</td>' +
                '</tr>';
            // R751: раскрытая панель файлов — отдельной строкой под моделью,
            // чтобы не сжимать остальные колонки таблицы.
            if (state.openFilesModel === m.name) {
                row += '<tr class="im-files-row"><td colspan="8">' +
                    '<div class="im-model-files-host" id="imModelFilesHost" data-model="' + escapeHtml(m.name) + '"></div>' +
                    '</td></tr>';
            }
            return row;
        }).join('');
        // R751: панель файлов рисует отдельный модуль (R628: не растить этот
        // файл). Модель могла исчезнуть (удалили/сменили бэкенд) — закрываем.
        if (state.openFilesModel) {
            var openModel = null;
            state.models.forEach(function (x) { if (x.name === state.openFilesModel) openModel = x; });
            if (!openModel) {
                state.openFilesModel = '';
                if (window.ImageModelFiles && typeof window.ImageModelFiles.close === 'function') {
                    window.ImageModelFiles.close();
                }
            } else if (window.ImageModelFiles && typeof window.ImageModelFiles.render === 'function') {
                window.ImageModelFiles.render({
                    backendId: state.selectedBackendId,
                    model: openModel,
                    hostId: 'imModelFilesHost'
                });
            }
        }
    }

    // =====================================================================
    // Load / Unload модели + прогресс
    // =====================================================================

    async function onLoadModel(name, force) {
        var backendId = state.selectedBackendId;
        if (!backendId || !name) return;
        try {
            // R88: у запуска загрузки капа нет (0): воркер отвечает 202 сразу, но
            // если запрос пойдёт с wait=true, кап обрезал бы саму загрузку.
            // R696: force=true — оператор нажал «Загрузить всё равно» у набора,
            // который воркер считает несовместимым (вердикт compat). Ошибку
            // воркера показываем как есть: в ней теперь есть причина и подсказка.
            await requestBackend(backendId, PATH_MODEL_LOAD, {
                method: 'POST',
                body: JSON.stringify(force ? { name: name, force: true } : { name: name }),
                timeoutMs: 0
            });
            toast(t('image.load_started', 'Loading {name}...', { name: name }), 'info');
            startLoadPolling(name);
        } catch (e) {
            toast(t('image.load_failed', 'Failed to load model: {error}', { error: (e && e.message) || String(e) }), 'error');
        }
    }

    async function onUnloadModel(name) {
        var backendId = state.selectedBackendId;
        if (!backendId || !name) return;
        try {
            // ВАЖНО: image-воркер выгружает ТЕКУЩУЮ модель (body {name} он
            // игнорирует, cmd/sdworker/handlers_model.go:284), а во время
            // генерации отвечает 409 "generation in progress" — это осмысленная
            // ошибка, поэтому показываем её текст как есть, а не глотаем.
            await requestBackend(backendId, PATH_MODEL_UNLOAD, {
                method: 'POST',
                body: JSON.stringify({ name: name }),
                timeoutMs: TIMEOUT_CONTROL_MS
            });
            toast(t('image.unload_done', 'Model unloaded: {name}', { name: name }), 'success');
            await loadModels();
        } catch (e) {
            toast(t('image.unload_failed', 'Failed to unload model: {error}', { error: (e && e.message) || String(e) }), 'error');
        }
    }

    /**
     * Удаление bundle с диска (Phase 9).
     *
     * ЗАЧЕМ ПОДТВЕРЖДЕНИЕ: это единственная необратимая операция на странице —
     * bundle'ы весят 1.5–12 ГБ, и «случайный клик» означал бы повторное
     * скачивание в сотни мегабайт трафика. confirm() с именем bundle в тексте
     * (ключ imageModels.confirm_delete_bundle) — минимальная защита.
     *
     * Серверная сторона отказывает, если модель загружена (409): показываем её
     * текст как есть, а не своё «не получилось» — там есть подсказка про unload.
     */
    /**
     * onShareModel — R89: перенести bundle на другой image-бэкенд.
     *
     * UI (выбор целей + прогресс по каждой) — в modules/model-share.js; здесь
     * только контекст: какой бэкенд выбран и какую модель берём источником.
     */
    function onShareModel(name) {
        var backendId = state.selectedBackendId;
        if (!backendId || !name) return;
        if (!window.ModelShare || typeof window.ModelShare.open !== 'function') {
            toast(t('share.unavailable', 'Модуль переноса моделей не загружен'), 'error');
            return;
        }
        window.ModelShare.open({ backendId: backendId, model: name, kind: 'image' });
    }

    async function onDeleteModel(name) {
        var backendId = state.selectedBackendId;
        if (!backendId || !name) return false;
        var ok = true;
        if (typeof window.confirm === 'function') {
            ok = window.confirm(t('imageModels.confirm_delete_bundle', 'Delete bundle {name} from disk?', { name: name }));
        }
        if (!ok) return false;
        try {
            var res = await requestBackend(backendId, PATH_MODEL_DELETE, {
                method: 'POST',
                body: JSON.stringify({ name: name }),
                timeoutMs: TIMEOUT_CONTROL_MS
            });
            var freed = Number((res && (res.freed_bytes || res.freedBytes)) || 0);
            toast(t('imageModels.deleted_freed', 'Deleted, {mb} MB freed', { mb: Math.round(freed / (1024 * 1024)) }), 'success');
            if (res && res.warning) toast(String(res.warning), 'warn');
        } catch (e) {
            toast(t('gguf.delete_error', 'Failed to delete model file') + ': ' + ((e && e.message) || String(e)), 'error');
            return false;
        }
        // Реестр воркер перечитал сам; перечитываем и список на странице.
        await loadModels();
        return true;
    }

    /**
     * Один снимок прогресса → DOM + терминальные состояния.
     *
     * Общий код для SSE и polling: транспорт отличается, а поведение (показать
     * стадию, закрыть поток на loaded/error, перечитать список моделей) — нет.
     * Иначе две ветки разъехались бы, и «загрузка завершилась, а UI висит» было
     * бы видно только в одном из режимов.
     */
    function applyLoadSnapshot(data, name) {
        var snap = normalizeLoadProgress(data, name);
        if (!snap) {
            // Трекер прогресса уже не помнит запись — считаем загрузку
            // завершённой и перечитываем список моделей (истина о state).
            stopLoadPolling();
            stopLoadTick();
            state.loadSnap = null;
            state.loadSnapAt = 0;
            state.loadSeenAt = null;
            renderLoadProgress(null);
            loadModels();
            return null;
        }
        state.loadSnap = snap;
        state.loadSnapAt = Date.now();
        if (snap.model && (!state.loadSeenAt || state.loadSeenAt.name !== snap.model)) {
            state.loadSeenAt = { name: snap.model, at: Date.now() - Math.max(0, snap.elapsedMs || 0) };
        }
        renderLoadProgress(snap);
        // R800: строка таблицы тоже показывает стадию/время — перерисовываем её
        // на каждое событие прогресса (это не тик, события редкие).
        renderModelsTable();
        var st = snap.state;
        if (st === 'error' || st === 'failed') {
            stopLoadPolling();
            stopLoadTick();
            state.loadSeenAt = null;
            state.loadError = snap.error || state.loadError;
            toast(t('image.load_failed', 'Failed to load model: {error}', { error: snap.error || t('image.unknown', 'unknown') }), 'error');
            loadModels();
        } else if (st === 'loaded' || st === 'ready') {
            stopLoadPolling();
            stopLoadTick();
            state.loadSeenAt = null;
            toast(t('image.load_done', 'Model loaded: {name}', { name: name }), 'success');
            loadModels();
        } else {
            startLoadTick();
        }
        // 'loading'/'starting'/'warming' — ждём дальше.
        return snap;
    }

    /** Периодический опрос прогресса: fallback, если SSE недоступен. */
    function startLoadPollingFallback(name) {
        var backendId = state.selectedBackendId;
        var tick = function () {
            requestBackend(backendId, PATH_LOAD_PROGRESS, { timeoutMs: TIMEOUT_CONTROL_MS }).then(function (data) {
                applyLoadSnapshot(data, name);
            }).catch(function (err) {
                // 404/недоступность прогресса не должны ломать загрузку:
                // останавливаем опрос и просто перечитываем список моделей.
                stopLoadPolling();
                renderLoadProgress(null);
                if (err && !isMissingEndpoint(err)) loadModels();
            });
        };
        tick();
        state.loadPoll = { timer: setInterval(tick, LOAD_POLL_MS), name: name, mode: 'poll' };
    }

    /**
     * Прогресс загрузки модели: SSE, с откатом на polling.
     *
     * ПОЧЕМУ SSE ПЕРВЫМ. Воркер отдаёт поток `data: {json}` на
     * /api/image/models/load/progress/stream (cmd/sdworker/handlers_model.go:342),
     * а прокси балансера стримит `text/event-stream` без буферизации
     * (internal/api/gguf_backend_proxy.go:isSSEResponse/streamCopy) — так же, как
     * для GGUF-страницы (webui/js/modules/gguf-load-progress.js:209). Опрос раз в
     * 1.5 с давал бы задержку до полутора секунд на КАЖДОЙ смене стадии, а
     * загрузка модели — это десятки секунд ожидания, где стадии «spawning» →
     * «loading weights» → «ready» и есть весь фидбек оператору.
     *
     * ПОЧЕМУ С ?token= В URL. EventSource не умеет отправлять заголовки, а
     * прокси-путь закрыт AuthMiddleware — buildProxyUrl дублирует токен в query
     * (AuthMiddleware принимает оба способа).
     *
     * ПОЧЕМУ FALLBACK ОБЯЗАТЕЛЕН. EventSource закрывается сам при HTTP 4xx/5xx
     * (readyState === CLOSED) — например, если воркер старее и ручки нет, или
     * прокси в чужой сборке буферизует поток. Тогда продолжаем опросом: страница
     * не должна остаться без прогресса вообще.
     */
    function startLoadPolling(name) {
        stopLoadPolling();
        var backendId = state.selectedBackendId;
        if (typeof EventSource !== 'function') {
            startLoadPollingFallback(name);
            return;
        }
        var es;
        try {
            es = new EventSource(buildProxyUrl(backendId, PATH_LOAD_PROGRESS_STREAM));
        } catch (e) {
            startLoadPollingFallback(name);
            return;
        }
        state.loadPoll = { es: es, name: name, timer: null, mode: 'sse' };
        es.onmessage = function (ev) {
            if (!state.loadPoll || state.loadPoll.es !== es) return; // поток уже остановлен
            var data = null;
            try { data = JSON.parse(ev.data); } catch (e2) { return; }
            applyLoadSnapshot(data, name);
        };
        es.onerror = function () {
            // CLOSED (2) = переподключения не будет (обычно HTTP 4xx/5xx) —
            // переключаемся на опрос. OPEN/CONNECTING оставляем браузеру:
            // он переподключается сам.
            if (typeof EventSource !== 'undefined' && es.readyState === EventSource.CLOSED) {
                if (!state.loadPoll || state.loadPoll.es !== es) return;
                try { es.close(); } catch (e3) { /* уже закрыт */ }
                state.loadPoll = null;
                startLoadPollingFallback(name);
            }
        };
    }

    /**
     * Отрисовка прогресса загрузки модели.
     *
     * ЗАЧЕМ без процента: image-воркер отдаёт снимок
     * {state, stage, elapsed_ms, error} (cmd/sdworker/handlers_model.go:36-44) —
     * процента загрузки 2-12 ГБ sd-server не сообщает. Рисовать «примерно 40%»
     * было бы выдумкой, поэтому показываем стадию и прошедшее время, а полосу
     * прогресса включаем только если воркер реально прислал progressPct
     * (совместимость с зеркалом cppworker-контракта).
     */
    function renderLoadProgress(snap) {
        var errEl = el('imgLoadError');
        if (!snap) {
            show('imgLoadProgress', false);
            if (errEl) { errEl.style.display = 'none'; errEl.textContent = ''; }
            return;
        }
        show('imgLoadProgress', true);
        // Время может быть нулём: воркер старее Phase 9 отдавал elapsed_ms=0, а
        // до старта отсчёта его ещё нет. Тогда НЕ рисуем пустые скобки
        // («Загрузка sd15-q4: ready ()») — это выглядит как сломанный UI, хотя
        // стадия уже получена. R800: время считается loadElapsedMs — оно растёт
        // между событиями SSE (иначе «идёт загрузка 12 с» замирало до следующей
        // стадии и выглядело зависанием).
        var elapsedMs = loadElapsedMs(snap.model || '');
        var elapsed = elapsedMs > 0 ? formatDuration(elapsedMs) : '';
        var name = snap.model || '';
        var label;
        if (snap.stage && elapsed) {
            label = t('image.load_progress', 'Loading {name}: {stage} ({t})', { name: name, stage: snap.stage, t: elapsed });
        } else if (snap.stage) {
            label = t('imageModels.load_stage', 'Загрузка {name}: {stage}', { name: name, stage: snap.stage });
        } else if (elapsed) {
            label = t('image.load_progress_plain', 'Loading {name} ({t})', { name: name, t: elapsed });
        } else {
            label = t('imageModels.load_name', 'Загрузка {name}', { name: name });
        }
        setText('imgLoadProgressLabel', label);
        // R800: ошибка движка — строкой в панели, а не только тостом в момент падения.
        if (errEl) {
            var errText = String(snap.error || '');
            if (errText) { errEl.textContent = errText; errEl.style.display = 'block'; }
            else { errEl.style.display = 'none'; errEl.textContent = ''; }
        }
        var pct = Number(snap.progressPct);
        var hasPct = !isNaN(pct) && pct > 0;
        show('imgLoadProgressBar', hasPct);
        var fill = el('imgLoadProgressFill');
        if (fill && hasPct) fill.style.width = Math.max(0, Math.min(100, pct)) + '%';
    }
    /** Остановка наблюдения за прогрессом: закрывает и SSE, и polling. */
    function stopLoadPolling() {
        if (state.loadPoll && state.loadPoll.timer) clearInterval(state.loadPoll.timer);
        if (state.loadPoll && state.loadPoll.es) {
            try { state.loadPoll.es.close(); } catch (e) { /* уже закрыт */ }
        }
        state.loadPoll = null;
    }


    // =====================================================================
    // События
    // =====================================================================

    function onClick(e) {
        var target = e.target;
        // R710: кнопки добавления недостающих компонентов (свои data-атрибуты,
        // потому что их рисует общий модуль компонентов, а не эта страница).
        var compEl = target && target.closest ? target.closest('[data-icom-default],[data-icom-manual]') : null;
        if (compEl) {
            var compModel = compEl.getAttribute('data-icom-model') || '';
            var compRole = compEl.getAttribute('data-icom-default');
            if (compRole) {
                onAddDefaultComponent(compModel, compRole);
            } else {
                onManualComponent(compModel);
            }
            return;
        }
        var actionEl = target && target.closest ? target.closest('[data-img-action]') : null;
        if (!actionEl) return;
        var action = actionEl.getAttribute('data-img-action');
        if (action === 'model-files') {
            // R751: раскрыть/свернуть панель файлов группы. Открыта максимум
            // одна: при переключении старую закрываем, чтобы не крутились её
            // таймеры прогресса.
            var filesModel = actionEl.getAttribute('data-model') || '';
            if (!filesModel) return;
            var willOpen = state.openFilesModel !== filesModel;
            if (!willOpen && window.ImageModelFiles && typeof window.ImageModelFiles.close === 'function') {
                window.ImageModelFiles.close();
            }
            state.openFilesModel = willOpen ? filesModel : '';
            renderModelsTable();
            return;
        }
        if (action === 'load-model') {
            // data-force=1 — «Загрузить всё равно»: вердикт compat несовместим,
            // оператор осознанно пробует (R696).
            onLoadModel(actionEl.getAttribute('data-model'),
                actionEl.getAttribute('data-force') === '1');
        } else if (action === 'unload-model') {
            onUnloadModel(actionEl.getAttribute('data-model'));
        } else if (action === 'delete-model') {
            onDeleteModel(actionEl.getAttribute('data-model'));
        } else if (action === 'share-model') {
            // R89: перенос bundle на другой image-бэкенд (14 ГБ из HuggingFace
            // заново качать не нужно — балансер стримит каталог с источника).
            onShareModel(actionEl.getAttribute('data-model'));
        }
    }

    /**
     * renderBackendParamsState — таб «Настройки»: краткая сводка параметров
     * выбранного бэкенда. Форму держит image-backends-page.js (одна реализация
     * на проект, см. кнопку «Открыть параметры»).
     */
    function renderBackendParamsState() {
        var node = el('imBackendParamsState');
        if (!node) return;
        var b = null;
        (state.backends || []).forEach(function (x) { if (x.id === state.selectedBackendId) b = x; });
        if (!b) { node.textContent = t('imageModels.no_backend_selected', 'Image-бэкенд не выбран'); return; }
        node.textContent = b.name + ' · ' + t('imageBackends.col_host', 'Хост') + ': ' + (b.host || '-') +
            ' · ' + t('imageBackends.col_port', 'Порт воркера') + ': ' + (b.imagePort || '-');
    }

    function bindEvents() {
        if (state.bound) return;
        var page = el('image-page');
        if (!page) return;
        state.bound = true;
        // Делегирование: таблица моделей перерисовывается через innerHTML,
        // поэтому слушателей на кнопках было бы не навесить.
        // (Клики таба HF обрабатывает image-models-hf.js по своим data-imh-action.)
        page.addEventListener('click', onClick);

        // R84 (2026-10-03): своя кнопка «Обновить» удалена — страница
        // регистрирует провайдера, его дёргает общая кнопка/индикатор в шапке.
        // R493 (2026-11-17): удалена и вторая кнопка у таблицы моделей
        // (#imgModelsRefreshBtn). Тогда её оставляли как «отдельный ресурс», но
        // по факту её действие (loadModels) уже входит в refresh() выше:
        // loadBackends → loadModels. Оператор видел две кнопки «Обновить» на
        // одной странице, и обе делали одно и то же — одна из них лишняя.
        if (window.DataRefresh && typeof window.DataRefresh.register === 'function') {
            window.DataRefresh.register('image', function () { return refresh(); });
        }
        // R768: «Проверить диск» — принудительное перечитывание реестра моделей
        // на воркере (не то же, что refresh(): см. комментарий у onRescanModels).
        var rescanBtn = el('imModelsRescan');
        if (rescanBtn) rescanBtn.addEventListener('click', function () { onRescanModels(); });
        // R747: клик по бэкенду в ЛЕВОМ списке = смена выбора (как селект шапки).
        var backendList = el('imBackendList');
        if (backendList) backendList.addEventListener('click', function (e) {
            var item = e.target && e.target.closest ? e.target.closest('[data-im-backend-id]') : null;
            if (!item) return;
            var id = item.getAttribute('data-im-backend-id') || '';
            if (!id) return;
            state.selectedBackendId = id;
            var sel = el('imgBackendSelect');
            if (sel) sel.value = id;
            stopLoadPolling();
            loadModels();
            renderBackendParamsState();
            renderBackendSelect();
        });

        var backendSel = el('imgBackendSelect');
        if (backendSel) backendSel.addEventListener('change', function () {
            state.selectedBackendId = this.value;
            stopLoadPolling();
            loadModels();
            renderBackendParamsState();
        });
        // Таб «Настройки»: параметры бэкенда правит его собственный редактор
        // (модалка image-backends-page.js) — так валидация полей одна на проект.
        var paramsBtn = el('imBackendParamsBtn');
        if (paramsBtn) paramsBtn.addEventListener('click', function () {
            var b = null;
            (state.backends || []).forEach(function (x) { if (x.id === state.selectedBackendId) b = x; });
            if (!b) { toast(t('imageModels.no_backend_selected', 'Image-бэкенд не выбран'), 'error'); return; }
            if (window.ImageBackendsPage && window.ImageBackendsPage._actions &&
                typeof window.ImageBackendsPage._actions.openEditor === 'function') {
                window.ImageBackendsPage._actions.openEditor(b);
            } else {
                window.ImageModelsPage && window.ImageModelsPage.showTab &&
                    window.ImageModelsPage.showTab('overview');
            }
        });
        // #imgModelSelect остался в шапке как индикатор выбранной модели:
        // формы генерации, к которой применялись дефолты профиля, в WebUI больше нет.
    }

    // =====================================================================
    // Публичный API
    // =====================================================================

    function init() {
        var page = el('image-page');
        if (!page) return;
        bindEvents();
        if (!state.inited) {
            state.inited = true;
            if (window.I18N && typeof I18N.getLang === 'function') {
                // Смена языка перерисовывает статичный HTML через App._updateUITranslations,
                // но динамические куски (таблица моделей) собраны в JS — их нужно
                // перерисовать вручную. Табы HF/Загрузки перерисовывает их модуль
                // сам: image-models-hf.js подписан на i18n:changed в mount()
                // (R694; пересобирает только HTML активного таба из state — без
                // повторных /hf/files и с сохранением раскрытой карточки R693).
                window.addEventListener('i18n:changed', function () {
                    renderModelsTable();
                });
            }
        }
        refresh();
        // R-Image Phase 6 (2026-10-02): профили image-моделей - отдельный модуль
        // (image-profiles.js, грузится до этого файла). Хук минимальный: страница
        // владеет только своим DOM, профили - своим контейнером #imageProfiles.
        // Отсутствие модуля не должно ломать страницу (порядок/кэш script-тегов).
        if (window.ImageProfiles && typeof window.ImageProfiles.mount === 'function') {
            try {
                window.ImageProfiles.mount('imageProfiles');
            } catch (e) {
                if (window.console) console.warn('[ImagePage] ImageProfiles.mount failed:', e);
            }
        }
    }

    /** Только данные, без перерисовки статики (кнопка «Обновить» на странице). */
    function refreshData() { return refresh(); }

    window.ImagePage = {
        init: init,
        refresh: refreshData,
        // Экспорт для юнит-тестов (node webui/js/modules/image-page.test.js):
        // чистые функции не зависят от DOM.
        pure: pure,
        _state: state,
        // Действия для интеграционного smoke-теста с мок-DOM
        // (webui/js/modules/image-page-dom.test.js): проверить реальные
        // сценарии (refresh / load / unload / delete) без браузера. Загрузка
        // bundle проверяется в image-models-hf.test.js — у неё теперь свой модуль.
        _actions: {
            refresh: refresh,
            loadModel: onLoadModel,
            unloadModel: onUnloadModel,
            deleteModel: onDeleteModel,
            // R768: «Проверить диск» (POST /api/image/models/scan + перечитывание
            // списка) — экспортируется, чтобы DOM-тест проверял реальный путь.
            rescanModels: onRescanModels,
            renderBackendParamsState: renderBackendParamsState,
            stopPolling: stopLoadPolling,
            // R751: панель файлов группы (image-model-files.js) просит страницу
            // свернуть её без сетевого refresh — перерисовываем только таблицу.
            closeModelFiles: function () {
                state.openFilesModel = '';
                renderModelsTable();
            }
        }
    };
})();
