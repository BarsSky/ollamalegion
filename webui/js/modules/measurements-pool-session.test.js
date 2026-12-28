// measurements-pool-session.test.js — R1250: exercise the full simulated
// session-isolation measurement with mocked inference and cluster responses.
const assert = require('assert');

global.window = global;
global.window.location = { origin: 'http://measure.invalid' };
global.window.Api = {
  getAuthHeaders: function () { return { 'X-API-Token': 'test' }; },
  cluster: async function () {
    return {
      activeRequestList: [
        { requestId: 'r1', sessionId: 's-a', slot: { class: 'agent', slot: 1 } },
        { requestId: 'r2', sessionId: 's-b', slot: { class: 'agent', slot: 2 } },
        { requestId: 'r3', sessionId: 's-c', slot: { class: 'chat', slot: 3 } }
      ],
      backends: [{ id: 'b1', llamaCpp: { loadedModels: [] } }]
    };
  }
};

global.fetch = async function (url, opts) {
  await new Promise(function (resolve) { setTimeout(resolve, 60); });
  var body = JSON.parse(opts.body);
  var marker = body.messages[0].content.split(': ').pop();
  var client = (opts.headers || {})['X-Client-ID'] || '';
  var session = client === 'measure-cline-a' ? 's-a' : (client === 'measure-cline-b' ? 's-b' : 's-c');
  var request = client === 'measure-cline-a' ? 'r-a' : (client === 'measure-cline-b' ? 'r-b' : 'r-c');
  var headers = {
    'x-session-id': session,
    'x-request-id': request
  };
  var payload;
  if (String(url).indexOf('/api/chat') !== -1) {
    payload = { message: { content: marker }, prompt_eval_count: 10, eval_count: 2, done_reason: 'stop' };
  } else {
    payload = { choices: [{ message: { content: marker }, finish_reason: 'stop' }],
      usage: { prompt_tokens: 10, completion_tokens: 2 } };
  }
  return {
    status: 200,
    headers: { get: function (name) { return headers[String(name).toLowerCase()] || ''; } },
    text: async function () { return JSON.stringify(payload); }
  };
};

const MP = require('./measurements-pool.js');

(async function main() {
  const def = MP.registry.find(function (x) { return x.id === 'session_isolation'; });
  assert.ok(def && typeof def.run === 'function');
  const result = await def.run({ modelName: 'qwen4', backendId: 'b1' });
  assert.ok(result, 'result missing');
  assert.strictEqual(result.pass, true, JSON.stringify(result.checks));
  const byName = {};
  (result.checks || []).forEach(function (c) { byName[c.name] = c; });
  assert.ok(byName.own_marker.ok, JSON.stringify(byName.own_marker));
  assert.ok(byName.no_cross_marker.ok, JSON.stringify(byName.no_cross_marker));
  assert.ok(byName.distinct_sessions.ok, JSON.stringify(byName.distinct_sessions));
  assert.strictEqual(result.metrics.responses, 3);
  assert.ok(result.details.active.length >= 2);
  console.log('measurements-pool-session.test.js: OK');
})().catch(function (e) {
  console.error(e && e.stack ? e.stack : e);
  process.exit(1);
});
