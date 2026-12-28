// usage-calls-r1235.test.js — R1235 (P5 monitor evidence).
//
// The active-calls table is the place where an operator must distinguish
// queued / active / client_write and see the assigned slot class and sequence
// number. The renderer already receives phase and slot in activeRequestList;
// this test pins those fields so a later UI refactor cannot silently drop them.

const assert = require('assert');

global.window = global;
global.window.MonitorApp = {
  T: function (key) { return key; },
  esc: function (v) {
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;')
      .replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  },
};

const activeBody = { innerHTML: '' };
global.document = {
  querySelector: function (sel) {
    if (sel === '#activeCallsTable tbody') return activeBody;
    return null;
  },
  getElementById: function () { return null; },
};

require('./usage-calls.js');

window.MonitorUsageCalls.renderActive([
  {
    startedAt: '2026-12-28T12:00:00Z',
    clientName: 'cline',
    sessionId: 'session-one',
    model: 'qwen4',
    backendId: 'gpu-1',
    phase: 'client_write',
    stream: true,
    slot: { class: 'agent', slot: 1, ctx: 80000 },
    requestedNCtx: 80000,
  },
  {
    startedAt: '2026-12-28T12:00:01Z',
    clientName: 'openwebui',
    sessionId: 'session-two',
    model: 'qwen4',
    backendId: 'gpu-1',
    phase: 'queued',
    slot: { class: 'chat', slot: 3, ctx: 16384 },
    requestedNCtx: 16384,
  },
]);

assert.ok(activeBody.innerHTML.includes('client_write'), 'phase client_write must be visible');
assert.ok(activeBody.innerHTML.includes('agent#1'), 'slot class and sequence must be visible');
assert.ok(activeBody.innerHTML.includes('chat#3'), 'second slot class/sequence must be visible');
assert.ok(activeBody.innerHTML.includes('80000'), 'slot context window must be visible');
assert.ok(activeBody.innerHTML.includes('· SSE'), 'stream marker must stay next to phase');
console.log('usage-calls-r1235.test.js: OK');
