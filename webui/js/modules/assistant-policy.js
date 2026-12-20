// assistant-policy.js — R1049: per-backend strict assistant policy UI.
// The server computes the recommendation; this module only displays it and
// sends the operator toggle.
(function () {
  'use strict';

  function t(key, params, fallback) {
    var out = key;
    if (window.I18N && typeof window.I18N.t === 'function') out = window.I18N.t(key, params);
    if ((out === key || out === undefined || out === null) && fallback !== undefined) return fallback;
    return out;
  }

  function esc(value) {
    if (window.Utils && typeof window.Utils.escapeHtml === 'function') return window.Utils.escapeHtml(value);
    return String(value == null ? '' : value)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }

  var REASON_KEYS = {
    low_potential: 'assistant.reason_low_potential',
    tool_workload: 'assistant.reason_tool_workload',
    large_tool_calls: 'assistant.reason_large_tool_calls',
    potential_unknown: 'assistant.reason_potential_unknown',
    no_tool_traffic: 'assistant.reason_no_tool_traffic'
  };

  function reasonText(code) {
    return t(REASON_KEYS[code] || code, null, code);
  }

  function render(data) {
    var host = document.getElementById('assistantPolicyHost');
    if (!host) return;
    var backends = (data && data.backends) || [];
    var rows = [];
    for (var i = 0; i < backends.length; i++) {
      var b = backends[i];
      if (!b || !b.assistant) continue;
      var a = b.assistant;
      var rec = a.recommendation || {};
      var tele = a.telemetry || {};
      var policy = String(a.policy || 'off');
      var strict = policy === 'strict';
      var reasons = (rec.reasons || []).map(reasonText).join(' · ');
      var recommend = rec.recommended === true;
      var level = rec.level || 'insufficient';
      var levelLabel = recommend
        ? t('assistant.recommended', null, 'Рекомендуется')
        : (level === 'optional' ? t('assistant.optional', null, 'Не обязательно') : t('assistant.insufficient', null, 'Недостаточно данных'));
      var pot = rec.potentialLevel ? ('уровень ' + rec.potentialLevel + (rec.potentialScore ? ' · ' + Number(rec.potentialScore).toFixed(1) + '/100' : '')) : '';
      var toolLine = [];
      if (tele.toolRequests) toolLine.push(t('assistant.tool_requests', { count: tele.toolRequests }, 'tool-запросов: ' + tele.toolRequests));
      if (tele.largeToolCalls) toolLine.push(t('assistant.large_tool_calls', { count: tele.largeToolCalls }, 'крупных вызовов: ' + tele.largeToolCalls));
      rows.push(
        '<div class="ap-row" data-backend-id="' + esc(b.id) + '">' +
          '<div class="ap-row-head">' +
            '<strong>' + esc(b.name || b.id) + '</strong>' +
            ' <span class="ap-level ' + (recommend ? 'ap-level-rec' : 'ap-level-ok') + '">' + esc(levelLabel) + '</span>' +
            ' <span class="ap-mode ' + (strict ? 'ap-mode-on' : '') + '">' + esc(strict ? t('assistant.mode_strict', null, 'строгий включён') : t('assistant.mode_off', null, 'выключен')) + '</span>' +
          '</div>' +
          '<div class="ap-meta">' +
            (pot ? '<span>' + esc(pot) + '</span>' : '') +
            (toolLine.length ? '<span>' + esc(toolLine.join(' · ')) + '</span>' : '') +
            (a.updatedAt ? '<span>' + esc(t('assistant.updated', { at: a.updatedAt }, 'обновлено: ' + a.updatedAt)) + '</span>' : '') +
          '</div>' +
          (reasons ? '<div class="ap-reasons">' + esc(reasons) + '</div>' : '') +
          '<div class="ap-actions">' +
            '<button class="btn ' + (strict ? 'btn-secondary' : (recommend ? 'btn-primary' : 'btn-secondary')) + '" data-assistant-toggle="' + esc(b.id) + '" data-mode="' + (strict ? 'off' : 'strict') + '" data-admin-only>' +
              esc(strict ? t('assistant.disable', null, 'Выключить') : t('assistant.enable', null, 'Включить строгий режим')) +
            '</button>' +
          '</div>' +
        '</div>'
      );
    }
    if (!rows.length) {
      host.innerHTML = '<div class="ap-empty">' + esc(t('assistant.empty', null, 'Нет бэкендов с данными помощника.')) + '</div>';
      return;
    }
    host.innerHTML = rows.join('');
    var buttons = host.querySelectorAll('[data-assistant-toggle]');
    for (var j = 0; j < buttons.length; j++) {
      buttons[j].addEventListener('click', onToggle);
    }
  }

  function onToggle(ev) {
    var btn = ev.currentTarget;
    var id = btn.getAttribute('data-assistant-toggle');
    var mode = btn.getAttribute('data-mode');
    if (!id || !window.Api || typeof window.Api.post !== 'function') return;
    btn.disabled = true;
    window.Api.post('/api/v1/backends/' + encodeURIComponent(id) + '/assistant-policy', { mode: mode })
      .then(function () { return refresh(); })
      .catch(function (err) {
        btn.disabled = false;
        var host = document.getElementById('assistantPolicyHost');
        if (host) host.insertAdjacentHTML('afterbegin', '<div class="ap-error">' + esc(String(err && err.message ? err.message : err)) + '</div>');
      });
  }

  function refresh() {
    if (!window.Api || typeof window.Api.backends !== 'function') return Promise.resolve();
    return window.Api.backends().then(render).catch(function (err) {
      var host = document.getElementById('assistantPolicyHost');
      if (host) host.innerHTML = '<div class="ap-error">' + esc(String(err && err.message ? err.message : err)) + '</div>';
    });
  }

  function init() {
    if (!document.getElementById('assistantPolicyHost')) return;
    refresh();
    setInterval(refresh, 15000);
    window.addEventListener('hashchange', function () {
      if (window.location.hash === '#backends') refresh();
    });
    var btn = document.getElementById('assistantPolicyRefresh');
    if (btn) btn.addEventListener('click', refresh);
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();

  window.AssistantPolicy = { refresh: refresh };
})();
