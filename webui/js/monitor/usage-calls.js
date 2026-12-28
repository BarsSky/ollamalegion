// js/monitor/usage-calls.js — R1123: активные/завершённые вызовы и накопленный
// расход токенов по клиенту/сессии. Данные приходят в /api/v1/cluster:
// activeRequestList, recentCalls, usageByClient, usageBySession.
//
// Тексты промптов/ответов сюда не входят; показываются только метаданные,
// счётчики токенов и слот плана. Время — локальное; источник токенов
// (estimate/tokenizer/worker) виден в tooltip.

(function() {
  'use strict';

  var MA = window.MonitorApp;

  function T(key, vars) {
    try {
      if (MA && typeof MA.T === 'function') return MA.T(key, vars);
    } catch (e) { /* keep fallback */ }
    return key;
  }

  function esc(v) {
    if (MA && typeof MA.esc === 'function') return MA.esc(v);
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;')
      .replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  }

  function num(n) {
    var v = Number(n) || 0;
    try { return v.toLocaleString(); } catch (e) { return String(v); }
  }

  function shortId(v, n) {
    var s = String(v || '');
    var max = n || 18;
    return s.length > max ? s.slice(0, max - 1) + '…' : s;
  }

  function timeText(v) {
    if (!v || v === '0001-01-01T00:00:00Z') return '—';
    var d = new Date(v);
    if (isNaN(d.getTime())) return esc(v);
    try {
      return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
    } catch (e) { return String(d); }
  }

  function tokenSourceTitle(src) {
    if (!src) return '';
    if (src === 'estimate') return T('monitor.calls.source.estimate');
    if (src === 'tokenizer') return T('monitor.calls.source.tokenizer');
    if (src === 'worker') return T('monitor.calls.source.worker');
    return src;
  }

  function tokensCell(value, src) {
    var n = Number(value) || 0;
    if (n <= 0) return '—';
    var prefix = src === 'estimate' ? '≈' : '';
    var title = tokenSourceTitle(src);
    return '<span' + (title ? ' title="' + esc(title) + '"' : '') + '>' + prefix + num(n) + '</span>';
  }

  function slotText(slot) {
    if (!slot) return '—';
    var cls = slot.class || 'slot';
    return esc(cls) + '#' + esc(slot.slot);
  }

  function windowText(row) {
    var slot = row && row.slot;
    var ctx = slot && Number(slot.ctx) ? Number(slot.ctx) : Number(row && row.requestedNCtx) || 0;
    return ctx > 0 ? num(ctx) : '—';
  }

  function sessionRef(row) {
    var id = (row && (row.sessionId || row.chatId)) || '';
    if (!id) return '—';
    return '<span title="' + esc(id) + '">' + esc(shortId(id, 20)) + '</span>';
  }

  function parentRef(row) {
    var id = row && row.parentSessionId;
    if (!id) return '—';
    return '<span title="' + esc(id) + '">' + esc(shortId(id, 20)) + '</span>';
  }

  function clientText(v) {
    return esc(v || '—');
  }

  function setText(id, value) {
    var el = document.getElementById(id);
    if (el) el.textContent = String(value);
  }

  function emptyRow(cols, text) {
    return '<tr><td colspan="' + cols + '" style="color:var(--text-secondary);text-align:center;padding:16px">' +
      esc(text || T('monitor.common.noData')) + '</td></tr>';
  }

  function renderActive(rows) {
    var body = document.querySelector('#activeCallsTable tbody');
    setText('activeCallsCount', rows.length);
    if (!body) return;
    if (!rows.length) {
      body.innerHTML = emptyRow(11, T('monitor.calls.noActive'));
      return;
    }
    body.innerHTML = rows.map(function(r) {
      var phase = r.phase || '—';
      if (r.stream) phase += ' · SSE';
      return '<tr>' +
        '<td>' + timeText(r.startedAt) + '</td>' +
        '<td>' + clientText(r.clientName) + '</td>' +
        '<td>' + sessionRef(r) + '</td>' +
        '<td>' + parentRef(r) + '</td>' +
        '<td>' + esc(r.model || '—') + '</td>' +
        '<td>' + esc(r.backendId || '—') + '</td>' +
        '<td title="' + esc(r.slot ? JSON.stringify(r.slot) : '') + '">' + slotText(r.slot) + '</td>' +
        '<td class="col-right">' + windowText(r) + '</td>' +
        '<td class="col-right">' + tokensCell(r.promptTokens, r.promptTokensSource) + '</td>' +
        '<td class="col-right">' + (Number(r.outputBudget) > 0 ? num(r.outputBudget) : '—') + '</td>' +
        '<td>' + esc(phase) + '</td>' +
        '</tr>';
    }).join('');
  }

  function renderRecent(rows) {
    var body = document.querySelector('#recentCallsTable tbody');
    setText('recentCallsCount', rows.length);
    if (!body) return;
    if (!rows.length) {
      body.innerHTML = emptyRow(13, T('monitor.calls.noRecent'));
      return;
    }
    var list = rows.slice().reverse(); // свежие сверху
    body.innerHTML = list.map(function(r) {
      var total = Number(r.totalTokens) || ((Number(r.promptTokens) || 0) + (Number(r.completionTokens) || 0));
      var status = Number(r.status) || 0;
      var statusText = status > 0 ? String(status) : '—';
      return '<tr>' +
        '<td>' + timeText(r.finishedAt) + '</td>' +
        '<td>' + clientText(r.clientName) + '</td>' +
        '<td>' + sessionRef(r) + '</td>' +
        '<td>' + parentRef(r) + '</td>' +
        '<td>' + esc(r.model || '—') + '</td>' +
        '<td>' + esc(r.backendId || '—') + '</td>' +
        '<td title="' + esc(r.slot ? JSON.stringify(r.slot) : '') + '">' + slotText(r.slot) + '</td>' +
        '<td class="col-right">' + windowText(r) + '</td>' +
        '<td class="col-right">' + tokensCell(r.promptTokens, r.promptTokensSource) + '</td>' +
        '<td class="col-right">' + tokensCell(r.completionTokens, r.promptTokensSource) + '</td>' +
        '<td class="col-right">' + (total > 0 ? num(total) : '—') + '</td>' +
        '<td>' + esc(statusText) + '</td>' +
        '<td class="col-right">' + (Number(r.durationMs) > 0 ? num(r.durationMs) + ' ms' : '—') + '</td>' +
        '</tr>';
    }).join('');
  }

  function renderUsage(clients, sessions) {
    setText('usageClientCount', clients.length);
    setText('usageSessionCount', sessions.length);
    var cbody = document.querySelector('#usageByClientTable tbody');
    var sbody = document.querySelector('#usageBySessionTable tbody');
    if (cbody) {
      if (!clients.length) cbody.innerHTML = emptyRow(7, T('monitor.calls.noUsage'));
      else cbody.innerHTML = clients.map(function(u) {
        return '<tr>' +
          '<td title="' + esc(u.clientKey || '') + '">' + esc(u.clientName || u.clientKey || '—') + '</td>' +
          '<td>' + esc(u.clientIP || '—') + '</td>' +
          '<td class="col-right">' + num(u.requests) + '</td>' +
          '<td class="col-right">' + num(u.promptTokens) + '</td>' +
          '<td class="col-right">' + num(u.completionTokens) + '</td>' +
          '<td class="col-right">' + num(u.totalTokens) + '</td>' +
          '<td>' + timeText(u.lastSeen) + '</td>' +
          '</tr>';
      }).join('');
    }
    if (sbody) {
      if (!sessions.length) sbody.innerHTML = emptyRow(9, T('monitor.calls.noUsage'));
      else sbody.innerHTML = sessions.map(function(u) {
        var sid = u.sessionId || '';
        var parent = u.parentSessionId || '';
        var chat = u.chatId || '';
        return '<tr>' +
          '<td title="' + esc(sid) + '">' + esc(shortId(sid, 20) || '—') + '</td>' +
          '<td title="' + esc(parent) + '">' + esc(shortId(parent, 20) || '—') + '</td>' +
          '<td title="' + esc(chat) + '">' + esc(shortId(chat, 20) || '—') + '</td>' +
          '<td>' + clientText(u.clientName) + '</td>' +
          '<td class="col-right">' + num(u.requests) + '</td>' +
          '<td class="col-right">' + num(u.promptTokens) + '</td>' +
          '<td class="col-right">' + num(u.completionTokens) + '</td>' +
          '<td class="col-right">' + num(u.totalTokens) + '</td>' +
          '<td>' + timeText(u.lastSeen) + '</td>' +
          '</tr>';
      }).join('');
    }
  }

  function render(data) {
    var cluster = (data && data.cluster) || {};
    renderActive(cluster.activeRequestList || []);
    renderRecent(cluster.recentCalls || []);
    renderUsage(cluster.usageByClient || [], cluster.usageBySession || []);
  }

  window.MonitorUsageCalls = { render: render, renderActive: renderActive };
})();
