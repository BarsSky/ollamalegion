// js/monitor/init.js — Initialization, rebalance, animation loop

(function() {
  'use strict';

  var MA = window.MonitorApp;

  // R910: состояние формы shape владельца. Запрос синхронный (reload может идти
  // минуты), поэтому повторное открытие формы во время ожидания запрещено.
  var ownerShapeTarget = null;
  var ownerShapePending = false;

  function ownerActionToken() {
    try {
      return new URLSearchParams(location.search).get('token')
        || localStorage.getItem('apiToken')
        || (window.WEBUI_CONFIG && window.WEBUI_CONFIG.API_TOKEN)
        || '';
    } catch (e) {
      return '';
    }
  }

  // Save AutoPull config
  window.saveAutoPullConfig = function() {
    if (MA.demoMode) { alert(MA.T('monitor.rebalance.disabled')); return; }
    var enabled = document.getElementById('autoPullEnabled').checked;
    var maxConcurrent = parseInt(document.getElementById('autoPullMaxConcurrent').value) || 2;
    // R106c (2026-10-12): поле Pull Timeout убрано из панели (ожидание идёт по
    // состоянию закачки, а не по таймеру). Значение не задаём — сервер
    // использует своё; читать несуществующий элемент нельзя (был бы TypeError).
    var pullTimeout = '120s';
    var retryCount = parseInt(document.getElementById('autoPullRetryCount').value) || 1;
    // Validate
    if (maxConcurrent < 1) maxConcurrent = 1;
    if (maxConcurrent > 10) maxConcurrent = 10;
    if (retryCount < 0) retryCount = 0;
    if (retryCount > 5) retryCount = 5;
    var cfg = { enabled: enabled, maxConcurrent: maxConcurrent, pullTimeout: pullTimeout, retryCount: retryCount };
    var statusEl = document.getElementById('autoPullSaveStatus');
    if (statusEl) statusEl.style.display = 'none';
    if (typeof window.updateAutoPullConfig === 'function') {
      window.updateAutoPullConfig(cfg).then(function() {
        if (statusEl) {
          statusEl.textContent = MA.T('monitor.autoPull.saved');
          statusEl.style.display = 'inline';
          setTimeout(function() { if (statusEl) statusEl.style.display = 'none'; }, 3000);
        }
        if (typeof window.fetchAll === 'function') window.fetchAll();
      }).catch(function(e) {
        console.error('[monitor] save autopull config failed:', e);
        if (statusEl) {
          statusEl.textContent = '✗ ' + MA.T('monitor.common.error') + ': ' + (e.message || 'Unknown');
          statusEl.style.color = 'var(--danger)';
          statusEl.style.display = 'inline';
          setTimeout(function() { if (statusEl) { statusEl.style.display = 'none'; statusEl.style.color = 'var(--success)'; } }, 5000);
        }
      });
    }
  };

  // AutoPull toggle listener
  document.addEventListener('change', function(e) {
    if (e.target && e.target.id === 'autoPullEnabled') {
      var label = document.getElementById('autoPullEnabledLabel');
      if (label) label.textContent = e.target.checked
        ? (MA.T('monitor.autoPull.on') || 'Вкл')
        : (MA.T('monitor.autoPull.off') || 'Выкл');
    }
  });

  // Rebalance
  //
  // R66c (2026-09-22): кнопка дёргала GET /api/v1/queue/rebalance — такого
  // эндпоинта в балансере НЕТ (есть только /api/v1/queue/stats|details|history),
  // поэтому каждое нажатие давало 404 и alert с ошибкой, а сама балансировка
  // не запускалась. Теперь используется реальный механизм R59:
  //   GET  /api/v1/admin/cluster/autosuggest        — предложения по перекладке
  //   POST /api/v1/admin/cluster/autosuggest/apply  — применить их
  // (см. internal/api/handlers_autosuggest.go).
  function _showRebalanceBanner(text, ok) {
    var c = document.getElementById('alertContainer');
    if (!c) return;
    // R696: контейнер баннеров переехал в fixed-док и по умолчанию скрыт, когда
    // тревог нет. Временное сообщение о перебалансировке обязано показать док,
    // даже если постоянных предупреждений сейчас ноль; после удаления баннера
    // просим док пересчитать видимость по последнему списку тревог.
    if (window.MonitorAlerts) {
      if (typeof window.MonitorAlerts.sync === 'function') window.MonitorAlerts.sync();
      if (typeof window.MonitorAlerts.reveal === 'function') window.MonitorAlerts.reveal();
    }
    var b = document.createElement('div');
    b.className = 'alert-banner';
    b.style.cssText = ok
      ? 'background:rgba(34,197,94,0.08);border:1px solid rgba(34,197,94,0.25);color:var(--success)'
      : 'background:rgba(234,179,8,0.08);border:1px solid rgba(234,179,8,0.25);color:var(--warning)';
    b.innerHTML = '<span>' + (ok ? '✅' : 'ℹ️') + '</span><span></span>';
    b.lastChild.textContent = text; // textContent — без HTML-инъекций из ответа
    c.insertBefore(b, c.firstChild);
    setTimeout(function() {
      if (b.parentNode) b.remove();
      if (window.MonitorAlerts && typeof window.MonitorAlerts.sync === 'function') window.MonitorAlerts.sync();
    }, 6000);
  }

  window.forceRebalance = function() {
    if (MA.demoMode) { alert(MA.T('monitor.rebalance.disabled')); return; }
    var token = new URLSearchParams(location.search).get('token') || localStorage.getItem('apiToken') || '';
    var ctrl = new AbortController();
    var tid = setTimeout(function() { ctrl.abort(); }, 15000);
    var headers = token ? { 'X-API-Token': token } : {};

    fetch(MA.API_BASE + '/api/v1/admin/cluster/autosuggest', {
      headers: headers,
      signal: ctrl.signal
    }).then(function(r) {
      if (!r.ok) throw new Error('autosuggest ' + r.status + ' ' + r.statusText);
      return r.json();
    }).then(function(res) {
      var suggestions = (res && res.suggestions) || [];
      var ids = suggestions.map(function(s) { return s && s.id; }).filter(Boolean);
      if (!ids.length) {
        clearTimeout(tid);
        _showRebalanceBanner(MA.T('monitor.rebalance.nothing') || 'Балансировка не требуется: предложений нет', false);
        return null;
      }
      return fetch(MA.API_BASE + '/api/v1/admin/cluster/autosuggest/apply', {
        method: 'POST',
        headers: Object.assign({ 'Content-Type': 'application/json' }, headers),
        body: JSON.stringify({ suggestion_ids: ids }),
        signal: ctrl.signal
      }).then(function(r2) {
        if (!r2.ok) throw new Error('apply ' + r2.status + ' ' + r2.statusText);
        return r2.json().then(function(body) {
          return { applied: ids.length, body: body };
        });
      });
    }).then(function(out) {
      clearTimeout(tid);
      if (!out) return;
      console.log('[monitor] rebalance applied:', out);
      _showRebalanceBanner(
        (MA.T('monitor.rebalance.success') || 'Rebalance started') + ' (' + out.applied + ')',
        true
      );
      if (typeof window.fetchAll === 'function') window.fetchAll();
    }).catch(function(e) {
      clearTimeout(tid);
      console.error('[monitor] rebalance failed:', e);
      alert(MA.T('monitor.rebalance.error') + e.message);
    });
  };

  // Panel toggle
  window.togglePanel = function(id) {
    document.getElementById(id).classList.toggle('open');
  };

  // R494 (2026-11-12, по архиву стенда A10 ×2): «выровнять окно копии».
  //
  // ПОЧЕМУ ПОДТВЕРЖДЕНИЕ, А НЕ АВТОМАТ. Перезагрузка 27B — это минуты и
  // выгрузка прогретой модели; молчаливое «само поднялось» оператор увидел бы
  // как зависший стенд. Балансер уже проверил, что копия СВОБОДНА (0 сессий,
  // 0 активных) — этим кнопка и безопасна, — но время выбирает человек.
  //
  // ПЕРЕЗАГРУЗКА ИДЁТ ЧЕРЕЗ СУЩЕСТВУЮЩУЮ РУЧКУ
  // POST /api/v1/cluster/models/{name}/reload. Второй дороги загрузки моделей не
  // заводим: у неё был бы свой набор проверок состояния узла (R263) и она
  // разошлась бы с операторской.
  window.alignWindowAction = function(idx) {
    var a = (MA.alignActions || [])[idx];
    if (!a) return;
    if (MA.demoMode) { alert(MA.T('monitor.rebalance.disabled')); return; }
    var q = MA.T('monitor.alert.windowAlignConfirm', {
      model: a.model, backend: a.backendId, target: a.target, current: a.current || 0
    });
    if (typeof window.confirm === 'function' && !window.confirm(q)) return;
    var token = new URLSearchParams(location.search).get('token') || localStorage.getItem('apiToken') || '';
    var ctrl = new AbortController();
    var tid = setTimeout(function() { ctrl.abort(); }, 30000);
    var headers = Object.assign({ 'Content-Type': 'application/json' }, token ? { 'X-API-Token': token } : {});
    fetch(MA.API_BASE + '/api/v1/cluster/models/' + encodeURIComponent(a.model) + '/reload', {
      method: 'POST',
      headers: headers,
      signal: ctrl.signal,
      body: JSON.stringify({
        operation: 'reload',
        backendId: a.backendId,
        contextSize: a.target,
        reason: 'R494 window align'
      })
    }).then(function(r) {
      clearTimeout(tid);
      return r.json().catch(function() { return {}; }).then(function(body) {
        if (!r.ok && !(body && body.deferred)) {
          throw new Error((body && (body.message || body.error)) || (r.status + ' ' + r.statusText));
        }
        return body || {};
      });
    }).then(function(body) {
      var ok = !body.deferred;
      var msg = ok
        ? MA.T('monitor.alert.windowAlignStarted', { backend: a.backendId, target: a.target })
        : MA.T('monitor.alert.windowAlignDeferred', { reason: body.deferredReason || '' });
      _showRebalanceBanner(msg, ok);
      if (typeof window.fetchAll === 'function') window.fetchAll();
    }).catch(function(e) {
      clearTimeout(tid);
      console.error('[monitor] window align failed:', e);
      _showRebalanceBanner(MA.T('monitor.alert.windowAlignFailed', { error: e.message }), false);
    });
  };

  // R910: форма shape владельца. Сам запрос идёт через action=shape ownership
  // API и синхронно ждёт reload (до 5 минут): MonitorApiXhr имеет таймаут 20с,
  // поэтому здесь отдельный fetch с длинным AbortController.
  window.openOwnerShapeModal = function(backendId, model) {
    if (!backendId || !model) return;
    if (MA.demoMode) { alert(MA.T('monitor.rebalance.disabled')); return; }
    if (ownerShapePending) {
      _showRebalanceBanner(MA.T('monitor.ownerShape.pending', {
        model: ownerShapeTarget ? ownerShapeTarget.model : model,
        backend: ownerShapeTarget ? ownerShapeTarget.backendId : backendId
      }), false);
      return;
    }
    ownerShapeTarget = { backendId: backendId, model: model };
    ['ownerShapeBatch', 'ownerShapeGpu', 'ownerShapeKv', 'ownerShapeFlash',
      'ownerShapeMmap', 'ownerShapeAdvanced'].forEach(function(id) {
      var el = document.getElementById(id);
      if (el) el.value = '';
    });
    var targetEl = document.getElementById('ownerShapeTarget');
    if (targetEl) {
      targetEl.textContent = MA.T('monitor.ownerShape.target', {
        model: model, backend: backendId
      });
    }
    var applyBtn = document.getElementById('ownerShapeApply');
    if (applyBtn) applyBtn.disabled = false;
    var modal = document.getElementById('ownerShapeModal');
    if (modal) modal.style.display = 'flex';
    var batchEl = document.getElementById('ownerShapeBatch');
    if (batchEl && typeof batchEl.focus === 'function') batchEl.focus();
  };

  window.closeOwnerShapeModal = function() {
    var modal = document.getElementById('ownerShapeModal');
    if (modal) modal.style.display = 'none';
  };

  window.applyOwnerShapeAction = function() {
    if (!ownerShapeTarget || ownerShapePending) return;
    var target = ownerShapeTarget;
    function field(id) {
      var el = document.getElementById(id);
      return el ? el.value : '';
    }
    var values = {
      batch: field('ownerShapeBatch'),
      gpu: field('ownerShapeGpu'),
      kv: field('ownerShapeKv'),
      flash: field('ownerShapeFlash'),
      mmap: field('ownerShapeMmap'),
      advanced: field('ownerShapeAdvanced')
    };
    var built = typeof MA.buildOwnerShapeOptions === 'function'
      ? MA.buildOwnerShapeOptions(values)
      : { error: 'empty' };
    if (built.error) {
      var errorKeys = {
        batch: 'monitor.ownerShape.error.batch',
        gpu: 'monitor.ownerShape.error.gpu',
        kv: 'monitor.ownerShape.error.kv',
        flash: 'monitor.ownerShape.error.flash',
        mmap: 'monitor.ownerShape.error.mmap',
        advanced: 'monitor.ownerShape.error.advanced',
        empty: 'monitor.ownerShape.error.empty'
      };
      alert(MA.T(errorKeys[built.error] || 'monitor.ownerShape.error.empty'));
      return;
    }
    var q = MA.T('monitor.ownerShape.confirm', {
      model: target.model, backend: target.backendId
    });
    if (typeof window.confirm === 'function' && !window.confirm(q)) return;

    var headers = { 'Content-Type': 'application/json' };
    var token = ownerActionToken();
    if (token) headers['X-API-Token'] = token;
    var ctrl = new AbortController();
    var tid = setTimeout(function() { ctrl.abort(); }, 300000);
    ownerShapePending = true;
    var applyBtn = document.getElementById('ownerShapeApply');
    if (applyBtn) applyBtn.disabled = true;
    _showRebalanceBanner(MA.T('monitor.ownerShape.pending', {
      model: target.model, backend: target.backendId
    }), false);

    fetch(MA.API_BASE + '/api/v1/model-ownership', {
      method: 'POST',
      headers: headers,
      signal: ctrl.signal,
      body: JSON.stringify({
        action: 'shape',
        backendId: target.backendId,
        model: target.model,
        options: built.options
      })
    }).then(function(r) {
      clearTimeout(tid);
      return r.json().catch(function() { return {}; }).then(function(body) {
        if (!r.ok) {
          throw new Error((body && (body.message || body.error)) || (r.status + ' ' + r.statusText));
        }
        return body || {};
      });
    }).then(function() {
      ownerShapePending = false;
      if (applyBtn) applyBtn.disabled = false;
      window.closeOwnerShapeModal();
      _showRebalanceBanner(MA.T('monitor.ownerShape.success', {
        model: target.model, backend: target.backendId
      }), true);
      if (typeof window.fetchAll === 'function') window.fetchAll();
    }).catch(function(e) {
      clearTimeout(tid);
      ownerShapePending = false;
      if (applyBtn) applyBtn.disabled = false;
      console.error('[monitor] owner shape failed:', e);
      _showRebalanceBanner(MA.T('monitor.ownerShape.failed', {
        error: (e && e.message) ? e.message : 'Unknown'
      }), false);
    });
  };

  // R910: ручное назначение/освобождение владельца копии из строки сессии
  // Monitor. Назначение принимает только активный чат этой копии; API
  // отклоняет остальных (chat_not_active), поэтому после ошибки UI просто
  // обновляет снимок. shape открывает форму выше и не использует этот
  // короткий запрос: reload может длиться минуты.
  window.ownerControlAction = function(action, backendId, model, chatKey, chatId) {
    if (!backendId || !model) return;
    if (action === 'shape') {
      if (typeof window.openOwnerShapeModal === 'function') {
        window.openOwnerShapeModal(backendId, model);
      }
      return;
    }
    if (action !== 'assign' && action !== 'release') return;
    if (MA.demoMode) { alert(MA.T('monitor.rebalance.disabled')); return; }
    if (action === 'assign' && !chatKey) return;
    var chatLabel = chatId || chatKey || '?';
    var q = action === 'assign'
      ? MA.T('monitor.sessions.ownerAssignConfirm', { chat: chatLabel, model: model, backend: backendId })
      : MA.T('monitor.sessions.ownerReleaseConfirm', { model: model, backend: backendId });
    if (typeof window.confirm === 'function' && !window.confirm(q)) return;
    if (!window.MonitorApiXhr || typeof window.MonitorApiXhr.post !== 'function') {
      _showRebalanceBanner(MA.T('monitor.sessions.ownerActionFailed', { error: 'API client unavailable' }), false);
      return;
    }
    var payload = { action: action, backendId: backendId, model: model };
    if (action === 'assign') payload.chatKey = chatKey;
    window.MonitorApiXhr.post('/api/v1/model-ownership', payload).then(function() {
      var msg = action === 'assign'
        ? MA.T('monitor.sessions.ownerAssigned', { chat: chatLabel, model: model, backend: backendId })
        : MA.T('monitor.sessions.ownerReleased', { model: model, backend: backendId });
      _showRebalanceBanner(msg, true);
      if (typeof window.fetchAll === 'function') window.fetchAll();
    }).catch(function(e) {
      console.error('[monitor] owner action failed:', e);
      _showRebalanceBanner(
        MA.T('monitor.sessions.ownerActionFailed', { error: (e && e.message) ? e.message : 'Unknown' }),
        false
      );
    });
  };

  // Help modal
  window.toggleHelp = function() {
    var m = document.getElementById('helpModal');
    if (!m) return;
    m.style.display = (m.style.display === 'flex' || m.style.display === '') ? 'none' : 'flex';
  };

  // Animation loop
  // R192 (2026-10-20): цикл анимации не должен умирать от одного исключения.
  //
  // ЖАЛОБА: «монитор подвисает, картинка смазывается, ничего не обновляется».
  // drawTopo/drawConveyor вызываются на каждом кадре; любое исключение внутри
  // (например, из-за временно отсутствующих данных) выбрасывало нас из anim(),
  // и requestAnimationFrame больше НЕ ПЛАНИРОВАЛСЯ — канвас навсегда замирал
  // с последним (недочищенным) кадром. Теперь исключение логируется, а кадр
  // планируется всегда.
  function anim() {
    try {
      if (typeof window.drawTopo === 'function') window.drawTopo();
      if (typeof window.drawConveyor === 'function') window.drawConveyor();
    } catch (err) {
      if (!anim._warned) {
        anim._warned = true;
        console.warn('[monitor] render loop error (further errors suppressed):', err);
      }
    }
    requestAnimationFrame(anim);
  }
  // INIT
  document.documentElement.setAttribute('lang', MA.LANG());
  setTimeout(function() { if (typeof window.updateMonitorTexts === 'function') window.updateMonitorTexts(); }, 100);
  setTimeout(function() { if (typeof window.updateMonitorTexts === 'function') window.updateMonitorTexts(); }, 500);

  // Round 18f: render backend-type switcher IMMEDIATELY at init (не ждём первого fetch).
  // Раньше renderBackendTypeSwitcher() вызывался только из updateUI(), который
  // стартует после fetchAll(). Если fetch падает или долго идёт — switcher пустой.
  // Также рендерим All/Ollama/llama.cpp — раньше было только Ollama/llama.cpp.
  if (typeof window.renderBackendTypeSwitcher === 'function') {
    try { window.renderBackendTypeSwitcher(); } catch (e) { console.warn('[init] switcher:', e); }
  }
  // R909: фильтр таблицы бэкендов (#backendFilter) ранее не был подключён вовсе;
  // setupFilter восстанавливает значение из UIState и сохраняет ввод.
  if (typeof MonitorBackends !== 'undefined' && typeof MonitorBackends.setupFilter === 'function') {
    try { MonitorBackends.setupFilter('backendFilter'); } catch (e) { console.warn('[init] backend filter:', e); }
  }

  MA.timerId = setInterval(window.fetchAllSafe, MA.refreshInterval);
  // A.2: отдельный sparkline-поллер (5s) — не нагружает основной 2s цикл UI.
  if (window.Sparkline && typeof window.Sparkline.startPoller === 'function') {
    window.Sparkline.startPoller();
  }
  anim();
  if (typeof window.fetchAll === 'function') window.fetchAll();
})();
