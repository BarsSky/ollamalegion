#!/usr/bin/env node
/**
 * verify-modern-ui-r909.js — browser smoke for the Preact + Query pages
 * (queue, agents, sessions), keyed models/backends tables and keyed logs island.
 *
 * Starts a tiny static server with mocked queue/admin endpoints, loads
 * /?page=queue, and verifies:
 *   - the legacy shell hands the page over to window.ModernUI;
 *   - query data reaches the Preact page;
 *   - a 5s poll refreshes data while the two row DOM nodes keep their identity;
 *   - the Query-owned agents page refreshes without losing its tbody rows;
 *   - an expired session pauses Query polling (no 401 storm);
 *   - a status WebSocket event invalidates the agents Query immediately;
 *   - the Query-owned sessions page keeps rows, metrics and the active search;
 *   - an expanded backend row and its DOM nodes survive a data update;
 *   - model bulk selection, sort/search and the keyed card DOM node survive a
 *     data update, and selection/sort/search survive an F5;
 *   - an expanded log message and its open fields <details> survive a new log
 *     entry prepended above them.
 *
 * This is an optional developer check (it needs Edge or Chromium and a free
 * port 18183). The compact CI-friendly regression tests live in
 * webui/tests/modern-runtime-r909.test.js.
 */
'use strict';

const http = require('http');
const fs = require('fs');
const path = require('path');
const ROOT = path.join(__dirname, '..');
const WEB = path.join(ROOT, 'webui');
const { chromium } = require(path.join(ROOT, 'node_modules', 'playwright'));

const MIME = {
    '.html': 'text/html; charset=utf-8',
    '.js': 'text/javascript; charset=utf-8',
    '.css': 'text/css; charset=utf-8',
    '.json': 'application/json; charset=utf-8',
    '.svg': 'image/svg+xml',
    '.png': 'image/png',
    '.jpg': 'image/jpeg',
    '.ico': 'image/x-icon',
    '.woff2': 'font/woff2',
    '.txt': 'text/plain; charset=utf-8',
};

let statsHits = 0;
let agentStatsHits = 0;
let sessionStatsHits = 0;

function json(res, status, body) {
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' });
    res.end(JSON.stringify(body));
}

