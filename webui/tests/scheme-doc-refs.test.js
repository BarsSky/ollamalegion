// scheme-doc-refs.test.js — проверка, что ссылки §N в старых и новой схемах
// указывают на реально существующие разделы своих технических документов.
// Без этого карта уходит в «документ §9», а документа с §9 уже нет.
const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const WEBUI = path.join(ROOT, 'webui');
const SCHEMES = [
  'webui/docs/scheme.json',
  'webui/docs/scheme-balancer.json',
  'webui/docs/scheme-model-policy.json',
];

let passed = 0;
const failures = [];
function check(name, fn) {
  try {
    fn();
    passed++;
    console.log('  ✓ ' + name);
  } catch (e) {
    failures.push(name + ': ' + e.message);
    console.log('  ✗ ' + name + ': ' + e.message);
  }
}

function headingsOf(doc) {
  const out = new Set();
  doc.split(/\r?\n/).forEach(function(line) {
    const m = /^#{1,6}\s+(\d+(?:\.\d+)?)(?:\.|\s|$)/.exec(line);
    if (m) out.add(m[1]);
  });
  return out;
}

SCHEMES.forEach(function(rel) {
  const file = path.join(ROOT, rel);
  const scheme = JSON.parse(fs.readFileSync(file, 'utf8'));
  const techPath = path.resolve(WEBUI, scheme.docs.tech);
  const doc = fs.readFileSync(techPath, 'utf8');
  const sections = headingsOf(doc);

  check(rel + ': документ существует и разделы §N разрешаются', function() {
    assert.ok(sections.size > 0, 'в техническом документе не найдено разделов');
    const bad = [];
    scheme.nodes.forEach(function(n) {
      const refs = [];
      const re = /§(\d+(?:\.\d+)?)/g;
      let m;
      while ((m = re.exec(String(n.doc || ''))) !== null) refs.push(m[1]);
      if (!refs.length) {
        bad.push(n.id + ': нет ссылки на раздел');
        return;
      }
      refs.forEach(function(ref) {
        if (!sections.has(ref)) bad.push(n.id + ': §' + ref + ' отсутствует в ' + scheme.docs.tech);
      });
    });
    if (bad.length) throw new Error(bad.join('; '));
  });
});

if (failures.length) {
  console.log('\nscheme-doc-refs: ' + failures.length + ' проверок упало');
  process.exit(1);
}
console.log('\nscheme-doc-refs: OK (' + passed + ' проверок)');
