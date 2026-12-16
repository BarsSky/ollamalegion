// backend-potential.js — R908 (2026-12-16): отображение оценки потенциала
// бэкенда (level S/A/B/C/D + score) в WebUI.
//
// ПОЧЕМУ ОТДЕЛЬНЫЙ МОДУЛЬ. Бейдж нужен в трёх независимых рендерерах: таблица
// дашборда (renderers-cluster.js), страница «Бэкенды» (renderers-pages.js) и
// Monitor (ui-renderer.js). Дублировать разметку и расчёт ширины шкалы в трёх
// местах — гарантированная рассинхронизация; модуль грузится до всех трёх и
// отдаёт чистые функции HTML/строк.
//
// Данные приходят с сервера (GET /api/v1/cluster, /api/v1/backends):
//   backend.potential = {
//     version, known, provisional, score, level, confidence,
//     components: [{key, max, points, known, value, unit}],
//     inputs: {vramTotalMB, ramTotalMB, gpuModel, gpuCount, ...}
//   }
// Модуль НЕ пересчитывает оценку: один источник истины — backendpotential.
(function () {
  'use strict';

  function t(key, params, fallback) {
    var out = key;
    if (window.I18N && typeof window.I18N.t === 'function') {
      out = window.I18N.t(key, params);
    }
    if ((out === key || out === undefined || out === null) && fallback !== undefined) {
      return fallback;
    }
    return out;
  }

  function esc(value) {
    if (window.Utils && typeof window.Utils.escapeHtml === 'function') {
      return window.Utils.escapeHtml(value);
    }
    return String(value == null ? '' : value)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function num(v, fallback) {
    var n = Number(v);
    return Number.isFinite(n) ? n : (fallback || 0);
  }

  function trimZero(s) {
    return String(s).replace(/\.0+$/, '');
  }

  function fmtOne(v) {
    return trimZero(num(v).toFixed(1));
  }

  function pct(v) {
    return Math.max(0, Math.min(100, num(v)));
  }

  function levelClass(level) {
    var l = String(level || '').toLowerCase();
    return /^[sabcd]$/.test(l) ? 'bp-level-' + l : 'bp-level-none';
  }

  function levelName(level, fallback) {
    var l = String(level || '').toLowerCase();
    if (!l) return fallback || '';
    return t('potential.level.' + l, null, fallback || String(level));
  }

  var COMPONENT_FALLBACK = {
    vram: 'VRAM',
    ram: 'RAM',
    memory_speed: 'Memory speed',
    gpu_compute: 'GPU',
    cpu: 'CPU'
  };

  function componentLabel(key) {
    return t('potential.component.' + key, null, COMPONENT_FALLBACK[key] || key);
  }

  function formatValue(c) {
    if (!c || !c.known) return t('potential.unknown', null, 'n/a');
    var value = num(c.value);
    switch (c.unit) {
      case 'GiB':
        return fmtOne(value) + ' GiB';
      case 'GB/s':
        return (value >= 100 ? Math.round(value) : fmtOne(value)) + ' GB/s';
      case 'MHz':
        return Math.round(value) + ' MHz';
      case 'threads':
        return Math.round(value) + ' ' + t('potential.unit.threads', null, 'threads');
      default:
        return value > 0 ? String(value) + (c.unit ? ' ' + c.unit : '') : t('potential.unknown', null, 'n/a');
    }
  }

  function scoreText(c) {
    if (!c || !c.known) return '0 / ' + fmtOne(c ? c.max : 0);
    return fmtOne(c.points) + ' / ' + fmtOne(c.max);
  }

  function confidencePercent(p) {
    return Math.round(pct(num(p && p.confidence) * 100));
  }

  function componentTooltipLine(c) {
    var value = formatValue(c);
    return componentLabel(c.key) + ': ' + value + ' (' + scoreText(c) + ')';
  }

  function tooltipText(p) {
    var lines = [
      t('potential.badge_tooltip', {
        level: p.level,
        score: fmtOne(p.score),
        confidence: confidencePercent(p),
        name: levelName(p.level, p.level)
      }, 'Backend potential: ' + p.level + ', ' + fmtOne(p.score) + '/100, confidence ' + confidencePercent(p) + '%')
    ];
    var comps = Array.isArray(p.components) ? p.components : [];
    for (var i = 0; i < comps.length; i++) {
      lines.push(componentTooltipLine(comps[i]));
    }
    return lines.join('\n');
  }

  // badgeHtml(backend, {compact: true}) — компактный бейдж для таблиц.
  // Показывает букву уровня, кольцо score и (в полном варианте) подпись.
  // Нет known/level — нет бейджа: пустой кружок «0» выглядел бы как оценка
  // нулевого потенциала, хотя это «данных нет».
  function badgeHtml(backend, opts) {
    var p = backend && backend.potential;
    if (!p || !p.known || !p.level) return '';
    var compact = !!(opts && opts.compact);
    var score = pct(p.score);
    var cls = levelClass(p.level);
    var title = tooltipText(p);
    var aria = t('potential.aria', {
      level: p.level,
      score: fmtOne(p.score),
      confidence: confidencePercent(p)
    }, 'Potential ' + p.level + ', ' + fmtOne(p.score) + ' of 100');
    var html = '<span class="bp-badge ' + cls + (compact ? ' bp-badge-compact' : '') + '"' +
      ' style="--bp-score:' + score.toFixed(1) + '"' +
      ' data-potential-level="' + esc(p.level) + '"' +
      ' data-potential-score="' + esc(fmtOne(p.score)) + '"' +
      ' title="' + esc(title) + '"' +
      ' aria-label="' + esc(aria) + '">';
    html += '<span class="bp-gauge" aria-hidden="true"><span class="bp-gauge-inner"><span class="bp-gauge-letter">' +
      esc(p.level) + '</span></span></span>';
    html += '<span class="bp-badge-score">' + esc(Math.round(score)) + '</span>';
    if (!compact) {
      html += '<span class="bp-badge-label">' + esc(t('potential.short', null, 'potential')) + '</span>';
    }
    html += '</span>';
    return html;
  }

  function componentHtml(c) {
    var known = !!(c && c.known);
    var ratio = known ? pct(num(c.max) > 0 ? num(c.points) / num(c.max) * 100 : 0) : 0;
    var rowClass = 'bp-component' + (known ? '' : ' bp-component-unknown');
    return '<div class="' + rowClass + '" data-potential-component="' + esc(c.key) + '">' +
      '<div class="bp-component-head">' +
        '<span class="bp-component-label">' + esc(componentLabel(c.key)) + '</span>' +
        '<span class="bp-component-value">' + esc(formatValue(c)) + '</span>' +
      '</div>' +
      '<div class="bp-bar" role="presentation"><span class="bp-bar-fill" style="width:' + ratio.toFixed(1) + '%"></span></div>' +
      '<div class="bp-component-foot">' +
        '<span>' + esc(known ? '' : t('potential.unknown', null, 'n/a')) + '</span>' +
        '<span class="bp-component-points">' + esc(known ? scoreText(c) : '0 / ' + fmtOne(c.max)) + '</span>' +
      '</div>' +
    '</div>';
  }

  // detailHtml(backend) — развёрнутая карточка для раскрытой строки страницы
  // «Бэкенды». Показывает уровень, score, уверенность, полосу каждого
  // компонента и границы оценки (локальное железо, v1 не влияет на выбор).
  function detailHtml(backend) {
    var p = backend && backend.potential;
    if (!p || !p.known || !p.level) return '';
    var cls = levelClass(p.level);
    var score = fmtOne(p.score);
    var conf = confidencePercent(p);
    var comps = Array.isArray(p.components) ? p.components : [];
    var input = p.inputs || {};
    var parts = [];
    if (input.gpuModel) {
      parts.push(String(input.gpuModel) + (num(input.gpuCount) > 1 ? ' ×' + Math.round(num(input.gpuCount)) : ''));
    } else if (num(input.gpuCount) > 0) {
      parts.push(t('potential.gpu_count', { count: Math.round(num(input.gpuCount)) }, 'GPU: ' + Math.round(num(input.gpuCount))));
    }
    if (input.cpuModel) parts.push(String(input.cpuModel));
    var caption = parts.length ? parts.join(' · ') : '';

    var html = '<div class="bp-detail ' + cls + ' bp-detail-' + cls.replace('bp-level-', '') + '"' +
      ' style="--bp-score:' + pct(p.score).toFixed(1) + '"' +
      ' data-potential-version="' + esc(p.version || '') + '">';
    html += '<div class="bp-detail-head">' +
      '<div class="bp-detail-gauge" aria-hidden="true"><span class="bp-detail-gauge-inner">' +
        '<span class="bp-detail-gauge-letter">' + esc(p.level) + '</span>' +
      '</span></div>' +
      '<div class="bp-detail-copy">' +
        '<div class="bp-detail-title">' + esc(t('potential.title', null, 'Backend potential')) +
          ' <span class="bp-detail-tag">' + esc(t('potential.provisional', null, 'provisional')) + '</span>' +
        '</div>' +
        '<div class="bp-detail-meta">' +
          '<span class="bp-detail-score">' + esc(score) + ' / 100</span>' +
          '<span class="bp-detail-sep" aria-hidden="true"></span>' +
          '<span>' + esc(levelName(p.level, p.level)) + '</span>' +
          '<span class="bp-detail-sep" aria-hidden="true"></span>' +
          '<span class="' + (conf < 80 ? 'bp-detail-confidence is-low' : 'bp-detail-confidence') + '">' +
            esc(t('potential.confidence', null, 'Confidence')) + ': ' + conf + '%' +
          '</span>' +
        '</div>' +
        (caption ? '<div class="bp-detail-caption" title="' + esc(caption) + '">' + esc(caption) + '</div>' : '') +
      '</div>' +
    '</div>';
    html += '<div class="bp-components" aria-label="' + esc(t('potential.breakdown', null, 'Score breakdown')) + '">';
    for (var i = 0; i < comps.length; i++) html += componentHtml(comps[i]);
    html += '</div>';
    html += '<div class="bp-detail-note">' +
      esc(t('potential.local_only', null, 'Local hardware only: donor memory and RPC nodes are not counted.')) +
      ' ' + esc(t('potential.not_used', null, 'v1: display only, not used for backend selection.')) +
    '</div>';
    html += '</div>';
    return html;
  }

  // Чистые функции для node-тестов. В браузере тот же объект используется
  // рендерерами напрямую.
  window.BackendPotential = {
    badgeHtml: badgeHtml,
    detailHtml: detailHtml,
    tooltipText: tooltipText,
    levelClass: levelClass,
    formatValue: formatValue
  };
})();
