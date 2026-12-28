// measurements-pool.js — R1250: common measurement pool for the WebUI Tests page.
//
// A measurement is a small JS script registered in MEASUREMENTS below. It runs
// in the browser against the same public inference surface as real clients
// (Cline / OpenWebUI), returns a standard result, and the result is posted to
// /api/v1/tests/results so diagnostics include it. Future measurements belong
// in this registry, not as one-off buttons on other pages.
//
// No prompt text is stored by the default runners; responses are summarized by
// markers/status/usage. No arbitrary shell command is accepted from HTTP.

const MeasurementsPool = (function () {
    'use strict';

    var MEASUREMENTS = [
        {
            id: 'rpc_link',
            titleKey: 'tests.pool.rpc.title',
            title: 'RPC-канал',
            descKey: 'tests.pool.rpc.desc',
            desc: 'Замерить канал до узлов раскладки; effective и per-node mbps.',
            scope: 'network',
            needsModel: false,
            run: runRpcLink
        },
        {
            id: 'generation',
            titleKey: 'tests.pool.generation.title',
            title: 'Генерация',
            descKey: 'tests.pool.generation.desc',
            desc: 'Короткий запрос в выбранную модель: prompt/eval tokens, время и t/s.',
            scope: 'model',
            needsModel: true,
            run: runGeneration
        },
        {
            id: 'prefix_state',
            titleKey: 'tests.pool.prefix.title',
            title: 'Prefix-state',
            descKey: 'tests.pool.prefix.desc',
            desc: 'Счётчики сохранения/восстановления prefix-state выбранного воркера.',
            scope: 'worker',
            needsModel: false,
            run: runPrefixState
        },
        {
            id: 'batched_snapshot',
            titleKey: 'tests.pool.batched.title',
            title: 'Batched snapshot',
            descKey: 'tests.pool.batched.desc',
            desc: 'Снимок batched-sessions (фазы/токены/seqId) из кластера.',
            scope: 'worker',
            needsModel: false,
            run: runBatchedSnapshot
        },
        {
            id: 'session_isolation',
            titleKey: 'tests.pool.sessions.title',
            title: '2 Cline 80k + OpenWebUI 12k',
            descKey: 'tests.pool.sessions.desc',
            desc: 'Три одновременных запроса с разными маркерами/заголовками; проверка своих/чужих маркеров, сессий и слотов.',
            scope: 'parallel',
            needsModel: true,
            run: runSessionIsolation
        }
    ];

    var state = {
        mounted: false,
        getContext: null,
        busy: '',
        last: null,
        results: [],
        loading: false
    };

    function t(key, fallback, vars) {
        var text = fallback || key;
        if (typeof window !== 'undefined' && window.I18N && typeof window.I18N.t === 'function') {
            var v = window.I18N.t(key);
            if (v && v !== key) text = v;
        }
        if (vars && typeof vars === 'object') {
            text = String(text).replace(/\{(\w+)\}/g, function (m, name) {
                return vars[name] !== undefined ? String(vars[name]) : m;
            });
        }
        return text;
    }

    function esc(value) {
        if (value === null || value === undefined) return '';
        var s = String(value);
        if (typeof window !== 'undefined' && window.Utils && typeof window.Utils.escapeHtml === 'function') {
            return window.Utils.escapeHtml(s);
        }
        return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    function api() {
        return (typeof window !== 'undefined' && window.Api) || null;
    }

    function makeCheck(name, ok, detail, severity) {
        return { name: name, ok: !!ok, severity: severity || 'error', detail: detail || '' };
    }

    function nowIso() {
        return new Date().toISOString();
    }

    function sleep(ms) {
        return new Promise(function (resolve) { setTimeout(resolve, ms); });
    }

    function contextBackend(ctx) {
        return (ctx && ctx.backend) || null;
    }

    function contextModel(ctx) {
        var b = contextBackend(ctx);
        if (ctx && ctx.modelName) return ctx.modelName;
        if (b && Array.isArray(b.loadedModels) && b.loadedModels.length) return b.loadedModels[0].name || '';
        return '';
    }

    function parseOpenAIResponse(json) {
        json = json || {};
        var ch = (json.choices || [])[0] || {};
        var msg = ch.message || {};
        return {
            content: String(msg.content || ''),
            reasoning: String(msg.reasoning_content || msg.reasoning || ''),
            finish: ch.finish_reason || '',
            promptTokens: Number(json.usage && json.usage.prompt_tokens) || 0,
            completionTokens: Number(json.usage && json.usage.completion_tokens) || 0
        };
    }

    function parseOllamaResponse(json) {
        json = json || {};
        var msg = json.message || {};
        return {
            content: String(msg.content || json.response || ''),
            reasoning: String(msg.thinking || '' ),
            finish: json.done_reason || '',
            promptTokens: Number(json.prompt_eval_count) || 0,
            completionTokens: Number(json.eval_count) || 0
        };
    }

    function responseText(r) {
        return ((r && r.parsed && r.parsed.content) || '') + '\n' +
            ((r && r.parsed && r.parsed.reasoning) || '');
    }

    function summarizeChecks(checks) {
        var hasError = false, hasWarn = false;
        (checks || []).forEach(function (c) {
            if (c.ok) return;
            if (String(c.severity || 'error') === 'warn') hasWarn = true;
            else hasError = true;
        });
        return {
            status: hasError ? 'error' : (hasWarn ? 'warn' : 'ok'),
            pass: !hasError
        };
    }

    function authHeaders(extra) {
        var h = { 'Content-Type': 'application/json' };
        if (api() && typeof api().getAuthHeaders === 'function') {
            try {
                var base = api().getAuthHeaders();
                Object.keys(base || {}).forEach(function (k) { h[k] = base[k]; });
            } catch (e) { /* keep minimal headers */ }
        }
        Object.keys(extra || {}).forEach(function (k) { h[k] = extra[k]; });
        return h;
    }

    function sameOriginBase() {
        try {
            if (typeof window !== 'undefined' && window.location && window.location.origin) {
                return window.location.origin;
            }
        } catch (e) { /* ignore */ }
        return '';
    }

    async function directFetch(path, body, headers) {
        if (typeof fetch !== 'function') throw new Error('fetch unavailable');
        var ctrl = (typeof AbortController !== 'undefined') ? new AbortController() : null;
        var timer = ctrl ? setTimeout(function () { ctrl.abort(); }, 180000) : null;
        try {
            var res = await fetch(sameOriginBase() + path, {
                method: 'POST',
                headers: authHeaders(headers),
                body: JSON.stringify(body),
                signal: ctrl ? ctrl.signal : undefined
            });
            var text = await res.text();
            return {
                status: res.status,
                headers: {
                    sessionId: res.headers.get('x-session-id') || '',
                    requestId: res.headers.get('x-request-id') || '',
                    backendId: res.headers.get('x-backend-id') || '',
                    contextLength: res.headers.get('x-model-context-length') || ''
                },
                text: text
            };
        } finally {
            if (timer) clearTimeout(timer);
        }
    }

    function parseDirectResponse(kind, raw) {
        if (kind === 'openai') {
            try { return parseOpenAIResponse(JSON.parse(raw)); } catch (e) { /* fall through */ }
        } else {
            try { return parseOllamaResponse(JSON.parse(raw)); } catch (e) { /* fall through */ }
        }
        return { content: '', reasoning: '', finish: '', promptTokens: 0, completionTokens: 0 };
    }

    function collectClusterSnapshot(cluster) {
        var out = { active: [], batched: [] };
        if (!cluster || typeof cluster !== 'object') return out;
        var seen = {};
        (Array.isArray(cluster.activeRequestList) ? cluster.activeRequestList : []).forEach(function (r) {
            if (!r) return;
            var key = r.requestId || [r.sessionId, r.backendId, r.startedAt].join('|');
            if (seen[key]) return;
            seen[key] = true;
            out.active.push({
                requestId: r.requestId || '',
                sessionId: r.sessionId || '',
                clientKey: r.clientKey || r.clientName || '',
                model: r.model || '',
                backendId: r.backendId || '',
                phase: r.phase || '',
                slot: r.slot || null
            });
        });
        (Array.isArray(cluster.backends) ? cluster.backends : []).forEach(function (b) {
            var models = (b && b.llamaCpp && Array.isArray(b.llamaCpp.loadedModels)) ? b.llamaCpp.loadedModels : [];
            models.forEach(function (m) {
                (Array.isArray(m && m.batchedSessions) ? m.batchedSessions : []).forEach(function (s) {
                    if (!s) return;
                    out.batched.push({
                        backendId: b.id || '',
                        model: m.name || '',
                        id: s.id,
                        seqId: s.seqId,
                        phase: s.phase || '',
                        promptTokens: s.promptTokens || 0,
                        generatedTokens: s.generatedTokens || 0,
                        maxTokens: s.maxTokens || 0,
                        prefillDone: !!s.prefillDone,
                        reasoning: !!s.reasoning,
                        mtpReady: !!s.mtpReady
                    });
                });
            });
        });
        return out;
    }

    async function runRpcLink(ctx) {
        var a = api();
        if (!a || typeof a.measureRpcLink !== 'function') throw new Error('Api.measureRpcLink недоступен');
        var resp = await a.measureRpcLink((ctx && ctx.backendId) || '');
        var results = (resp && resp.results) || [];
        var failures = results.filter(function (r) { return r && r.error; });
        var checks = [
            makeCheck('node_measure', results.length > 0 && failures.length === 0,
                'nodes=' + results.length + ', errors=' + failures.length),
            makeCheck('effective', !!(resp && resp.effective && Number(resp.effective.mbps) > 0),
                resp && resp.effective ? ('mbps=' + resp.effective.mbps) : 'no effective')
        ];
        return {
            metrics: {
                effectiveMbps: resp && resp.effective ? resp.effective.mbps : 0,
                nodes: results.length,
                errors: failures.length
            },
            checks: checks,
            details: { effective: resp && resp.effective, nodes: results }
        };
    }

    async function runGeneration(ctx) {
        var a = api();
        if (!a || typeof a.quickGenerationTest !== 'function') throw new Error('Api.quickGenerationTest недоступен');
        var model = contextModel(ctx);
        if (!model) throw new Error(t('tests.pool.no_model', 'Модель не загружена'));
        var r = await a.quickGenerationTest(model, (ctx && ctx.backendId) || '');
        var f = (r && r.final) || {};
        var promptCount = Number(f.prompt_eval_count) || 0;
        var evalCount = Number(f.eval_count) || 0;
        var evalNs = Number(f.eval_duration) || 0;
        var promptNs = Number(f.prompt_eval_duration) || 0;
        var tps = (evalCount > 0 && evalNs > 0) ? (evalCount / (evalNs / 1e9)) : 0;
        var checks = [
            makeCheck('answer', evalCount > 0 || promptCount > 0,
                'prompt=' + promptCount + ', eval=' + evalCount),
            makeCheck('done', !!f.done_reason, 'done=' + (f.done_reason || '') )
        ];
        return {
            metrics: {
                wallMs: r && r.wallMs || 0,
                chunks: r && r.chunks || 0,
                promptTokens: promptCount,
                evalTokens: evalCount,
                promptMs: promptNs > 0 ? Math.round(promptNs / 1e6) : 0,
                evalMs: evalNs > 0 ? Math.round(evalNs / 1e6) : 0,
                tokensPerSec: Math.round(tps * 100) / 100
            },
            checks: checks,
            details: { final: f },
            summary: t('tests.pool.generation.summary', 'eval {eval} токенов, {tps} t/s', {
                eval: evalCount, tps: tps > 0 ? tps.toFixed(2) : '—'
            })
        };
    }

    async function runPrefixState(ctx) {
        var a = api();
        if (!a || typeof a.workerMetrics !== 'function') throw new Error('Api.workerMetrics недоступен');
        if (!ctx || !ctx.backendId) throw new Error(t('tests.pool.no_backend', 'Бэкенд не выбран'));
        var m = await a.workerMetrics(ctx.backendId);
        var ps = (m && m.totals && m.totals.prefix_state) || null;
        if (!ps) throw new Error(t('tests.prefix_missing', 'воркер не отдал prefix_state'));
        return {
            metrics: {
                enabled: !!ps.enabled,
                saves: ps.saves || 0,
                save_skips: ps.save_skips || 0,
                save_errors: ps.save_errors || 0,
                restores: ps.restores || 0,
                restore_hits: ps.restore_hits || 0,
                restore_misses: ps.restore_misses || 0,
                reused_tokens: ps.reused_tokens || 0,
                bytes: ps.bytes || 0,
                save_ms: ps.save_ms || 0,
                restore_ms: ps.restore_ms || 0
            },
            checks: [makeCheck('prefix_state_present', true, 'counters received')],
            details: { prefix_state: ps }
        };
    }

    async function runBatchedSnapshot() {
        var a = api();
        if (!a || typeof a.cluster !== 'function') throw new Error('Api.cluster недоступен');
        var cluster = await a.cluster();
        var snap = collectClusterSnapshot(cluster);
        var phases = { prefill: 0, decode: 0, finished: 0 };
        snap.batched.forEach(function (s) {
            if (phases[s.phase] !== undefined) phases[s.phase]++;
        });
        return {
            metrics: {
                activeRequests: snap.active.length,
                batchedSessions: snap.batched.length,
                prefill: phases.prefill,
                decode: phases.decode,
                finished: phases.finished
            },
            checks: [makeCheck('snapshot', true, 'sessions=' + snap.batched.length)],
            details: { active: snap.active, batched: snap.batched }
        };
    }

    async function runSessionIsolation(ctx) {
        var model = contextModel(ctx);
        if (!model) throw new Error(t('tests.pool.no_model', 'Модель не загружена'));
        var token = String(Date.now()) + '-' + Math.floor(Math.random() * 100000);
        var markers = {
            clineA: 'MEASURE-A-' + token,
            clineB: 'MEASURE-B-' + token,
            webui: 'MEASURE-C-' + token
        };
        var jobs = [
            {
                id: 'cline-a', kind: 'openai', marker: markers.clineA,
                path: '/v1/chat/completions',
                headers: { 'X-Client-ID': 'measure-cline-a', 'X-Tab-ID': 'measure-tab-a-' + token },
                body: {
                    model: model, stream: false, max_tokens: 96, num_ctx: 80000,
                    messages: [{ role: 'user', content: 'Reply with exactly this code and nothing else: ' + markers.clineA }]
                }
            },
            {
                id: 'cline-b', kind: 'openai', marker: markers.clineB,
                path: '/v1/chat/completions',
                headers: { 'X-Client-ID': 'measure-cline-b', 'X-Tab-ID': 'measure-tab-b-' + token },
                body: {
                    model: model, stream: false, max_tokens: 96, num_ctx: 80000,
                    messages: [{ role: 'user', content: 'Reply with exactly this code and nothing else: ' + markers.clineB }]
                }
            },
            {
                id: 'openwebui', kind: 'ollama', marker: markers.webui,
                path: '/api/chat', headers: {},
                body: {
                    model: model, stream: false, options: { num_ctx: 12288, num_predict: 96, temperature: 0 },
                    messages: [{ role: 'user', content: 'Reply with exactly this code and nothing else: ' + markers.webui }]
                }
            }
        ];

        var snapshots = { active: [], batched: [], polls: 0 };
        var polling = true;
        var seenActive = {};
        var seenBatched = {};
        var pollPromise = (async function () {
            var a = api();
            while (polling) {
                try {
                    if (a && typeof a.cluster === 'function') {
                        var c = await a.cluster();
                        var snap = collectClusterSnapshot(c);
                        snapshots.polls++;
                        snap.active.forEach(function (x) {
                            var key = (x.requestId || '') + '|' + (x.sessionId || '') + '|' + (x.backendId || '') + '|' + JSON.stringify(x.slot || null);
                            if (!seenActive[key]) { seenActive[key] = true; snapshots.active.push(x); }
                        });
                        snap.batched.forEach(function (x) {
                            var key = [x.backendId, x.model, x.id, x.seqId, x.phase].join('|');
                            if (!seenBatched[key]) { seenBatched[key] = true; snapshots.batched.push(x); }
                        });
                    }
                } catch (e) { /* polling is observational */ }
                await sleep(250);
            }
        })();

        var responses;
        try {
            responses = await Promise.all(jobs.map(async function (job) {
                var started = Date.now();
                var raw;
                try {
                    raw = await directFetch(job.path, job.body, job.headers);
                } catch (e) {
                    return {
                        id: job.id, marker: job.marker, kind: job.kind,
                        status: 0, latencyMs: Date.now() - started,
                        text: '', parsed: { content: '', reasoning: '', finish: '', promptTokens: 0, completionTokens: 0 },
                        headers: {}, error: (e && e.message) || String(e)
                    };
                }
                var parsed = parseDirectResponse(job.kind, raw.text);
                return {
                    id: job.id, marker: job.marker, kind: job.kind,
                    status: raw.status, latencyMs: Date.now() - started,
                    text: raw.text, parsed: parsed, headers: raw.headers || {}, error: ''
                };
            }));
        } finally {
            polling = false;
            await pollPromise;
        }

        var checks = [];
        checks.push(makeCheck('http_ok', responses.every(function (r) { return r.status === 200; }),
            responses.map(function (r) { return r.id + '=' + r.status; }).join(', ')));
        var ownFailures = [], crossFailures = [], sessions = [], requestIds = [];
        responses.forEach(function (r) {
            var bodyText = responseText(r);
            if (bodyText.indexOf(r.marker) === -1) ownFailures.push(r.id);
            jobs.forEach(function (job) {
                if (job.id !== r.id && bodyText.indexOf(job.marker) !== -1) crossFailures.push(r.id + '→' + job.id);
            });
            if (r.headers && r.headers.sessionId) sessions.push(r.headers.sessionId);
            if (r.headers && r.headers.requestId) requestIds.push(r.headers.requestId);
        });
        checks.push(makeCheck('own_marker', ownFailures.length === 0, 'missing=' + ownFailures.join(',') ));
        checks.push(makeCheck('no_cross_marker', crossFailures.length === 0, 'cross=' + crossFailures.join(',') ));
        var distinctSessions = sessions.length === responses.length &&
            sessions.every(function (id, i) { return sessions.indexOf(id) === i; });
        checks.push(makeCheck('distinct_sessions', distinctSessions,
            'sessions=' + sessions.join(',') +
            (sessions.length === responses.length ? '' : '; missing headers')));
        var distinctRequests = requestIds.length === responses.length &&
            requestIds.every(function (id, i) { return requestIds.indexOf(id) === i; });
        checks.push(makeCheck('distinct_requests', distinctRequests, 'requests=' + requestIds.join(','), 'warn'));
        var activeWithSlots = snapshots.active.filter(function (x) { return !!x.slot; });
        checks.push(makeCheck('parallel_observed', snapshots.active.length >= 2,
            'active snapshots=' + snapshots.active.length + ', polls=' + snapshots.polls, 'warn'));
        checks.push(makeCheck('slots_observed', activeWithSlots.length >= 2,
            'slots=' + activeWithSlots.length + ', polls=' + snapshots.polls, 'warn'));
        checks.push(makeCheck('batched_observed', snapshots.batched.length > 0,
            'batched=' + snapshots.batched.length, 'warn'));

        var settled = summarizeChecks(checks);
        return {
            status: settled.status,
            pass: settled.pass,
            metrics: {
                responses: responses.length,
                wallMs: Math.max.apply(null, responses.map(function (r) { return r.latencyMs; }).concat([0])),
                sessions: sessions.length,
                distinctSessions: sessions.filter(function (id, i) { return sessions.indexOf(id) === i; }).length,
                activeObserved: snapshots.active.length,
                slotsObserved: activeWithSlots.length,
                batchedObserved: snapshots.batched.length,
                polls: snapshots.polls
            },
            checks: checks,
            details: {
                parameters: {
                    model: model,
                    clineContext: 80000,
                    openwebuiContext: 12288,
                    maxTokens: 96
                },
                responses: responses.map(function (r) {
                    return {
                        id: r.id, kind: r.kind, status: r.status, latencyMs: r.latencyMs,
                        content: (r.parsed && r.parsed.content || '').slice(0, 300),
                        reasoning: (r.parsed && r.parsed.reasoning || '').slice(0, 300),
                        finish: r.parsed && r.parsed.finish || '',
                        promptTokens: r.parsed && r.parsed.promptTokens || 0,
                        completionTokens: r.parsed && r.parsed.completionTokens || 0,
                        headers: r.headers || {}, error: r.error || ''
                    };
                }),
                active: snapshots.active.slice(0, 40),
                batched: snapshots.batched.slice(0, 80)
            },
            summary: t('tests.pool.sessions.summary', 'own={own}, cross={cross}, sessions={sessions}', {
                own: ownFailures.length, cross: crossFailures.length, sessions: sessions.length
            })
        };
    }

    function resultFor(def, base, extra) {
        var r = extra || {};
        var checks = r.checks || [];
        var settled = summarizeChecks(checks);
        return {
            kind: def.id,
            title: t(def.titleKey, def.title),
            status: r.status || settled.status,
            pass: r.pass !== undefined ? !!r.pass : settled.pass,
            startedAt: base.startedAt,
            finishedAt: base.finishedAt,
            durationMs: base.durationMs,
            summary: r.summary || '',
            parameters: Object.assign({}, base.parameters || {}, r.parameters || {}),
            metrics: r.metrics || {},
            checks: checks,
            details: r.details || {}
        };
    }

    async function execute(def) {
        var ctx = {};
        if (typeof state.getContext === 'function') {
            try { ctx = state.getContext() || {}; } catch (e) { ctx = {}; }
        }
        if (def.needsModel && !contextModel(ctx)) {
            throw new Error(t('tests.pool.no_model', 'Модель не загружена'));
        }
        var startedAt = nowIso();
        var t0 = Date.now();
        var extra;
        try {
            extra = await def.run(ctx);
        } catch (e) {
            return resultFor(def, {
                startedAt: startedAt, finishedAt: nowIso(), durationMs: Date.now() - t0,
                parameters: { backendId: ctx.backendId || '', model: contextModel(ctx) || '' }
            }, {
                status: 'error', pass: false, summary: (e && e.message) ? e.message : String(e),
                checks: [makeCheck('run', false, (e && e.message) ? e.message : String(e))]
            });
        }
        var res = resultFor(def, {
            startedAt: startedAt, finishedAt: nowIso(), durationMs: Date.now() - t0,
            parameters: { backendId: ctx.backendId || '', model: contextModel(ctx) || '' }
        }, extra);
        var a = api();
        if (a && typeof a.saveMeasurement === 'function') {
            try {
                var saved = await a.saveMeasurement(res);
                if (saved && saved.result) {
                    res = saved.result;
                }
            } catch (e) {
                res.details = Object.assign({}, res.details || {}, { saved: false, saveError: (e && e.message) || String(e) });
            }
        }
        return res;
    }

    function testResult(kind) {
        var list = state.results || [];
        for (var i = 0; i < list.length; i++) {
            if (list[i] && list[i].kind === kind) return list[i];
        }
        if (state.last && state.last.kind === kind) return state.last;
        return null;
    }

    function scopeText(def) {
        return t('tests.pool.scope.' + def.scope, def.scope);
    }

    function renderTable() {
        var tbody = document.querySelector('#testsPoolTable tbody');
        if (!tbody) return;
        tbody.innerHTML = MEASUREMENTS.map(function (def) {
            var last = testResult(def.id);
            var result = last
                ? ('<span class="tests-badge tests-badge-' + esc(last.status || 'warn') + '">' +
                    esc(t('tests.pool.status.' + last.status, last.status)) + '</span>' +
                    (last.summary ? ' <small>' + esc(last.summary) + '</small>' : ''))
                : '—';
            var running = state.busy === def.id;
            return '<tr data-pool-kind="' + esc(def.id) + '">' +
                '<td><strong>' + esc(t(def.titleKey, def.title)) + '</strong></td>' +
                '<td>' + esc(scopeText(def)) + '</td>' +
                '<td><small>' + esc(t(def.descKey, def.desc)) + '</small></td>' +
                '<td>' + result + '</td>' +
                '<td><button class="btn btn-secondary tests-pool-run" data-admin-only data-pool-run="' + esc(def.id) + '"' +
                    (state.busy ? ' disabled' : '') + '>' +
                    esc(running ? t('tests.pool.running', 'Выполняется…') : t('tests.pool.run', 'Запустить')) +
                    '</button></td></tr>';
        }).join('');
    }

    function renderResult() {
        var el = document.getElementById('testsPoolResults');
        if (!el) return;
        var r = state.last || (state.results && state.results[0]);
        if (!r) {
            el.innerHTML = '<span class="tests-muted">' + esc(t('tests.pool.no_results', 'Замеров ещё нет.')) + '</span>';
            return;
        }
        var checks = Array.isArray(r.checks) ? r.checks : [];
        var checkHtml = checks.length ? checks.map(function (c) {
            return '<div class="tests-pool-check ' + (c.ok ? 'is-ok' : 'is-fail') + '">' +
                (c.ok ? '✓' : '✗') + ' <strong>' + esc(c.name) + '</strong>' +
                (c.severity === 'warn' ? ' <small>(warn)</small>' : '') +
                (c.detail ? ' — ' + esc(c.detail) : '') + '</div>';
        }).join('') : '<span class="tests-muted">—</span>';
        var metrics = (r.metrics && Object.keys(r.metrics).length)
            ? JSON.stringify(r.metrics, null, 2) : '—';
        el.innerHTML =
            '<div class="tests-pool-result-head"><strong>' + esc(r.title || r.kind || 'measurement') + '</strong>' +
            ' <span class="tests-badge tests-badge-' + esc(r.status || 'warn') + '">' +
            esc(t('tests.pool.status.' + (r.status || 'warn'), r.status || 'warn')) + '</span>' +
            (r.summary ? ' — ' + esc(r.summary) : '') +
            (r.id ? ' <small>id=' + esc(r.id) + '</small>' : '') + '</div>' +
            '<div class="tests-pool-checks">' + checkHtml + '</div>' +
            '<details class="tests-pool-details"><summary>' +
            esc(t('tests.pool.metrics', 'Метрики и детали')) + '</summary>' +
            '<pre>' + esc(metrics) + '</pre>' +
            (r.details ? '<pre>' + esc(JSON.stringify(r.details, null, 2)) + '</pre>' : '') +
            '</details>';
    }

    function setStatus(text, kind) {
        var el = document.getElementById('testsPoolStatus');
        if (!el) return;
        el.textContent = text || '';
        el.className = 'diag-status' + (kind ? ' diag-status-' + kind : '');
    }

    async function load() {
        if (state.loading) return;
        var a = api();
        if (!a || typeof a.measurementResults !== 'function') return;
        state.loading = true;
        try {
            var resp = await a.measurementResults(false);
            state.results = (resp && resp.results) || [];
            if (!state.last && state.results.length) state.last = state.results[0];
            renderTable();
            renderResult();
        } catch (e) {
            setStatus(t('tests.pool.load_error', 'Не удалось получить историю замеров') + ': ' + ((e && e.message) || e), 'error');
        } finally {
            state.loading = false;
        }
    }

    async function run(kind) {
        if (state.busy) return;
        var def = MEASUREMENTS.filter(function (x) { return x.id === kind; })[0];
        if (!def) {
            setStatus(t('tests.pool.unknown', 'Неизвестный замер') + ': ' + kind, 'error');
            return;
        }
        state.busy = kind;
        renderTable();
        setStatus(t('tests.pool.running', 'Выполняется…') + ' ' + t(def.titleKey, def.title), '');
        try {
            var res = await execute(def);
            state.last = res;
            state.results = [res].concat((state.results || []).filter(function (x) { return x.id !== res.id; }));
            renderResult();
            setStatus(t('tests.pool.done', 'Замер завершён') + ': ' + (res.summary || res.status),
                res.status === 'ok' ? 'ok' : (res.status === 'error' ? 'error' : 'warn'));
        } catch (e) {
            setStatus(t('tests.pool.error', 'Замер не удался') + ': ' + ((e && e.message) || e), 'error');
        } finally {
            state.busy = '';
            renderTable();
        }
    }

    async function downloadDiag(btn) {
        var a = api();
        if (!a || typeof a.downloadDiagBundle !== 'function') {
            setStatus('Api.downloadDiagBundle недоступен', 'error');
            return;
        }
        if (btn) btn.disabled = true;
        setStatus(t('tests.pool.diag_building', 'Собираю архив диагностики…'), '');
        try {
            var res = await a.downloadDiagBundle();
            setStatus(t('tests.pool.diag_done', 'Архив скачан') + ': ' +
                (res && res.filename || '') + ' (' + (res && res.bytes || 0) + ' B)', 'ok');
        } catch (e) {
            setStatus(t('tests.pool.diag_error', 'Не удалось скачать архив') + ': ' + ((e && e.message) || e), 'error');
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    function mount(opts) {
        opts = opts || {};
        state.getContext = typeof opts.getContext === 'function' ? opts.getContext : null;
        if (state.mounted) return;
        state.mounted = true;
        var tbody = document.querySelector('#testsPoolTable tbody');
        if (tbody) {
            tbody.addEventListener('click', function (ev) {
                var btn = ev.target && ev.target.closest ? ev.target.closest('[data-pool-run]') : null;
                if (btn) run(btn.getAttribute('data-pool-run'));
            });
        }
        var dl = document.getElementById('testsPoolDownloadDiag');
        if (dl) dl.addEventListener('click', function () { downloadDiag(dl); });
        var reload = document.getElementById('testsPoolReload');
        if (reload) reload.addEventListener('click', function () { load(); });
        renderTable();
        load();
    }

    function unmount() {
        state.mounted = false;
    }

    return {
        registry: MEASUREMENTS,
        mount: mount,
        unmount: unmount,
        load: load,
        run: run,
        renderTable: renderTable,
        renderResult: renderResult,
        state: state,
        // pure helpers for node tests
        parseOpenAIResponse: parseOpenAIResponse,
        parseOllamaResponse: parseOllamaResponse,
        summarizeChecks: summarizeChecks,
        collectClusterSnapshot: collectClusterSnapshot
    };
})();

try { window.MeasurementsPool = MeasurementsPool; } catch (e) { /* no window (tests) */ }
if (typeof module !== 'undefined' && module.exports) module.exports = MeasurementsPool;
