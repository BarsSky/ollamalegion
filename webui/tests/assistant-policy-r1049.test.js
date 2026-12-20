// R1049: strict assistant policy UI wiring.
const assert = require('assert');
const fs = require('fs');
const path = require('path');

const root = path.join(__dirname, '..');
const html = fs.readFileSync(path.join(root, 'index.html'), 'utf8');
assert.ok(html.includes('id="assistantPolicyCard"'), 'assistant policy card must exist');
assert.ok(html.includes('js/modules/assistant-policy.js'), 'module script must be included');
assert.ok(html.includes('css/assistant-policy.css'), 'module stylesheet must be included');
assert.ok(html.includes('assistant-policy'), 'backend page must reference assistant policy UI');

const moduleSource = fs.readFileSync(path.join(root, 'js', 'modules', 'assistant-policy.js'), 'utf8');
assert.ok(moduleSource.includes('recommendation'), 'module must render server recommendation');
assert.ok(moduleSource.includes('/assistant-policy'), 'module must call backend policy endpoint');
assert.ok(moduleSource.includes('data-admin-only'), 'toggle must be admin-only');

global.window = { addEventListener: function () {} };
global.document = {
  readyState: 'complete',
  getElementById: function () { return null; },
  addEventListener: function () {}
};
require('../js/modules/assistant-policy.js');
assert.ok(global.window.AssistantPolicy, 'AssistantPolicy must be exposed');
assert.strictEqual(typeof global.window.AssistantPolicy.refresh, 'function');

const ru = fs.readFileSync(path.join(root, 'js', 'i18n', 'ru.js'), 'utf8');
const en = fs.readFileSync(path.join(root, 'js', 'i18n', 'en.js'), 'utf8');
for (const key of ['assistant.title', 'assistant.enable', 'assistant.reason_low_potential']) {
  assert.ok(ru.includes('"' + key + '"'), 'ru i18n missing ' + key);
  assert.ok(en.includes('"' + key + '"'), 'en i18n missing ' + key);
}
console.log('assistant-policy-r1049: ok');
