// tests-page.js — R898 (2026-12-13): вкладка «Тесты» WebUI.
//
// ЗАЧЕМ. Оператору нужен один экран, где видно, что стенд реально работает:
// версии master/donor, RPC-протокол, свежий замер канала (балансер → узел) и
// загруженная модель. Раньше для этого запускали scripts/perf_rpc_link_r892.ps1
// и сверяли JSON руками.
//
// ГРАНИЦЫ. Страница только читает /api/v1/backends и по кнопке вызывает
// существующий POST /api/v1/rpc/link/measure. Она НЕ меняет раскладку, не
// перезагружает модель и не выдумывает prefill/generation: эти проверки будут
// отдельными действиями с подтверждением.
//
// Экспортируется как window.TestsPage (см. scripts/check_iife_exports.py).
const TestsPage = (function () {
    'use strict';

    // R909 follow-up: выбранный бэкенд и фильтры истории «Тестов» — UI-состояние.
    function testsUIState() {
        return (typeof window !== 'undefined' && window.UIState) || null;
    }

    function readTestsString(key, fallback) {
        var ui = testsUIState();
        if (!ui || typeof ui.getString !== 'function') return fallback;
        try { return String(ui.getString(key, fallback) || ''); } catch (e) { return fallback; }
    }

    function writeTestsString(key, value) {
        var ui = testsUIState();
        if (!ui || typeof ui.setString !== 'function') return;
        try { ui.setString(key, String(value === undefined || value === null ? '' : value)); } catch (e) { /* ignore */ }
    }

    function readTestsBool(key) {
        var ui = testsUIState();
        if (!ui || typeof ui.getString !== 'function') return null;
        try {
            var v = String(ui.getString(key, '') || '');
            if (v === '1') return true;
            if (v === '0') return false;
        } catch (e) { /* ignore */ }
        return null;
    }

    function writeTestsBool(key, on) {
        writeTestsString(key, on ? '1' : '0');
    }

    function readTestsSelectedBackend() {
        return readTestsString('tests.selectedBackend', '');
    }

    function saveTestsSelectedBackend() {
        writeTestsString('tests.selectedBackend', state.selectedBackendId || '');
    }

    var state = {
        mounted: false,
        loading: false,
        measuring: false,
        backends: [],
        effective: null,
        lastError: '',
        selectedBackendId: readTestsSelectedBackend(),
        history: [],
        historyWanted: false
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

    function setStatus(text, kind) {
        var el = document.getElementById('testsPageStatus');
        if (!el) return;
        el.textContent = text || '';
        el.className = 'diag-status' + (kind ? ' diag-status-' + kind : '');
    }

    function setUpdated() {
        var el = document.getElementById('testsPageUpdated');
        if (el) el.textContent = t('tests.updated', 'Обновлено') + ': ' + new Date().toLocaleTimeString();
    }

    function mbpsText(v) {
        if (v === null || v === undefined || !isFinite(Number(v)) || Number(v) <= 0) return '—';
        return String(Math.round(Number(v))) + ' ' + t('tests.mbps', 'Мбит/с');
    }

    function backendRole(b) {
        var role = String((b && b.role) || '').toLowerCase();
        if (role === 'main') return t('tests.role_main', 'master');
        if (role === 'donor') return t('tests.role_donor', 'donor');
        return role || '—';
    }

    // R898: «Тесты» должны показывать не только main/donor, но и
    // самодостаточные llama.cpp-узлы (standalone/без роли). RPC-замер имеет
    // смысл для любого воркера, у которого открыт /api/rpc-link-probe.
    function isLlamaBackend(b) {
        if (!b) return false;
        var typ = String(b.type || '').toLowerCase();
        var role = String(b.role || '').toLowerCase();
        if (typ === 'llama_cpp' || typ === 'llamacpp') return true;
        return role === 'main' || role === 'donor' || role === 'standalone';
    }

    function llamaBackends() {
        return (state.backends || []).filter(isLlamaBackend);
    }

    function selectedBackend() {
        var list = llamaBackends();
        var id = state.selectedBackendId;
        for (var i = 0; i < list.length; i++) {
            if (list[i].id === id) return list[i];
        }
        var main = list.filter(function (b) { return String(b.role || '').toLowerCase() === 'main'; })[0];
        return main || list[0] || null;
    }

    function linkOf(b) {
        var auto = (b && b.rpcLinkAuto) || null;
        var n = auto ? Number(auto.mbps) : 0;
        return n > 0 ? n : 0;
    }

    function effectiveFromBackends(list) {
        var best = 0;
        var who = '';
        (list || []).forEach(function (b) {
            var role = String((b && b.role) || '').toLowerCase();
            if (role !== 'main' && role !== 'donor') return;
            var n = linkOf(b);
            if (n > 0 && (best === 0 || n < best)) {
                best = n;
                who = b.id || '';
            }
        });
        return best > 0 ? { mbps: best, backendId: who, source: 'auto' } : null;
    }

    function renderSummary() {
        var el = document.getElementById('testsSummary');
        if (!el) return;
        var list = state.backends || [];
        var main = list.filter(function (b) { return String(b.role || '').toLowerCase() === 'main'; })[0] || null;
        var donor = list.filter(function (b) { return String(b.role || '').toLowerCase() === 'donor'; })[0] || null;
        var eff = state.effective || effectiveFromBackends(list);
        var model = main && main.loadedModels && main.loadedModels[0] ? main.loadedModels[0] : null;
        var cards = [
            {
                label: t('tests.card_master', 'Мастер'),
                value: main ? (main.workerVersion || '—') : '—',
                sub: main ? ((main.llamaBuild && main.llamaBuild.current) || 'llama: —') : t('tests.not_found', 'не найден')
            },
            {
                label: t('tests.card_donor', 'Донор'),
                value: donor ? (donor.workerVersion || '—') : '—',
                sub: donor ? ((donor.llamaBuild && donor.llamaBuild.current) || 'llama: —') : t('tests.not_found', 'не найден')
            },
            {
                label: t('tests.card_rpc', 'RPC-канал (минимум)'),
                value: eff ? mbpsText(eff.mbps) : '—',
                sub: eff && eff.backendId ? esc(eff.backendId) : t('tests.no_measure', 'замера нет')
            },
            {
                label: t('tests.card_model', 'Модель'),
                value: model ? (model.name || '—') : '—',
                sub: model
                    ? t('tests.card_model_meta',
                        (model.numGpuLayers || 0) + '/' + (model.nLayers || 0) + ' слоёв, ctx ' + (model.contextLength || 0),
                        { layers: model.numGpuLayers || 0, total: model.nLayers || 0, ctx: model.contextLength || 0 })
                    : t('tests.no_model', 'не загружена')
            }
        ];
        el.innerHTML = cards.map(function (c) {
            return '<div class="tests-card">' +
                '<div class="tests-card-label">' + esc(c.label) + '</div>' +
                '<div class="tests-card-value">' + esc(c.value) + '</div>' +
                '<div class="tests-card-sub">' + esc(c.sub) + '</div>' +
                '</div>';
        }).join('');
    }

    function renderTable() {
        var tbody = document.querySelector('#testsBackendsTable tbody');
        if (!tbody) return;
        var list = llamaBackends();
        if (!list.length) {
            tbody.innerHTML = '<tr><td colspan="8" class="tests-empty">' +
                esc(t('tests.nodes_empty', 'Нет llama.cpp-бэкендов')) + '</td></tr>';
            return;
        }
        tbody.innerHTML = list.map(function (b) {
            var auto = b.rpcLinkAuto || null;
            var node = (b.rpcNode && b.rpcNode.running) ? t('tests.rpc_running', 'работает') : t('tests.rpc_off', 'не поднят');
            var mismatch = b.workerReleaseMismatch ? ' <span class="tests-badge tests-badge-warn">release mismatch</span>' : '';
            var sel = (selectedBackend() && selectedBackend().id === b.id) ? ' class="tests-row-selected"' : '';
            return '<tr data-test-backend="' + esc(b.id) + '"' + sel + '>' +
                '<td><strong>' + esc(b.id) + '</strong>' + mismatch + '<br><small>' + esc(b.host || '') + '</small></td>' +
                '<td>' + esc(backendRole(b)) + '</td>' +
                '<td>' + esc(b.status || '—') + '</td>' +
                '<td>' + esc(b.workerVersion || '—') + '</td>' +
                '<td>' + esc((b.llamaBuild && b.llamaBuild.current) || '—') + '</td>' +
                '<td>' + esc(b.workerRpcProto || '—') + '</td>' +
                '<td>' + esc(node) + '<br><small>' + esc(auto ? (auto.measured_at || '') : '') + '</small></td>' +
                '<td>' + esc(auto ? mbpsText(auto.mbps) : '—') +
                    ' <button class="btn btn-secondary tests-row-measure" data-test-measure="' + esc(b.id) + '">' +
                    esc(t('tests.measure_node', 'Замерить')) + '</button>' +
                    ' <button class="btn btn-secondary tests-row-measure" data-test-prefix="' + esc(b.id) + '">' +
                    'prefix</button></td>' +
                '</tr>';
        }).join('');
        Array.prototype.forEach.call(tbody.querySelectorAll('[data-test-measure]'), function (btn) {
            btn.addEventListener('click', function () {
                measure(btn.getAttribute('data-test-measure'));
            });
        });
        Array.prototype.forEach.call(tbody.querySelectorAll('[data-test-prefix]'), function (btn) {
            btn.addEventListener('click', function () {
                loadPrefix(btn.getAttribute('data-test-prefix'));
            });
        });
        renderBackendSelect();
    }

    function renderBackendSelect() {
        var sel = document.getElementById('testsBackendSelect');
        if (!sel) return;
        var list = llamaBackends();
        var current = selectedBackend();
        sel.innerHTML = list.map(function (b) {
            return '<option value="' + esc(b.id) + '"' +
                (current && current.id === b.id ? ' selected' : '') + '>' +
                esc(b.id + ' · ' + backendRole(b) + ' · ' + (b.status || '—')) + '</option>';
        }).join('');
    }

    function renderRun(html) {
        var el = document.getElementById('testsRunResult');
        if (el) el.innerHTML = html;
    }

    function ms(v) {
        var n = Number(v);
        if (!isFinite(n) || n <= 0) return '—';
        return t('tests.ms_value', (n / 1e6).toFixed(1) + ' мс', { value: (n / 1e6).toFixed(1) });
    }

    async function runGeneration() {
        var b = selectedBackend();
        var model = b && b.loadedModels && b.loadedModels[0];
        if (!b || !model) {
            setStatus(t('tests.no_model', 'Модель не загружена'), 'warn');
            return;
        }
        var active = Number(model.activeQueries || 0);
        if (active > 0) {
            setStatus(t('tests.model_busy', 'Модель занята запросом; тест не запускаю'), 'warn');
            return;
        }
        if (typeof window.confirm === 'function' &&
            !window.confirm(t('tests.confirm_generation',
                'Отправить короткий тестовый запрос в модель? Он займёт GPU на несколько секунд.'))) {
            return;
        }
        var btn = document.getElementById('testsGeneration');
        if (btn) btn.disabled = true;
        setStatus(t('tests.generation_running', 'Тестовый запрос выполняется…'), '');
        try {
            var r = await window.Api.quickGenerationTest(model.name, b.id);
            var f = r.final || {};
            var tps = (f.eval_count && f.eval_duration)
                ? (f.eval_count / (f.eval_duration / 1e9)) : 0;
            renderRun(
                '<strong>' + esc(t('tests.generation_done', 'Генерация')) + '</strong>: ' +
                esc(t('tests.generation_stats', r.wallMs + ' мс wall, ' + r.chunks + ' чанков',
                    { wallMs: r.wallMs, chunks: r.chunks })) +
                '<br>prompt: ' + esc(t('tests.tokens_ms',
                    (f.prompt_eval_count || 0) + ' токенов, ' + ms(f.prompt_eval_duration),
                    { count: f.prompt_eval_count || 0, duration: ms(f.prompt_eval_duration) })) +
                '<br>eval: ' + esc(t('tests.tokens_ms',
                    (f.eval_count || 0) + ' токенов, ' + ms(f.eval_duration),
                    { count: f.eval_count || 0, duration: ms(f.eval_duration) })) +
                '<br>t/s: ' + esc(tps > 0 ? tps.toFixed(2) : '—') +
                '<br>done: ' + esc(f.done_reason || '—')
            );
            setStatus(t('tests.generation_ok', 'Тест генерации завершён'), 'ok');
        } catch (e) {
            setStatus(t('tests.generation_error', 'Тест генерации не удался') + ': ' + ((e && e.message) || e), 'error');
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    async function loadPrefix(backendId) {
        var b = backendId ? llamaBackends().filter(function (x) { return x.id === backendId; })[0] : selectedBackend();
        if (!b) {
            setStatus(t('tests.not_found', 'Бэкенд не найден'), 'warn');
            return;
        }
        var btn = document.getElementById('testsPrefixState');
        if (btn) btn.disabled = true;
        setStatus(t('tests.prefix_loading', 'Читаю prefix-state воркера…'), '');
        try {
            var m = await window.Api.workerMetrics(b.id);
            var ps = (m && m.totals && m.totals.prefix_state) || null;
            if (!ps) throw new Error(t('tests.prefix_missing', 'воркер не отдал prefix_state'));
            renderRun(
                '<strong>prefix-state</strong>: ' +
                esc(ps.enabled ? t('tests.enabled', 'включён') : t('tests.disabled', 'выключен')) +
                '<br>saves: ' + esc(ps.saves) + ', skips: ' + esc(ps.save_skips) +
                ', errors: ' + esc(ps.save_errors) +
                '<br>restores: ' + esc(ps.restores) + ', hits: ' + esc(ps.restore_hits) +
                ', misses: ' + esc(ps.restore_misses) +
                '<br>reused tokens: ' + esc(ps.reused_tokens) +
                ', bytes: ' + esc(ps.bytes) +
                '<br>save: ' + esc(ms(ps.save_ms)) + ', restore: ' + esc(ms(ps.restore_ms))
            );
            setStatus(t('tests.prefix_ok', 'prefix-state прочитан'), 'ok');
        } catch (e) {
            setStatus(t('tests.prefix_error', 'Не удалось прочитать prefix-state') + ': ' + ((e && e.message) || e), 'error');
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    function traceStage(trace, name) {
        var stages = (trace && trace.stages) || [];
        for (var i = stages.length - 1; i >= 0; i--) {
            if (stages[i] && stages[i].stage === name) return stages[i];
        }
        return null;
    }

    function traceField(stage, key, fallback) {
        if (!stage || !stage.fields || stage.fields[key] === undefined ||
            stage.fields[key] === null || stage.fields[key] === '') return fallback;
        return stage.fields[key];
    }

    function renderTrace(trace) {
        var el = document.getElementById('testsTrace');
        if (!el) return;
        if (!trace || !trace.request_id) {
            el.innerHTML = '<span class="tests-muted">' + esc(t('tests.trace_empty', 'Ходов ещё нет.')) + '</span>';
            return;
        }
        var pol = traceStage(trace, 'turn_policy');
        var guard = traceStage(trace, 'loop_guard');
        var reset = traceStage(trace, 'turn_reset');
        var resp = traceStage(trace, 'response');
        var req = traceStage(trace, 'request');
        var rows = [
            [t('tests.trace_request', 'Запрос'), (trace.request_id || '') + ' · ' + (trace.outcome || '') +
                ' · msgs=' + traceField(req, 'messages', '—')],
            [t('tests.trace_policy', 'turn_policy'), traceField(pol, 'action', '—') +
                ' · reasons=' + traceField(pol, 'reasons', '—') +
                ' · compaction=' + traceField(pol, 'compaction_summary', '—') +
                ' · repeats=' + traceField(pol, 'max_observed_repeat', '—')],
            [t('tests.trace_guard', 'loop_guard'), traceField(guard, 'action', '—') +
                ' · ' + traceField(guard, 'reason', '—') +
                ' · pairs=' + traceField(guard, 'pairs', '—') +
                ' · period=' + traceField(guard, 'period', '—') +
                ' · tools=' + traceField(guard, 'tool_names', '—')],
            [t('tests.trace_reset', 'turn_reset'), traceField(reset, 'action', '—') +
                ' · ' + traceField(reset, 'reason', '—') +
                ' · terminal=' + traceField(reset, 'terminal', '—')],
            [t('tests.trace_response', 'Ответ'), 'done=' + traceField(resp, 'done_reason', '—') +
                ' · tokens=' + traceField(resp, 'generated_tokens', '—') +
                ' · tools=' + traceField(resp, 'tool_names', '—') +
                ' · tps=' + traceField(resp, 'generation_tps', '—')]
        ];
        el.innerHTML = '<table class="diag-table"><tbody>' + rows.map(function (r) {
            return '<tr><th>' + esc(r[0]) + '</th><td>' + esc(r[1]) + '</td></tr>';
        }).join('') + '</tbody></table>';
    }

    async function loadTrace(backendId) {
        var b = backendId ? llamaBackends().filter(function (x) { return x.id === backendId; })[0] : selectedBackend();
        if (!b) {
            renderTrace(null);
            return;
        }
        state.selectedBackendId = b.id;
        saveTestsSelectedBackend();
        try {
            if (!window.Api || typeof window.Api.workerTurnTrace !== 'function') {
                throw new Error(t('tests.api_missing', 'API-обёртка недоступна'));
            }
            var trace = await window.Api.workerTurnTrace(b.id);
            renderTrace(trace);
        } catch (e) {
            var el = document.getElementById('testsTrace');
            if (el) el.innerHTML = '<span class="tests-muted">' +
                esc(t('tests.trace_error', 'Не удалось получить последний ход') + ': ' + ((e && e.message) || e)) +
                '</span>';
        }
    }

    function historyStart(t) {
        var ms = Date.parse(t && t.started_at);
        return isFinite(ms) ? ms : 0;
    }

    function historyEnd(t) {
        var ms = Date.parse(t && t.finished_at);
        return isFinite(ms) ? ms : Date.now();
    }

    function historyClient(t) {
        var req = traceStage(t, 'request');
        var ip = traceField(req, 'client_ip', '');
        var ua = traceField(req, 'client_ua', '');
        if (!ip && !ua) return t && t.task_key ? ('task ' + t.task_key) : '—';
        return (ip || '—') + (ua ? ' · ' + ua : '');
    }

    function historyKey(t) {
        var req = traceStage(t, 'request');
        var ip = traceField(req, 'client_ip', '');
        var ua = traceField(req, 'client_ua', '');
        return (t.model || '') + '|' + ip + '|' + ua;
    }

    function fmtTime(ms) {
        if (!ms) return '—';
        try { return new Date(ms).toLocaleString(); } catch (e) { return '—'; }
    }

    function fmtDuration(ms) {
        if (!isFinite(ms) || ms < 0) return '—';
        var s = Math.round(ms / 1000);
        var h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), r = s % 60;
        if (h > 0) return t('tests.fmt_hours', h + ' ч ' + m + ' мин', { h: h, m: m });
        if (m > 0) return t('tests.fmt_minutes', m + ' мин ' + r + ' с', { m: m, r: r });
        return t('tests.fmt_seconds', r + ' с', { r: r });
    }

    function activeSession(list) {
        var arr = (list || []).slice().sort(function (a, b) {
            return historyStart(a) - historyStart(b);
        });
        if (!arr.length) return null;
        var last = arr[arr.length - 1];
        var key = historyKey(last);
        var start = arr.length - 1;
        for (var i = arr.length - 2; i >= 0; i--) {
            if (historyKey(arr[i]) !== key) break;
            // Разрыв больше 10 минут — это уже другая сессия, даже если клиент тот же.
            var gap = historyStart(arr[i + 1]) - historyEnd(arr[i]);
            if (gap > 10 * 60 * 1000) break;
            start = i;
        }
        var parts = arr.slice(start);
        var since = historyStart(parts[0]);
        var until = last.outcome === 'in_progress' ? Date.now() : historyEnd(last);
        return {
            key: key, traces: parts, start: since, end: until,
            durationMs: Math.max(0, until - since), active: last.outcome === 'in_progress',
            model: last.model || '—', client: historyClient(last)
        };
    }

    function renderHistory() {
        var tbody = document.querySelector('#testsHistoryTable tbody');
        if (!tbody) return;
        var list = (state.history || []).slice();
        var session = activeSession(list);
        var problemsOnly = document.getElementById('testsHistoryProblems');
        var sessionOnly = document.getElementById('testsHistorySession');
        var onlyProblems = !!(problemsOnly && problemsOnly.checked);
        var onlySession = !!(sessionOnly && sessionOnly.checked);
        var sessionSet = {};
        if (session) session.traces.forEach(function (t) { sessionSet[t.request_id] = true; });
        var shown = list.slice().reverse().filter(function (t) {
            if (onlySession && !sessionSet[t.request_id]) return false;
            if (!onlyProblems) return true;
            var guard = traceStage(t, 'loop_guard');
            var reset = traceStage(t, 'turn_reset');
            return traceField(guard, 'action', '') === 'stop' ||
                String(traceField(reset, 'terminal', '')) === 'true';
        });
        var sum = document.getElementById('testsSessionSummary');
        if (sum) {
            sum.innerHTML = session
                ? '<strong>' + esc(session.active ? t('tests.session_active', 'Активная сессия') :
                    t('tests.session_last', 'Последняя сессия')) + '</strong>: ' +
                    esc(session.model) + ' · ' + esc(session.client) +
                    '<br>' + esc(t('tests.session_started', 'Начало')) + ': ' + esc(fmtTime(session.start)) +
                    ' · ' + esc(t('tests.session_duration', 'Длительность')) + ': ' + esc(fmtDuration(session.durationMs)) +
                    ' · ' + esc(t('tests.session_turns', 'Ходов')) + ': ' + esc(session.traces.length)
                : '<span class="tests-muted">' + esc(t('tests.history_empty', 'История ходов пуста.')) + '</span>';
        }
        if (!shown.length) {
            tbody.innerHTML = '<tr><td colspan="9" class="tests-empty">' +
                esc(t('tests.history_empty', 'История ходов пуста.')) + '</td></tr>';
            return;
        }
        tbody.innerHTML = shown.map(function (t) {
            var req = traceStage(t, 'request');
            var pol = traceStage(t, 'turn_policy');
            var guard = traceStage(t, 'loop_guard');
            var reset = traceStage(t, 'turn_reset');
            var guardTxt = traceField(guard, 'action', '—') +
                (traceField(guard, 'reason', '') ? ' / ' + traceField(guard, 'reason', '') : '');
            var resetTxt = traceField(reset, 'action', '—') +
                (traceField(reset, 'terminal', '') === 'true' ? ' / terminal' : '');
            var dur = t.outcome === 'in_progress' ? (Date.now() - historyStart(t)) : (historyEnd(t) - historyStart(t));
            return '<tr' + (sessionSet[t.request_id] ? ' class="tests-row-selected"' : '') + '>' +
                '<td>' + esc(fmtTime(historyStart(t))) + '</td>' +
                '<td>' + esc(fmtDuration(dur)) + '</td>' +
                '<td>' + esc(t.outcome || '—') + '</td>' +
                '<td>' + esc(t.model || '—') + '</td>' +
                '<td>' + esc(historyClient(t)) + '</td>' +
                '<td>' + esc(traceField(req, 'messages', '—')) + '</td>' +
                '<td>' + esc(traceField(pol, 'action', '—')) + '</td>' +
                '<td>' + esc(guardTxt) + '</td>' +
                '<td>' + esc(resetTxt) + '</td>' +
                '</tr>';
        }).join('');
    }

    async function loadHistory(backendId) {
        var b = backendId ? llamaBackends().filter(function (x) { return x.id === backendId; })[0] : selectedBackend();
        if (!b) {
            state.history = [];
            renderHistory();
            return;
        }
        try {
            if (!window.Api || typeof window.Api.workerTurnHistory !== 'function') return;
            var resp = await window.Api.workerTurnHistory(b.id, 32);
            state.history = (resp && resp.traces) || [];
            renderHistory();
        } catch (e) {
            var tbody = document.querySelector('#testsHistoryTable tbody');
            if (tbody) tbody.innerHTML = '<tr><td colspan="9" class="tests-empty">' +
                esc(t('tests.history_error', 'Не удалось получить историю') + ': ' + ((e && e.message) || e)) +
                '</td></tr>';
        }
    }

    function renderEffective() {
        var el = document.getElementById('testsEffective');
        if (!el) return;
        var eff = state.effective || effectiveFromBackends(state.backends);
        if (!eff) {
            el.innerHTML = '<span class="tests-muted">' + esc(t('tests.no_effective', 'Действующая скорость канала: замеров пока нет.')) + '</span>';
            return;
        }
        var src = eff.source || 'auto';
        el.innerHTML = '<strong>' + esc(t('tests.effective', 'В оценку раскладки пойдёт')) + ':</strong> ' +
            esc(mbpsText(eff.mbps)) +
            ' <span class="tests-muted">(' + esc(src) + (eff.backendId ? ', ' + esc(eff.backendId) : '') + ')</span>';
    }

    function render() {
        renderSummary();
        renderTable();
        renderEffective();
        setUpdated();
    }

    async function load() {
        if (state.loading) return;
        state.loading = true;
        setStatus(t('tests.loading', 'Загружаю состояние стенда…'), '');
        try {
            if (!window.Api || typeof window.Api.backends !== 'function') {
                throw new Error(t('tests.api_missing', 'Api.backends недоступен'));
            }
            var resp = await window.Api.backends();
            state.backends = (resp && resp.backends) || [];
            state.lastError = '';
            render();
            setStatus(t('tests.ok', 'Состояние получено'), 'ok');
            loadTrace();
            loadHistory();
            if (window.MeasurementsPool && typeof window.MeasurementsPool.load === 'function') {
                window.MeasurementsPool.load();
            }
        } catch (e) {
            state.lastError = (e && e.message) ? e.message : String(e);
            setStatus(t('tests.error', 'Не удалось получить состояние') + ': ' + state.lastError, 'error');
        } finally {
            state.loading = false;
        }
    }

    async function measure(backendId) {
        if (state.measuring) return;
        state.measuring = true;
        var btn = document.getElementById('testsMeasureRpc');
        if (btn) btn.disabled = true;
        setStatus(t('tests.measuring', 'Замеряю канал… до 60 с на узел'), '');
        try {
            if (!window.Api || typeof window.Api.measureRpcLink !== 'function') {
                throw new Error(t('tests.api_missing', 'Api.measureRpcLink недоступен'));
            }
            var resp = await window.Api.measureRpcLink(backendId || '');
            if (resp && resp.effective) state.effective = resp.effective;
            var failures = (resp && resp.results || []).filter(function (r) { return r && r.error; });
            await load();
            if (failures.length) {
                setStatus(t('tests.measure_partial', 'Замер завершён с ошибками: ') +
                    failures.map(function (r) { return r.backendId + ': ' + r.error; }).join('; '), 'warn');
            } else {
                setStatus(t('tests.measure_ok', 'Замер канала завершён'), 'ok');
            }
        } catch (e) {
            setStatus(t('tests.measure_error', 'Замер канала не удался') + ': ' + ((e && e.message) || e), 'error');
        } finally {
            state.measuring = false;
            if (btn) btn.disabled = false;
        }
    }

    function mount() {
        if (state.mounted) return;
        state.mounted = true;
        var measureAll = document.getElementById('testsMeasureRpc');
        if (measureAll) measureAll.addEventListener('click', function () { measure(''); });
        var gen = document.getElementById('testsGeneration');
        if (gen) gen.addEventListener('click', runGeneration);
        var prefix = document.getElementById('testsPrefixState');
        if (prefix) prefix.addEventListener('click', loadPrefix);
        var traceBtn = document.getElementById('testsLoadTrace');
        if (traceBtn) traceBtn.addEventListener('click', function () { loadTrace(); });
        var sel = document.getElementById('testsBackendSelect');
        if (sel) sel.addEventListener('change', function () {
            state.selectedBackendId = sel.value;
            saveTestsSelectedBackend();
            render();
            loadTrace(sel.value);
            loadHistory(sel.value);
        });
        // R909 follow-up: фильтры истории переживают F5. Значение восстанавливаем
        // до навешивания обработчика, чтобы UI сразу показывал сохранённый выбор.
        [
            { id: 'testsHistoryProblems', key: 'tests.historyProblems' },
            { id: 'testsHistorySession', key: 'tests.historySession' }
        ].forEach(function (f) {
            var cb = document.getElementById(f.id);
            if (!cb) return;
            var saved = readTestsBool(f.key);
            if (saved !== null) cb.checked = saved;
            cb.addEventListener('change', function () {
                writeTestsBool(f.key, !!cb.checked);
                renderHistory();
            });
        });
        // R1250: common measurement pool. TestsPage owns selected backend/model,
        // the pool executes requests and stores results for diagnostics.
        if (window.MeasurementsPool && typeof window.MeasurementsPool.mount === 'function') {
            window.MeasurementsPool.mount({
                getContext: function () {
                    var b = selectedBackend();
                    var m = b && Array.isArray(b.loadedModels) && b.loadedModels.length ? b.loadedModels[0] : null;
                    return {
                        backendId: b ? b.id : '',
                        backend: b,
                        modelName: m ? (m.name || '') : ''
                    };
                }
            });
        }
    }

    function unmount() {
        state.mounted = false;
    }

    return {
        mount: mount,
        unmount: unmount,
        load: load,
        measure: measure,
        runGeneration: runGeneration,
        loadPrefix: loadPrefix,
        loadTrace: loadTrace,
        loadHistory: loadHistory,
        activeSession: activeSession,
        render: render,
        state: state,
        // для node-тестов (без DOM)
        effectiveFromBackends: effectiveFromBackends,
        mbpsText: mbpsText,
        fmtDuration: fmtDuration
    };
})();

try { window.TestsPage = TestsPage; } catch (e) { /* no window (tests) */ }
// R493/R903: у страницы нет своей кнопки «Обновить» - обновление идёт через
// единый реестр DataRefresh (кнопка в шапке). data-refresh.js подключается
// раньше tests-page.js (index.html), поэтому регистрация доступна сразу.
try {
    if (window.DataRefresh && typeof window.DataRefresh.register === 'function') {
        window.DataRefresh.register('tests', function () { return TestsPage.load(); });
    }
} catch (e) { /* no window/DataRefresh (node-тесты) */ }
if (typeof module !== 'undefined' && module.exports) module.exports = TestsPage;
