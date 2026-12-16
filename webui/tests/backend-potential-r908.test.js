// R908 (2026-12-16): backend-potential.js — чистый рендер бейджа и карточки
// потенциала. Запуск: node webui/tests/backend-potential-r908.test.js
const assert = require('assert');

global.window = {
  I18N: {
    // Тест проверяет и fallback'и модуля, поэтому возвращаем ключ.
    t: function (key) { return key; }
  },
  Utils: {
    escapeHtml: function (v) {
      return String(v == null ? '' : v)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
    }
  }
};

require('../js/modules/backend-potential.js');

const BP = global.window.BackendPotential;
assert.ok(BP, 'BackendPotential must be exposed');
assert.strictEqual(typeof BP.badgeHtml, 'function');
assert.strictEqual(typeof BP.detailHtml, 'function');

function backend(overrides) {
  return {
    id: 'a10',
    potential: Object.assign({
      version: 'v2-provisional',
      known: true,
      provisional: true,
      score: 64.8,
      level: 'A',
      confidence: 1,
      components: [
        { key: 'vram', max: 40, points: 25.9, known: true, value: 24, unit: 'GiB' },
        { key: 'ram', max: 15, points: 9, known: true, value: 64, unit: 'GiB' },
        { key: 'memory_speed', max: 20, points: 12, known: true, value: 600, unit: 'GB/s' },
        { key: 'gpu_compute', max: 15, points: 12, known: true, value: 2542.5, unit: 'MHz-eq' },
        { key: 'cpu', max: 10, points: 6, known: true, value: 32, unit: 'threads' }
      ],
      inputs: {
        gpuModel: 'NVIDIA A10',
        gpuCount: 1,
        cpuModel: 'AMD EPYC'
      }
    }, overrides || {})
  };
}

const badge = BP.badgeHtml(backend(), { compact: true });
assert.ok(badge.includes('bp-level-a'), 'badge must use the level class');
assert.ok(badge.includes('data-potential-level="A"'));
assert.ok(badge.includes('data-potential-score="64.8"'));
assert.ok(badge.includes('style="--bp-score:64.8"'));
assert.ok(badge.includes('>A<'), 'gauge letter must be visible');
assert.ok(!badge.includes('bp-badge-label'), 'compact badge must not add a text label');
assert.ok(badge.includes('title="'), 'badge must carry the breakdown in title');

const full = BP.badgeHtml(backend());
assert.ok(full.includes('bp-badge-label'), 'non-compact badge has a label');

assert.strictEqual(BP.badgeHtml(backend({ known: false })), '', 'no data means no badge');
assert.strictEqual(BP.badgeHtml(backend({ level: '' })), '', 'no level means no badge');
assert.strictEqual(BP.badgeHtml({}, { compact: true }), '', 'missing potential means no badge');

const detail = BP.detailHtml(backend());
assert.ok(detail.includes('bp-detail bp-level-a'), 'detail must use the level class');
assert.ok(detail.includes('data-potential-version="v2-provisional"'));
assert.ok(detail.includes('64.8 / 100'));
assert.ok(detail.includes('bp-components'));
assert.ok(detail.includes('data-potential-component="vram"'));
assert.ok(detail.includes('24 GiB'));
assert.ok(detail.includes('600 GB/s'));
assert.ok(detail.includes('2542.5 MHz-eq'));
assert.ok(detail.includes('confidence') || detail.includes('Confidence'), 'detail must show confidence');

const unknown = BP.detailHtml(backend({
  components: [
    { key: 'vram', max: 40, points: 25.9, known: true, value: 24, unit: 'GiB' },
    { key: 'memory_speed', max: 20, points: 0, known: false, value: 0, unit: 'GB/s' }
  ]
}));
assert.ok(unknown.includes('bp-component-unknown'));
assert.ok(unknown.includes('0 / 20'), 'unknown component must show its max, not invented points');

const escaped = BP.detailHtml(backend({ inputs: { gpuModel: '<script>alert(1)</script>' } }));
assert.ok(!escaped.includes('<script>'), 'GPU model must be HTML-escaped');

console.log('backend-potential-r908: ok');
