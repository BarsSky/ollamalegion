// R1061: per-backend runtime policy controls in the assistant card.
const assert = require('assert');
const fs = require('fs');
const path = require('path');

const root = path.join(__dirname, '..');
const moduleSource = fs.readFileSync(path.join(root, 'js', 'modules', 'assistant-policy.js'), 'utf8');
for (const needle of [
  '/runtime-policy',
  'data-rp-mode',
  'data-rp-limit',
  'data-rp-guidance',
  'data-rp-save',
  'data-rp-reset',
  'toolLoopGuard',
  'clientGuidance',
]) {
  assert.ok(moduleSource.includes(needle), 'runtime policy UI missing ' + needle);
}

const css = fs.readFileSync(path.join(root, 'css', 'assistant-policy.css'), 'utf8');
assert.ok(css.includes('.ap-runtime'), 'runtime policy styles missing');

for (const lang of ['ru', 'en']) {
  const i18n = fs.readFileSync(path.join(root, 'js', 'i18n', lang + '.js'), 'utf8');
  for (const key of [
    'assistant.runtime_policy',
    'assistant.loop_guard',
    'assistant.client_guidance',
    'assistant.save_policy',
    'assistant.reset_runtime_policy',
  ]) {
    assert.ok(i18n.includes('"' + key + '"'), lang + ' i18n missing ' + key);
  }
}
console.log('runtime-policy-r1061: ok');
