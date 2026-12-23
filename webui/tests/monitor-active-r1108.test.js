// monitor-active-r1108.test.js — R1108: in-flight registry и чат-уровень монитора.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const ROOT = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('R1108: реестр отслеживает stream и non-stream, chat и session', () => {
    const src = read('internal/balancer/inflight.go');
    assert.ok(src.indexOf('type inflightRegistry struct') >= 0, 'нет inflightRegistry');
    assert.ok(src.indexOf('func (r *inflightRegistry) Begin') >= 0, 'нет Begin');
    assert.ok(src.indexOf('func (r *inflightRegistry) SetSession') >= 0, 'нет SetSession');
    assert.ok(src.indexOf('func (r *inflightRegistry) SetChat') >= 0, 'нет SetChat');
    assert.ok(src.indexOf('func (r *inflightRegistry) SessionActivity') >= 0, 'нет SessionActivity');
    assert.ok(src.indexOf('func (p *Proxy) waitInflightEmptyR1108') >= 0, 'нет ожидания non-stream при shutdown');
});

check('R1108: sessions/recentClients используют in-flight активность', () => {
    const sessions = read('internal/api/handlers_sessions.go');
    assert.ok(sessions.indexOf('GetSessionActivityR1108') >= 0, 'sessions не читает реестр');
    assert.ok(sessions.indexOf('ActiveRequests') >= 0 && sessions.indexOf('ActiveStreams') >= 0,
        'sessions не отдаёт activeRequests/activeStreams');
    const recent = read('internal/balancer/recent_clients.go');
    assert.ok(recent.indexOf('ClientActivity()') >= 0, 'recentClients не сливает активные записи');
    assert.ok(recent.indexOf('ActiveRequests') >= 0, 'RecentClient не отдаёт activeRequests');
    const sessionMgr = read('internal/balancer/session_manager.go');
    assert.ok(sessionMgr.indexOf('activeChecker') >= 0, 'cleanup не учитывает in-flight сессию');
});

check('R1108: монитор показывает активность non-stream и chatId', () => {
    const ui = read('webui/js/monitor/ui-renderer.js');
    assert.ok(ui.indexOf('activeRequests') >= 0, 'монитор не читает activeRequests');
    assert.ok(ui.indexOf('monitor.sessions.activeRequest') >= 0, 'нет индикатора active request');
    assert.ok(ui.indexOf('existingClients') >= 0, 'synthetic recent clients всё ещё по одному имени');
    const topo = read('webui/js/monitor/canvas-topology.js');
    assert.ok(topo.indexOf('activeRequests') >= 0, 'топология не знает activeRequests');
    assert.ok(topo.indexOf('s.chatId') >= 0, 'топология не показывает chatId');
    const pages = read('webui/js/modules/renderers-pages.js');
    assert.ok(pages.indexOf('sessions.status_streaming') >= 0, 'страница Sessions не различает streaming');
    assert.ok(pages.indexOf('sessions.status_active') >= 0, 'страница Sessions не различает active non-stream');
});

check('R1108: health/shutdown и i18n', () => {
    const core = read('internal/api/handlers_core.go');
    assert.ok(core.indexOf('health: ping lock probe failed') >= 0, 'ping не логирует lock_stuck');
    assert.ok(core.indexOf('inflight_requests') >= 0, 'health не пишет inflight');
    const services = read('internal/balancer/proxy_services.go');
    assert.ok(services.indexOf('active_requests_remaining') >= 0, 'shutdown не пишет active requests');
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    ['monitor.sessions.activeCount', 'monitor.sessions.activeRequest',
        'monitor.sessions.chat', 'sessions.status_active', 'sessions.status_streaming'].forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
});

console.log('\nmonitor active + inflight R1108: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
