// logs-stream-r970.test.js - R970 (2026-12-20): прямой исполняющий тест
// live-tail логов (ранее модуль проверялся только косвенно session-expiry).
//
// Запуск: node webui/tests/logs-stream-r970.test.js
'use strict';

const assert = require('assert');

let passed = 0;
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  ✓ ' + name);
    } catch (e) {
        console.error('  ✗ ' + name + ' — ' + (e && e.message));
        throw e;
    }
}

global.window = global;
global.WEBUI_CONFIG = { API_BASE: 'http://api.local/' };
global.location = { protocol: 'http:', host: 'panel.local' };

const instances = [];
class FakeWebSocket {
    constructor(url) {
        this.url = url;
        this.readyState = 1; // OPEN
        this.closed = null;
        instances.push(this);
    }
    close(code, reason) {
        this.closed = { code: code, reason: reason };
        this.readyState = 3;
        if (typeof this.onclose === 'function') this.onclose({ code: code, reason: reason });
    }
}
FakeWebSocket.OPEN = 1;
global.WebSocket = FakeWebSocket;

const timers = [];
global.setTimeout = function (fn, ms) {
    const timer = { fn: fn, ms: ms, cleared: false };
    timers.push(timer);
    return timer;
};
global.clearTimeout = function (timer) {
    if (timer) timer.cleared = true;
};

const realRandom = Math.random;
Math.random = function () { return 0.5; };

require('../js/modules/logs-stream.js');
const s = global.window.logsStream;
assert.ok(s, 'logs-stream.js обязан выставить window.logsStream');

const seen = { open: 0, close: 0, snapshots: [], entries: [] };

check('start: URL с токеном и подписка на сообщения', function () {
    s.start({
        token: 'a b',
        onOpen: function () { seen.open++; },
        onClose: function () { seen.close++; },
        onSnapshot: function (msg) { seen.snapshots.push(msg); },
        onEntry: function (entry) { seen.entries.push(entry); }
    });
    assert.strictEqual(instances.length, 1, 'WebSocket не создан');
    assert.strictEqual(instances[0].url, 'ws://api.local/ws/logs?token=a%20b');

    instances[0].onopen();
    assert.strictEqual(seen.open, 1);

    instances[0].onmessage({ data: JSON.stringify({ type: 'snapshot', entries: [{ message: 'old' }], count: 1 }) });
    instances[0].onmessage({ data: JSON.stringify({ type: 'ping' }) });
    instances[0].onmessage({ data: '{not json' });
    instances[0].onmessage({ data: JSON.stringify({ time: 't', level: 'info', message: 'live' }) });
    assert.strictEqual(seen.snapshots.length, 1, 'snapshot не доставлен');
    assert.strictEqual(seen.entries.length, 1, 'live-запись не доставлена');
    assert.strictEqual(seen.entries[0].message, 'live');
    assert.strictEqual(s.status().connected, true, 'status не видит OPEN');
});

check('onclose: backoff 1s и повторный connect', function () {
    instances[0].onclose({ code: 1006 });
    assert.strictEqual(seen.close, 1, 'onClose не вызван');
    assert.strictEqual(s.reconnectAttempts, 1, 'reconnectAttempts не увеличен');
    assert.strictEqual(timers.length, 1, 'таймер reconnect не запланирован');
    assert.strictEqual(timers[0].ms, 1000, 'первый backoff должен быть 1000 мс с jitter=0');

    timers[0].fn();
    assert.strictEqual(instances.length, 2, 'повторный WebSocket не создан');
    assert.strictEqual(instances[1].url, instances[0].url, 'URL изменился при reconnect');
});

check('stop: закрывает сокет, снимает таймер и не шлёт reconnect', function () {
    s.stop();
    assert.strictEqual(instances[1].closed.code, 1000, 'stop не закрыл сокет кодом 1000');
    assert.strictEqual(s.shouldReconnect, false);
    assert.strictEqual(s.reconnectTimer, null);
    assert.strictEqual(s.status().connected, false, 'после stop status всё ещё connected');

    // onclose после stop не должен планировать новый таймер.
    instances[1].onclose({ code: 1000 });
    assert.strictEqual(timers.length, 1, 'после stop запланирован reconnect');
});

check('resume: поднимает соединение без дублирования подписчиков', function () {
    s.resume();
    assert.strictEqual(instances.length, 3, 'resume не создал WebSocket');
    assert.strictEqual(s.reconnectAttempts, 0, 'resume не сбросил попытки');
    assert.strictEqual(s.shouldReconnect, true);
    instances[2].onopen();
    instances[2].onmessage({ data: JSON.stringify({ time: 't2', level: 'info', message: 'after resume' }) });
    assert.strictEqual(seen.entries.length, 2, 'запись после resume потеряна');
});

check('status: истёкшая сессия не планирует reconnect', function () {
    s.stop();
    const before = timers.length;
    s.shouldReconnect = true;
    global.SessionExpiry = { isExpired: function () { return true; } };
    instances[2].onclose({ code: 1001 });
    assert.strictEqual(timers.length, before, 'истёкшая сессия не должна планировать reconnect');
    delete global.SessionExpiry;
    s.stop();
});

Math.random = realRandom;
console.log('\nPASS=' + passed);
