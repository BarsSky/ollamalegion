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

  function option(value, label, current) {
    return '<option value="' + esc(value) + '"' + (String(current) === String(value) ? ' selected' : '') + '>' + esc(label) + '</option>';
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
      var rpInfo = b.runtimePolicy || {};
      var rp = rpInfo.policy || {};
      var tl = rp.toolLoopGuard || null;
      var tlMode = (tl && tl.mode) ? tl.mode : 'default';
      var tlLimit = (tl && tl.limit != null) ? tl.limit : '';
      var cgMode = rp.clientGuidance || 'default';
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
        '<div class="ap-row" data-backend-id="' + esc(b.id) + '" data-assistant-policy="' + esc(policy) + '">' +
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
          '<div class="ap-runtime">' +
            '<div class="ap-runtime-title">' + esc(t('assistant.runtime_policy', null, 'Политики выполнения')) + '</div>' +
            '<div class="ap-runtime-grid">' +
              '<label>' + esc(t('assistant.loop_guard', null, 'R776 loop guard')) +
                ' <select data-rp-mode>' +
                  option('default', t('assistant.default_option', null, 'по умолчанию (env)'), tlMode) +
                  option('on', 'on', tlMode) +
                  option('shadow', 'shadow', tlMode) +
                  option('off', 'off', tlMode) +
                '</select></label>' +
              '<label>' + esc(t('assistant.loop_limit', null, 'лимит')) +
                ' <input type="number" min="1" max="50" data-rp-limit value="' + esc(tlLimit) + '" placeholder="default"></label>' +
              '<label>' + esc(t('assistant.client_guidance', null, 'R456-подсказки')) +
                ' <select data-rp-guidance>' +
                  option('default', t('assistant.default_option', null, 'по умолчанию (env)'), cgMode) +
                  option('on', 'on', cgMode) +
                  option('off', 'off', cgMode) +
                '</select></label>' +
            '</div>' +
            '<div class="ap-actions">' +
              '<button class="btn btn-secondary" data-rp-save="' + esc(b.id) + '" data-admin-only>' +
                esc(t('assistant.save_policy', null, 'Сохранить policy')) +
              '</button>' +
              '<button class="btn btn-secondary" data-rp-reset="' + esc(b.id) + '" data-admin-only>' +
                esc(t('assistant.reset_runtime_policy', null, 'Сбросить R776/подсказки')) +
              '</button>' +
            '</div>' +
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
    var saveButtons = host.querySelectorAll('[data-rp-save]');
    for (var k = 0; k < saveButtons.length; k++) {
      saveButtons[k].addEventListener('click', onRuntimeSave);
    }
    var resetButtons = host.querySelectorAll('[data-rp-reset]');
    for (var m = 0; m < resetButtons.length; m++) {
      resetButtons[m].addEventListener('click', onRuntimeReset);
    }
  }

  function showPolicyError(err) {
    var host = document.getElementById('assistantPolicyHost');
    if (host) host.insertAdjacentHTML('afterbegin', '<div class="ap-error">' + esc(String(err && err.message ? err.message : err)) + '</div>');
  }

  function runtimePolicyRequest(id, payload, btn) {
    if (!id || !window.Api || typeof window.Api.post !== 'function') return;
    btn.disabled = true;
    window.Api.post('/api/v1/backends/' + encodeURIComponent(id) + '/runtime-policy', payload)
      .then(function () { return refresh(); })
      .catch(function (err) { btn.disabled = false; showPolicyError(err); });
  }

  function onRuntimeSave(ev) {
    var btn = ev.currentTarget;
    var id = btn.getAttribute('data-rp-save');
    var row = btn.closest('.ap-row');
    if (!row) return;
    var modeEl = row.querySelector('[data-rp-mode]');
    var limitEl = row.querySelector('[data-rp-limit]');
    var guidanceEl = row.querySelector('[data-rp-guidance]');
    var mode = modeEl ? modeEl.value : 'default';
    var limitRaw = limitEl ? String(limitEl.value || '').trim() : '';
    var guidance = guidanceEl ? guidanceEl.value : 'default';
    var payload = { toolLoopGuard: null, clientGuidance: '' };
    if (mode !== 'default' || limitRaw !== '') {
      if (mode === 'default') {
        showPolicyError(new Error('Выберите режим R776, если задан лимит'));
        return;
      }
      var guard = { mode: mode };
      if (limitRaw !== '') {
        var n = Number(limitRaw);
        if (!isFinite(n) || Math.floor(n) !== n || n < 1 || n > 50) {
          showPolicyError(new Error('Лимит R776 должен быть целым числом 1..50'));
          return;
        }
        guard.limit = n;
      }
      payload.toolLoopGuard = guard;
    }
    if (guidance !== 'default') payload.clientGuidance = guidance;
    runtimePolicyRequest(id, payload, btn);
  }

  function onRuntimeReset(ev) {
    var btn = ev.currentTarget;
    var id = btn.getAttribute('data-rp-reset');
    var row = btn.closest('.ap-row');
    if (!row) return;
    var assistant = row.getAttribute('data-assistant-policy') || 'off';
    // Clear only R776/clientGuidance; preserve the strict assistant bit.
    runtimePolicyRequest(id, { assistantPolicy: assistant }, btn);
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