const server = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://127.0.0.1');
    if (u.pathname === '/api/v1/auth/me') {
        json(res, 200, { usersConfigured: false, authenticated: false, tokenAuth: false, user: null, csrf: '' });
        return;
    }
    if (u.pathname === '/api/v1/cluster') {
        json(res, 200, {
            totalBackends: 0, healthyBackends: 0, backends: [], totalRequests: 0,
            totalAttempts: 0, activeRequests: 0, queuedRequests: 0, rps: 0,
        });
        return;
    }
    if (u.pathname === '/api/v1/backends') {
        json(res, 200, { backends: [], total: 0 });
        return;
    }
    if (u.pathname === '/api/v1/queue/stats') {
        statsHits++;
        json(res, 200, {
            admission: {
                enabled: true,
                waiting: 2,
                served_total: 10 + statsHits,
                avg_wait_ms: 1500,
                active_sessions: 1,
                wait_max_sec: 300,
                timeout_total: 0,
                waited_total: 10,
                unidentified_waiting: 0,
                waiting_by_backend: { 'worker-a': 2 },
                waiting_detail: [
                    { session: 'conv:r909-one', backend: 'worker-a', waited_ms: 1200, position: 1, session_known: true, protocol: 'openai' },
                    { session: 'conv:r909-two', backend: 'worker-a', waited_ms: 800, position: 2, session_known: true, protocol: 'ollama' },
                ],
            },
            gates: { notices: [{ gate: 'slots', backend_id: 'worker-a', message: 'занято 1/1', count: 1 }] },
        });
        return;
    }
    if (u.pathname === '/api/v1/queue/details') {
        json(res, 200, { all: [], total: 0, pending: [], processing: [] });
        return;
    }
    if (u.pathname === '/api/v1/queue/history') {
        json(res, 200, { history: [] });
        return;
    }
    if (u.pathname === '/api/v1/sessions') {
        sessionStatsHits++;
        json(res, 200, {
            sessions: [
                {
                    id: 'session-aaaaaaaaaaaaaaaaaaaaaaaa', clientName: 'client-alpha',
                    backendId: 'backend-a', model: 'model-a', protocol: 'openai',
                    requestCount: 3, lastRequestAt: '2026-12-17T12:00:00Z', clientIP: '127.0.0.1',
                },
                {
                    id: 'session-bbbbbbbbbbbbbbbbbbbbbbbb', clientName: 'client-beta',
                    backendId: 'backend-b', model: 'model-b', protocol: 'ollama',
                    requestCount: 5, lastRequestAt: '2026-12-17T12:00:01Z', clientIP: '127.0.0.2',
                },
            ],
            total: 2,
        });
        return;
    }
    if (u.pathname === '/api/v1/agents/stats') {
        agentStatsHits++;
        json(res, 200, {
            agents: [
                {
                    id: 'agent-a', hostname: 'agent-a', status: 'healthy', host: '127.0.0.1',
                    agentPort: 18032, platform: 'linux', uptime: 3600,
                    lastHeartbeat: '2026-12-17T12:00:00Z', ollamaVersion: '0.6.0',
                },
                {
                    id: 'agent-b', hostname: 'agent-b', status: 'healthy', host: '127.0.0.2',
                    agentPort: 18033, platform: 'linux', uptime: 7200,
                    lastHeartbeat: '2026-12-17T12:00:01Z', ollamaVersion: '0.6.0',
                },
            ],
            totalAgents: 2,
            healthyAgents: 2,
        });
        return;
    }
    if (u.pathname === '/api/v1/cluster/config') {
        json(res, 200, {});
        return;
    }
    if (u.pathname.startsWith('/api/')) {
        json(res, 404, { error: 'not mocked: ' + u.pathname });
        return;
    }

    let p = decodeURIComponent(u.pathname);
    if (p === '/') p = '/index.html';
    const file = path.join(WEB, p);
    if (!file.startsWith(WEB) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) {
        res.writeHead(404);
        res.end('not found');
        return;
    }
    res.writeHead(200, { 'Content-Type': MIME[path.extname(file).toLowerCase()] || 'application/octet-stream' });
    fs.createReadStream(file).pipe(res);
});

async function launchBrowser() {
    // Chromium from node_modules does not start reliably on all Windows hosts;
    // the repository's other live checks use the installed Edge channel.
    try {
        return await chromium.launch({ channel: 'msedge', headless: true });
    } catch (e) {
        return await chromium.launch({ headless: true });
    }
}

