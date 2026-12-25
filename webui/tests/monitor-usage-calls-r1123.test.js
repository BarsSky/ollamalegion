// monitor-usage-calls-r1123.test.js — R1123: Monitor показывает активные и
// завершённые вызовы, слот, окно, prompt/completion и суммы по клиенту/сессии.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');
const ROOT = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

const src = read('webui/js/monitor/usage-calls.js');
const html = read('webui/monitor.html');
const ru = read('webui/js/i18n/ru.js');
const en = read('webui/js/i18n/en.js');

function harness() {
    const bodies = {};
    ['#activeCallsTable tbody', '#recentCallsTable tbody',
        '#usageByClientTable tbody', '#usageBySessionTable tbody'].forEach((sel) => {
        bodies[sel] = { innerHTML: '' };
    });
    const elems = {};
    ['activeCallsCount', 'recentCallsCount', 'usageClientCount', 'usageSessionCount'].forEach((id) => {
        elems[id] = { textContent: '' };
    });
    const sandbox = {
        console,
        document: {
            querySelector: (sel) => bodies[sel] || null,
            getElementById: (id) => elems[id] || null
        },
        window: {
            MonitorApp: {
                T: (key) => key,
                esc: (v) => String(v == null ? '' : v)
                    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')
            }
        }
    };
    vm.createContext(sandbox);
    vm.runInContext(src, sandbox);
    return { sandbox, bodies, elems };
}

check('R1123: monitor.html подключает модуль и панели', () => {
    assert.ok(html.indexOf('js/monitor/usage-calls.js') > 0, 'нет script usage-calls.js');
    const modAt = html.indexOf('src="js/monitor/usage-calls.js');
    const rendererAt = html.indexOf('src="js/monitor/ui-renderer.js');
    assert.ok(modAt > 0 && rendererAt > 0 && modAt < rendererAt, 'модуль должен грузиться до ui-renderer.js');
    ['panelActiveCalls', 'panelRecentCalls', 'panelUsage',
        'activeCallsTable', 'recentCallsTable', 'usageByClientTable', 'usageBySessionTable'].forEach((id) => {
        assert.ok(html.indexOf('id="' + id + '"') > 0, 'нет элемента ' + id);
    });
});

check('R1123: активный вызов показывает слот, окно, токены и родителя', () => {
    const { sandbox, bodies, elems } = harness();
    sandbox.window.MonitorUsageCalls.render({
        cluster: {
            activeRequestList: [{
                requestId: 'req-1', clientName: 'OpenWebUI', sessionId: 'session-abcdefghijklmnop',
                parentSessionId: 'parent-abcdefghijklmnop', model: 'm', backendId: 'bk-1',
                slot: { class: 'agent1', slot: 1, ctx: 98304 }, promptTokens: 1234,
                promptTokensSource: 'estimate', outputBudget: 512, phase: 'streaming', startedAt: new Date().toISOString()
            }]
        }
    });
    const out = bodies['#activeCallsTable tbody'].innerHTML;
    assert.ok(out.indexOf('agent1#1') >= 0, 'слот не показан');
    assert.ok(out.indexOf('98,304') >= 0 || out.indexOf('98304') >= 0, 'окно слота не показано');
    assert.ok(out.indexOf('≈') >= 0 && out.indexOf('1,234') >= 0, 'prompt-оценка не помечена');
    assert.ok(out.indexOf('parent-') >= 0, 'родитель не показан');
    assert.strictEqual(elems.activeCallsCount.textContent, '1');
});

check('R1123: recentCalls показывает completion/total/статус и экранирует текст', () => {
    const { sandbox, bodies } = harness();
    sandbox.window.MonitorUsageCalls.render({
        cluster: {
            recentCalls: [
                { requestId: 'r1', clientName: '<b>x</b>', sessionId: 's1', slot: { class: 'chat', slot: 0, ctx: 16384 },
                    promptTokens: 100, completionTokens: 20, totalTokens: 120, promptTokensSource: 'worker',
                    status: 200, durationMs: 1234, finishedAt: new Date().toISOString() },
                { requestId: 'r2', clientName: 'c2', sessionId: 's2', promptTokens: 50, status: 413,
                    finishedAt: new Date().toISOString() }
            ]
        }
    });
    const out = bodies['#recentCallsTable tbody'].innerHTML;
    assert.ok(out.indexOf('&lt;b&gt;x&lt;/b&gt;') >= 0, 'clientName не экранирован');
    assert.ok(out.indexOf('120') >= 0 && out.indexOf('20') >= 0, 'completion/total не показаны');
    assert.ok(out.indexOf('413') >= 0, 'статус 413 не показан');
    // свежие сверху: r2 (413) должен идти раньше r1 (200)
    assert.ok(out.indexOf('413') < out.indexOf('120'), 'recentCalls не отсортированы свежими вверх');
});

check('R1123: usage показывает суммы по клиенту и сессии', () => {
    const { sandbox, bodies, elems } = harness();
    sandbox.window.MonitorUsageCalls.render({
        cluster: {
            usageByClient: [{ clientKey: 'c1', clientName: 'OpenWebUI', clientIP: '10.0.0.5', requests: 3,
                promptTokens: 1000, completionTokens: 200, totalTokens: 1200, lastSeen: new Date().toISOString() }],
            usageBySession: [{ sessionId: 'sess-1', parentSessionId: 'parent-1', chatId: 'chat-1',
                clientName: 'OpenWebUI', requests: 2, promptTokens: 900, completionTokens: 100,
                totalTokens: 1000, lastSeen: new Date().toISOString() }]
        }
    });
    const c = bodies['#usageByClientTable tbody'].innerHTML;
    const s = bodies['#usageBySessionTable tbody'].innerHTML;
    assert.ok(c.indexOf('1,200') >= 0 || c.indexOf('1200') >= 0, 'клиентский total не показан');
    assert.ok(s.indexOf('sess-1') >= 0 && s.indexOf('parent-1') >= 0, 'сессия/родитель в usage не показаны');
    assert.strictEqual(elems.usageClientCount.textContent, '1');
    assert.strictEqual(elems.usageSessionCount.textContent, '1');
});

check('R1123: ключи Monitor добавлены в ru/en', () => {
    ['monitor.panel.activeCalls', 'monitor.panel.recentCalls', 'monitor.panel.usage',
        'monitor.calls.prompt', 'monitor.calls.completion', 'monitor.calls.total', 'monitor.calls.slot',
        'monitor.calls.window', 'monitor.calls.noUsage', 'monitor.calls.source.worker'].forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
});

console.log('\nmonitor usage/calls R1123: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
