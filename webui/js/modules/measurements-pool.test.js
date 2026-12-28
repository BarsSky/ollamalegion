// measurements-pool.test.js — R1250. Pure helpers of the measurement pool.
const assert = require('assert');
global.window = global;
const MP = require('./measurements-pool.js');

assert.ok(Array.isArray(MP.registry));
for (const id of ['rpc_link', 'generation', 'prefix_state', 'batched_snapshot', 'session_isolation']) {
    assert.ok(MP.registry.some(function (x) { return x.id === id; }), 'missing ' + id);
}

const openai = MP.parseOpenAIResponse({
    choices: [{ message: { content: 'HF-123', reasoning_content: 'r' }, finish_reason: 'stop' }],
    usage: { prompt_tokens: 7, completion_tokens: 2 }
});
assert.strictEqual(openai.content, 'HF-123');
assert.strictEqual(openai.reasoning, 'r');
assert.strictEqual(openai.promptTokens, 7);
assert.strictEqual(openai.completionTokens, 2);

const ollama = MP.parseOllamaResponse({
    message: { content: 'HF-456', thinking: 't' },
    prompt_eval_count: 9, eval_count: 3, done_reason: 'stop'
});
assert.strictEqual(ollama.content, 'HF-456');
assert.strictEqual(ollama.reasoning, 't');
assert.strictEqual(ollama.promptTokens, 9);
assert.strictEqual(ollama.completionTokens, 3);

const warnOnly = MP.summarizeChecks([{ ok: true }, { ok: false, severity: 'warn' }]);
assert.strictEqual(warnOnly.status, 'warn');
assert.strictEqual(warnOnly.pass, true);
const hardFail = MP.summarizeChecks([{ ok: true }, { ok: false, severity: 'error' }]);
assert.strictEqual(hardFail.status, 'error');
assert.strictEqual(hardFail.pass, false);

const snap = MP.collectClusterSnapshot({
    activeRequestList: [{ requestId: 'r1', sessionId: 's1', slot: { class: 'agent', slot: 1 } }],
    backends: [{ id: 'b1', llamaCpp: { loadedModels: [{ name: 'qwen4', batchedSessions: [
        { id: 1, seqId: 1, phase: 'decode', promptTokens: 80, generatedTokens: 4 }
    ] }] } }]
});
assert.strictEqual(snap.active.length, 1);
assert.strictEqual(snap.active[0].slot.class, 'agent');
assert.strictEqual(snap.batched.length, 1);
assert.strictEqual(snap.batched[0].phase, 'decode');

console.log('measurements-pool.test.js: OK');