(async () => {
    await new Promise((resolve) => server.listen(18183, '127.0.0.1', resolve));
    const browser = await launchBrowser();
    try {
        const context = await browser.newContext({ viewport: { width: 1400, height: 900 } });
        const page = await context.newPage();
        const pageErrors = [];
        page.on('pageerror', (e) => pageErrors.push('pageerror: ' + e.message));

        await page.goto('http://127.0.0.1:18183/?page=queue', {
            waitUntil: 'domcontentloaded',
            timeout: 30000,
        });
        await page.waitForSelector('#queue-page .queue-modern', { timeout: 20000 });
        await page.waitForSelector('#queue-page [data-queue-tasks] tbody tr', { timeout: 10000 });
        await page.waitForTimeout(800);

        const before = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#queue-page [data-queue-tasks] tbody tr'));
            window.__r909Rows = rows;
            return {
                modern: !!(window.ModernUI && window.ModernUI.ownsPage('queue')),
                rows: rows.length,
                replaced: document.querySelector('#queue-page')?.dataset.modernPage,
            };
        });
        const hitsBefore = statsHits;
        await page.waitForTimeout(6500);
        const after = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#queue-page [data-queue-tasks] tbody tr'));
            return {
                sameFirst: rows[0] === window.__r909Rows[0],
                sameSecond: rows[1] === window.__r909Rows[1],
                rows: rows.length,
            };
        });

        // R909: agents is a Query-owned page (tbody rows + metric cards).
        await page.goto('http://127.0.0.1:18183/?page=agents', {
            waitUntil: 'domcontentloaded',
            timeout: 30000,
        });
        await page.waitForSelector('#agentsTableBody tr[data-agent-id]', { timeout: 20000 });
        await page.waitForTimeout(100);
        // R909: an expired session must pause Query polling just like the
        // legacy DataRefresh cycle (no 401 storm).
        await page.waitForTimeout(200);
        const agentHitsBeforeAuthPause = agentStatsHits;
        await page.evaluate(() => {
            // Simulate the real SessionExpiry state too: markFresh() must not
            // clear the flag while SessionExpiry still reports the guest as
            // expired. (The real app sets both together in session-expiry.js.)
            window.__r909OrigSessionExpired = window.SessionExpiry && window.SessionExpiry.isExpired;
            if (window.SessionExpiry) window.SessionExpiry.isExpired = () => true;
            window.DataRefresh.setAuthExpired(true);
        });
        await page.waitForTimeout(5500);
        const agentHitsDuringAuthPause = agentStatsHits;
        await page.evaluate(() => {
            window.DataRefresh.setAuthExpired(false);
            if (window.SessionExpiry && window.__r909OrigSessionExpired) {
                window.SessionExpiry.isExpired = window.__r909OrigSessionExpired;
            }
        });
        await page.waitForTimeout(300);
        const agentsBefore = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#agentsTableBody tr[data-agent-id]'));
            window.__r909AgentRows = rows;
            return {
                owns: !!(window.ModernUI && window.ModernUI.ownsPage('agents')),
                rows: rows.length,
                total: document.getElementById('agentsTotal')?.textContent,
                healthy: document.getElementById('agentsHealthy')?.textContent,
                offline: document.getElementById('agentsOffline')?.textContent,
            };
        });
        const agentHitsBefore = agentStatsHits;
        await page.evaluate(() => window.ModernUI.refreshPage('agents'));
        await page.waitForTimeout(500);
        const agentsAfter = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#agentsTableBody tr[data-agent-id]'));
            return {
                rows: rows.length,
                sameFirst: rows[0] === window.__r909AgentRows[0],
                sameSecond: rows[1] === window.__r909AgentRows[1],
                total: document.getElementById('agentsTotal')?.textContent,
            };
        });
        // R909: a backend status WebSocket event invalidates the active agents
        // Query immediately, without waiting for the 5s polling interval.
        const agentHitsBeforeWs = agentStatsHits;
        await page.evaluate(() => {
            window.dispatchEvent(new CustomEvent('ws-message', {
                detail: {
                    eventType: 'status_change', backendId: 'smoke-backend',
                    data: { oldStatus: 'healthy', newStatus: 'unhealthy' },
                },
            }));
        });
        await page.waitForTimeout(400);
        const agentHitsAfterWs = agentStatsHits;

        // R909: sessions is a Query-owned page with a legacy search filter. The
        // tbody rows and the current search must survive a refresh.
        await page.goto('http://127.0.0.1:18183/?page=sessions', {
            waitUntil: 'domcontentloaded',
            timeout: 30000,
        });
        await page.waitForSelector('#sessionsTableBody tr[data-session-id]', { timeout: 20000 });
        await page.waitForTimeout(150);
        const sessionsBefore = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#sessionsTableBody tr[data-session-id]'));
            window.__r909SessionRows = rows;
            return {
                owns: !!(window.ModernUI && window.ModernUI.ownsPage('sessions')),
                rows: rows.length,
                totalSessions: document.getElementById('totalSessions')?.textContent,
                sessionRate: document.getElementById('sessionRate')?.textContent,
            };
        });
        await page.fill('#sessionSearch', 'client-alpha');
        await page.waitForTimeout(250);
        const sessionSearchBeforeRefresh = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#sessionsTableBody tr[data-session-id]'));
            return rows.filter((row) => getComputedStyle(row).display !== 'none').length;
        });
        const sessionHitsBeforeWs = sessionStatsHits;
        await page.evaluate(() => {
            window.dispatchEvent(new CustomEvent('ws-message', {
                detail: { eventType: 'status_change', backendId: 'smoke-backend', data: {} },
            }));
        });
        await page.waitForTimeout(400);
        const sessionHitsAfterWs = sessionStatsHits;
        const sessionHitsBefore = sessionStatsHits;
        await page.evaluate(() => window.ModernUI.refreshPage('sessions'));
        await page.waitForTimeout(400);
        const sessionHitsAfter = sessionStatsHits;
        const sessionsAfter = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#sessionsTableBody tr[data-session-id]'));
            return {
                rows: rows.length,
                sameFirst: rows[0] === window.__r909SessionRows[0],
                sameSecond: rows[1] === window.__r909SessionRows[1],
                totalSessions: document.getElementById('totalSessions')?.textContent,
                sessionRate: document.getElementById('sessionRate')?.textContent,
                visible: rows.filter((row) => getComputedStyle(row).display !== 'none').length,
            };
        });

        // R909: backends rows are now a keyed Preact table. The row content is
        // still built by Renderers.backendsRow, but expansion state and <tr>
        // identity must survive a subsequent poll-like store update.
        await page.goto('http://127.0.0.1:18183/?page=backends', {
            waitUntil: 'domcontentloaded',
            timeout: 30000,
        });
        await page.waitForFunction(() => !!(window.ModernUI && window.ModernUI.backends), { timeout: 20000 });
        await page.evaluate(() => {
            window.ModernUI.backends.setBackends([
                {
                    id: 'smoke-backend', name: 'Smoke Backend', host: '127.0.0.1', status: 'healthy',
                    type: 'ollama', backendType: 'ollama', ollamaPort: 11434, agentPort: 18032,
                    hasAgent: true, weight: 1, maxConcurrentRequests: 10, labels: ['gpu:test'],
                    lastAgentContact: null, ollama: { runningModels: [] },
                },
                {
                    id: 'smoke-backend-2', name: 'Smoke Backend 2', host: '127.0.0.2', status: 'healthy',
                    type: 'llama_cpp', backendType: 'llama_cpp', cppWorkerPort: 8080, agentPort: 18033,
                    hasAgent: false, weight: 2, maxConcurrentRequests: 8, labels: [],
                    lastAgentContact: null, llamaCpp: { loadedModels: [] },
                },
            ]);
        });
        await page.waitForSelector('#backendsManageBody .be-main-row', { timeout: 10000 });
        await page.locator('#backendsManageBody .be-main-row').first().click({ position: { x: 5, y: 5 } });
        await page.waitForTimeout(100);
        const backendsBefore = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#backendsManageBody .be-main-row'));
            const details = Array.from(document.querySelectorAll('#backendsManageBody .be-detail-row'));
            window.__r909BackendRow = rows[0];
            window.__r909BackendDetail = details[0];
            return {
                rows: rows.length,
                expanded: getComputedStyle(details[0]).display !== 'none',
                icon: rows[0].querySelector('.be-expand-icon')?.textContent,
            };
        });
        await page.evaluate(() => {
            const next = window.ModernUI.backends.getBackends().map((b) => (
                b.id === 'smoke-backend' ? { ...b, name: 'Smoke Backend renamed' } : b
            ));
            window.ModernUI.backends.setBackends(next);
        });
        await page.waitForTimeout(100);
        const backendsAfter = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#backendsManageBody .be-main-row'));
            const details = Array.from(document.querySelectorAll('#backendsManageBody .be-detail-row'));
            return {
                sameRow: window.__r909BackendRow.isConnected && rows[0] === window.__r909BackendRow,
                sameDetail: window.__r909BackendDetail.isConnected && details[0] === window.__r909BackendDetail,
                expanded: getComputedStyle(details[0]).display !== 'none',
                icon: rows[0].querySelector('.be-expand-icon')?.textContent,
                renamed: rows[0].textContent.includes('Smoke Backend renamed'),
            };
        });

        // R909: model cards are keyed Preact nodes; selection and the card DOM
        // identity must survive a store update (modelsPage no longer writes the
        // grid HTML itself).
        await page.goto('http://127.0.0.1:18183/?page=models', {
            waitUntil: 'domcontentloaded',
            timeout: 30000,
        });
        await page.waitForFunction(() => !!(window.Renderers && window.bulkModels), { timeout: 20000 });
        await page.evaluate(() => {
            window.__r909ModelBackend = {
                id: 'smoke-ollama', name: 'Smoke Ollama', host: '127.0.0.1', status: 'healthy',
                type: 'ollama', backendType: 'ollama', ollamaPort: 11434, agentPort: 18032,
                weight: 1, labels: [], gpu: {}, system: {},
                ollama: {
                    runningModels: [
                        {
                            name: 'smoke-model', size: 1073741824, family: 'llama',
                            parameterSize: '1B', quantization: 'Q4_K_M',
                        },
                        {
                            name: 'zzz-smoke', size: 2147483648, family: 'llama',
                            parameterSize: '2B', quantization: 'Q4_K_M',
                        },
                    ],
                },
                llamaCpp: { loadedModels: [] },
            };
            window.Renderers.modelsPage([window.__r909ModelBackend]);
        });
        await page.waitForSelector('#modelsGrid .model-card', { timeout: 10000 });
        await page.locator('#modelsGrid .model-select-cb').first().check();
        await page.waitForTimeout(100);
        const modelSelectionBefore = await page.evaluate(() => {
            window.__r909ModelCard = document.querySelector('#modelsGrid .model-card');
            return {
                selected: window.bulkModels._selected.size,
                checked: !!document.querySelector('#modelsGrid .model-select-cb')?.checked,
                cardSelected: !!document.querySelector('#modelsGrid .model-card')?.classList.contains('selected'),
            };
        });
        await page.evaluate(() => {
            window.Renderers.modelsPage([window.__r909ModelBackend]);
        });
        await page.waitForTimeout(150);
        const modelSelectionAfter = await page.evaluate(() => ({
            selected: window.bulkModels._selected.size,
            checked: !!document.querySelector('#modelsGrid .model-select-cb')?.checked,
            cardSelected: !!document.querySelector('#modelsGrid .model-card')?.classList.contains('selected'),
            sameCard: window.__r909ModelCard.isConnected &&
                document.querySelector('#modelsGrid .model-card') === window.__r909ModelCard,
        }));
        // Sort/search are legacy DOM helpers; the Preact island must re-apply the
        // current UI state after every store update, not only on the first render.
        await page.selectOption('#modelsSortBy', 'name-desc');
        await page.evaluate(() => window.Renderers.modelsPage([window.__r909ModelBackend]));
        await page.waitForTimeout(150);
        const modelSortAfter = await page.evaluate(() => (
            document.querySelector('#modelsGrid .model-card')?.dataset.model || ''
        ));
        await page.fill('#modelsSearch', 'smoke-model');
        await page.waitForTimeout(250);
        await page.evaluate(() => window.Renderers.modelsPage([window.__r909ModelBackend]));
        await page.waitForTimeout(150);
        const modelFilterAfter = await page.evaluate(() => {
            const cards = Array.from(document.querySelectorAll('#modelsGrid .model-card'));
            return {
                visible: cards.filter((card) => getComputedStyle(card).display !== 'none').length,
                selected: window.bulkModels._selected.size,
            };
        });

        // R909: model selection/sort/search are UI state; all three must survive
        // an F5. The backend fixture is stored separately so we can re-feed it
        // after reload (the mock cluster endpoint itself stays empty).
        await page.evaluate(() => {
            sessionStorage.setItem('r909.modelBackend', JSON.stringify(window.__r909ModelBackend));
        });
        await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
        await page.waitForFunction(
            () => !!(window.Renderers && window.bulkModels && window.ModernUI && window.ModernUI.models),
            { timeout: 20000 }
        );
        await page.waitForTimeout(700);
        await page.evaluate(() => {
            const raw = sessionStorage.getItem('r909.modelBackend');
            if (raw) window.Renderers.modelsPage([JSON.parse(raw)]);
        });
        await page.waitForSelector('#modelsGrid .model-card', { state: 'attached', timeout: 10000 });
        await page.waitForTimeout(250);
        const modelReload = await page.evaluate(() => {
            const card = document.querySelector('#modelsGrid .model-card[data-model="smoke-model"]');
            return {
                selected: window.bulkModels._selected.size,
                checked: !!card?.querySelector('.model-select-cb')?.checked,
                cardSelected: !!card?.classList.contains('selected'),
                sort: document.getElementById('modelsSortBy')?.value,
                search: document.getElementById('modelsSearch')?.value,
                firstModel: document.querySelector('#modelsGrid .model-card')?.dataset.model,
            };
        });

        // R909: logs are now a Preact island behind renderLogs(). Check that an
        // expanded message, an open fields block and the row DOM node survive
        // both a store update and a new entry prepended above them.
        await page.goto('http://127.0.0.1:18183/?page=logs', {
            waitUntil: 'domcontentloaded',
            timeout: 30000,
        });
        await page.waitForSelector('#logsContainer .logs-list', { timeout: 20000 });
        // The mocked server has no /ws/* endpoint: reconnect errors legitimately
        // append app logs and would replace the synthetic snapshot. Stop test
        // channels before installing it (production code is not affected).
        await page.evaluate(() => {
            try {
                if (window.logsStream && typeof window.logsStream.stop === 'function') window.logsStream.stop();
            } catch (e) { /* ignore */ }
            try {
                if (window.WebSocketManager && typeof window.WebSocketManager.disconnect === 'function') {
                    window.WebSocketManager.disconnect();
                }
            } catch (e) { /* ignore */ }
        });
        await page.waitForTimeout(200);
        await page.evaluate(() => {
            window.ModernUI.logs.setEntries([
                {
                    time: '12:00:00', level: 'INFO', source: 'smoke',
                    message: 'long smoke message ' + 'x'.repeat(320),
                    fields: { alpha: 'one', beta: 'two' },
                },
                { time: '12:00:01', level: 'ERROR', message: 'second smoke entry' },
            ]);
        });
        await page.waitForSelector('#logsContainer .log-entry', { timeout: 10000 });
        await page.locator('#logsContainer .log-expand-btn').first().click();
        await page.locator('#logsContainer .log-fields summary').first().click();
        await page.waitForTimeout(100);
        const logsBefore = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#logsContainer .log-entry'));
            window.__r909LogRow = rows[0];
            return {
                rows: rows.length,
                expanded: !!rows[0].querySelector('.log-message-expanded'),
                fieldsOpen: !!rows[0].querySelector('.log-fields')?.open,
            };
        });
        // Hide the expanded row with a filter, then reveal it again: the
        // expansion/fields state lives in the Preact island, not in the row DOM.
        await page.evaluate(() => {
            window.logFilters = { level: 'error' };
            window.ModernUI.logs.setEntries(window.ModernUI.logs.getEntries());
        });
        await page.waitForFunction(() => document.querySelectorAll('#logsContainer .log-entry').length === 1);
        await page.evaluate(() => {
            window.logFilters = {};
            window.ModernUI.logs.setEntries(window.ModernUI.logs.getEntries());
        });
        await page.waitForFunction(() => document.querySelectorAll('#logsContainer .log-entry').length === 2);
        const logsAfterFilter = await page.evaluate(() => {
            const rows = Array.from(document.querySelectorAll('#logsContainer .log-entry'));
            window.__r909LogRow = rows[0];
            return {
                expanded: !!rows[0].querySelector('.log-message-expanded'),
                fieldsOpen: !!rows[0].querySelector('.log-fields')?.open,
            };
        });
        await page.evaluate(() => {
            const old = window.ModernUI.logs.getEntries();
            window.ModernUI.logs.setEntries([
                { time: '12:00:02', level: 'WARN', source: 'smoke', message: 'new entry at the top' },
                ...old,
            ]);
        });
        await page.waitForFunction(() => document.querySelectorAll('#logsContainer .log-entry').length === 3);
        const logsAfter = await page.evaluate(() => {
            const row = window.__r909LogRow;
            return {
                sameRow: row.isConnected && document.querySelectorAll('#logsContainer .log-entry')[1] === row,
                expanded: !!row.querySelector('.log-message-expanded'),
                fieldsOpen: !!row.querySelector('.log-fields')?.open,
                rows: document.querySelectorAll('#logsContainer .log-entry').length,
            };
        });

        // R909 follow-up: the legacy backends fallback (modern-ui.js missing,
        // old cache or script failure) used to rebuild tbody and collapse the
        // expanded assessment on every auto-refresh. It must share the same
        // persistent UI-state key and keep the panel open after a redraw.
        const legacyPage = await context.newPage();
        await legacyPage.route('**/modern-ui.js*', (route) => route.abort());
        await legacyPage.goto('http://127.0.0.1:18183/?page=backends', {
            waitUntil: 'domcontentloaded',
            timeout: 30000,
        });
        await legacyPage.waitForFunction(() => !!(window.Renderers && window.Renderers.backendsPage), { timeout: 20000 });
        await legacyPage.evaluate(() => {
            window.__legacyBackend = {
                id: 'legacy-backend', name: 'Legacy Backend', host: '127.0.0.1', status: 'healthy',
                type: 'llama_cpp', backendType: 'llama_cpp', cppWorkerPort: 18092,
                labels: [], potential: {
                    version: 'v2-provisional', known: true, provisional: true,
                    level: 'B', score: 55, confidence: 0.8,
                    components: [], inputs: { vramTotalMB: 8192 },
                },
            };
            window.Renderers.backendsPage([window.__legacyBackend]);
        });
        await legacyPage.waitForSelector('#backendsManageBody .be-main-row', { timeout: 10000 });
        await legacyPage.locator('#backendsManageBody .be-main-row').first().click({ position: { x: 5, y: 5 } });
        await legacyPage.waitForTimeout(100);
        const legacyBackendsBefore = await legacyPage.evaluate(() => ({
            display: getComputedStyle(document.querySelector('#backendsManageBody .be-detail-row')).display,
            hasPotential: !!document.querySelector('#backendsManageBody .be-detail-row .bp-detail'),
            session: sessionStorage.getItem('ollamalegion.ui.v1.backends.expanded'),
        }));
        await legacyPage.evaluate(() => window.Renderers.backendsPage([window.__legacyBackend]));
        await legacyPage.waitForTimeout(100);
        const legacyBackendsAfter = await legacyPage.evaluate(() => ({
            display: getComputedStyle(document.querySelector('#backendsManageBody .be-detail-row')).display,
            icon: document.querySelector('#backendsManageBody .be-main-row .be-expand-icon')?.textContent,
            session: sessionStorage.getItem('ollamalegion.ui.v1.backends.expanded'),
        }));
        await legacyPage.close();

        console.log(JSON.stringify({
            before,
            after,
            agentsBefore,
            agentsAfter,
            agentHitsBeforeAuthPause,
            agentHitsDuringAuthPause,
            agentStatsHitsBefore: agentHitsBefore,
            agentStatsHitsAfter: agentStatsHits,
            agentHitsBeforeWs,
            agentHitsAfterWs,
            sessionsBefore,
            sessionSearchBeforeRefresh,
            sessionsAfter,
            sessionHitsBeforeWs,
            sessionHitsAfterWs,
            sessionStatsHitsBefore: sessionHitsBefore,
            sessionStatsHitsAfter: sessionHitsAfter,
            backendsBefore,
            backendsAfter,
            legacyBackendsBefore,
            legacyBackendsAfter,
            modelSelectionBefore,
            modelSelectionAfter,
            modelSortAfter,
            modelFilterAfter,
            modelReload,
            logsBefore,
            logsAfterFilter,
            logsAfter,
            statsHitsBefore: hitsBefore,
            statsHitsAfter: statsHits,
            pageErrors,
        }, null, 2));
        if (!before.modern || !before.replaced || before.rows < 2 ||
            !after.sameFirst || !after.sameSecond || statsHits <= hitsBefore ||
            !agentsBefore.owns || agentsBefore.rows !== 2 ||
            agentHitsDuringAuthPause !== agentHitsBeforeAuthPause ||
            agentsBefore.total !== '2' || agentsBefore.healthy !== '2' ||
            agentsBefore.offline !== '0' ||
            agentsAfter.rows !== 2 || !agentsAfter.sameFirst || !agentsAfter.sameSecond ||
            agentsAfter.total !== '2' || agentStatsHits <= agentHitsBefore ||
            agentHitsAfterWs <= agentHitsBeforeWs ||
            !sessionsBefore.owns || sessionsBefore.rows !== 2 ||
            sessionsBefore.totalSessions !== '2' ||
            !String(sessionsBefore.sessionRate || '').startsWith('8') ||
            sessionSearchBeforeRefresh !== 1 ||
            sessionsAfter.rows !== 2 || !sessionsAfter.sameFirst || !sessionsAfter.sameSecond ||
            sessionsAfter.totalSessions !== '2' ||
            !String(sessionsAfter.sessionRate || '').startsWith('8') ||
            sessionsAfter.visible !== 1 || sessionHitsAfterWs <= sessionHitsBeforeWs ||
            sessionHitsAfter <= sessionHitsBefore ||
            !backendsBefore.expanded || backendsBefore.icon !== '▼' ||
            !backendsAfter.sameRow || !backendsAfter.sameDetail ||
            !backendsAfter.expanded || backendsAfter.icon !== '▼' ||
            !backendsAfter.renamed ||
            legacyBackendsBefore.display !== 'table-row' || !legacyBackendsBefore.hasPotential ||
            !String(legacyBackendsBefore.session || '').includes('legacy-backend') ||
            legacyBackendsAfter.display !== 'table-row' || legacyBackendsAfter.icon !== '▼' ||
            modelSelectionBefore.selected !== 1 || !modelSelectionBefore.checked ||
            !modelSelectionBefore.cardSelected ||
            modelSelectionAfter.selected !== 1 || !modelSelectionAfter.checked ||
            !modelSelectionAfter.cardSelected || !modelSelectionAfter.sameCard ||
            modelSortAfter !== 'zzz-smoke' ||
            modelFilterAfter.visible !== 1 || modelFilterAfter.selected !== 1 ||
            modelReload.selected !== 1 || !modelReload.checked ||
            !modelReload.cardSelected || modelReload.sort !== 'name-desc' ||
            modelReload.search !== 'smoke-model' || modelReload.firstModel !== 'zzz-smoke' ||
            !logsBefore.expanded || !logsBefore.fieldsOpen ||
            !logsAfterFilter.expanded || !logsAfterFilter.fieldsOpen ||
            !logsAfter.sameRow || !logsAfter.expanded || !logsAfter.fieldsOpen ||
            logsAfter.rows !== 3 || pageErrors.length) {
            process.exitCode = 1;
        }
    } finally {
        await browser.close();
        server.close();
    }
})().catch((err) => {
    console.error(err);
    try { server.close(); } catch (e) { /* ignore */ }
    process.exit(1);
});
