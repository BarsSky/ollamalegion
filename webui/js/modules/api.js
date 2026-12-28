/**
 * API layer with centralized error handling and token auth
 *
 * R60.16.1 (2026-09-08): API_BASE fallback chain.
 * Pre-R60.16.1: CFG.API_BASE || '' (always empty in entrypoint.sh).
 * This worked when the page was served from inside the docker network
 * (nginx proxied /api/* to loadbalancer:18081), but failed when the
 * page was opened from a host browser at http://localhost:18083 where
 * the same nginx still proxies correctly. The "" value made the JS use
 * relative URLs that the browser resolved against window.location.origin
 * (= localhost:18083), which IS the proxy path. So this should have
 * worked... but the data was still not loading for some clients.
 *
 * R60.16.1 adds window.location.origin as an explicit fallback in case
 * the empty API_BASE doesn't work in some browser/proxy combination.
 * The order: WEBUI_CONFIG.API_BASE (if non-empty) > same-origin
 * (window.location.origin) > '' (relative).
 */
const Api = (function () {
    const CFG = window.WEBUI_CONFIG || {};
    // Fallback chain: env-injected > same-origin (works in docker-network
    // AND host browser via nginx proxy) > relative (legacy).
    function resolveApiBase() {
        if (CFG.API_BASE) return CFG.API_BASE;
        try {
            if (typeof window !== 'undefined' && window.location && window.location.origin) {
                return window.location.origin;
            }
        } catch (e) { /* ignore SSR / non-browser contexts */ }
        return '';
    }
    const API_BASE = resolveApiBase();

    function apiT(key, fallback, vars) {
        let text = fallback === undefined || fallback === null ? key : fallback;
        if (window.I18N && typeof window.I18N.t === 'function') {
            const v = window.I18N.t(key);
            if (v && v !== key) text = v;
        }
        if (vars && typeof vars === 'object') {
            text = String(text).replace(/\{(\w+)\}/g, function (m, name) {
                return Object.prototype.hasOwnProperty.call(vars, name) ? String(vars[name]) : m;
            });
        }
        return text;
    }

    /**
     * API_READ_TIMEOUT_MS — жёсткий таймаут на ЧТЕНИЕ (GET/HEAD).
     *
     * ЗАЧЕМ (R91, 2026-10-08). У `fetch` без AbortController нет таймаута вообще:
     * если балансер не отвечает, промис не завершается НИКОГДА. Для панели это
     * хуже ошибки: страница GGUF держит флаг «обновление уже идёт»
     * (gguf-renderer-refresh.js: _detailRefreshInProgress) и снимает его только в
     * then/catch — то есть один зависший запрос НАВСЕГДА отключает обновление
     * выбранного бэкенда: вкладки «Модели»/«Настройки» остаются пустыми, пока
     * оператор не перезагрузит страницу. Ровно это и наблюдалось, когда
     * admin-плоскость балансера встала в дедлок (см. CHANGELOG 0.7.47): настройки
     * открывались «с большой задержкой» (упирались во внешний 15-секундный
     * таймаут спиннера), а остальная информация «пропадала».
     *
     * ПОЧЕМУ ТОЛЬКО ЧТЕНИЕ. Запись (POST/PUT/DELETE) намеренно БЕЗ таймаута:
     * через неё идут длительные операции — применение профиля с reload модели,
     * перенос модели, старт загрузки. Обрывать их по таймауту нельзя. Для чтений
     * жёсткий предел правильный: данные либо есть, либо это ошибка, которую надо
     * показать.
     *
     * Переопределяется на вызов: `request(url, { timeoutMs: 0 })` — без таймаута,
     * `{ timeoutMs: 5000 }` — свой предел. Глобально — `WEBUI_CONFIG.API_READ_TIMEOUT_MS`
     * (нужно тестам и тем, у кого балансер отвечает медленно).
     */
    const API_READ_TIMEOUT_MS = (Number(CFG.API_READ_TIMEOUT_MS) > 0)
        ? Number(CFG.API_READ_TIMEOUT_MS)
        : 20000;

    // R909 stage 5: ETag-кэш GET-ответов, которые явно запросили etag:true.
    // На 304 возвращаем последнее тело; для /api/v1/cluster это тот же снимок
    // (ревизия/время снимка обновляются в fetchClusterState по признаку 304).
    const etagCache = new Map();

    // Internal: build fetch options with auth headers
    function getOptions(options = {}) {
        const headers = {
            'Content-Type': 'application/json',
            ...(options.headers || {})
        };
        if (CFG.API_TOKEN) {
            headers['X-API-Token'] = CFG.API_TOKEN;
        }
        return { ...options, headers };
    }

    // Internal: perform fetch with error handling
    async function request(url, options = {}) {
        const method = String(options.method || 'GET').toUpperCase();
        const isRead = method === 'GET' || method === 'HEAD';
        // 0 = без таймаута (запись и явное переопределение).
        const timeoutMs = options.timeoutMs !== undefined
            ? options.timeoutMs
            : (isRead ? API_READ_TIMEOUT_MS : 0);

        const opts = getOptions(options);
        let timer = null;
        // Свой AbortController только если вызывающий не принёс свой signal —
        // иначе мы отобрали бы у него управление отменой.
        if (timeoutMs > 0 && !opts.signal && typeof AbortController !== 'undefined') {
            const controller = new AbortController();
            opts.signal = controller.signal;
            timer = setTimeout(function () { controller.abort(); }, timeoutMs);
        }
        try {
            const response = await fetch(url, opts);
            // R909 stage 5: 304 — не ошибка для GET с If-None-Match; вызывающий
            // код (getJson) вернёт последнее закэшированное тело.
            if (response.status === 304 && options.allowNotModified) {
                return response;
            }
            if (!response.ok) {
                const text = await response.text().catch(() => '');
                let body = text;
                try { body = JSON.parse(text); } catch {}
                const err = new Error(`HTTP ${response.status}: ${response.statusText}`);
                err.status = response.status;
                err.body = body;
                err.url = String(url);
                // R679: 401 = СЕССИЯ ИСТЕКЛА, а не «ошибка запроса».
                //
                // Раньше 401 уходил наверх как обычная ошибка: каждый модуль
                // ловил её, звал свой toast и писал console.error — в открытой
                // панели получалась лента «пользователь неавторизован», а сам
                // Auth оставался админским. Теперь сигнал уходит в ЕДИНСТВЕННУЮ
                // точку (session-expiry.js): она переводит панель в гостя,
                // показывает одно объяснение и гасит повторы. Исключение —
                // /auth/login: там 401 означает неверный пароль, а не истёкшую
                // сессию (иначе опечатка разлогинивала бы панель).
                if (response.status === 401 && String(url).indexOf('/api/v1/auth/') === -1) {
                    noteSessionExpired('http', { status: 401, url: String(url) });
                }
                throw err;
            }
            return response;
        } catch (err) {
            // Отмена по нашему таймауту: сообщение должно объяснять ПРИЧИНУ
            // («балансер не ответил за 20 с»), а не показывать «The user aborted
            // a request» — по такому тексту оператор не поймёт, что делать.
            if (err && (err.name === 'AbortError') && timer) {
                const timeoutErr = new Error(apiT('api.timeout',
                    'Таймаут чтения ({sec} с): {method} {url} не ответил. ' +
                    'Проверьте балансер: GET /health и логи контейнера ol-stack-balancer',
                    { sec: Math.round(timeoutMs / 1000), method: method, url: url }));
                timeoutErr.code = 'timeout';
                timeoutErr.timeoutMs = timeoutMs;
                timeoutErr.url = url;
                throw timeoutErr;
            }
            // Network errors bubble up with message
            if (!err.status) {
                err.message = `Network error: ${err.message}`;
            }
            throw err;
        } finally {
            if (timer) clearTimeout(timer);
        }
    }

    // Internal: generic GET returning JSON. options.etag включает условный
    // GET (If-None-Match) и локальный кэш тела по URL.
    async function getJson(endpoint, options = {}) {
        const url = `${API_BASE}${endpoint}`;
        const useEtag = !!options.etag;
        const cached = useEtag ? etagCache.get(url) : null;
        const headers = {};
        if (cached && cached.etag) {
            headers['If-None-Match'] = cached.etag;
        }
        const response = await request(url, {
            headers: headers,
            allowNotModified: useEtag,
        });
        if (response.status === 304) {
            return cached ? cached.data : null;
        }
        const data = await response.json();
        if (useEtag) {
            const etag = response.headers && typeof response.headers.get === 'function'
                ? response.headers.get('ETag')
                : '';
            if (etag) {
                etagCache.set(url, { etag: etag, data: data });
            }
        }
        return data;
    }

    /**
     * noteSessionExpired — R679: сигнал «сессия истекла» в единую точку.
     *
     * ЗАЧЕМ ЗДЕСЬ, А НЕ В КАЖДОМ МОДУЛЕ. `request()` — единственный транспорт для
     * ВСЕХ Api.* вызовов, поэтому это самая полная точка, где виден 401 от
     * балансера. Решение «что делать» принимает session-expiry.js; здесь только
     * передаём сигнал. Модуль может быть не подключён (старый образ/тесты) —
     * тогда поведение остаётся прежним, без падений.
     */
    function noteSessionExpired(source, detail) {
        try {
            if (typeof window !== 'undefined' && window.SessionExpiry &&
                typeof window.SessionExpiry.note === 'function') {
                window.SessionExpiry.note(source, detail);
            }
        } catch (e) { /* диагностика не должна ломать обработку ошибки */ }
    }

    /**
     * referencePath — путь к записи справочника (R493).
     *
     * Внутренний помощник объекта `Api.reference`: обе сущности (рекомендации и
     * шаблоны) живут на одном префиксе `/api/v1/reference/`, поэтому путь
     * собирается в одном месте, а не в семи методах. Неизвестный вид записей —
     * ошибка вызывающего кода, а не молчаливый запрос в пустоту.
     */
    function referencePath(kind, id, action) {
        const raw = String(kind == null ? '' : kind).trim().toLowerCase();
        let segment;
        if (raw === 'recommendations' || raw === 'recommendation') {
            segment = 'recommendations';
        } else if (raw === 'templates' || raw === 'template') {
            segment = 'templates';
        } else {
            throw new Error(apiT('api.reference_unknown_kind',
                'Api.reference: неизвестный вид записей "{kind}" (ожидались recommendations|templates)',
                { kind: kind }));
        }
        let path = '/api/v1/reference/' + segment;
        if (id !== undefined && id !== null && String(id) !== '') {
            path += '/' + encodeURIComponent(String(id));
        }
        if (action) {
            path += '/' + action;
        }
        return path;
    }

    return {
        // Health check
        async health() {
            return getJson('/api/v1/health');
        },

        // Cluster state
        async cluster() {
            return getJson('/api/v1/cluster', { etag: true });
        },

        // R65d (2026-09-20): registered backends WITH their configuration.
        //
        // Зачем отдельный метод: страница бэкендов берёт данные из
        // GET /api/v1/cluster, который отдаёт []types.BackendMetrics — там НЕТ
        // weight, labels, maxModels, autoTune, apiStyle, gpuMode. При этом
        // renderers.js:203,839,841,899 и utils.js:37-40 эти поля читают, поэтому
        // колонки Weight/Labels/MaxModels всегда показывали 1/-/-, карточка
        // AutoTune не рисовалась, а детект cloud-режима по labels не работал.
        // Перечисленные поля есть только в GET /api/v1/backends
        // (internal/api/handlers_backends.go:189-214, autoTune на :303), который
        // до R65d не вызывался из WebUI вообще.
        //
        // Returns: { backends: [...], total: N }
        async backends() {
            return getJson('/api/v1/backends');
        },

        // Один бэкенд с полной конфигурацией (weight, labels, limits, token-статус).
        async backend(id) {
            return getJson('/api/v1/backends/' + encodeURIComponent(id));
        },

        // R898: замер канала до узла раскладки (POST /api/v1/rpc/link/measure).
        // Без backendId балансер замеряет всех участников main|donor.
        async measureRpcLink(backendId) {
            const response = await request(`${API_BASE}/api/v1/rpc/link/measure`, {
                method: 'POST',
                body: JSON.stringify(backendId ? { backendId: backendId } : {})
            });
            return response.json();
        },

        // R898: prefix-state и счётчики воркера через существующий GGUF-прокси.
        // WebUI не ходит в cppworker напрямую (CORS/docker network).
        async workerMetrics(backendId) {
            return getJson('/api/v1/gguf/backends/' + encodeURIComponent(backendId) +
                '/proxy/api/infer/metrics');
        },

        // R898: последний ход воркера — turn_policy/loop_guard/turn_reset и
        // generation/response summary. Только чтение, без влияния на модель.
        async workerTurnTrace(backendId) {
            return getJson('/api/v1/gguf/backends/' + encodeURIComponent(backendId) +
                '/proxy/api/v1/cppworker/debug/last-turn');
        },

        // R899: история ходов (кольцо воркера, до 32) для сессионной картины.
        async workerTurnHistory(backendId, limit) {
            const n = Math.max(1, Math.min(32, Number(limit) || 32));
            return getJson('/api/v1/gguf/backends/' + encodeURIComponent(backendId) +
                '/proxy/api/v1/cppworker/debug/last-turn?all=1&limit=' + n);
        },

        // R898: короткий живой тест генерации через /api/chat.
        // Возвращает итоговый done-кадр Ollama и wall-clock. Не стримит наружу:
        // WebUI нужны prompt_eval_count/duration и eval_duration для статистики.
        async quickGenerationTest(modelName, backendId) {
            const body = {
                model: modelName,
                stream: true,
                messages: [{ role: 'user', content: 'Ответь одним словом: OK.' }],
                options: { temperature: 0, num_ctx: 32768, num_predict: 8 }
            };
            const t0 = (typeof performance !== 'undefined' && performance.now)
                ? performance.now() : Date.now();
            // backendId задан — тестируем ИМЕННО выбранный узел через уже
            // существующий GGUF-прокси, не отдавая запрос общему балансеру.
            const url = backendId
                ? `${API_BASE}/api/v1/gguf/backends/${encodeURIComponent(backendId)}/proxy/api/chat`
                : `${API_BASE}/api/chat`;
            const response = await request(url, {
                method: 'POST',
                body: JSON.stringify(body),
                timeoutMs: 180000
            });
            const text = await response.text();
            const t1 = (typeof performance !== 'undefined' && performance.now)
                ? performance.now() : Date.now();
            let final = null;
            let chunks = 0;
            text.split(/\r?\n/).forEach(function (line) {
                line = line.trim();
                if (!line) return;
                try {
                    const obj = JSON.parse(line);
                    chunks++;
                    if (obj && obj.done) final = obj;
                } catch (e) { /* не-NDJSON — не повод падать */ }
            });
            if (!final) throw new Error('воркер не вернул done-кадр');
            return { wallMs: Math.round(t1 - t0), chunks: chunks, final: final };
        },

        // Queue stats
        async queueStats() {
            return getJson('/api/v1/queue/stats');
        },

        // Queue details (pending tasks)
        async queueDetails() {
            return getJson('/api/v1/queue/details');
        },

        // Queue history (completed tasks)
        async queueHistory() {
            return getJson('/api/v1/queue/history');
        },

        // Sessions
        async sessions() {
            return getJson('/api/v1/sessions');
        },

        // Cluster config (settings)
        async config() {
            return getJson('/api/v1/cluster/config');
        },

        // Backend CRUD
        async createBackend(data) {
            const response = await request(`${API_BASE}/api/v1/backends`, {
                method: 'POST',
                body: JSON.stringify(data)
            });
            return response.ok;
        },

        async updateBackend(id, data) {
            const response = await request(`${API_BASE}/api/v1/backends/${id}`, {
                method: 'PUT',
                body: JSON.stringify(data)
            });
            return response.ok;
        },

        async deleteBackend(id) {
            const response = await request(`${API_BASE}/api/v1/backends/${id}`, {
                method: 'DELETE'
            });
            return response.ok;
        },

        async updateConfig(data) {
            const response = await request(`${API_BASE}/api/v1/cluster/config`, {
                method: 'PUT',
                body: JSON.stringify(data)
            });
            return response.ok;
        },

        async updateBackendLimits(id, maxConcurrentRequests) {
            const response = await request(`${API_BASE}/api/v1/backends/${id}/limits`, {
                method: 'PUT',
                body: JSON.stringify({ maxConcurrentRequests })
            });
            return response.ok;
        },

        // Get single backend config (with weight, maxConcurrentReqs etc.)
        async getBackend(id) {
            return getJson(`/api/v1/backends/${id}`);
        },

        // R118 (2026-10-14): роль бэкенда в раскладке слоёв.
        //
        // Оператор в панели указывает, кто главный (мастер раскладки), кто донор
        // (узел раскладки), а кто самодостаточный. Роли хранит и применяет
        // балансер: главному он сам пришлёт rpcEnabled + список адресов доноров,
        // поэтому править .env и заходить на машины не нужно.
        //   role: 'standalone' | 'main' | 'donor' | '' (снять роль)
        async setBackendRole(id, role) {
            const response = await request(`${API_BASE}/api/v1/backends/${id}/role`, {
                method: 'PUT',
                body: JSON.stringify({ role: role || '' })
            });
            return response.ok;
        },

        // R229 (2026-10-22): тумблер раскладки RPC — решение оператора.
        //
        // Живой дефект: выключенная вручную раскладка возвращалась гардом балансера
        // через ~15 секунд (роль главного + живой донор = «включить»). Теперь выбор
        // хранится в записи бэкенда и побеждает роль, пока оператор не вернёт «авто».
        //   mode: 'on' | 'off' | 'auto'
        // Возвращаем тело ответа: у «Применить» есть смысл показать warning, если
        // воркер не подтвердил (тогда «нажал и ничего не произошло» не повторится).
        async setBackendRPCLayout(id, mode) {
            const response = await request(`${API_BASE}/api/v1/backends/${id}/rpc-layout`, {
                method: 'PUT',
                body: JSON.stringify({ mode: mode || 'auto' })
            });
            let body = null;
            try { body = await response.json(); } catch (e) { body = null; }
            return { ok: response.ok, status: response.status, body: body };
        },
        async updateBackendLimitsFull(id, maxConcurrentRequests, maxModels) {
            const response = await request(`${API_BASE}/api/v1/backends/${id}/limits`, {
                method: 'PUT',
                body: JSON.stringify({ maxConcurrentRequests, maxModels })
            });
            let body = null;
            try { body = await response.json(); } catch (e) { body = null; }
            return { ok: response.ok, status: response.status, body: body };
        },

        // Generic POST helper returning JSON.
        //
        // R91 (2026-10-08): третий аргумент options — прокидывается в request как
        // есть (signal для отмены, timeoutMs для явного предела). Раньше он не
        // принимался вовсе, поэтому вызывающий не мог ни отменить длительную
        // операцию, ни задать свой таймаут.
        async post(endpoint, data, options = {}) {
            const response = await request(`${API_BASE}${endpoint}`, {
                method: 'POST',
                ...options,
                ...(data ? { body: JSON.stringify(data) } : {})
            });
            if (response.status === 204 || response.headers.get('content-length') === '0') return null;
            const ct = response.headers.get('content-type') || '';
            return ct.includes('application/json') ? response.json() : response.text();
        },

        // Proxy logs
        async proxyLogs(limit = 50) {
            return getJson(`/api/v1/proxy/logs?limit=${limit}`);
        },

        // Model Management API
        async backendModels(id) {
            return getJson(`/api/v1/backends/${id}/models`);
        },

        async backendModelOperation(id, operation, modelName, options = {}) {
            const payload = { operation, modelName, ...options };
            // R83/v60 (2026-10-01): 409 busy — это НЕ транспортная ошибка, а
            // структурированный ответ бэкенда:
            //   {success:false, busy:true, retryWithForce:true,
            //    error:"model '...' is busy with active inference requests"}
            // (cppworker cmd/cppworker/handlers_model.go:942-965, балансер
            // internal/balancer/model_management.go:1423-1433).
            //
            // request() бросает исключение на любой !response.ok (api.js:50-58),
            // поэтому признаки busy/retryWithForce терялись, и страница Models
            // показывала тупиковое «HTTP 409: Conflict»: выгрузить ЗАНЯТУЮ модель
            // из WebUI было нельзя, оставалось ждать конца генерации. GGUF-слой
            // эту же ситуацию уже обрабатывает (gguf-api.js:463-475) — теперь
            // поведение одинаковое.
            try {
                const response = await request(`${API_BASE}/api/v1/backends/${id}/models`, {
                    method: 'POST',
                    body: JSON.stringify(payload)
                });
                return response.json();
            } catch (err) {
                if (err && err.status === 409 && err.body && typeof err.body === 'object') {
                    return Object.assign({ success: false, status: 409 }, err.body);
                }
                throw err;
            }
        },

        async modelOperationsStatus() {
            return getJson('/api/v1/models/operations');
        },

        // R1250: bounded history of measurements from the Tests pool.
        async measurementResults(all) {
            return getJson('/api/v1/tests/results' + (all ? '?all=1' : ''));
        },

        // R1250: store a finished browser-side measurement for diagnostics.
        async saveMeasurement(result) {
            const response = await request(`${API_BASE}/api/v1/tests/results`, {
                method: 'POST',
                body: JSON.stringify(result || {})
            });
            return response.json();
        },

        // Agents API
        async agentsStats() {
            return getJson('/api/v1/agents/stats');
        },

        async agentInfo(id) {
            return getJson('/api/v1/agents/' + encodeURIComponent(id));
        },

        // R900: обновление образа cppworker из WebUI (opt-in updater).
        async workerUpdateStatus() {
            return getJson('/api/v1/admin/worker/update');
        },

        async startWorkerUpdate(tag) {
            const response = await request(`${API_BASE}/api/v1/admin/worker/update`, {
                method: 'POST',
                body: JSON.stringify({ tag: tag || '' })
            });
            return response.json();
        },

        async restartAgent(backendId) {
            const response = await request(`${API_BASE}/api/v1/agents/${encodeURIComponent(backendId)}/restart`, {
                method: 'POST'
            });
            return response.json();
        },

        async agentLogs(backendId, limit = 100) {
            return getJson(`/api/v1/agents/${encodeURIComponent(backendId)}/logs?limit=${limit}`);
        },

        // R250 (2026-10-28): «не использовать бэкенд» из списка бэкендов.
        //
        // ЗАЧЕМ ОТДЕЛЬНЫЙ МЕТОД, А НЕ updateBackend: PUT /api/v1/backends/{id}
        // пересобирает запись и требует остальных полей; здесь же меняется РОВНО
        // один флаг (enabled), а балансер отвечает сразу и без обращений к узлу.
        // Именно поэтому выключить можно и недоступный узел.
        async setBackendEnabled(backendId, enabled, reason) {
            const response = await request(`${API_BASE}/api/v1/backends/${encodeURIComponent(backendId)}/enabled`, {
                method: 'POST',
                body: JSON.stringify({ enabled: !!enabled, reason: reason || '' })
            });
            return response.json();
        },

        // Config reset to defaults
        async resetConfig() {
            const response = await request(`${API_BASE}/api/v1/config/reset`, {
                method: 'POST'
            });
            return response.json();
        },

        // ===== R305 (этап 3 рефакторинга настроек): реестр «горячих» настроек =====
        //
        // ЗАЧЕМ ОТДЕЛЬНАЯ ГРУППА, А НЕ config(). Балансер (R278) держит реестр
        // настроек, которые применяются БЕЗ рестарта: значение берётся из
        // override-файла → env → дефолта, и это НЕ config.json. Команда
        // `GET /api/v1/cluster/config` их не отдаёт вовсе, поэтому до этой правки
        // 17 настроек (LB_STREAM_STALL_ABORT_SEC, LB_DONOR_ALLOW_OWN_COPIES,
        // LB_ADMISSION_WAIT_SEC, …) в панели были невидимы: оператор менял env,
        // перезапускал стенд и не понимал, почему «значение из env ни на что не
        // влияет» (его перекрывал override) — либо наоборот.
        //
        // ПОЧЕМУ ЗДЕСЬ, А НЕ В МОДУЛЕ СТРАНИЦЫ. Оба меняющих запроса — админские
        // (auth middleware на /api/v1/settings), поэтому идём тем же
        // `request()`/`getJson()`, что и остальные PUT: X-API-Token (break-glass)
        // добавляет getOptions(), а X-CSRF-Token для сессионных мутаций —
        // единая обёртка window.fetch в auth.js (R209). Собирать заголовки в
        // модуле вручную не нужно и опасно: так уже получали 401 (R66d).
        //
        // КОНТРАКТ (internal/api/handlers_settings_r278.go):
        //   GET  /api/v1/settings        -> {settings:[{name,type,group,description,
        //                                   hotReload,default,effective,source}],
        //                                   count,overrides,sourcePriority}
        //   PUT  /api/v1/settings        <- {name, value}   (value — ЦЕЛОЕ: bool=0/1,
        //                                   duration_sec=секунды) → {status,effective,source,...}
        //   POST /api/v1/settings/reset  <- {name} или {} (все) → {status,effective,source}
        /**
         * R389: скачать логи БАЛАНСЕРА файлом (GET /api/v1/logs/export).
         *
         * Отличие от кнопки «Экспорт»: та выгружает только то, что браузер
         * получил по WebSocket с момента открытия страницы. Здесь — снимок
         * ring-buffer'а балансера (история до открытия вкладки включительно),
         * с серверными фильтрами по уровню/тексту и готовым именем файла.
         *
         * @param {{level?: string, q?: string, format?: string, limit?: number}} params
         * @returns {Promise<{entries: number, filename: string}>}
         */
        async exportServerLogs(params = {}) {
            const qs = new URLSearchParams();
            if (params.level && params.level !== 'all') qs.set('level', params.level);
            if (params.q) qs.set('q', params.q);
            if (params.format) qs.set('format', params.format);
            qs.set('limit', String(params.limit || 5000));
            const response = await request(`${API_BASE}/api/v1/logs/export?${qs.toString()}`, {
                method: 'GET',
                timeoutMs: 60000
            });
            const blob = await response.blob();
            const disposition = response.headers.get('Content-Disposition') || '';
            const match = /filename="([^"]+)"/.exec(disposition);
            const filename = match ? match[1] : 'balancer-logs.txt';
            const url = URL.createObjectURL(blob);
            const a = document.createElement('a');
            a.href = url;
            a.download = filename;
            document.body.appendChild(a);
            a.click();
            a.remove();
            setTimeout(function () { URL.revokeObjectURL(url); }, 10000);
            const entries = Number(response.headers.get('X-Logs-Exported') || 0);
            return { entries: entries, filename: filename };
        },
        hotSettings: {
            /**
             * GET /api/v1/settings — весь реестр с действующими значениями.
             * @returns {Promise<{settings: Array, count: number, overrides: number,
             *   sourcePriority: string[]}>}
             */
            async list() {
                return getJson('/api/v1/settings');
            },

            /**
             * PUT /api/v1/settings — записать override (применяется на лету).
             *
             * Значение НЕ приводится здесь: тип настройки знает только реестр,
             * поэтому приведение (bool → 0/1, duration_sec → секунды) делает
             * вызывающая страница до вызова, а сервер валидирует по своему типу.
             * @param {string} name — имя вида LB_...
             * @param {number} value — целое.
             * @returns {Promise<Object>} — обновлённая запись: {status,name,value,
             *   effective,source,applied,hotReload}.
             */
            async set(name, value) {
                const response = await request(`${API_BASE}/api/v1/settings`, {
                    method: 'PUT',
                    body: JSON.stringify({ name: name, value: value })
                });
                return response.json();
            },

            /**
             * POST /api/v1/settings/reset — снять override по имени ({} — все).
             *
             * ПОЧЕМУ ОТДЕЛЬНЫЙ ПУТЬ: reset не «пишет ноль», а удаляет запись, после
             * чего действует env, а если и его нет — дефолт. Поэтому в UI это
             * единственный способ вернуть скрытое env-значение.
             * @param {string} [name] — без имени сбрасываются ВСЕ override.
             * @returns {Promise<Object>} — {status:'reset', name?, effective, source}.
             */
            async reset(name) {
                const response = await request(`${API_BASE}/api/v1/settings/reset`, {
                    method: 'POST',
                    body: JSON.stringify(name ? { name: name } : {})
                });
                return response.json();
            }
        },

        // R914 C0: оптимизатор контекста — отдельный конфиг (не реестр горячих
        // настроек: там только целые числа). GET отдаёт снимок с config/defaults/
        // warnings/audit; PUT принимает ПОЛНЫЙ config, reset возвращает дефолты.
        contextOptimizer: {
            async get() {
                return getJson('/api/v1/context-optimizer');
            },
            async save(config) {
                const response = await request(`${API_BASE}/api/v1/context-optimizer`, {
                    method: 'PUT',
                    body: JSON.stringify(config)
                });
                return response.json();
            },
            async reset() {
                const response = await request(`${API_BASE}/api/v1/context-optimizer/reset`, {
                    method: 'POST',
                    body: '{}'
                });
                return response.json();
            },
            async sessions() {
                return getJson('/api/v1/context-optimizer/sessions');
            },
            async deleteSession(id) {
                const response = await request(`${API_BASE}/api/v1/context-optimizer/sessions/${encodeURIComponent(id)}`, {
                    method: 'DELETE'
                });
                return response.json();
            },
            async clearSessions() {
                const response = await request(`${API_BASE}/api/v1/context-optimizer/sessions`, {
                    method: 'DELETE'
                });
                return response.json();
            },
            async preview(payload) {
                const response = await request(`${API_BASE}/api/v1/context-optimizer/preview`, {
                    method: 'POST',
                    body: JSON.stringify(payload || {})
                });
                return response.json();
            }
        },

        // GGUF backends info
        async fetchGgufBackends() {
            return getJson('/api/v1/gguf/backends');
        },

        // ===== Per-Model Profiles (Q3 W3-4 — Session 15, cppworker-params.js) =====
        // Управляются балансировщиком (НЕ отдельным cppworker'ом): список профилей
        // общий для всех llama_cpp бэкендов. Каждый профиль — это набор параметров
        // загрузки (n_ctx, batch_size, gpu_layers и т.д.), применяемый в 3-tier
        // resolver'е между per-request body и per-backend default. Endpoint POST
        // .../apply дополнительно делает reload модели на бэкендах, где она уже
        // загружена (n_ctx immutable после LoadModel).
        cppworkerModelProfiles: {
            /**
             * GET /api/v1/cppworker/model-profiles — список всех профилей.
             * @returns {Promise<{models: Object<string, LlamaCppModelProfile>, total: number}>}
             */
            async list() {
                return getJson('/api/v1/cppworker/model-profiles');
            },

            /**
             * GET /api/v1/cppworker/model-profiles/{name} — один профиль.
             * @param {string} modelName — имя модели (например, "gemma-4-E4B-it-Q4_K_M").
             * @returns {Promise<{model: string, profile: LlamaCppModelProfile}>}
             * @throws Error со status=404 если профиль не найден.
             */
            async get(modelName) {
                return getJson('/api/v1/cppworker/model-profiles/' + encodeURIComponent(modelName));
            },

            /**
             * PUT /api/v1/cppworker/model-profiles/{name} — создать или обновить.
             * @param {string} modelName — имя модели.
             * @param {Object} profile — {contextLength, batchSize, numGpuLayers, flashAttn?, numa?, useMmap?, notes?, streamingTimeoutSec?, ...}.
             * @returns {Promise<Object>}
             */
            async upsert(modelName, profile) {
                const response = await request(`${API_BASE}/api/v1/cppworker/model-profiles/${encodeURIComponent(modelName)}`, {
                    method: 'PUT',
                    body: JSON.stringify(profile)
                });
                return response.json();
            },

            /**
             * DELETE /api/v1/cppworker/model-profiles/{name} — удалить профиль.
             * @param {string} modelName — имя модели.
             * @returns {Promise<Object>}
             */
            async remove(modelName) {
                const response = await request(`${API_BASE}/api/v1/cppworker/model-profiles/${encodeURIComponent(modelName)}`, {
                    method: 'DELETE'
                });
                return response.json();
            },

            /**
             * POST /api/v1/cppworker/model-profiles/{name}/apply — save + reload
             * модели на всех llama_cpp бэкендах, где она загружена.
             * @param {string} modelName — имя модели.
             * @param {Object} [profile] — опциональное частичное обновление профиля (merge с существующим).
             * @returns {Promise<Object>} — синхронный ответ 200 (все бэкенды idle),
             *                                ИЛИ 202 + {applyId, progressUrl, ...} (async path при занятом бэкенде).
             */
            async apply(modelName, profile, backendID) {
                // R66d (2026-09-23): БАГ — здесь был raw fetch с
                // `request._getAuthHeaders ? ... : {}`, а такой функции у
                // `request` НЕТ (она нигде в проекте не определена). В итоге
                // заголовок X-API-Token не отправлялся вообще, и кнопка
                // «Применить» в Per-Model Profiles стабильно получала
                //   401 {"error":"Unauthorized: valid API token required"}
                // (балансер: AuthMiddleware на /api/v1/cppworker/model-profiles/).
                // Теперь используется общий `request()`, который добавляет
                // X-API-Token из WEBUI_CONFIG.API_TOKEN (см. getOptions).
                // 202 Accepted не считается ошибкой: request() пропускает любой
                // 2xx, а статус отдаём наружу через _status (async apply path).
                // R228: скоуп — только выбранный бэкенд (иначе задевало все, включая донора).
                let url = `${API_BASE}/api/v1/cppworker/model-profiles/${encodeURIComponent(modelName)}/apply`;
                if (backendID) { url += "?backend=" + encodeURIComponent(backendID); }
                const options = { method: 'POST' };
                if (profile && Object.keys(profile).length > 0) {
                    options.body = JSON.stringify(profile);
                }
                const response = await request(url, options);
                const data = await response.json();
                // Attach status to result so caller can distinguish sync (200) vs async (202)
                data._status = response.status;
                return data;
            }
        },

        // ===== Справка/рекомендации и шаблоны параметров (R493, 2026-11-17) =====
        //
        // Сервер: `internal/reference` (хранилище `model-reference.json`) +
        // `internal/api/handlers_reference*.go`. Контракт — docs/plans/archive/
        // 2026-11-17-reference-templates-design.md §3, фактическая реализация —
        // docs/plans/archive/2026-11-17-reference-api-implementation.md §2.3.
        //
        // ПОЧЕМУ ОДНА ОБЁРТКА НА ДВЕ СУЩНОСТИ. Маршруты рекомендаций и шаблонов
        // отличаются только сегментом пути (recommendations|templates), а
        // коды ошибок (503 store_unavailable, 409 revision_conflict,
        // 422 profile_does_not_fit_memory) у них общие. Второй объект дал бы
        // вторую копию обработки этих кодов в UI — ровно то, от чего
        // предупреждает заголовок этого файла («не собирай заголовки руками»).
        //
        // Заголовки (X-API-Token, X-CSRF-Token) и таймауты берутся из общего
        // `request()`: GET ограничен по времени, мутации — без таймаута
        // (применение шаблона перезагружает модель, обрывать его нельзя).
        reference: {
            /**
             * GET /api/v1/reference/{kind} — список записей.
             * @param {string} kind — 'recommendations' | 'templates'.
             * @returns {Promise<{items: Array, total: number, schemaVersion: number}>}
             */
            async list(kind) {
                return getJson(referencePath(kind));
            },

            /**
             * GET /api/v1/reference/{kind}/{id} — одна запись.
             * Для рекомендации ответ `{recommendation, relatedTemplates}`,
             * для шаблона — `{template, usage:{usedByProfiles}}`.
             * @throws Error со status=404, если записи нет.
             */
            async get(kind, id) {
                return getJson(referencePath(kind, id));
            },

            /**
             * PUT /api/v1/reference/{kind}/{id} — создать или обновить (upsert).
             * @param {Object} body — запись; `revision` в теле — необязательная
             *   оптимистичная блокировка (не совпала → 409 revision_conflict).
             * @returns {Promise<{status: string, recommendation?: Object, template?: Object, warning?: string}>}
             */
            async upsert(kind, id, body) {
                const response = await request(`${API_BASE}${referencePath(kind, id)}`, {
                    method: 'PUT',
                    body: JSON.stringify(body || {})
                });
                return response.json();
            },

            /**
             * DELETE /api/v1/reference/{kind}/{id}.
             * @returns {Promise<{status: string, id: string, warning?: string}>}
             */
            async remove(kind, id) {
                const response = await request(`${API_BASE}${referencePath(kind, id)}`, {
                    method: 'DELETE'
                });
                return response.json();
            },

            /**
             * POST /api/v1/reference/recommendations/{id}/to-template —
             * превратить запись-справку в шаблон (params[] → плоский объект).
             * @param {Object} [body] — {templateId?, name?}; по умолчанию id записи.
             * @returns {Promise<{status: string, template: Object}>} — 201.
             */
            async toTemplate(recommendationId, body) {
                const path = referencePath('recommendations', recommendationId, 'to-template');
                const response = await request(`${API_BASE}${path}`, {
                    method: 'POST',
                    body: JSON.stringify(body || {})
                });
                return response.json();
            },

            /**
             * POST /api/v1/reference/templates/{id}/preview — сухой прогон.
             * Ничего не сохраняет и reload не запускает.
             * @param {Object} body — {model, backendId?}.
             * @returns {Promise<{ok, model, templateId, templateVersion, profile,
             *   valid:{ok,violations}, diff:Array, targets:Array, memory, warnings}>}
             */
            async preview(templateId, body) {
                const path = referencePath('templates', templateId, 'preview');
                const response = await request(`${API_BASE}${path}`, {
                    method: 'POST',
                    body: JSON.stringify(body || {})
                });
                return response.json();
            },

            /**
             * POST /api/v1/reference/templates/{id}/apply — применить шаблон.
             * 200 — синхронный ответ `{status:'applied', model, templateId,
             * templateVersion, mode, profile, backends}`; 202 (занятый бэкенд) —
             * существующий async-путь профилей как есть (applyId/progressUrl).
             * @param {Object} body — {model, backendId, mode:'profile-only'|'profile+reload',
             *   confirmNonFeasible?, revision?}.
             */
            async apply(templateId, body) {
                const path = referencePath('templates', templateId, 'apply');
                const response = await request(`${API_BASE}${path}`, {
                    method: 'POST',
                    body: JSON.stringify(body || {})
                });
                const data = await response.json();
                // 202 не считается ошибкой (request пропускает любой 2xx), но
                // вызывающему нужно отличить синхронный путь от async-прогресса.
                data._status = response.status;
                return data;
            }
        },

        // ===== Настройки загрузки: дефолты и модели в папке (R83, 2026-09-30) =====
        // Отвечает на запросы оператора «видеть, какие настройки доступны для
        // загрузки» и «прописать параметры новой модели в конфиг из WebUI».
        cppworkerLoadDefaults: {
            /**
             * GET /api/v1/cppworker/load-defaults
             * @returns {Promise<{defaultModelProfile, effective, source, cppworker, profilesCount}>}
             *   effective/source — значение и источник («defaultProfile» | «cppworker-env» | «none»).
             */
            async get() {
                return getJson('/api/v1/cppworker/load-defaults');
            },

            /**
             * PUT /api/v1/cppworker/load-defaults — записать настройки по умолчанию
             * в конфиг балансера (config.defaultModelProfile).
             * @param {Object} profile — частичный набор полей (merge с существующим).
             */
            async save(profile) {
                const response = await request(`${API_BASE}/api/v1/cppworker/load-defaults`, {
                    method: 'PUT',
                    body: JSON.stringify(profile)
                });
                return response.json();
            },

            /**
             * GET /api/v1/cppworker/model-catalog — модели, лежащие в папке
             * (включая ещё не загруженные), с эффективными настройками.
             * @returns {Promise<{files: Array, total: number, cppworker: Object}>}
             */
            async catalog() {
                return getJson('/api/v1/cppworker/model-catalog');
            }
        },

        // ===== Active Queries (Round 26 v0.5.13) =====
        // Используется для busy badge в WebUI: показывает, генерирует ли модель
        // ответ прямо сейчас. Помогает UX — пользователь видит, что apply нужно
        // подождать, а не сидеть с disabled формой "Save".
        cppworkerActiveQueries: {
            /**
             * GET /api/v1/gguf/backends/{id}/proxy/api/models/active-queries?model=<name>
             * Возвращает {model, activeQueries: N} для конкретной модели на конкретном бэкенде.
             * @param {string} backendId — ID cppworker'а.
             * @param {string} modelName — имя модели.
             * @returns {Promise<{model: string, activeQueries: number}>}
             */
            async get(backendId, modelName) {
                // Используем существующий proxyToCppWorker (GgufApi), не идём напрямую.
                if (!window.GgufApi || !window.GgufApi.requestViaBackend) {
                    throw new Error('GgufApi.requestViaBackend not available');
                }
                const path = `/api/models/active-queries?model=${encodeURIComponent(modelName)}`;
                const data = await window.GgufApi.requestViaBackend(backendId, path);
                return { model: data.model || modelName, activeQueries: data.activeQueries || 0 };
            }
        },

        // ===== Cancel Active Generation (Round 32 #2) =====
        // Отменяет активную inference-генерацию для конкретной модели.
        // Используется кнопкой "Cancel" на busy badge в WebUI (см. gguf-renderer.js).
        // cppworker AbortWatcher → bridge.RequestAbort → C-bridge прерывает
        // текущий llama_decode при следующей проверке abort флага (каждые
        // ~100ms после Round 32 n_batch=64).
        //
        // POST /api/cancel
        // Body: {"model": "...", "request_id": "..."} (request_id опционален)
        // Response: {"cancelled": N, "by": "model|user_id|all", "request_id": "..."}
        cppworkerCancelGeneration: {
            /**
             * POST /api/v1/gguf/backends/{id}/proxy/api/cancel
             * Отменяет активные генерации для указанной модели.
             * @param {string} backendId — ID cppworker'а.
             * @param {string} modelName — имя модели.
             * @param {string} [userId] — опционально, отменять только запросы конкретного user.
             * @returns {Promise<{cancelled: number, by: string, request_id: string}>}
             */
            async post(backendId, modelName, userId) {
                if (!window.GgufApi || !window.GgufApi.requestViaBackend) {
                    throw new Error('GgufApi.requestViaBackend not available');
                }
                const body = { model: modelName };
                if (userId) body.user_id = userId;
                const data = await window.GgufApi.requestViaBackend(backendId, '/api/cancel', {
                    method: 'POST',
                    body: JSON.stringify(body),
                });
                return {
                    cancelled: data.cancelled || 0,
                    by: data.by || 'model',
                    request_id: data.request_id || '',
                };
            }
        },

        // ===== Apply Profile Progress (Round 26 v0.5.13) =====
        // Async apply + SSE progress. handleAsyncApply возвращает 202 + applyId,
        // и UI подписывается на /api/v1/cppworker/model-profiles/{name}/apply/progress.
        cppworkerApplyProgress: {
            /**
             * GET /api/v1/cppworker/model-profiles/{name}/apply/progress?applyId=X
             * EventSource-совместимый SSE endpoint. Возвращает EventSource.
             * @param {string} modelName — имя модели.
             * @param {string} applyId — ID async apply job'а.
             * @param {Object} callbacks — {onProgress, onComplete, onError}.
             * @returns {EventSource}
             */
            streamProgress(modelName, applyId, callbacks) {
                if (typeof EventSource === 'undefined') {
                    // Fallback для старых браузеров
                    throw new Error('EventSource not supported');
                }
                // R66d (2026-09-23): EventSource НЕ умеет custom headers, поэтому
                // токен передаём query-параметром ?token= — балансерный
                // AuthMiddleware принимает его (internal/api/auth.go:59-61).
                // Без этого SSE прогресса apply получал 401 и молча падал в
                // polling (а если и status-эндпоинт недоступен — в вечное
                // «Применение профиля…»).
                let url = `${API_BASE}/api/v1/cppworker/model-profiles/${encodeURIComponent(modelName)}/apply/progress?applyId=${encodeURIComponent(applyId)}`;
                if (CFG.API_TOKEN) {
                    url += '&token=' + encodeURIComponent(CFG.API_TOKEN);
                }
                const es = new EventSource(url, { withCredentials: true });
                es.addEventListener('progress', (e) => {
                    try {
                        const data = JSON.parse(e.data);
                        if (callbacks.onProgress) callbacks.onProgress(data);
                    } catch (err) { /* ignore */ }
                });
                es.addEventListener('complete', (e) => {
                    try {
                        const data = JSON.parse(e.data);
                        if (callbacks.onComplete) callbacks.onComplete(data);
                    } catch (err) { /* ignore */ }
                    es.close();
                });
                es.onerror = (e) => {
                    if (callbacks.onError) callbacks.onError(e);
                    // EventSource auto-reconnects — close explicitly to stop
                    es.close();
                };
                return es;
            },

            /**
             * GET /api/v1/cppworker/model-profiles/{name}/apply/status/{applyId}
             * Одноразовый JSON snapshot. Для fallback если SSE не работает.
             * @param {string} modelName — имя модели.
             * @param {string} applyId — ID async apply job'а.
             * @returns {Promise<Object>}
             */
            async getStatus(modelName, applyId) {
                return getJson(`/api/v1/cppworker/model-profiles/${encodeURIComponent(modelName)}/apply/status/${encodeURIComponent(applyId)}`);
            },

            /**
             * Polling fallback: опрашивает /status каждые 1s пока terminal.
             * @param {string} modelName — имя модели.
             * @param {string} applyId — ID async apply job'а.
             * @param {number} [maxWaitMs=300000] — max 5 минут.
             * @returns {Promise<Object>}
             */
            async pollStatus(modelName, applyId, maxWaitMs = 300000) {
                const start = Date.now();
                while (Date.now() - start < maxWaitMs) {
                    const status = await this.getStatus(modelName, applyId);
                    if (status.terminal) return status;
                    await new Promise(r => setTimeout(r, 1000));
                }
                throw new Error('pollStatus: timeout after ' + maxWaitMs + 'ms');
            }
        },

        // ===== Cluster Model Management (Q3 W4 — Session 19, model details panel) =====
        // Управление моделями на уровне кластера через балансировщик (порт 18081),
        // без прямого обращения к каждому cppworker. Endpoint'ы:
        //   GET  /api/v1/cluster/models/loaded                    — список загруженных
        //   GET  /api/v1/cluster/models/loading                   — список загружающихся
        //   GET  /api/v1/cluster/models/{name}/info               — детали модели (/api/show)
        //   POST /api/v1/cluster/models/{name}/reload              — load/unload/reload
        clusterModels: {
            /**
             * GET /api/v1/cluster/models/loaded.
             * @returns {Promise<{count: number, models: Array, modelsPerBackend?: Object<string, number>}>}
             */
            async loaded() {
                return getJson('/api/v1/cluster/models/loaded');
            },

            /**
             * GET /api/v1/cluster/models/loading.
             * @returns {Promise<{count: number, models: Array}>}
             */
            async loading() {
                return getJson('/api/v1/cluster/models/loading');
            },

            /**
             * GET /api/v1/cluster/models/{name}/info.
             * Проксирует Ollama /api/show на каждый бэкенд в кластере и возвращает
             * агрегированный результат (details.family, details.format, details.parameter_size,
             * details.quantization_level, model_info.architecture, model_info.n_layers,
             * model_info.n_embd, model_info.context_size, model_info.gpu_layers, model_info.state).
             *
             * @param {string} modelName — имя модели (например, "gemma-4-E4B-it-Q4_K_M").
             * @returns {Promise<{model: string, count: number, okCount: number, backends: Array<{
             *     backendId: string,
             *     backendType: string,
             *     status: "ok" | "not_found" | "error" | "unavailable",
             *     info?: Object,
             *     error?: string,
             *     httpStatus?: number
             * }>}>}
             */
            async info(modelName) {
                return getJson('/api/v1/cluster/models/' + encodeURIComponent(modelName) + '/info');
            },

            /**
             * POST /api/v1/cluster/models/{name}/reload.
             * @param {string} modelName — имя модели.
             * @param {Object} [options] — { operation?, backendId?, contextSize?, gpuLayers?, reason?, ... }.
             * @returns {Promise<{model: string, operation: string, results: Array}>}
             */
            async reload(modelName, options = {}) {
                const response = await request(
                    `${API_BASE}/api/v1/cluster/models/${encodeURIComponent(modelName)}/reload`,
                    {
                        method: 'POST',
                        body: JSON.stringify(options)
                    }
                );
                return response.json();
            },

            /**
             * POST /api/v1/cluster/models/bulk — массовая операция над списком моделей.
             *
             * Используется для UI-операций Load/Unload Selected (после multi-select
             * в моделях — см. webui/js/modules/bulk-models.js). Для "unload" без явного
             * списка `models` сервер сам подберёт все загруженные модели из cluster state.
             *
             * @param {Object} body — { operation, models: [{model, operation?, backendId?, contextSize?, gpuLayers?}], backendId?, contextSize?, gpuLayers?, reason? }
             * @returns {Promise<{
             *     operation: string,
             *     total: number,
             *     succeeded: number,
             *     failed: number,
             *     results: Array<{model, operation, succeeded, results: Array<{backendId, status, message?, error?, httpStatus?}>}>,
             *     startedAt: string,  // RFC3339Nano
             *     durationMs: number
             * }>}
             */
            async bulk(body) {
                const response = await request(`${API_BASE}/api/v1/cluster/models/bulk`, {
                    method: 'POST',
                    body: JSON.stringify(body)
                });
                return response.json();
            }
        },

        // Generic error handler for UI
        //
        // R679: 401 из ШУМА превращён в состояние. Пока панель уже переведена в
        // гостя из-за истёкшей сессии (SessionExpiry.isExpired), повторные
        // сообщения об авторизации НЕ порождают ни console.error, ни события
        // api-error — иначе каждый модуль показывал бы свой toast, и «поток
        // ошибок» из живой жалобы остался бы на месте. Остальные ошибки
        // (диск, таймаут, 500) не глушатся: шум не должен прятать реальные
        // проблемы.
        handleError(err, fallbackMessage = 'Ошибка API') {
            const msg = err?.message || fallbackMessage;
            const SE = (typeof window !== 'undefined') ? window.SessionExpiry : null;
            const isAuthStatus = !!(err && (err.status === 401 || err.status === 403));
            if (SE && typeof SE.isExpired === 'function' && SE.isExpired() &&
                (isAuthStatus || (typeof SE.shouldSilence === 'function' && SE.shouldSilence(msg)))) {
                return msg;
            }
            console.error(err);
            window.dispatchEvent(new CustomEvent('api-error', { detail: { message: msg, error: err } }));
            return msg;
        },

        // ===== Session 17 (2026-07-27): runtime overrides =====
        // Проверяет, есть ли активный sidecar override для llamaCpp-секции.
        // Используется для badge "Runtime overrides active" в UI.
        // @returns {Promise<{exists: boolean, enabled: boolean, config?: LlamaCppConfig}>}
        async getLlamaCppOverride() {
            const response = await request(`${API_BASE}/api/v1/cluster/llama-cpp/overrides`, {
                method: 'GET',
            });
            return response.json();
        },

        // Сбрасывает override (Reset to bundled defaults). In-memory state
        // восстанавливается к base значениям из config.json — restart не нужен.
        // @returns {Promise<{status: string, existed_before: boolean}>}
        async deleteLlamaCppOverride() {
            const response = await request(`${API_BASE}/api/v1/cluster/llama-cpp/overrides`, {
                method: 'DELETE',
            });
            return response.json();
        },

        // R476 (2026-11-07): диагностика стенда.
        //
        // Один запрос вместо пяти: сводка собирает версии, действующие флаги
        // (set/unset), конфигурацию окна, профили моделей и снимок кластера.
        // Нужна, чтобы оператор мог отдать данные для разбора копированием, а
        // не обходом страниц.
        async diagSummary() {
            return getJson('/api/v1/diag/summary');
        },

        // Скачивание архива диагностики (сводка + логи балансера + архивы
        // воркеров). Через blob, а не window.open: запрос идёт с auth-заголовками
        // (сессия/токен), иначе балансер ответит 401.
        async downloadDiagBundle() {
            const response = await request(`${API_BASE}/api/v1/diag/bundle`, {
                method: 'GET',
                timeoutMs: 180000
            });
            const blob = await response.blob();
            const disposition = response.headers.get('Content-Disposition') || '';
            const match = /filename="([^"]+)"/.exec(disposition);
            const filename = match ? match[1] : 'ollamalegion-diag.zip';
            const url = URL.createObjectURL(blob);
            const a = document.createElement('a');
            a.href = url;
            a.download = filename;
            document.body.appendChild(a);
            a.click();
            a.remove();
            setTimeout(function () { URL.revokeObjectURL(url); }, 10000);
            return { bytes: blob.size, filename: filename };
        },

        // R59.5 (2026-09-03): shared auth header builder. Returns headers
        // suitable for raw `fetch()` calls in modules that don't go through
        // the `request()` helper (autotune_settings.js, gguf-renderer.js
        // backend CRUD, etc.). Includes X-API-Token when WEBUI_CONFIG has
        // one; empty object otherwise (e.g. when token is not yet loaded).
        getAuthHeaders() {
            const headers = { 'Content-Type': 'application/json' };
            // R202 (2026-10-21): браузер работает через сессию (cookie), токен из
            // страницы не нужен. Мутирующие запросы требуют X-CSRF-Token (из /auth/me).
            if (typeof window !== 'undefined' && window.Auth && typeof window.Auth.csrf === 'function') {
                const csrf = window.Auth.csrf();
                if (csrf) { headers['X-CSRF-Token'] = csrf; }
            }
            if (CFG.API_TOKEN) {
                headers['X-API-Token'] = CFG.API_TOKEN; // break-glass
            }
            return headers;
        }
    };
})();

// Session 17 P.9 (2026-07-27): `const Api = ...` был локальной переменной IIFE.
// Другие модули (cppworker-params.js, setup-wizard.js) используют `window.Api.*`,
// но window.Api никогда не присваивался → "Cannot read properties of undefined
// (reading 'list')" в Per-Model Profile UI. Фикс: экспортируем в window.
if (typeof window !== 'undefined') {
    window.Api = Api;
}
