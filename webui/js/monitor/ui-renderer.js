// js/monitor/ui-renderer.js — UI update and table rendering

(function() {
  'use strict';

  var MA = window.MonitorApp;
  var T = MA.T;

  // =====================================================================
  // R641: панели (изображения, авто-пулл, виртуальные модели) — в
  // ui-renderer-panels.js, он грузится ПЕРЕД этим файлом.
  // =====================================================================

  var panels = window.MonitorUiPanels;
  if (!panels) {
    // Без панелей страница молча потеряет image-раздел и авто-пулл: лучше
    // громкая ошибка в консоли, чем «панели пустые и непонятно почему».
    throw new Error('ui-renderer.js: window.MonitorUiPanels не загружен — проверьте порядок <script> в monitor.html');
  }
  var imageBlockOf = panels.imageBlockOf;
  var imageModelsOf = panels.imageModelsOf;
  var imagePortOf = panels.imagePortOf;
  var isImageBackendType = panels.isImageBackendType;
  var isImageBackend = panels.isImageBackend;
  var imageStateText = panels.imageStateText;
  var imageSizeBytesOf = panels.imageSizeBytesOf;
  var fmtBytesShort = panels.fmtBytesShort;
  var escHtml = panels.escHtml;
  var fmtImageDuration = panels.fmtImageDuration;
  var fmtImageSize = panels.fmtImageSize;
  var fmtImageTime = panels.fmtImageTime;
  var imageRequestStatusText = panels.imageRequestStatusText;
  var imageRequestStatusBadge = panels.imageRequestStatusBadge;
  var updateText = panels.updateText;
  var applyImageRequestsPanelI18n = panels.applyImageRequestsPanelI18n;
  var renderImageRequests = panels.renderImageRequests;
  // R-Media (2026-11-27): строка счётчиков медиа-пула. Тот же принцип, что у
  // image-панели: данные уже лежат в ответе /api/v1/cluster (cluster.media),
  // поэтому панель не делает своего запроса.
  var renderMediaRequests = panels.renderMediaRequests;
  var renderAutoPullPanel = panels.renderAutoPullPanel;
  var renderVirtualModels = panels.renderVirtualModels;
  // R829: причины троттлинга GPU делятся на «железо ограничило частоты» и
  // «карта просто в простое» — второе тревогой не является (см. панель-модуль).
  var splitGpuThrottleReasonsR829 = panels.splitGpuThrottleReasonsR829;

  // R238d: служебные статусы/операции приходят от балансера английскими кодами
  // (healthy/offline/load...). Показываем их переведёнными, а неизвестные —
  // как есть, чтобы поле не превратилось в сырой translation key.
  function backendStatusLabel(s) {
    if (!s) { return ''; }
    var k = 'monitor.backendStatus.' + s;
    var v = T(k);
    return (v && v !== k) ? v : s;
  }
  function opLabel(s) {
    if (!s) { return ''; }
    var k = 'monitor.op.' + s;
    var v = T(k);
    return (v && v !== k) ? v : s;
  }

  // R501 / аудит C-3: одна трактовка вместимости в UI.
  //
  // Балансер присылает ДВА поля: maxConcurrentRequests (вместимость, которую
  // применяет, = effective) и effectiveMaxConcurrentRequests (R83-fix, для
  // баннера «потенциал параллельности не раскрыт»). Приоритет — effective.
  // Ноль/отсутствие НЕ подменяется выдуманным «10»: неизвестная вместимость
  // означает «не знаем», а не «десять слотов».
  function backendCapacityOf(b) {
    if (!b) { return 0; }
    var v = b.effectiveMaxConcurrentRequests;
    if (!(v > 0)) { v = b.maxConcurrentRequests; }
    return (v > 0) ? v : 0;
  }

  // backendLoadRatio — загрузка бэкенда (0..∞). Неизвестная вместимость — 0:
  // бэкенд не считается ни заполненным, ни свободным «по умолчанию».
  function backendLoadRatio(b) {
    var c = backendCapacityOf(b);
    if (!(c > 0)) { return 0; }
    return (b.activeRequests || 0) / c;
  }

  // --- Фильтр по типу бэкенда (R92, 2026-10-09) -------------------------------
  //
  // ЖИВАЯ ЖАЛОБА: «кнопки смены типа бэкенда не отрабатывают и не рисуются
  // правильно». Причина: monitor.html НЕ подключает js/modules/backend-type-filter.js
  // (это модуль страницы настроек: он дёргает Api.updateConfig, вкладки agents/gguf,
  // карточки режимов). Поэтому window.BackendTypeFilter на Monitor — undefined, и
  // renderBackendTypeSwitcher() всегда видел тип «all»: подсветка не переезжала на
  // нажатую кнопку, а данных это не фильтровало (замер: клик llama.cpp →
  // localStorage=llama_cpp, active=['all'], строк таблицы столько же).
  //
  // Теперь состояние фильтра живёт здесь, синхронизируется с localStorage (тот же
  // ключ, что у страницы настроек) и с BackendTypeFilter, если он всё-таки есть.
  var LS_BACKEND_TYPE = 'ollamalegion_backend_type';
  var BACKEND_TYPES = ['ollama', 'llama_cpp', 'image_cpp'];

  function storedBackendType() {
    try {
      var v = localStorage.getItem(LS_BACKEND_TYPE) || '';
      return BACKEND_TYPES.indexOf(v) >= 0 ? v : '';
    } catch (e) {
      return '';
    }
  }

  var monitorBackendType = storedBackendType();

  function currentBackendType() {
    if (window.BackendTypeFilter && typeof window.BackendTypeFilter.getCurrentType === 'function') {
      try {
        var t = window.BackendTypeFilter.getCurrentType() || '';
        if (BACKEND_TYPES.indexOf(t) >= 0) return t;
      } catch (e) { /* модуль настроек может быть в переходном состоянии */ }
    }
    return monitorBackendType;
  }

  // userChoseBackendType — оператор (или страница настроек) уже выбирал тип:
  // ключ есть, даже если он пустой («Все»).
  function userChoseBackendType() {
    try { return localStorage.getItem(LS_BACKEND_TYPE) !== null; } catch (e) { return false; }
  }

  // effectiveMonitorType — тип, который монитор РЕАЛЬНО применяет.
  //
  // R92: подсветка кнопки и фильтр обязаны совпадать. Раньше при отсутствии
  // выбора подсвечивалась «Все», а данные фильтровались серверным
  // effectiveBackendType (в живом замере: активно «Все», а в таблице 2 бэкенда из
  // 4) — ровно то, что оператор описал как «кнопки не рисуются правильно».
  // Теперь при отсутствии выбора подсвечивается тот тип, который пришёл от
  // сервера как доминирующий.
  function effectiveMonitorType(serverEffectiveType) {
    var user = currentBackendType();
    if (user) return user;
    if (userChoseBackendType()) return '';   // оператор явно выбрал «Все»
    // Тип, который применил последний рендер (его же видит и подсветка кнопки —
    // подсветка и данные обязаны совпадать).
    if (typeof MA.monitorEffectiveType === 'string' && MA.monitorEffectiveType) {
      return MA.monitorEffectiveType;
    }
    var server = String(serverEffectiveType || '');
    if (!server) {
      try {
        server = String((MA.lastData && MA.lastData.cluster && MA.lastData.cluster.effectiveBackendType) || '');
      } catch (e) { server = ''; }
    }
    return BACKEND_TYPES.indexOf(server) >= 0 ? server : '';
  }

  // backendTypeOf — тип бэкенда из ответа кластера (у image-воркеров
  // backendType='image_cpp', у текстовых 'llama_cpp'/'ollama').
  function backendTypeOf(b) {
    return String((b && (b.backendType || b.BackendType || b.backend_type || b.type)) || '');
  }

  // matchesBackendType — «Все» (пусто) не фильтрует НИЧЕГО; выбранный тип
  // показывает только свои бэкенды. До правки «llama.cpp» тянул ещё и image_cpp,
  // а «ollama» — image_cpp, поэтому переключение почти не меняло картинку.
  function matchesBackendType(b, type) {
    if (!type) return true;
    return backendTypeOf(b) === type;
  }

  /**
   * aggVRAM — суммарная VRAM кластера БЕЗ двойного счёта по одной физкарте.
   *
   * Берём общий хелпер из monitor-metrics.js (window.MonitorAggregates), потому
   * что сумм по бэкендам в проекте несколько, и они обязаны считать одинаково;
   * локальный fallback нужен на случай старого набора скриптов/кеша, когда
   * monitor-metrics.js ещё не загрузился (порядок defer-скриптов).
   *
   * Почему это вообще нужно: cppworker и imageworker на ОДНОЙ машине читают
   * nvidia-smi одной карты и присылают одинаковые memoryTotal/Used. Наивная
   * сумма давала 16 GB на карте в 8 GB в шапке Monitor и в баннере
   * «VRAM заполнена».
   */
  function aggVRAM(backends) {
    if (window.MonitorAggregates && typeof window.MonitorAggregates.aggregateVRAM === 'function') {
      return window.MonitorAggregates.aggregateVRAM(backends);
    }
    // Fallback: группируем по UUID карт, иначе по имени хоста, и берём максимум
    // в группе (две записи об одной карте не складываем).
    var byGPU = {};
    (Array.isArray(backends) ? backends : []).forEach(function(b) {
      var v = (b && b.vram) || null;
      if (!v || !v.totalGB) return;
      var g = (b && b.gpu) || {};
      var rawUUIDs = g.uuids || g.UUIDs;
      var uuids = Array.isArray(rawUUIDs) ? rawUUIDs.filter(Boolean).sort() : [];
      var key = uuids.length ? 'gpu:' + uuids.join(',') : 'host:' + ((b && (b.host || b.id)) || 'unknown');
      var prev = byGPU[key];
      if (prev) {
        prev.totalGB = Math.max(prev.totalGB, v.totalGB || 0);
        prev.usedGB = Math.max(prev.usedGB, v.usedGB || 0);
      } else {
        byGPU[key] = { totalGB: v.totalGB || 0, usedGB: v.usedGB || 0 };
      }
    });
    var totalGB = 0, usedGB = 0;
    Object.keys(byGPU).forEach(function(k) { totalGB += byGPU[k].totalGB; usedGB += byGPU[k].usedGB; });
    return { totalGB: totalGB, usedGB: usedGB, groups: Object.keys(byGPU).length, deduped: false };
  }


  /** Бейдж типа бэкенда: Utils.getBackendTypeBadge, иначе локальные стили. */
  function backendTypeBadgeHtml(b, bt) {
    if (window.Utils && typeof window.Utils.getBackendTypeBadge === 'function') {
      return window.Utils.getBackendTypeBadge(b);
    }
    if (isImageBackendType(bt)) {
      return ' <span class="badge" style="background:#4ade8020;border:1px solid #4ade80;color:#4ade80;font-size:var(--font-size-xs);padding:0 4px;border-radius:3px">🎨 image.cpp</span>';
    }
    if (bt === 'llama_cpp') {
      return ' <span class="badge" style="background:#ff6d0020;border:1px solid #ff6d00;color:#ff6d00;font-size:var(--font-size-xs);padding:0 4px;border-radius:3px">🦒 llama.cpp</span>';
    }
    if (bt === 'ollama' || !bt) {
      return ' <span class="badge" style="background:#1a73e820;border:1px solid #1a73e8;color:#1a73e8;font-size:var(--font-size-xs);padding:0 4px;border-radius:3px">🦙 Ollama</span>';
    }
    return '';
  }


  /**
   * R83: один упавший рендер не должен убивать всю страницу.
   *
   * До этой правки любое исключение в середине updateUI (как раз ReferenceError
   * выше) выбрасывало управление из функции целиком: терялись ВСЕ панели после
   * упавшей — placement, candidates, virtualModels, диагностика, кластерные
   * ресурсы, таблица бэкендов, диск/сеть, очередь, сессии и топология.
   * Теперь каждая панель изолирована: падает — пишем в консоль и продолжаем.
   */
  function safeRender(name, fn) {
    try {
      fn();
    } catch (e) {
      console.error('[monitor] render ' + name + ' failed:', e);
    }
  }

  /**
   * B-12: Добавляет переключатель backend-типа в заголовок Monitor.
   * Ollama ↔ llama.cpp — синхронизируется с BackendTypeFilter и localStorage.
   */
  function renderBackendTypeSwitcher() {
    var container = document.getElementById('monitorBackendTypeSwitcher');
    if (!container) return;

    // R92: состояние берём из собственного (синхронизированного) значения, а не
    // только из модуля настроек, которого на этой странице нет. Подсвечиваем
    // ФАКТИЧЕСКИ применённый тип (см. effectiveMonitorType).
    var currentType = effectiveMonitorType();

    function btnClass(t) {
      var active = (t === '' && currentType === '') || t === currentType;
      return 'mtype-btn' + (active ? ' active' : '');
    }
    function btnStyle(t) {
      var active = (t === '' && currentType === '') || t === currentType;
      // Подсветка активной кнопки через класс (mtype-btn.active в monitor-app.css)
      // + инлайн как fallback, чтобы состояние было видно даже без CSS.
      return 'font-size:var(--font-size-xs);padding:3px 8px;border-radius:4px;border:1px solid var(--border-color);background:' +
        (active ? 'var(--accent)' : 'var(--bg-secondary)') + ';color:' +
        (active ? '#fff' : 'var(--text-primary)') + ';cursor:pointer;font-weight:600';
    }
    function btn(type, label, title, extra) {
      return '<button type="button" data-type="' + (type || 'all') + '" class="' + btnClass(type) + '"' +
        ' onclick="window.switchBackendType(\'' + (type || 'all') + '\')" style="' + btnStyle(type) + '"' +
        ' title="' + title + '"' + (extra || '') + '>' + label + '</button>';
    }

    // Round 18f: 3-state switcher (All / Ollama / llama.cpp) вместо 2-state.
    // R-Image Phase 5: четвёртое состояние — image.cpp.
    // Кнопки вместо <select> — нагляднее и не зависит от native dropdown.
    container.innerHTML =
      '<div class="monitor-type-switcher" style="display:flex;align-items:center;gap:4px">' +
        '<span style="font-size:var(--font-size-xs);color:var(--text-secondary);font-weight:600;margin-right:4px">' + T('monitor.common.backendType') + '</span>' +
        btn('', T('monitor.common.allBackends'), 'Все бэкенды') +
        btn('ollama', '🦙 Ollama', 'Ollama API') +
        btn('llama_cpp', '🦒 llama.cpp', 'llama.cpp / GGUF') +
        btn('image_cpp', '🎨 image.cpp', 'image.cpp / stable-diffusion.cpp') +
        '<span data-type="counter" class="mtype-counter" style="font-size:var(--font-size-xs);color:var(--text-secondary);margin-left:4px"></span>' +
      '</div>';
    updateSwitcherCounts();
  }

  // updateSwitcherCounts — сколько бэкендов каждого типа в последнем ответе.
  // Оператор сразу видит, есть ли вообще смысл в переключении (и почему пусто).
  function updateSwitcherCounts() {
    var el = document.querySelector('#monitorBackendTypeSwitcher [data-type="counter"]');
    if (!el) return;
    // Защищаемся от отсутствующих lastData/topo: этот рендер вызывается и в
    // урезанных окружениях (тесты), и до первого ответа API.
    var cluster = (MA.lastData && MA.lastData.cluster) || null;
    var bk = (cluster && cluster.backends) || (MA.topo && MA.topo.backends) || [];
    var counts = { ollama: 0, llama_cpp: 0, image_cpp: 0 };
    bk.forEach(function(b) {
      var t = backendTypeOf(b);
      if (counts[t] !== undefined) counts[t]++;
    });
    el.textContent = '🦙' + counts.ollama + ' 🦒' + counts.llama_cpp + ' 🎨' + counts.image_cpp;
  }

  function switchBackendType(type) {
    // Round 18f: нормализуем 'all' → '' для фильтра.
    if (type === 'all' || BACKEND_TYPES.indexOf(type) < 0) type = '';
    monitorBackendType = type;
    try { localStorage.setItem(LS_BACKEND_TYPE, type || ''); } catch (e) { /* private mode */ }
    if (window.BackendTypeFilter && typeof window.BackendTypeFilter.setCurrentType === 'function') {
      try { window.BackendTypeFilter.setCurrentType(type); } catch (e) { /* ignore */ }
    }
    // Re-render switcher buttons (active state changed)
    try { renderBackendTypeSwitcher(); } catch (e) { /* ignore */ }

    // R92: раньше здесь звался MonitorApp.fetchData() — такого метода нет
    // (в api.js функция называется fetchAll), поэтому нажатие не давало НИКАКОЙ
    // видимой реакции до следующего 2-секундного опроса. Теперь сразу
    // перерисовываем из последнего ответа, а если его ещё нет — просим данные.
    try {
      if (MA.lastData && typeof window.updateUI === 'function') {
        window.updateUI(MA.lastData);
      } else if (typeof window.fetchAll === 'function') {
        window.fetchAll();
      }
    } catch (e) { /* ignore */ }
  }

  function renderLoadFeasibility(bk) {
    var body = document.getElementById('feasibilityBody');
    if (!body) return;

    if (!bk || bk.length === 0) {
      body.innerHTML = '<div style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</div>';
      return;
    }

    // Collect per-backend feasibility info from ollama.backendCapacity (Ollama)
    // или llamaCpp.loadedModels + freeSlots (llama.cpp). Round 18f: для llama.cpp
    // бэкенда b.ollama == null, читаем из b.llamaCpp.
    var cards = bk.map(function(b) {
      var isLlamaCpp = (b.backendType || b.BackendType || '') === 'llama_cpp';

      if (isLlamaCpp) {
        // === llama.cpp backend ===
        var lc = b.llamaCpp || b.LlamaCpp || {};
        var loadedModels = Array.isArray(lc.loadedModels) ? lc.loadedModels : [];
        var freeSlots = (lc.freeSlots !== undefined) ? lc.freeSlots
                       : (lc.availableSlots !== undefined) ? lc.availableSlots
                       : 0;
        var maxConcurrent = (lc.maxConcurrentReqs !== undefined) ? lc.maxConcurrentReqs
                           : (b.maxConcurrentRequests || 4);
        // Для llama.cpp «loadable» = сколько ещё моделей может загрузить.
        // Грубая оценка: maxConcurrent - loadedModels.length (cppworker load = slot).
        var loadableCount = Math.max(0, maxConcurrent - loadedModels.length);

        var totalVRAM = b.vram ? b.vram.totalGB : 0;
        var usedVRAM = b.vram ? b.vram.usedGB : 0;
        var freeVRAM = Math.max(0, totalVRAM - usedVRAM) * 1024; // GB → MB

        var fillColor = loadableCount >= 1 ? 'var(--success)' : 'var(--warning)';
        var fillPct = totalVRAM > 0 ? Math.min(100, (usedVRAM / totalVRAM) * 100) : 0;

        // Loaded models: каждый показываем как «✅ loaded»
        var loadableModelsHtml = '';
        if (loadedModels.length > 0) {
          loadableModelsHtml += '<div style="margin-top:6px;font-size:var(--font-size-xs);color:var(--text-secondary)">✅ ' + T('monitor.feasibility.canLoad') + ' (' + loadedModels.length + ')</div>' +
            loadedModels.slice(0, 8).map(function(m) {
              var nm = m.name || m.Name || m;
              var ctx = m.contextLength ? ' C:' + m.contextLength : '';
              return '<span class="badge badge-green" style="font-size:var(--font-size-xs);margin:1px 2px" title="loaded">' + MA.esc(nm) + ctx + '</span>';
            }).join('') + (loadedModels.length > 8 ? ' <span style="font-size:var(--font-size-xs);color:var(--text-secondary)">+' + (loadedModels.length - 8) + '</span>' : '');
        }

        return '<div class="capacity-card" style="min-width:280px;flex:1">' +
          '<h4>' + MA.esc(b.id) + ' 🦒 ' + T('monitor.feasibility.modeLlamaCpp') + '</h4>' +
          // VRAM bar
          '<div style="margin-bottom:6px">' +
            '<div style="display:flex;justify-content:space-between;font-size:var(--font-size-xs);color:var(--text-secondary);margin-bottom:2px">' +
              '<span>' + T('monitor.feasibility.vram') + ' (' + (totalVRAM > 0 ? usedVRAM.toFixed(1) + '/' + totalVRAM.toFixed(0) + 'GB' : '—') + ')</span>' +
              '<span>' + fillPct.toFixed(0) + '%</span>' +
            '</div>' +
            '<div class="bar-track-wide"><div class="bar-fill-wide" style="width:' + fillPct + '%;background:' + fillColor + '"></div></div>' +
          '</div>' +
          // Free VRAM + Loadable count
          '<div style="display:flex;gap:12px;margin-top:6px">' +
            '<div style="flex:1;background:var(--bg-secondary);border-radius:6px;padding:6px 8px;text-align:center">' +
              '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);text-transform:uppercase;letter-spacing:0.5px">' + T('monitor.feasibility.freeVram') + '</div>' +
              '<div style="font-size:var(--font-size-md);font-weight:700;color:' + (freeVRAM > 4096 ? 'var(--success)' : freeVRAM > 1024 ? 'var(--warning)' : 'var(--danger)') + '">' + (freeVRAM > 1024 ? (freeVRAM / 1024).toFixed(1) + 'G' : freeVRAM.toFixed(0) + 'M') + '</div>' +
            '</div>' +
            '<div style="flex:1;background:var(--bg-secondary);border-radius:6px;padding:6px 8px;text-align:center">' +
              '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);text-transform:uppercase;letter-spacing:0.5px">' + T('monitor.feasibility.loadable') + '</div>' +
              '<div style="font-size:var(--font-size-md);font-weight:700;color:' + fillColor + '">' + loadableCount + '</div>' +
            '</div>' +
            '<div style="flex:1;background:var(--bg-secondary);border-radius:6px;padding:6px 8px;text-align:center">' +
              '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);text-transform:uppercase;letter-spacing:0.5px">' + T('monitor.feasibility.loaded') + '</div>' +
              '<div style="font-size:var(--font-size-md);font-weight:700;color:var(--accent)">' + loadedModels.length + '</div>' +
            '</div>' +
          '</div>' +
          (loadableModelsHtml ? '<div style="margin-top:4px">' + loadableModelsHtml + '</div>' : '') +
        '</div>';
      }

      // === Ollama backend ===
      var cap = b.ollama && b.ollama.backendCapacity;
      if (!cap) return null;

      var freeVRAM = cap.freeVram || 0; // MB
      var loadableCount = cap.loadableModelCount || 0;
      var guaranteedVRAM = cap.guaranteedVram || 0;
      var mode = cap.mode || 'gpu';
      var availableModels = cap.availableModels || [];

      // Total VRAM in GB for display
      var totalVRAM = b.vram ? b.vram.totalGB : 0;
      var usedVRAM = b.vram ? b.vram.usedGB : 0;

      // Color based on free VRAM / loadable models
      var fillColor = loadableCount >= 3 ? 'var(--success)' : loadableCount >= 1 ? 'var(--warning)' : 'var(--danger)';
      var fillPct = totalVRAM > 0 ? Math.min(100, (usedVRAM / totalVRAM) * 100) : 0;

      // Render available models that can be loaded
      var loadableModelsHtml = '';
      if (availableModels.length > 0) {
        var canLoad = availableModels.filter(function(m) { return m.canLoad; });
        var cannotLoad = availableModels.filter(function(m) { return !m.canLoad; });

        if (canLoad.length > 0) {
          loadableModelsHtml += '<div style="margin-top:6px;font-size:var(--font-size-xs);color:var(--text-secondary)">✅ ' + T('monitor.feasibility.canLoad') + '</div>' +
            canLoad.slice(0, 8).map(function(m) {
              var vramMB = m.estimatedVram || m.vramUsage || 0;
              return '<span class="badge badge-green" style="font-size:var(--font-size-xs);margin:1px 2px" title="~' + vramMB + 'MB VRAM">' + MA.esc(m.name) + '</span>';
            }).join('') + (canLoad.length > 8 ? ' <span style="font-size:var(--font-size-xs);color:var(--text-secondary)">+' + (canLoad.length - 8) + '</span>' : '');
        }
        if (cannotLoad.length > 0) {
          loadableModelsHtml += '<div style="margin-top:4px;font-size:var(--font-size-xs);color:var(--text-secondary)">❌ ' + T('monitor.feasibility.cannotLoad') + '</div>' +
            cannotLoad.slice(0, 5).map(function(m) {
              var vramMB = m.estimatedVram || m.vramUsage || 0;
              return '<span class="badge badge-red" style="font-size:var(--font-size-xs);margin:1px 2px" title="~' + vramMB + 'MB VRAM">' + MA.esc(m.name) + '</span>';
            }).join('') + (cannotLoad.length > 5 ? ' <span style="font-size:var(--font-size-xs);color:var(--text-secondary)">+' + (cannotLoad.length - 5) + '</span>' : '');
        }
      }

      return '<div class="capacity-card" style="min-width:280px;flex:1">' +
        '<h4>' + MA.esc(b.id) + (mode === 'cpu' ? ' 🖥️ ' + T('monitor.feasibility.modeCpu') : ' 🎮 ' + T('monitor.feasibility.modeGpu')) + '</h4>' +
        // VRAM bar
        '<div style="margin-bottom:6px">' +
          '<div style="display:flex;justify-content:space-between;font-size:var(--font-size-xs);color:var(--text-secondary);margin-bottom:2px">' +
            '<span>' + T('monitor.feasibility.vram') + ' (' + (totalVRAM > 0 ? usedVRAM.toFixed(1) + '/' + totalVRAM.toFixed(0) + 'GB' : '—') + ')</span>' +
            '<span>' + fillPct.toFixed(0) + '%</span>' +
          '</div>' +
          '<div class="bar-track-wide"><div class="bar-fill-wide" style="width:' + fillPct + '%;background:' + fillColor + '"></div></div>' +
        '</div>' +
        // Free VRAM + Loadable count
        '<div style="display:flex;gap:12px;margin-top:6px">' +
          '<div style="flex:1;background:var(--bg-secondary);border-radius:6px;padding:6px 8px;text-align:center">' +
            '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);text-transform:uppercase;letter-spacing:0.5px">' + T('monitor.feasibility.freeVram') + '</div>' +
            '<div style="font-size:var(--font-size-md);font-weight:700;color:' + (freeVRAM > 4096 ? 'var(--success)' : freeVRAM > 1024 ? 'var(--warning)' : 'var(--danger)') + '">' + (freeVRAM > 1024 ? (freeVRAM / 1024).toFixed(1) + 'G' : freeVRAM + 'M') + '</div>' +
          '</div>' +
          '<div style="flex:1;background:var(--bg-secondary);border-radius:6px;padding:6px 8px;text-align:center">' +
            '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);text-transform:uppercase;letter-spacing:0.5px">' + T('monitor.feasibility.loadable') + '</div>' +
            '<div style="font-size:var(--font-size-md);font-weight:700;color:' + fillColor + '">' + loadableCount + '</div>' +
          '</div>' +
          '<div style="flex:1;background:var(--bg-secondary);border-radius:6px;padding:6px 8px;text-align:center">' +
            '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);text-transform:uppercase;letter-spacing:0.5px">' + T('monitor.feasibility.available') + '</div>' +
            '<div style="font-size:var(--font-size-md);font-weight:700;color:var(--accent)">' + availableModels.length + '</div>' +
          '</div>' +
        '</div>' +
        // Loadable / Non-loadable models
        (loadableModelsHtml ? '<div style="margin-top:4px">' + loadableModelsHtml + '</div>' : '') +
      '</div>';
    }).filter(function(c) { return c !== null; });

    if (cards.length === 0) {
      body.innerHTML = '<div style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.feasibility.noCapacity') + '</div>';
      return;
    }

    body.innerHTML = '<div style="display:flex;flex-wrap:wrap;gap:10px">' + cards.join('') + '</div>';
  }

  function updateUI(data) {
    if (!data || !data.cluster) {
      ['statRate','statRPSCluster','statActive','statPending','statProcessing','statSessions','statBackends','statVRAM','statModelsLoaded'].forEach(function(id) {
        document.getElementById(id).textContent = id === 'statVRAM' ? '—' : '0';
      });
      MA.lastTotalRequests = 0;
      MA.requestRate = 0;
      // R-Image Phase 8: кластера нет -> прячем панель image-запросов, иначе на
      // экране остались бы счётчики прошлого успешного опроса.
      var ip = document.getElementById('panelImageRequests');
      if (ip) ip.style.display = 'none';
      // R-Media: кластера нет -> прячем и строку счётчиков медиа (иначе на
      // экране остались бы числа прошлого успешного опроса).
      var mp = document.getElementById('panelMediaRequests');
      if (mp) mp.style.display = 'none';
      if (typeof window.setConnStatus === 'function') window.setConnStatus(T('monitor.status.idle'), 'green');
      return;
    }

    var adapt = function(b) {
      if (!b) return b;
      if (b.activeRequests !== undefined && b.vram !== undefined) {
        // R-Image Phase 5: у "полного" бэкенда (cluster уже отдал
        // activeRequests/vram) модели image-воркера всё равно лежат только в
        // backend.image.models, а тип может прийти в другой форме (image.cpp).
        // Без этой ветки колонка Models оставалась пустой, а фильтр по типу
        // "image.cpp" не находил бэкенд.
        var fullImg = b.image || b.Image || {};
        var patch = {};
        if (!b.models && Array.isArray(fullImg.models) && fullImg.models.length) {
          patch.models = fullImg.models.map(function (m) { return m.name || m.Name || m; });
        }
        if (window.Utils && typeof window.Utils.normalizeBackendType === 'function') {
          var normBt = window.Utils.normalizeBackendType(b.backendType || b.BackendType || b.type || b.Type || '');
          if (normBt && normBt !== b.backendType) patch.backendType = normBt;
        }
        return Object.keys(patch).length ? Object.assign({}, b, patch) : b;
      }
      var o = b.ollama || b.Ollama || {};
      // Round 18f: для llama.cpp бэкендов читаем из b.llamaCpp (cppworker poller).
      // balancer НЕ выставляет b.ollama.activeRequests для llama.cpp, поэтому
      // stats bar (statActive/statRate/statRPSCluster) показывал «—». Теперь
      // fallback на b.llamaCpp для всех полей.
      var lc = b.llamaCpp || b.LlamaCpp || {};
      // R-Image Phase 5: image-воркер отдаёт свой блок метрик (state,
      // currentModel, vramFreeMb/vramTotalMb, models[]) в backend.image.
      var img = b.image || b.Image || {};
      var g = b.gpu || b.GPU || {}, s = b.system || b.System || {};
      var sr = (b.status || b.Status || '').toString().toLowerCase();
      var sm = { healthy: 'active', active: 'active', ready: 'ready', unhealthy: 'error', offline: 'offline', starting: 'starting', ollama_unavailable: 'ollama_unavailable' };
      // Active requests / RPS — fallback llama.cpp → ollama → 0.
      var activeReq = b.activeRequests;
      if (activeReq === undefined) activeReq = lc.activeRequests !== undefined ? lc.activeRequests : (o.activeRequests || 0);
      // Models list — для llama.cpp берём из loadedModels.
      // R-Image Phase 5: у image-бэкенда ни runningModels, ни loadedModels -
      // модели лежат в backend.image.models. Без этой ветки Monitor показывал
      // 0 моделей у image-бэкенда с загруженной SD-моделью.
      var models = b.models;
      if (!models) {
        if (Array.isArray(img.models) && img.models.length) {
          models = img.models.map(function (m) { return m.name || m.Name || m; });
        } else if (Array.isArray(lc.loadedModels) && lc.loadedModels.length) {
          models = lc.loadedModels.map(function (m) { return m.name || m.Name || m; });
        } else {
          models = (o.runningModels || []).map(function (m) { return m.name || m; });
        }
      }
      // UUID физических карт — по ним Monitor понимает, что несколько бэкендов
      // видят ОДНУ видеокарту, и не удваивает её память. Нормализуем к
      // lowerCamelCase независимо от регистра исходного JSON.
      g = Object.assign({}, g);
      if (g.uuids === undefined && g.UUIDs !== undefined) g.uuids = g.UUIDs;
      if (g.uuids === undefined && g.Uuids !== undefined) g.uuids = g.Uuids;

      return Object.assign({}, b, {
        id: b.id || b.ID,
        status: sm[sr] || sr || 'unknown',
        score: b.score !== undefined ? b.score : (b.Score !== undefined ? b.Score : 50),
        activeRequests: activeReq,
        maxConcurrentRequests: b.maxConcurrentRequests !== undefined ? b.maxConcurrentRequests : (lc.maxConcurrentReqs || lc.maxConcurrentRequests || o.maxConcurrentRequests || 10),
        models: models,
        // R-Image Phase 5: нормализуем тип (image.cpp/imagecpp -> image_cpp),
        // иначе бейдж типа и фильтр по типу не узнают image-бэкенд.
        backendType: (window.Utils && typeof window.Utils.normalizeBackendType === 'function')
          ? window.Utils.normalizeBackendType(b.backendType || b.BackendType || b.type || b.Type || '')
          : (b.backendType || b.BackendType || b.type || b.Type || ''),
        // Round 18f: rps / avgResponseTime — fallback llama.cpp → ollama.
        rps: b.rps !== undefined ? b.rps : (lc.requestsPerSecond !== undefined ? lc.requestsPerSecond : (o.requestsPerSecond || 0)),
        avgResponseTime: b.avgResponseTime !== undefined ? b.avgResponseTime : (lc.avgResponseTime !== undefined ? lc.avgResponseTime : (o.avgResponseTime || 0)),
        freeSlots: b.freeSlots !== undefined ? b.freeSlots : (lc.freeSlots !== undefined ? lc.freeSlots : null),
        vram: b.vram || {
          totalGB: (g.memoryTotal || g.MemoryTotal || 0) / 1024,
          usedGB: (g.memoryUsed || g.MemoryUsed || 0) / 1024,
          usagePercent: (g.memoryTotal || g.MemoryTotal || 0) > 0 ? (g.memoryUsed || g.MemoryUsed || 0) / (g.memoryTotal || g.MemoryTotal || 1) * 100 : 0
        },
        memoryUsagePercent: b.memoryUsagePercent || (function() {
          var t = s.memoryTotal || s.MemoryTotal || 0, u = s.memoryUsed || s.MemoryUsed || 0;
          return t > 0 ? u / t * 100 : 0;
        })(),
        gpu: g, system: s, ollama: o, llamaCpp: lc, image: img
      });
    };

    if (data.cluster && data.cluster.backends) data.cluster.backends = data.cluster.backends.map(adapt);
    if (data.cluster && data.cluster.backendMetrics) data.cluster.backendMetrics = data.cluster.backendMetrics.map(adapt);

    var bk = MA.stableBackendOrder(data.cluster.backends || []);

    // Фильтрация бэкендов по effectiveBackendType (клиентский fallback)
    // Если effectiveBackendType задан — оставляем только бэкенды этого типа
    // R92: раньше здесь был только localStorage, а «Все» (пустая строка) не
    // отменяло серверный effectiveBackendType. Теперь тип, который РЕАЛЬНО
    // применяется, считает одна функция — effectiveMonitorType(); она же
    // подсвечивает кнопку (подсветка и данные не могут разъехаться).
    var effType = effectiveMonitorType(data.cluster.effectiveBackendType);
    MA.monitorEffectiveType = effType;
    if (effType) {
      bk = bk.filter(function(b) { return matchesBackendType(b, effType); });
    }

    // Сохраняем backendEngine глобально для использования в бейджах и топологии
    MA.backendEngine = data.cluster.backendEngine || 'ollama_api';
    MA.effectiveBackendType = data.cluster.effectiveBackendType || '';
    // R757: порог температуры GPU — из того же ответа /api/v1/cluster, что и
    // строки таблицы. Без него температура рисовалась бы без оценки «горячо ли».
    clusterGpuMaxTemp = Number(data.cluster.gpuMaxTemp) || 0;
    var q = data.queueDetails || {};
    var rawSs = (data.sessions && data.sessions.sessions) || [];
    var recentClients = data.cluster.recentClients || [];
    var warmingUpModels = data.cluster.warmingUpModels || [];
    // R238b: «фактовый» режим конвейера включаем ТОЛЬКО для демо-ответа
    // (cluster.demo === true). В живом балансере этих массивов нет, и раньше
    // `data.cluster.recentRequests || []` давал пустой [], который всё равно
    // включал demoLifecycle: живой монитор терял случайные частицы топологии и
    // discovery, а частиц ответа не получал (событий-то нет).
    var lcPayload = (MA && typeof MA.lifecyclePayload === 'function')
      ? MA.lifecyclePayload(data.cluster)
      : { recentRequests: data.cluster.demo ? (data.cluster.recentRequests || []) : null,
          recentResponses: data.cluster.demo ? (data.cluster.recentResponses || []) : null };
    var recentRequests = lcPayload.recentRequests;
    var recentResponses = lcPayload.recentResponses;
    var act = bk.reduce(function(s, b) { return s + (b.activeRequests || 0); }, 0);
    // Защита от пустого блока клиентов: если есть активные запросы, но сессии пусты,
    // создаём синтетические сессии для отображения на топологии
    var ss = [].concat(rawSs);
    if (rawSs.length === 0 && act > 0) {
      ss = ss.concat(bk.filter(function(b) { return b.activeRequests > 0; }).map(function(b) {
        return {
          id: 'active-' + b.id,
          clientName: T('monitor.synthetic.activeRequest'),
          clientIP: '—',
          model: (b.models && b.models[0]) || '?',
          backendId: b.id,
          requestCount: b.activeRequests,
          lastRequestAt: new Date().toISOString()
        };
      }));
    }
    // Synthetic sessions для RecentClients без сессии (например, при /api/tags)
    // R1108: ключ — clientIP+clientName, а не один clientName: разные IP с
    // одинаковым UA не должны скрывать друг друга. Активность и фаза берутся
    // из in-flight реестра, чтобы non-stream запрос не выглядел idle.
    var existingClients = {};
    ss.forEach(function(s) {
      existingClients[(s.clientIP || '') + '|' + (s.clientName || '')] = true;
    });
    recentClients.forEach(function(rc) {
      // R1253: probes like `GET /api/tags` have no model. They are recorded in
      // recentClients (recordRecentClient runs for every HTTP request), but a
      // topology tile with an empty model is noise next to the real client.
      if (!rc.model) return;
      var clientKey = (rc.clientIP || '') + '|' + (rc.clientName || '');
      if (!existingClients[clientKey]) {
        existingClients[clientKey] = true;
        ss.push({
          id: 'rc-' + rc.clientName + '-' + rc.clientIP,
          clientName: rc.clientName,
          clientIP: rc.clientIP,
          model: rc.model || '-',
          backendId: null,
          requestCount: rc.requestCount || 1,
          lastRequestAt: rc.lastRequestAt || new Date().toISOString(),
          hasActiveStream: !!rc.isStreamActive,
          activeRequests: Number(rc.activeRequests) || 0,
          activeStreams: Number(rc.activeStreams) || 0,
          phase: ''
        });
      }
    });
    // R1253: the unified queue has no legacy `processing_count`, so the old
    // fallback always rendered "Processing 0". When queueDetails has no
    // processing count, activeInference requests are the processing requests.
    var pend = q.pending_count || 0, proc = Number(q.processing_count) || 0;
    if (proc === 0 && act > 0) proc = act;
    // Дедуп по физической GPU (см. MonitorAggregates.aggregateVRAM): несколько
    // бэкендов одной машины читают nvidia-smi ОДНОЙ карты, и наивная сумма
    // показывала удвоенную память (16 GB на карте 8 GB).
    var vramAgg = aggVRAM(bk);
    var totV = vramAgg.totalGB;
    var usdV = vramAgg.usedGB;
    var tml = bk.reduce(function(s, b) { return s + ((b.models || []).length); }, 0);

    document.getElementById('statBackends').textContent = bk.length;
    document.getElementById('statActive').textContent = act;
    document.getElementById('statPending').textContent = pend;
    document.getElementById('statProcessing').textContent = proc;
    document.getElementById('statSessions').textContent = ss.length;

    var now = Date.now(), dt = (now - MA.lastTime) / 1000;
    var tr = data.cluster.totalRequests || 0;
    // Защита от first-frame spike: первый вызов только сохраняет значения, не вычисляя RPS
    if (!MA._rpsInitialized) {
      MA.requestRate = 0;
      MA._rpsInitialized = true;
    } else {
      MA.requestRate = Math.max(0, dt > 0.1 ? (tr - MA.lastTotalRequests) / dt : 0);
    }
    MA.lastTotalRequests = tr;
    MA.lastTime = now;

    // R1253: low-traffic rates such as 0.0167 req/s were rounded to "0.0" by
    // toFixed(1), making the monitor look dead. Keep two decimals below 1.
    var rateTextR1253 = function(v) {
      var n = Number(v) || 0;
      if (n <= 0) return '0';
      return n < 1 ? n.toFixed(2) : n.toFixed(1);
    };
    var rateForHeader = MA.requestRate;
    if (rateForHeader <= 0 && Number(data.cluster.rps) > 0) rateForHeader = Number(data.cluster.rps);
    document.getElementById('statRate').textContent = rateTextR1253(rateForHeader);
    document.getElementById('statRPSCluster').textContent = rateTextR1253(data.cluster.rps);
    document.getElementById('statVRAM').textContent = totV > 0 ? usdV.toFixed(1) + '/' + totV.toFixed(0) + 'G' : '—';
    document.getElementById('statModelsLoaded').textContent = tml;

    if (ss.length === 0 && act === 0 && pend === 0 && proc === 0) {
      document.getElementById('statusDot').className = 'dot';
      if (typeof window.setConnStatus === 'function') window.setConnStatus(T('monitor.status.idle'), 'green');
    }

    // Round 18f: hide Ollama-specific panels if no Ollama backends present.
    // Auto-Pull / Virtual Models — специфичны для Ollama workflow.
    // Если в кластере только llama.cpp — панели бесполезны, скрываем.
    //
    // R83: каждый рендер изолирован через safeRender — см. её комментарий.
    safeRender('hideOllamaOnlyPanels', function() { hideOllamaOnlyPanels(bk); });

    safeRender('autoPullPanel', function() { renderAutoPullPanel(data.autoPullConfig || null, data.autoPullStatus || null); });
    safeRender('modelOps', function() { renderModelOps(data.modelOps || null); });
    safeRender('dispatchStats', function() { renderDispatchStats(data.queueStats || {}); });
    safeRender('admissionStats', function() { renderAdmissionStats(data.queueStats || {}); });
    safeRender('placementPolicy', function() { renderPlacementPolicy(data.placement || {}); });
    safeRender('candidateBackends', function() { renderCandidateBackends(data.candidates || null); });
    safeRender('virtualModels', function() { renderVirtualModels(data.virtualModels || null); });
    safeRender('diagnose', function() { diagnose(data); });
    safeRender('clusterResources', function() { renderClusterResources(bk); });
    safeRender('modelsInMemory', function() { renderModelsInMemory(bk, ss); });
    safeRender('backends', function() { renderBackends(bk, data.modelOps || null); });
    // R-Image Phase 8: панель запросов к image-бэкендам. Передаём уже
    // отфильтрованный bk — если пользователь отфильтровал страницу по типу без
    // image-бэкендов, панель скроется вместе с их строками в таблице.
    safeRender('imageRequests', function() { renderImageRequests(data, bk); });
    // R-Media (2026-11-27): строка счётчиков медиа-запросов (total/ok/failed/
    // rejected) и числа удерживаемых локов карт. Панель скрывается сама, если
    // в кластере нет media_gen.
    safeRender('mediaRequests', function() { renderMediaRequests(data, bk); });
    // Добавляем бейджи типа бэкенда после рендера таблиц
    safeRender('backendTypeBadges', function() {
      if (window.BackendTypeBadges) {
          BackendTypeBadges.enhanceBackendsTable();
      }
    });
    // Round 32 #4 (2026-08-10): bind delegated click handler для inline Unload buttons
    // в таблице backends. handler attached ОДИН раз (через _ggufUnloadBound флаг)
    // чтобы не утекали listeners при каждом refresh'е таблицы.
    safeRender('bindUnloadHandlers', function() { bindUnloadHandlers(); });
    safeRender('diskNetwork', function() { renderDiskNetwork(bk); });
    // B-12: Render backend type switcher on first load
    safeRender('backendTypeSwitcher', function() { renderBackendTypeSwitcher(); });
    safeRender('loadFeasibility', function() { renderLoadFeasibility(bk); });
    safeRender('queue', function() { renderQueue(q); });
    safeRender('sessions', function() { renderSessions(ss); });
    safeRender('usageCalls', function() {
      if (window.MonitorUsageCalls && typeof window.MonitorUsageCalls.render === 'function') {
        window.MonitorUsageCalls.render(data);
      }
    });
    safeRender('topology', function() {
      if (typeof window.updateTopology === 'function') window.updateTopology(bk, ss, q, recentClients, warmingUpModels, recentRequests, recentResponses);
    });
  }

  // =====================================================================
  // R696 (2026-11-23): ПРЕДУПРЕЖДЕНИЯ — ВНЕ ПОТОКА И БЕЗ ДУБЛИКАТОВ.
  //
  // ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «из-за сообщений, помеченных красным шрифтом,
  // область, в которой отображается монитор, начинает уменьшаться — это
  // неудобно». Замер r695 (CDP, 1280x900): .topo-viewport 245.5px при 0
  // сообщениях, 205px при 1, 196.5px при 5 и 20 — при том, что сами
  // предупреждения оператору нужны. Причина: #alertContainer стоял в потоке
  // между полотном топологии и панелями, и каждый баннер отнимал высоту у
  // монитора. Вторая причина: список не схлопывал повторы — 20 застрявших
  // запросов одной модели давали 20 одинаковых строк.
  //
  // Теперь (1) док #alertDock позиционирован fixed (css/monitor-app.css) и в
  // layout не участвует вообще; (2) у каждой тревоги есть КЛЮЧ, одинаковые
  // ключи сливаются в один баннер со счётчиком «×N» — одно сообщение на
  // бэкенд, а не по одному на запрос; (3) переполнение скроллится внутри
  // дока; (4) свернуть/развернуть может оператор, состояние переживает
  // обновление данных (иначе следующий опрос разворачивал бы панель обратно).
  // =====================================================================

  // pushAlert — добавить тревогу или увеличить счётчик уже добавленной.
  // Ключ обязателен: без него «одно сообщение на бэкенд» не гарантируется.
  function pushAlert(list, alert, key) {
    var k = key || alert.text;
    for (var i = 0; i < list.length; i++) {
      if (list[i].key === k) {
        list[i].count++;
        return list[i];
      }
    }
    alert.key = k;
    alert.count = 1;
    list.push(alert);
    return alert;
  }

  // Состояние дока — модульное, а не в DOM: перерисовка списка на каждом
  // опросе не должна терять выбор оператора.
  var alertsCollapsed = false;
  var lastAlerts = [];

  function alertDockEls() {
    return {
      dock: document.getElementById('alertDock'),
      list: document.getElementById('alertContainer'),
      toggle: document.getElementById('alertDockToggle'),
      icon: document.getElementById('alertDockIcon'),
      count: document.getElementById('alertDockCount')
    };
  }

  // placeAlertDock — позиция дока и предел высоты списка по ФАКТИЧЕСКИМ
  // прямоугольникам, а не по магическим числам.
  //
  // ЗАЧЕМ. Шапка монитора в iframe переносится: на 1280x900 она занимает 120px,
  // а не 52. Фиксированные top:62px накрыли бы её кнопки (пауза, язык, справка)
  // — оператор не смог бы нажать их, не свернув предупреждения. Поэтому док
  // ставится сразу ПОД шапкой, а список ограничивается высотой полотна
  // топологии: док не заходит ни на полосу статистики, ни на заголовки панелей
  // (у них справа кнопка-шеврон). Никакой геометрии самого монитора это не
  // меняет: док вне потока, его высота в layout не участвует.
  function placeAlertDock() {
    var el = alertDockEls();
    if (!el.dock || !el.dock.style) return;
    var top = 62;
    var header = document.querySelector('header');
    if (header && typeof header.getBoundingClientRect === 'function') {
      var hr = header.getBoundingClientRect();
      if (hr && hr.height > 0) top = Math.round(hr.bottom + 8);
    }
    el.dock.style.top = top + 'px';
    var viewport = document.querySelector('.topo-viewport');
    if (el.list && el.list.style && viewport && typeof viewport.getBoundingClientRect === 'function') {
      var vr = viewport.getBoundingClientRect();
      // 48px — кнопка-счётчик, зазор и поле списка. Меньше 96px делать нельзя:
      // предупреждение должно оставаться читаемым.
      var avail = Math.round(vr.bottom - top - 48);
      if (avail > 0) el.list.style.maxHeight = Math.max(96, avail) + 'px';
    }
  }
  if (window.addEventListener) {
    window.addEventListener('resize', function() { placeAlertDock(); });
  }

  // syncAlertDock — привести кнопку-счётчик и видимость дока к списку тревог.
  // Никакой геометрии монитора здесь не меняется: док вне потока.
  function syncAlertDock(alerts) {
    var el = alertDockEls();
    if (!el.dock || !el.list) return;
    var has = alerts && alerts.length > 0;
    el.dock.hidden = !has;
    el.list.hidden = has && alertsCollapsed;
    if (el.toggle) {
      el.toggle.hidden = !has;
      el.toggle.setAttribute('aria-expanded', (has && alertsCollapsed) ? 'false' : 'true');
      var label = T('monitor.alerts.toggle');
      el.toggle.setAttribute('aria-label', label);
      el.toggle.title = label;
    }
    if (has) placeAlertDock();
    if (!has) return;
    var red = false;
    for (var i = 0; i < alerts.length; i++) {
      if (alerts[i].level === 'red') { red = true; break; }
    }
    if (el.icon) el.icon.textContent = red ? '❌' : '⚠️';
    if (el.count) el.count.textContent = String(alerts.length);
  }

  function renderAlerts(alerts) {
    lastAlerts = alerts || [];
    var list = document.getElementById('alertContainer');
    if (list) {
      var html = lastAlerts.map(function(a) {
        var btn = '';
        if (a.action === 'rebalance') {
          btn = '<button onclick="forceRebalance()" style="margin-left:8px;padding:2px 8px;font-size:var(--font-size-xs);background:var(--danger);color:#fff;border:none;border-radius:4px;cursor:pointer">' + T('monitor.alert.rebalance') + '</button>';
        } else if (a.action === 'windowAlign') {
          btn = '<button onclick="alignWindowAction(' + Number(a.idx) + ')" style="margin-left:8px;padding:2px 8px;font-size:var(--font-size-xs);background:var(--warning);color:#fff;border:none;border-radius:4px;cursor:pointer">' + T('monitor.alert.windowAlignButton') + '</button>';
        }
        // Счётчик «×N» — сколько повторов схлопнуто в этот баннер (R696).
        var cnt = (a.count > 1)
          ? '<span class="alert-banner-count" title="' + MA.esc(T('monitor.alerts.merged', { count: a.count })) + '">×' + a.count + '</span>'
          : '';
        return '<div class="alert-banner alert-' + a.level + '" role="listitem">' +
          '<span class="alert-banner-icon" aria-hidden="true">' + (a.level === 'red' ? '❌' : '⚠️') + '</span>' +
          '<span class="alert-banner-text">' + MA.esc(a.text) + '</span>' + cnt + btn +
          '</div>';
      }).join('');
      // Перерисовываем только при РЕАЛЬНОМ изменении: иначе каждые 2 с
      // пересоздавались бы кнопки внутри баннеров (фокус терялся) и
      // aria-live=polite переобъявлял бы весь список на каждом опросе.
      if (list.innerHTML !== html) list.innerHTML = html;
    }
    syncAlertDock(lastAlerts);
  }

  // Публичный (для тестов и для временных баннеров init.js) интерфейс дока.
  window.MonitorAlerts = {
    toggle: function() {
      var el = alertDockEls();
      if (!el.dock || el.dock.hidden) return;
      alertsCollapsed = !alertsCollapsed;
      syncAlertDock(lastAlerts);
    },
    isCollapsed: function() { return alertsCollapsed; },
    reveal: function() {
      var el = alertDockEls();
      if (!el.dock) return;
      el.dock.hidden = false;
      // Временное сообщение (перебалансировка) показываем даже в свёрнутом
      // доке: иначе нажатие кнопки выглядело бы «ничего не произошло».
      if (el.list) el.list.hidden = false;
      if (el.toggle) el.toggle.hidden = false;
    },
    sync: function() { syncAlertDock(lastAlerts); },
    count: function() { return lastAlerts.length; }
  };
  (function bindAlertDockToggle() {
    var t = document.getElementById('alertDockToggle');
    if (t && t.addEventListener) {
      t.addEventListener('click', function(e) {
        if (e && typeof e.preventDefault === 'function') e.preventDefault();
        window.MonitorAlerts.toggle();
      });
    }
  })();

  function diagnose(data) {
    var alerts = [], bks = data.cluster.backends || [], q = data.queueDetails || {}, all = q.all || [];
    // R494: индексы кнопок «Выровнять» живут в этом списке и пересобираются на
    // каждый рендер — иначе после обновления данных кнопка подставила бы старую
    // пару «модель/узел».
    MA.alignActions = [];
    var activeBks = bks.filter(function(b) { return b.status === 'active' || b.status === 'ready'; });
    // R425 (2026-11-03): «свободных» бэкендов для ТЕКСТОВОЙ очереди считаем
    // только по её типу. ЖИВОЙ ДЕФЕКТ: в очереди стоял запрос к llama.cpp, а
    // баннер называл свободным imageworker (image.cpp, 0/64) и предлагал
    // «перераспределить» — перекладка текстовой модели на image-бэкенд заведомо
    // даёт ошибку, типы несовместимы. Фильтр по типу — в state.js
    // (freeTextBackends), чтобы правило было одно и покрыто тестом.
    var freeBks = (typeof MA.freeTextBackends === 'function')
      ? MA.freeTextBackends(bks, 0.5)
      : activeBks.filter(function(b) {
          var m = b.maxConcurrentRequests || 10;
          return (b.activeRequests || 0) / m < 0.5;
        });
    if (q.pending_count > 0 && freeBks.length > 0) {
      pushAlert(alerts, {
        level: 'red',
        action: 'rebalance',
        text: T('monitor.alert.pendingWithFree', { pending: q.pending_count, backends: freeBks.map(function(b) { return b.id; }).join(', ') })
      }, 'pendingWithFree');
    }
    // R700 (2026-11-24): ПОЧЕМУ заявка ждёт — гейты с числами (диск, RAM, VRAM,
    // окно, слоты). ЖИВАЯ ЖАЛОБА: «есть свободный бэкенд, а запрос в очереди»;
    // причина существовала только в логе балансера (why_queued) и в теле 503,
    // то есть на мониторе её не было вовсе.
    //
    // Данные уже приходят: монитор опрашивает /api/v1/queue/stats, ответ лежит в
    // data.queueStats.gates.notices (см. gate_notices.go). Ключ — «гейт+узел»:
    // один баннер на причину, а не на запрос; счётчик «×N» схлопывает повторы
    // (pushAlert), поэтому ночной поток ожидающих не превращается в стену строк.
    var gateNotices = (data.queueStats && data.queueStats.gates && data.queueStats.gates.notices) || [];
    gateNotices.forEach(function(n) {
      if (!n || !n.gate || !n.message) return;
      var level = (n.severity === 'critical' || n.severity === 'error') ? 'red' : 'yellow';
      pushAlert(alerts, { level: level, text: n.message }, 'gate:' + n.gate + ':' + (n.backend_id || ''));
    });
    all.forEach(function(r) {
      if (r.status === 'pending' && r.enqueued) {
        var w = (Date.now() - new Date(r.enqueued).getTime()) / 1000;
        if (w > 10) pushAlert(alerts, { level: 'yellow', text: T('monitor.alert.stuckInQueue', { model: r.model, sec: w.toFixed(0) }) }, 'stuckInQueue:' + r.model);
      }
    });
    // R493 (2026-11-12, жалоба оператора): «сессий две и два бэкенда занято,
    // больше сессий нет — перераспределение не требуется», а баннер предлагал его.
    // Причина: совет строился по загрузке бэкенда, без двух фактов —
    //   (а) есть ли КОНТЕНЦИЯ: одна сессия на бэкенд и пустая очередь = двигать
    //       нечего, переезд только сбросит прогрев;
    //   (б) способна ли альтернатива принять ЭТУ модель: должна быть загружена,
    //       и её окно не меньше (иначе R459 запержит, как в архиве: 131072 < 198656).
    var sessPerBackend = (typeof MA.sessionsPerBackend === 'function')
      ? MA.sessionsPerBackend(data.sessions && data.sessions.sessions)
      : {};
    (data.sessions && data.sessions.sessions || []).forEach(function(s) {
      if (!s.backendId) return;
      var b = bks.find(function(x) { return x.id === s.backendId; });
      if (!b) return;
      var m = b.maxConcurrentRequests || 10, l = (b.activeRequests || 0) / m;
      if (l <= 0.8) return;
      // (а) конкуренция: больше одной сессии на бэкенд ИЛИ есть ожидающие.
      var onBackend = sessPerBackend[b.id] || 0;
      var pending = q.pending_count || 0;
      if (onBackend <= 1 && pending === 0) return;
      // R425 (2026-11-03): альтернативой может быть только бэкенд ТОГО ЖЕ типа.
      // (б) R493: и только если на нём ЗАГРУЖЕНА эта модель и окно не меньше.
      var alt = (typeof MA.altBackendsFor === 'function')
        ? MA.altBackendsFor(bks, b, 0.5, s.model)
        : activeBks.filter(function(x) { return x.id !== b.id && backendLoadRatio(x) < 0.5; });
      if (alt.length > 0) {
        pushAlert(alerts, {
          level: 'yellow',
          text: T('monitor.alert.sessionOverloaded', { id: s.id.slice(0, 8), backend: b.id, load: (l * 100).toFixed(0), alt: alt.map(function(a) { return a.id; }).join(', ') })
        }, 'sessionOverloaded:' + b.id);
      }
    });
    bks.forEach(function(b) {
      // R501 / аудит C-3: загрузка и тревога «бэкенд заполнен» считаются по
      // ЭФФЕКТИВНОЙ вместимости. Раньше здесь стояло `maxConcurrentReqs || 10`:
      // (а) выдуманный дефолт 10 давал ложную тревогу «заполнен», когда
      // вместимость неизвестна; (б) статика завышала знаменатель ровно в тех
      // случаях, где балансер пускает меньше (узел с n_parallel=1 и статикой 4
      // показывал 25% при полной занятости).
      var m = backendCapacityOf(b), l = backendLoadRatio(b);
      if (l >= 1.0) pushAlert(alerts, { level: 'red', text: T('monitor.alert.backendFull', { backend: b.id, active: b.activeRequests || 0, max: m }) }, 'backendFull:' + b.id);
      // R757 (2026-11-25): перегрев и троттлинг GPU — в док предупреждений.
      //
      // До правки это было ТОЛЬКО в логе балансера: за живой сессией
      // `backend GPU горячее заданного предела (soft, не блокирует)
      // temperature=88 threshold=85` повторилось 14 раз, а оператор видел лишь
      // GPU% и баннера не получал. Порог берём из состояния кластера (тот же,
      // по которому балансер пишет WARN), вопросы «критично ли 88 °C» —
      // закрывает текст подсказки в Настройках.
      var gpuM = b.gpu || {};
      var gpuT = Number(gpuM.temperature);
      var gpuReasons = Array.isArray(gpuM.throttleReasonsList) ? gpuM.throttleReasonsList : [];
      // R829 (2026-12-03): троттлинг — это ОГРАНИЧЕНИЕ частот железом, а не
      // любая непустая маска NVML. Живой дефект: стенд отдавал
      // `throttleReasons: 1` → `["gpu_idle"]`, и панель рисовала красный баннер
      // «карта сообщает троттлинг (gpu_idle) при 51 °C». 51-52 °C — норма, а
      // `gpu_idle` — штатное снижение частот в простое (P8). Поэтому тревога
      // строится по split.active; причина из split.benign только упоминается в
      // подсказке бейджа (чтобы оператор видел, ПОЧЕМУ маска непустая).
      var gpuSplit = splitGpuThrottleReasonsR829(gpuReasons);
      if (gpuSplit.active.length) {
        pushAlert(alerts, {
          level: 'red',
          text: T('monitor.alert.gpuThrottle', {
            backend: b.id,
            reasons: gpuSplit.active.join(', '),
            temp: (Number.isFinite(gpuT) && gpuT > 0) ? gpuT : '?'
          })
        }, 'gpuThrottle:' + b.id);
      } else if (clusterGpuMaxTemp > 0 && Number.isFinite(gpuT) && gpuT > clusterGpuMaxTemp) {
        pushAlert(alerts, {
          level: 'yellow',
          text: T('monitor.alert.gpuHot', { backend: b.id, temp: gpuT, threshold: clusterGpuMaxTemp })
        }, 'gpuHot:' + b.id);
      }
    });
    // R494 (2026-11-12, по архиву стенда A10 ×2): «одна модель — разные окна».
    //
    // ЖИВОЙ ФАКТ. Мастер держал Qwen3.8-27B с окном 198656, A10-126 — с 131072.
    // Снаружи это выглядело как «балансер не использует второй узел»: сессия не
    // могла туда уехать (R459 запрещает окно меньше), и узел простаивал.
    //
    // Числа приходят из балансера (GET /api/v1/window/align): он видит сессии,
    // активные запросы и потолок LB_WINDOW_ALIGN_MAX_N_CTX. Здесь только показ и
    // кнопка — сама перезагрузка требует подтверждения оператором: 27B грузится
    // минутами, и «само поднялось» выбило бы чужую работу.
    if (typeof MA.windowAlignAlerts === 'function') {
      var waAlerts = MA.windowAlignAlerts(data.windowAlign && data.windowAlign.suggestions, T);
      waAlerts.forEach(function(a) {
        MA.alignActions = MA.alignActions || [];
        MA.alignActions.push({ model: a.model, backendId: a.backendId, target: a.target });
        a.idx = MA.alignActions.length - 1;
        // Ключ включает модель и узел: у одного бэкенда не может быть двух
        // баннеров «выровнять окно», но у разных узлов — может.
        pushAlert(alerts, a, 'windowAlign:' + (a.model || '') + '@' + (a.backendId || ''));
      });
    }
    // R83-fix (2026-10-09): «потенциал параллельности не раскрыт».
    //
    // Воркер держит модель с N слотами (cppworker max_slots -> runtimeModelSlots),
    // а балансер пропускает меньше (effectiveMaxConcurrentRequests). Это НЕ ошибка
    // и НЕ повод что-то менять автоматически. Источники: слоты модели задаются
    // профилем (parallel) и требуют reload; лимит балансера (0 = авто) задаётся
    // в «Настройки → Лимиты бэкендов» и применяется сразу. Задача баннера —
    // сказать оператору, что потенциал не раскрыт, и назвать эти настройки;
    // решение остаётся за ним.
    //
    // Оба числа приходят из /api/v1/cluster (types.BackendMetrics): считать
    // «эффективную вместимость» в JS нельзя — она зависит от резолвера балансера,
    // и предупреждение было бы ложным.
    bks.forEach(function(b) {
      var slots = b.runtimeModelSlots || 0;
      var eff = b.effectiveMaxConcurrentRequests || 0;
      if (slots > 1 && eff > 0 && eff < slots) {
        pushAlert(alerts, {
          level: 'yellow',
          text: T('monitor.alert.parallelismUnused', {
            backend: b.id,
            slots: slots,
            effective: eff
          })
        }, 'parallelismUnused:' + b.id);
      }
    });
    var ms = data.cluster.queue ? data.cluster.queue.max_size : 100, cs = q.current_size || 0;
    if (cs > ms * 0.8) pushAlert(alerts, { level: 'red', text: T('monitor.alert.queueFull', { pct: (cs / ms * 100).toFixed(0), size: cs, max: ms }) }, 'queueFull');
    var vramAlerts = aggVRAM(bks);
    var tv = vramAlerts.totalGB;
    var uv = vramAlerts.usedGB;
    if (tv > 0 && uv / tv > 0.85) pushAlert(alerts, { level: 'red', text: T('monitor.alert.vramFull', { pct: (uv / tv * 100).toFixed(0), used: uv.toFixed(1), total: tv.toFixed(0) }) }, 'vramFull');

    // R696: список и док — единственная точка записи. Геометрия монитора от
    // количества сообщений не зависит: #alertDock — fixed (см. monitor-app.css).
    renderAlerts(alerts);
  }

  function renderClusterResources(bk) {
    var g = document.getElementById('capacityGrid');
    if (!bk.length) { g.innerHTML = '<div style="color:var(--text-secondary);text-align:center;padding:8px">' + T('monitor.common.noData') + '</div>'; return; }
    var metrics = [
      { label: T('metrics.gpuUtil'), key: 'gpu', unit: '%', color: 'var(--accent)' },
      { label: T('metrics.vramUsed'), key: 'vram', unit: '%', color: 'var(--purple-accent)' },
      { label: T('metrics.cpuUsed'), key: 'system', subkey: 'cpuUsagePercent', unit: '%', color: 'var(--success)' },
      { label: T('metrics.ramUsed'), key: 'system', subkey: 'memoryUsagePercent', unit: '%', color: 'var(--warning)', useFlatKey: 'memoryUsagePercent' }
    ];
    g.innerHTML = metrics.map(function(m) {
      var vals = bk.map(function(b) {
        if (m.useFlatKey) return b[m.useFlatKey] || 0;
        if (m.subkey) return (b[m.key] && b[m.key][m.subkey]) || 0;
        return (b[m.key] && b[m.key].usagePercent) || 0;
      }).filter(function(v) { return v > 0; });
      var avg = vals.length ? vals.reduce(function(a, b) { return a + b; }, 0) / vals.length : 0;
      var max = vals.length ? Math.max.apply(null, vals) : 0;
      var slKey = m.key === 'system' ? (m.useFlatKey ? 'ram' : 'cpu') : m.key;
      var clusterSl = '';
      if (window.Sparkline) {
        try {
          var avgVal = avg, maxVal = max;
          clusterSl = '<div class="sl-cluster-cell" style="margin-top:4px">' + window.Sparkline.renderCluster(slKey, avgVal, maxVal, m.color) + '</div>';
        } catch (e) { clusterSl = ''; }
      }
      return '<div class="capacity-card"><h4>' + MA.esc(m.label) + '</h4><div class="capacity-bar"><div class="bar-track-wide"><div class="bar-fill-wide" style="width:' + avg + '%;background:' + m.color + '"></div></div><span class="capacity-val">' + MA.esc(T('monitor.capacity.avg')) + ' ' + avg.toFixed(0) + m.unit + '</span></div><div class="capacity-bar"><div class="bar-track-wide"><div class="bar-fill-wide" style="width:' + max + '%;background:' + m.color + ';opacity:0.5"></div></div><span class="capacity-val">' + MA.esc(T('monitor.capacity.max')) + ' ' + max.toFixed(0) + m.unit + '</span></div>' + clusterSl + '</div>';
    }).join('') +
      '<div class="capacity-card"><h4>' + T('monitor.capacity.freeSlots') + '</h4>' +
      bk.map(function(b) {
        var m = b.maxConcurrentRequests || 10, a = b.activeRequests || 0, f = m - a, p = a / m * 100;
        var c = p >= 80 ? 'var(--danger)' : p >= 50 ? 'var(--warning)' : 'var(--success)';
        return '<div class="capacity-bar"><span style="font-size:var(--font-size-xs);min-width:80px">' + MA.esc(b.id) + '</span><div class="bar-track-wide"><div class="bar-fill-wide" style="width:' + p + '%;background:' + c + '"></div></div><span class="capacity-val">' + f + '/' + m + '</span></div>';
      }).join('') + '</div>' +
      '<div class="capacity-card"><h4>' + T('monitor.capacity.vramPerBackend') + '</h4>' +
      bk.map(function(b) {
        var t = b.vram ? b.vram.totalGB : 0, u = b.vram ? b.vram.usedGB : 0, p = t > 0 ? u / t * 100 : 0;
        var c = p >= 85 ? 'var(--danger)' : p >= 60 ? 'var(--warning)' : 'var(--success)';
        return '<div class="capacity-bar"><span style="font-size:var(--font-size-xs);min-width:80px">' + MA.esc(b.id) + '</span><div class="bar-track-wide"><div class="bar-fill-wide" style="width:' + p + '%;background:' + c + '"></div></div><span class="capacity-val">' + u.toFixed(1) + '/' + t.toFixed(0) + 'G</span></div>';
      }).join('') + '</div>';
  }

  function renderModelsInMemory(bk, ss) {
    var mm = {};
    // Local models from backends
    bk.forEach(function(b) {
      // R-Image Phase 5: модели image-воркера лежат в backend.image.models.
      // b.models у image-бэкенда появляется только после adapt(); страницу может
      // отрисовать и код без adapt (демо-режим, старый кэш скриптов), поэтому
      // читаем оба источника и не дублируем имена.
      var imgModels = imageModelsOf(b);
      var list = (b.models || []).slice();
      imgModels.forEach(function(im) {
        var nm = im && (im.name || im.Name);
        if (nm && list.indexOf(nm) < 0) list.push(nm);
      });
      list.forEach(function(m) {
        if (!mm[m]) mm[m] = { bks: [], sc: 0, cloud: false, image: null };
        mm[m].bks.push(b.id);
        // Метаданные image-модели: состояние, размер, оценка VRAM, семейство.
        var im2 = null;
        for (var i = 0; i < imgModels.length; i++) {
          if ((imgModels[i].name || imgModels[i].Name) === m) { im2 = imgModels[i]; break; }
        }
        if (im2) {
          mm[m].image = {
            state: im2.state || '',
            family: im2.family || '',
            sizeBytes: imageSizeBytesOf(im2),
            vramMb: Number(im2.vramEstimateMb || im2.vram_estimate_mb || 0) || 0,
            activeQueries: im2.activeQueries || 0
          };
        }
      });
    });
    // Add models from sessions (including cloud models not loaded locally)
    ss.forEach(function(s) {
      if (!s.model) return;
      if (!mm[s.model]) mm[s.model] = { bks: [], sc: 0, cloud: MA.isCloudModel(s.model), image: null };
      if (MA.isCloudModel(s.model)) mm[s.model].cloud = true;
      mm[s.model].sc++;
    });
    var models = Object.keys(mm).map(function(k) { return { name: k, info: mm[k] }; }).sort(function(a, b) { return b.info.sc - a.info.sc; });
    document.getElementById('modelsCount').textContent = models.length;
    var tb = document.querySelector('#modelsTable tbody');
    if (!models.length) { tb.innerHTML = '<tr><td colspan="5" style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</td></tr>'; return; }
    tb.innerHTML = models.map(function(m) {
      var fb = bk.find(function(b) { return (b.models || []).indexOf(m.name) >= 0; });
      var vg = fb && fb.vram && fb.vram.usedGB ? (fb.vram.usedGB / (fb.models || []).length).toFixed(1) : (m.info.cloud ? '☁️' : '—');
      // R-Image Phase 5: у image-модели есть собственная оценка VRAM
      // (vramEstimateMb) - она честнее, чем деление VRAM бэкенда на число моделей.
      var imgMeta = m.info.image;
      var vramCell;
      if (m.info.cloud) vramCell = '☁️ N/A';
      else if (imgMeta && imgMeta.vramMb > 0) {
        vramCell = '~' + (imgMeta.vramMb >= 1024
          ? (imgMeta.vramMb / 1024).toFixed(1) + ' GB'
          : Math.round(imgMeta.vramMb) + ' MB');
      } else vramCell = '~' + vg + ' GB';
      // Find model info from backends for expiresAt and digest
      var expDate = '';
      var digestShort = '';
      if (fb && fb.ollama && fb.ollama.runningModels) {
        var mm = fb.ollama.runningModels.find(function(r) { return r.name === m.name || r.model === m.name; });
        if (mm) {
          expDate = mm.expiresAt || mm.ExpiresAt || mm.expires_at || '';
          var dig = mm.digest || mm.Digest || mm.digest || '';
          if (dig) digestShort = dig.substring(0, 12);
        }
      }
      var expHTML = '';
      if (expDate) {
        var expObj = new Date(expDate);
        var diff = expObj.getTime() - Date.now();
        var label = diff < 0 ? '⌛' + T('monitor.models.expired') : (diff < 60000 ? '⌛' + Math.round(diff/1000) + 's' : (diff < 3600000 ? '⌛' + Math.round(diff/60000) + T('renderers.minutes') : '⌛' + expDate.substring(0, 10)));
        expHTML = '<span title="' + MA.esc(expDate) + '" style="font-size:var(--font-size-xs);color:var(--warning);margin-left:4px">' + label + '</span>';
      }
      var digHTML = digestShort ? ' <code style="font-size:var(--font-size-xs);background:var(--bg-secondary);padding:1px 3px;border-radius:3px" title="' + MA.esc('Digest: ' + digestShort) + '">' + MA.esc(digestShort) + '</code>' : '';
      // R-Image Phase 5: состояние image-модели видно в колонке Model - иначе
      // загруженная и незагруженная SD-модель выглядели одинаково.
      var imgStateHTML = (imgMeta && imgMeta.state)
        ? ' <span class="badge" style="background:rgba(74,222,128,0.12);color:#4ade80;font-size:var(--font-size-xs);padding:0 4px;border-radius:2px" title="' +
          MA.esc(T('image.worker_state')) + '">🎨 ' + MA.esc(imageStateText(imgMeta.state)) + '</span>'
        : '';
      var nameCell = '<strong>' + MA.esc(m.name) + '</strong>' + digHTML + imgStateHTML + (m.info.cloud ? ' <span style="font-size:var(--font-size-xs);color:var(--accent);background:rgba(59,130,246,0.12);padding:1px 5px;border-radius:4px">☁️ ' + T('renderers.cloud') + '</span>' : '');
      // B-11: Добавляем бейдж backend-типа для каждого бэкенда
      var bkCell = m.info.cloud && m.info.bks.length === 0
        ? '<span class="badge badge-blue">☁️ cloud</span>'
        : m.info.bks.map(function(bid) {
            var fbBk = bk.find(function(x) { return x.id === bid; });
            var btBadge = '';
            if (fbBk && window.Utils && window.Utils.getBackendTypeBadge) {
              btBadge = ' ' + window.Utils.getBackendTypeBadge(fbBk);
            } else if (fbBk) {
              var btType = fbBk.backendType || fbBk.type || '';
              if (btType === 'llama_cpp') {
                btBadge = ' <span class="badge" style="background:#ff6d0020;border:1px solid #ff6d00;color:#ff6d00;font-size:var(--font-size-xs);padding:0 3px;border-radius:2px">🦒</span>';
              } else if (isImageBackendType(btType)) {
                // R-Image Phase 5: image_cpp раньше не имел ветки - у image-модели
                // в колонке Backends не было бейджа типа вообще.
                btBadge = ' <span class="badge" style="background:#4ade8020;border:1px solid #4ade80;color:#4ade80;font-size:var(--font-size-xs);padding:0 3px;border-radius:2px">🎨</span>';
              } else if (btType === 'ollama' || !btType) {
                btBadge = ' <span class="badge" style="background:#1a73e820;border:1px solid #1a73e8;color:#1a73e8;font-size:var(--font-size-xs);padding:0 3px;border-radius:2px">🦙</span>';
              }
            }
            return '<span class="badge badge-purple">' + MA.esc(bid) + btBadge + '</span>';
          }).join(' ');
      return '<tr><td>' + nameCell + '</td><td>' + bkCell + '</td><td class="col-right">' + m.info.sc + '</td><td class="col-right">' + vramCell + '</td><td class="col-right">' + (m.info.sc > 0 ? (m.info.cloud ? '☁️ ' + m.info.sc : '🔥 ' + m.info.sc) : '—') + '</td><td class="col-right" style="font-size:var(--font-size-xs)">' + expHTML + '</td></tr>';
    }).join('');
    // Update colspan for no-data row (was 5, now 6 with expiresAt column)
    if (!models.length) { 
      tb.innerHTML = '<tr><td colspan="6" style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</td></tr>'; 
    }

  }

  // ===== Unload handler (Round 32 #4, 2026-08-10) =====
  // Delegated click handler для inline Unload buttons в таблице backends.
  // При клике — вызывает GgufApi.manageModel(backendId, 'unload', modelName)
  // (тот же path что GGUF page использует) и показывает toast о результате.
  // При успехе — force refresh монитора (30s poll слишком медленный).
  function bindUnloadHandlers() {
    var tbody = document.querySelector('#backendsTable tbody');
    if (!tbody || tbody._ggufUnloadBound) return;
    tbody._ggufUnloadBound = true;
    tbody.addEventListener('click', function(e) {
      var btn = e.target.closest('.monitor-unload-btn');
      if (!btn) return;
      e.preventDefault();
      e.stopPropagation();
      var backendId = btn.getAttribute('data-backend');
      var modelName = btn.getAttribute('data-model');
      if (!backendId || !modelName) return;
      if (!window.GgufApi || !window.GgufApi.manageModel) {
        if (window.showToast) window.showToast('GgufApi not available', 'error');
        return;
      }
      btn.disabled = true;
      var origHtml = btn.innerHTML;
      btn.innerHTML = '<i class="fas fa-spinner fa-spin"></i>';
      if (window.showToast) window.showToast('Unloading ' + modelName + '...', 'info');
      window.GgufApi.manageModel(backendId, 'unload', modelName).then(function(result) {
        if (result && result.success === false) {
          if (window.showToast) window.showToast('Unload failed: ' + (result.error || 'unknown'), 'error');
        } else {
          if (window.showToast) window.showToast('Unloaded ' + modelName, 'success');
          // Force refresh — 30s poll слишком медленный.
          if (MA && typeof MA.refresh === 'function') MA.refresh();
        }
      }).catch(function(err) {
        if (window.showToast) window.showToast('Unload error: ' + (err && err.message || err), 'error');
      }).finally(function() {
        btn.disabled = false;
        btn.innerHTML = origHtml;
      });
    });
  }

  // R757 (2026-11-25): порог температуры GPU из состояния кластера
  // (types.ClusterState.GPUMaxTemp). Модульная переменная, потому что
  // renderBackends() получает только список бэкендов, а порог лежит рядом с ним
  // в data.cluster. 0 = «не задан» — тогда температуру показываем без оценки.
  var clusterGpuMaxTemp = 0;

  // gpuTempBadgeHtml — температура GPU рядом с GPU% и подсказка «горячо ли это».
  //
  // ЖИВАЯ ЖАЛОБА (R757): «в балансере постоянно фигурировала информация о
  // возможном троттлинге из-за температуры выше пороговой, но явно об этом не
  // сообщалось в WebUI и не понятно, какая на самом деле температура критична для
  // видеокарты». В таблице были только GPU% / VRAM% / CPU% / RAM%: температура и
  // порог существовали лишь в логе балансера (`temperature=88 threshold=85`).
  //
  // Цвет: красный — выше порога ИЛИ карта сама сообщает thermal-троттлинг (это
  // уже факт снижения частот); жёлтый — в пределах 10 °C до порога (приближение);
  // обычный — далеко от порога. Причина троттлинга приходит из NVML
  // (gpu.throttleReasonsList), «нет данных» отличается от «нет троттлинга» по
  // gpu.throttleKnown.
  function gpuTempBadgeHtml(b) {
    var g = b.gpu || {};
    var t = Number(g.temperature);
    var thr = clusterGpuMaxTemp;
    var reasons = Array.isArray(g.throttleReasonsList) ? g.throttleReasonsList : [];
    // R829: 🔥 и красный цвет — только за ФАКТ ограничения частот. `gpu_idle`
    // (и прочие благоприятные причины) означает «карта в простое»: показывать
    // за это пожар — тот самый ложный «троттлинг при 52 °C».
    var split = splitGpuThrottleReasonsR829(reasons);
    var active = split.active;
    var benign = split.benign;
    var thermal = active.some(function (r) {
      return String(r || '').toLowerCase().indexOf('thermal') >= 0;
    });
    if (!Number.isFinite(t) || t <= 0) {
      if (!active.length) return '';
      return ' <span class="badge badge-orange" title="' +
        MA.esc(T('monitor.gpu.tempUnknown') + ' | ' + T('monitor.gpu.throttleReasons') + ': ' + active.join(', ')) +
        '">🔥</span>';
    }
    var style = 'background:rgba(148,163,184,0.14);color:var(--text-secondary);border-color:var(--border)';
    if (thermal || (thr > 0 && t > thr)) {
      style = 'background:rgba(239,68,68,0.15);color:var(--danger);border-color:rgba(239,68,68,0.35)';
    } else if (thr > 0 && t > thr - 10) {
      style = 'background:rgba(240,173,78,0.15);color:var(--warning);border-color:rgba(240,173,78,0.35)';
    }
    var parts = [T('monitor.gpu.temp') + ': ' + t + ' °C'];
    if (thr > 0) parts.push(T('monitor.gpu.tempThreshold') + ': ' + thr + ' °C');
    if (active.length) parts.push(T('monitor.gpu.throttleReasons') + ': ' + active.join(', '));
    else if (benign.length) parts.push(T('monitor.gpu.throttleNone') + ' (' + T('monitor.gpu.throttleIdle') + ')');
    else if (g.throttleKnown) parts.push(T('monitor.gpu.throttleNone'));
    else parts.push(T('monitor.gpu.throttleUnknown'));
    return ' <span class="badge" style="' + style + ';font-size:var(--font-size-xs)" title="' +
      MA.esc(parts.join(' | ')) + '">' + t + ' °C' + (active.length ? ' 🔥' : '') + '</span>';
  }

  function renderBackends(bk, modelOps) {
    document.getElementById('backendCount').textContent = bk.length;
    var tb = document.querySelector('#backendsTable tbody');
    if (!bk.length) { tb.innerHTML = '<tr><td colspan="18" style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</td></tr>'; return; }
    // Build a lookup: backendId -> array of operations running on it
    var opsByBackend = {};
    if (modelOps) {
      var ops = modelOps.operations || [];
      if (!Array.isArray(ops)) ops = [];
      ops.forEach(function(op) {
        var bid = op.backendId || op.backendID;
        if (bid) {
          if (!opsByBackend[bid]) opsByBackend[bid] = [];
          opsByBackend[bid].push(op);
        }
      });
    }
    tb.innerHTML = bk.map(function(b) {
      // R-Image Phase 8 (2026-10-03): у image-бэкенда счётчики запросов лежат в
      // backend.image.requests (их пишет ImageRouter балансера), а не в
      // ollama/llamaCpp. Без этого блока строка image-воркера показывала
      // RPS = «-», Avg RT = «-» и Active = «0/10» даже когда генерации шли:
      // по таблице нельзя было понять, работает ли воркер. Для текстовых
      // бэкендов ветка не меняет ничего (imgReq там всегда null).
      var isImgRow = isImageBackendType(b.backendType || b.BackendType || b.backend_type || b.type || '') || isImageBackend(b);
      var imgReq = (isImgRow && b.image && b.image.requests) ? b.image.requests : null;
      var mr = b.maxConcurrentRequests || 10, a = b.activeRequests || 0;
      if (imgReq && imgReq.inFlight != null) a = imgReq.inFlight;
      var gu = (b.gpu && b.gpu.usagePercent != null) ? b.gpu.usagePercent : 0;
      var vu = (b.vram && b.vram.usagePercent != null) ? b.vram.usagePercent : (b.vramUsagePercent || 0);
      var cu = (b.system && b.system.cpuUsagePercent != null) ? b.system.cpuUsagePercent : 0;
      var ru = (b.memoryUsagePercent != null) ? b.memoryUsagePercent : ((b.system && b.system.memoryUsagePercent != null) ? b.system.memoryUsagePercent : 0);
      var sc = (b.score || b.weight || 0).toFixed(2);
      var scs = b.status === 'healthy' || b.status === 'active' || b.status === 'ready' ? 'badge-green' : (b.status === 'error' || b.status === 'unhealthy' ? 'badge-red' : (b.status === 'ollama_unavailable' ? 'badge-orange' : 'badge-yellow'));
      var up = b.lastSeen ? MA.fmtDur(Date.now() - new Date(b.lastSeen).getTime()) : '-';
      var rps = (b.ollama && b.ollama.requestsPerSecond != null) ? b.ollama.requestsPerSecond : 0;
      if (imgReq && imgReq.rps != null) rps = imgReq.rps;
      var avgRT = (b.ollama && b.ollama.avgResponseTime != null && b.ollama.avgResponseTime > 0) ? b.ollama.avgResponseTime.toFixed(0) + 'ms' : '-';
      if (imgReq && imgReq.avgDurationMs > 0) avgRT = fmtImageDuration(imgReq.avgDurationMs);
      var reqCap = (b.prediction && b.prediction.requestCapacity != null) ? b.prediction.requestCapacity.toFixed(0) + '%' : '-';
      // GPU hidden metrics tooltip
      var gpu = b.gpu || {};
      var gpuHidden = (gpu.powerLimit > 0 || gpu.gpuClock > 0 || gpu.memClock > 0)
        ? ' <span title="Limit: ' + (gpu.powerLimit || '-') + 'W | GPU: ' + (gpu.gpuClock || '-') + ' MHz | Mem: ' + (gpu.memClock || '-') + ' MHz">⚡</span>' : '';
      // CPU details
      var sys = b.system || {};
      var cpu = sys.cpu || {};
      var loadAvg = cpu.loadAverage1 != null ? cpu.loadAverage1.toFixed(2) : (sys.loadAverage1 != null ? sys.loadAverage1.toFixed(2) : '-');
      var cores = cpu.coreCount || '-';
      var cpuModel = cpu.model ? cpu.model.split(' ').slice(0, 2).join(' ') : '';
      var throttled = cpu.throttled != null ? (cpu.throttled ? '⚠️' : T('common.ok')) : '-';
      var cpuHint = T('monitor.hardware.load') + ': ' + loadAvg + ' | ' + T('monitor.hardware.cores') + ': ' + cores +
        (cpuModel ? ' (' + cpuModel + ')' : '') + ' | ' + T('monitor.hardware.throttle') + ': ' + throttled;
      // Loading indicator — show operations running on this backend
      var loadingCell = '';
      var backendOps = opsByBackend[b.id];
      if (backendOps && backendOps.length > 0) {
        var loadingIcons = backendOps.map(function(op) {
          var opType = op.operation || 'op';
          var modelName = op.modelName || '';
          return '<span class="badge badge-yellow" style="font-size:var(--font-size-xs);animation:pulse 1.5s infinite" title="' + MA.esc(opLabel(opType)) + ': ' + MA.esc(modelName) + '">⏳ ' + MA.esc(opLabel(opType)) + '</span>';
        }).join(' ');
        loadingCell = loadingIcons;
      } else {
        loadingCell = '<span style="font-size:var(--font-size-xs);color:var(--text-secondary)">—</span>';
      }
      // Per-backend type badge (🦙 Ollama / 🦒 llama.cpp / 🎨 image.cpp).
      // R-Image Phase 5: image_cpp раньше не попадал ни в одну ветку, поэтому
      // бейджа типа у image-бэкенда не было вообще (и по строке нельзя было
      // понять, что это stable-diffusion.cpp, а не Ollama).
      var bt = b.backendType || '';
      var isImg = isImageBackendType(bt) || isImageBackend(b);
      var btType = isImg ? 'image_cpp' : (bt || 'ollama');
      var typeBadge = backendTypeBadgeHtml(b, btType);
      // R-Image Phase 5: порт воркера и его состояние - прямо в строке.
      // У image-бэкенда нет валидных RPS/avgRT (воркер их не отдаёт), поэтому
      // без этих бейджей строка выглядела «мёртвой», хотя воркер работает.
      var imageBadges = '';
      if (isImg) {
        var imgPort = imagePortOf(b);
        var imgBlock = imageBlockOf(b);
        var imgState = String(imgBlock.state || '').toLowerCase();
        var imgStyle = 'background:rgba(74,222,128,0.12);color:#4ade80;border-color:rgba(74,222,128,0.3)';
        imageBadges += ' <span class="badge" style="' + imgStyle + '" title="' + MA.esc(T('image.worker_port')) + '">🔌 ' +
          (imgPort > 0 ? imgPort : MA.esc(T('image.port_unset'))) + '</span>';
        if (imgState) {
          imageBadges += ' <span class="badge" style="' + imgStyle + '" title="' + MA.esc(T('image.worker_state')) + '">' +
            MA.esc(imageStateText(imgState)) + '</span>';
        }
        if (imgBlock.lastError) {
          imageBadges += ' <span class="badge badge-orange" title="' + MA.esc(T('image.last_error') + ': ' + imgBlock.lastError) + '">⚠️</span>';
        }
      }
// Sparkline helper: record + render per backend (no-op if Sparkline not loaded).
      function sl(bid, key, color) {
        if (!window.Sparkline) return '';
        try {
          // R-Image Phase 8: у image-бэкенда истории avg RT в ollama нет -
          // берём avgDurationMs из image.requests, иначе график был бы нулевым.
          var avgRTraw = (b.ollama && b.ollama.avgResponseTime != null) ? b.ollama.avgResponseTime
            : ((imgReq && imgReq.avgDurationMs) ? imgReq.avgDurationMs : 0);
          window.Sparkline.recordMetricsHistory(bid, { gpu: gu, vram: vu, cpu: cu, ram: ru, rps: rps, avgRt: avgRTraw });
          return window.Sparkline.render(bid, key, color);
        } catch (e) { return ''; }
      }
      // === Round 32 #4 (2026-08-10): inline Unload button в Models cell ===
      // Раньше (до фикса) Monitor показывал бэйджи с именами моделей но без action
      // buttons — пользователь видел "загружено N моделей" но не мог ничего с этим
      // сделать прямо из Monitor'а. Приходилось идти на GGUF page → выбирать backend →
      // кликать Unload там. Теперь inline кнопка ✕ рядом с каждым именем.
      //
      // Использует GgufApi.manageModel(backendId, 'unload', modelName) — тот же
      // path что GGUF page (per-operation timeout, 30s для unload).
      //
      // R-Image Phase 5: для image-бэкенда кнопку unload НЕ рисуем - 
      // GgufApi.manageModel шлёт ollama/cppworker-путь (/api/v1/backends/{id}/models),
      // которого image-воркер не понимает; управление image-моделями живёт на
      // странице «Изображения» (/api/v1/image/models/...). Вместо кнопки
      // показываем состояние модели и её оценку VRAM в title.
      var modelsCell;
      if (isImg) {
        var imgModelsList = imageModelsOf(b);
        if (!imgModelsList.length) {
          modelsCell = '<span style="font-size:var(--font-size-xs);color:var(--text-secondary)">—</span>';
        } else {
          modelsCell = imgModelsList.slice(0, 3).map(function (m) {
            var st = String(m.state || '').toLowerCase();
            var col = (st === 'loaded') ? '#4ade80'
              : (st === 'loading') ? '#f0ad4e'
              : (st === 'error' || st === 'failed') ? '#ef4444'
              : 'var(--text-secondary)';
            var sub = [];
            var szTxt = fmtBytesShort(imageSizeBytesOf(m));
            if (szTxt) sub.push(szTxt);
            var vramMb = Number(m.vramEstimateMb || m.vram_estimate_mb || 0);
            if (vramMb > 0) sub.push('VRAM ' + (vramMb >= 1024 ? (vramMb / 1024).toFixed(1) + ' GB' : Math.round(vramMb) + ' MB'));
            sub.push(imageStateText(st));
            return '<span class="badge" style="background:rgba(74,222,128,0.10);color:' + col + ';border-color:' + col + '" title="' +
              MA.esc(String(m.name || '') + ' — ' + sub.join(' | ')) + '">🎨 ' + MA.esc(m.name) +
              ' <span style="opacity:0.8">(' + MA.esc(imageStateText(st)) + ')</span></span>';
          }).join(' ');
          if (imgModelsList.length > 3) modelsCell += ' +' + (imgModelsList.length - 3);
        }
      } else {
        modelsCell = (b.models || []).slice(0, 3).map(function(m) {
          return '<span class="badge" style="background:rgba(168,85,247,0.12);color:var(--purple-accent);border-color:rgba(168,85,247,0.2)">' +
            MA.esc(m) +
            ' <button class="monitor-unload-btn" data-backend="' + MA.esc(b.id) + '" data-model="' + MA.esc(m) + '" ' +
            'title="Unload ' + MA.esc(m) + '" ' +
            'style="background:transparent;border:none;color:inherit;cursor:pointer;padding:0 2px;font-size:var(--font-size-xs);line-height:1;opacity:0.7;">' +
            '<i class="fas fa-times"></i></button>' +
          '</span>';
        }).join(' ');
      }
      // R-Image Phase 8: три колонки счётчиков image-запросов (total/ok/failed).
      // У не-image бэкендов таких данных нет вовсе, поэтому там прочерк - так
      // сразу видно, что колонки относятся только к image_cpp. Считаем
      // завершённые исходы (total включает и ещё не завершённые accepted).
      var imgReqCells = imgReq
        ? '<td class="col-right">' + (imgReq.total || 0) + '</td>' +
          '<td class="col-right" style="color:var(--success)">' + (imgReq.ok || 0) + '</td>' +
          '<td class="col-right" style="color:' + ((imgReq.failed || 0) > 0 ? 'var(--danger)' : 'var(--text-secondary)') + '">' + (imgReq.failed || 0) + '</td>'
        : '<td class="col-right">-</td><td class="col-right">-</td><td class="col-right">-</td>';
      // R118.4 (2026-10-14): ячейка «Раскладка (RPC)» — селектор роли бэкенда
      // (главный/донор/самодостаточный) и состояние раскладки. Рисует
      // js/monitor/layout-panel.js: он же навешивает обработчики ниже. Раньше
      // управление раскладкой было только в API/.env — в панели его не было.
      var layoutCell = (window.MonitorLayout && typeof window.MonitorLayout.rowLayoutCell === 'function')
        ? window.MonitorLayout.rowLayoutCell(b) : '<td></td>';
      // R908: уровень потенциала рядом с ID. Данные приходят из
      // /api/v1/cluster; старые снимки без potential просто не рисуют бейдж.
      var potentialBadge = window.BackendPotential
        ? window.BackendPotential.badgeHtml(b, { compact: true })
        : '';
      return '<tr data-backend-type="' + MA.esc(btType) + '"><td><strong>' + MA.esc(b.id) + '</strong> ' + potentialBadge + imageBadges + typeBadge + '</td>' + layoutCell + '<td><span class="badge ' + scs + '">' + MA.esc(backendStatusLabel(b.status)) + '</span></td><td>' + MA.bar(gu) + ' ' + gu.toFixed(0) + '%' + gpuHidden + gpuTempBadgeHtml(b) + '<div class="sl-cell">' + sl(b.id, 'gpu', 'var(--accent)') + '</div></td><td>' + MA.bar(vu) + ' ' + vu.toFixed(0) + '%<div class="sl-cell">' + sl(b.id, 'vram', 'var(--purple-accent)') + '</div></td><td title="' + cpuHint + '">' + MA.bar(cu) + ' ' + cu.toFixed(0) + '%<div class="sl-cell">' + sl(b.id, 'cpu', 'var(--success)') + '</div></td><td>' + MA.bar(ru) + ' ' + ru.toFixed(0) + '%<div class="sl-cell">' + sl(b.id, 'ram', 'var(--warning)') + '</div></td><td class="col-right">' + a + '/' + mr + '</td><td class="col-right">' + (rps > 0 ? rps.toFixed(1) : '-') + '<div class="sl-cell">' + sl(b.id, 'rps', 'var(--info)') + '</div></td><td class="col-right">' + avgRT + '<div class="sl-cell">' + sl(b.id, 'avgRt', 'var(--text-secondary)') + '</div></td><td class="col-right">' + reqCap + '</td><td class="col-right">' + sc + '</td><td style="font-size:var(--font-size-xs)">' + loadingCell + '</td><td>' + modelsCell + '</td>' + imgReqCells + '<td class="col-right">' + up + '</td></tr>';
    }).join('');
    // R118.4: селекторы роли в свежеотрисованных строках + обновление панели
    // раскладки (роли/состояние приходят из /api/v1/backends, а не из cluster/state).
    if (window.MonitorLayout) {
      if (typeof window.MonitorLayout.bindRowSelectors === 'function') window.MonitorLayout.bindRowSelectors(tb);
      if (typeof window.MonitorLayout.load === 'function') window.MonitorLayout.load(false);
    }
  }

  // renderAdmissionStats — R70: admission-очередь (кто ждёт свободный слот).
  // Данные — GET /api/v1/queue/stats → поле "admission" (LB_ADMISSION_WAIT_SEC,
  // per-session справедливость, keepalive для streaming-ожидающих).
  function renderAdmissionStats(qs) {
    var a = (qs && qs.admission) || {};
    var enabled = a.enabled !== false;
    updateText('admWaiting', a.waiting || 0);
    updateText('admActive', a.active_sessions || 0);
    updateText('admServed', a.served_total || 0);
    updateText('admTimeouts', a.timeout_total || 0);
    var avg = a.avg_wait_ms || 0;
    updateText('admAvgWait', avg > 0 ? MA.fmtDur(avg) : '—');
    var waitMax = a.wait_max_sec || 0;
    updateText('admWaitMax', enabled ? (waitMax > 0 ? waitMax + T('monitor.admission.secSuffix') : '∞') : T('monitor.admission.off'));

    var sessions = a.sessions || [];
    var el = document.getElementById('admSessions');
    if (el) {
      el.textContent = sessions.length
        ? T('monitor.admission.sessions') + ': ' + sessions.join(', ')
        : '';
    }
  }

  // renderPlacementPolicy — R77: placement policy (стратегия размещения по
  // моделям). Данные — GET /api/v1/placement: enabled/fallback/operatingMode,
  // decisions[] (strategy/source/degraded/reason/matchedRule), replication
  // (managerReady/groups/candidates) и warnings валидации конфига.
  function renderPlacementPolicy(pl) {
    if (!document.getElementById('placementPanel') && !document.getElementById('placementStats')) return;
    var enabled = !!(pl && pl.enabled === true);
    updateText('plEnabled', enabled ? T('monitor.placement.on') : T('monitor.placement.off'));
    updateText('plFallback', (pl && pl.fallback) || 'error');
    updateText('plMode', (pl && pl.operatingMode) || 'standard');
    var decisions = (pl && pl.decisions) || [];
    // Первая строка отчёта — глобальный дефолт («*»), отдельно её не считаем.
    var modelCount = decisions.filter(function(d) { return d && d.model !== '*'; }).length;
    updateText('plModels', modelCount);

    var warns = (pl && pl.warnings) || [];
    updateText('plWarnings', warns.length);

    var repl = (pl && pl.replication) || {};
    updateText('plManager', repl.managerReady ? T('monitor.placement.ready') : T('monitor.placement.absent'));

    var groups = repl.groups || {};
    var groupLines = Object.keys(groups).map(function(name) {
      var g = groups[name] || {};
      var cand = (g.candidates || []).join(', ') || '—';
      return name + ': ' + (g.hasGroup ? T('monitor.placement.groupYes') : T('monitor.placement.groupNo')) + ' [' + cand + ']';
    });
    var gl = document.getElementById('plGroups');    if (gl) {
      gl.textContent = groupLines.length ? T('monitor.placement.groups') + ': ' + groupLines.join(' · ') : '';
    }
    var wl = document.getElementById('plWarnList');
    if (wl) {
      wl.textContent = warns.length ? T('monitor.placement.warnings') + ': ' + warns.join(' · ') : '';
    }

    var tb = document.querySelector('#placementTable tbody');
    if (!tb) return;
    if (!decisions.length) {
      tb.innerHTML = '<tr><td colspan="5" style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</td></tr>';
      return;
    }
    tb.innerHTML = decisions.map(function(d) {
      var strat = (d && d.strategy) || '-';
      var badge = 'badge-yellow';
      if (d && d.degraded) badge = 'badge-red';
      else if (d && d.executable === false) badge = 'badge-red';
      else if (strat === 'single') badge = 'badge-green';
      else if (strat === 'pool' || strat === 'replicated' || strat === 'auto') badge = 'badge-blue';
      var flags = [];
      if (d && d.degraded) flags.push(T('monitor.placement.degraded'));
      if (d && d.executable === false) flags.push(T('monitor.placement.notExecutable'));
      if (d && d.refined) flags.push(T('monitor.placement.autoResolved'));
      var reason = MA.esc((d && d.reason) || '');
      if (d && d.matchedRule) {
        reason += '<br><span style="color:var(--text-secondary)">' + MA.esc(d.matchedRule) + '</span>';
      }
      return '<tr><td><strong>' + MA.esc((d && d.model) || '*') + '</strong></td>' +
        '<td><span class="badge ' + badge + '">' + MA.esc(strat) + '</span>' +
        (flags.length ? '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);margin-top:2px">' + flags.join(', ') + '</div>' : '') + '</td>' +
        '<td>' + MA.esc((d && d.source) || '-') + '</td>' +
        '<td>' + MA.esc((d && d.fallback) || '-') + '</td>' +
        '<td style="font-size:var(--font-size-xs)">' + reason + '</td></tr>';
    }).join('');

    // R104 (S6 плана 2026-10-07): карточка логических бэкендов (объединённых
    // узлов) — из ТЕХ ЖЕ данных. Монитор опрашивает /api/v1/placement каждые ~2 с,
    // и отдельный запрос из карточки удваивал бы трафик на каждом тике.
    if (window.MonitorGroups && window.MonitorGroups.renderFromPlacement) {
      window.MonitorGroups.renderFromPlacement(pl);
    }
  }


  function renderQueue(q) {    var all = q.all || [];
    document.getElementById('queueCount').textContent = all.length;
    var tb = document.querySelector('#queueTable tbody');
    if (!all.length) { tb.innerHTML = '<tr><td colspan="6" style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</td></tr>'; return; }
    tb.innerHTML = all.map(function(r, i) {
      var w = r.enqueued ? Date.now() - new Date(r.enqueued).getTime() : 0;
      var st = r.status || (r.target ? 'processing' : 'pending');
      return '<tr><td>' + (i + 1) + '</td><td>' + MA.esc(r.model || '-') + '</td><td>' + MA.esc(r.target || 'Auto') + '</td><td><span class="badge ' + (st === 'processing' ? 'badge-green' : 'badge-yellow') + '">' + st + '</span></td><td class="col-right">' + MA.fmtDur(w) + '</td><td>' + MA.esc((r.sessionId || '-').slice(0, 12)) + '</td></tr>';
    }).join('');
  }

  // =====================================================================
  // Сессии: группировка по клиенту (clientName + clientIP).
  //
  // ЗАЧЕМ. Раньше каждая сессия была отдельной строкой: один клиент с десятью
  // чатами занимал десять строк и не было видно, что это один клиент. Теперь
  // строки клиента собраны под раскрывающейся «плашкой» (parent row), а
  // дочерние строки сохраняют прежние 7 колонок и прежнюю разметку ячеек.
  // =====================================================================
  var SESSION_GROUPS_STORAGE_KEY = 'ollamalegion_monitor_sessions_collapsed';
  var collapsedSessionGroups = null;
  var lastVisibleSessions = [];

  function sessionLastActivityMs(s) {
    if (!s || !s.lastRequestAt) return 0;
    var t = new Date(s.lastRequestAt).getTime();
    return isFinite(t) ? t : 0;
  }

  // sessionGroupKey — ключ группы: encodeURIComponent(clientName) +
  // encodeURIComponent(clientIP). Если оба поля пусты, группа персональная для
  // каждой сессии (id + позиция), иначе две безымянные сессии слиплись бы.
  function sessionGroupKey(s, index) {
    var name = (s && s.clientName != null) ? String(s.clientName) : '';
    var ip = (s && s.clientIP != null) ? String(s.clientIP) : '';
    if (!name && !ip) {
      var anonId = (s && s.id != null) ? String(s.id) : '';
      return 'anon|' + encodeURIComponent(anonId) + '|' + index;
    }
    return 'client|' + encodeURIComponent(name) + '|' + encodeURIComponent(ip);
  }

  // groupSessionsByClient — детерминированный порядок групп и стабильный
  // порядок дочерних строк (как пришли в ss). Группы сортируются: самая свежая
  // активность сверху, затем по имени клиента, IP и ключу.
  function groupSessionsByClient(sessions) {
    var list = Array.isArray(sessions) ? sessions : [];
    var byKey = {};
    var groups = [];
    list.forEach(function(s, i) {
      if (!s) return;
      var key = sessionGroupKey(s, i);
      var g = byKey[key];
      if (!g) {
        g = {
          key: key,
          clientName: s.clientName || '',
          clientIP: s.clientIP || '',
          sessions: [],
          lastActivity: 0,
          order: groups.length
        };
        byKey[key] = g;
        groups.push(g);
      }
      g.sessions.push(s);
      var t = sessionLastActivityMs(s);
      if (t > g.lastActivity) g.lastActivity = t;
      // На случай, если первая сессия группы пришла с пустым полем.
      if (!g.clientName && s.clientName) g.clientName = s.clientName;
      if (!g.clientIP && s.clientIP) g.clientIP = s.clientIP;
    });
    groups.sort(function(a, b) {
      if (a.lastActivity !== b.lastActivity) return b.lastActivity - a.lastActivity;
      var an = String(a.clientName || '').toLowerCase();
      var bn = String(b.clientName || '').toLowerCase();
      if (an !== bn) return an < bn ? -1 : 1;
      var ai = String(a.clientIP || '');
      var bi = String(b.clientIP || '');
      if (ai !== bi) return ai < bi ? -1 : 1;
      if (a.key !== b.key) return a.key < b.key ? -1 : 1;
      return a.order - b.order;
    });
    groups.forEach(function(g) { delete g.order; });
    return groups;
  }

  // Свёрнутые группы переживают перерисовку/опрос: ключи лежат в
  // sessionStorage. Если хранилище недоступно (private mode/iframe), состояние
  // продолжает работать в памяти страницы.
  function loadCollapsedSessionGroups() {
    if (collapsedSessionGroups) return collapsedSessionGroups;
    var map = {};
    try {
      var storage = window.sessionStorage;
      var raw = storage ? storage.getItem(SESSION_GROUPS_STORAGE_KEY) : null;
      if (raw) {
        var parsed = JSON.parse(raw);
        if (Array.isArray(parsed)) {
          parsed.forEach(function(k) {
            if (typeof k === 'string' && k) map[k] = true;
          });
        }
      }
    } catch (e) { /* sessionStorage недоступен или повреждён */ }
    collapsedSessionGroups = map;
    return map;
  }

  function saveCollapsedSessionGroups() {
    try {
      var storage = window.sessionStorage;
      if (!storage) return;
      var keys = [];
      Object.keys(collapsedSessionGroups || {}).forEach(function(k) {
        if (collapsedSessionGroups[k]) keys.push(k);
      });
      storage.setItem(SESSION_GROUPS_STORAGE_KEY, JSON.stringify(keys));
    } catch (e) { /* см. loadCollapsedSessionGroups */ }
  }

  // Дочерняя строка — прежние 7 ячеек и прежняя разметка. Подпись сессии:
  // chatId (если API его отдаёт), иначе короткий id сессии.
  function sessionChildRowHtml(s, groupKey) {
    var lastMs = sessionLastActivityMs(s);
    var idleMs = lastMs ? (Date.now() - lastMs) : NaN;
    var idl = isFinite(idleMs) ? MA.fmtDur(idleMs) : '-';
    var modelCell = MA.esc(s.model || '-');
    if (MA.isCloudModel(s.model)) modelCell += ' ☁️';
    // R229 (2026-10-22): бейдж протокола — OpenAI (/v1/...) или Ollama (/api/...).
    // В мониторе сессии выглядели одинаково, и жалобы «не работают инструменты»
    // (OpenAI-путь) и «n_ctx превышен» (Ollama-путь) было не различить по строке.
    var proto = String(s.protocol || '').toLowerCase();
    if (proto === 'openai') {
      modelCell += ' <span class="badge badge-green" title="OpenAI API (/v1/...)">OpenAI</span>';
    } else if (proto === 'ollama') {
      modelCell += ' <span class="badge badge-yellow" title="Ollama API (/api/...)">Ollama</span>';
    }
    var ipCol = MA.ipColor(s.clientIP);
    var ci = MA.getCI(s.clientName);
    // R1108: активность — не только SSE. Non-stream запрос тоже имеет
    // activeRequests>0; зелёная точка = streaming, янтарная = обычный
    // in-flight запрос, серая = idle.
    var activeReq = Number(s.activeRequests) || 0;
    var activeStreams = Number(s.activeStreams) || 0;
    var streaming = !!s.hasActiveStream || activeStreams > 0;
    var phaseSuffix = s.phase ? ' (' + s.phase + ')' : '';
    // R1113: явная привязка активной сессии к слоту плана. API отдаёт slots[]
    // (slot/class/ctx/requestId), поэтому оператор видит не только «сессия
    // активна», но и какой именно слот она занимает.
    var slotBadge = '';
    if (Array.isArray(s.slots) && s.slots.length > 0) {
      var slotNames = s.slots.map(function (a) {
        return (a.class || '?') + '#' + Number(a.slot || 0);
      });
      var slotTitle = s.slots.map(function (a) {
        return (a.class || '?') + '#' + Number(a.slot || 0) + '@' + Number(a.ctx || 0) +
          (a.requestId ? ' req ' + a.requestId : '') +
          (a.sessionId ? ' session ' + a.sessionId : '');
      }).join('; ');
      slotBadge = ' <span class="badge badge-info session-slot-badge" title="' +
        MA.esc(T('monitor.sessions.slotTitle') + ': ' + slotTitle) + '">' +
        MA.esc(T('monitor.sessions.slot', { slot: slotNames.join(', ') })) + '</span>';
    }
    var streamIndicator = '';
    if (streaming) {
      streamIndicator = ' <span title="' + MA.esc(T('monitor.sessions.activeStream') + phaseSuffix) +
        '" style="display:inline-block;width:8px;height:8px;border-radius:50%;background:#22c55e;margin-left:4px;box-shadow:0 0 6px #22c55e"></span>';
    } else if (activeReq > 0) {
      streamIndicator = ' <span title="' + MA.esc(T('monitor.sessions.activeRequest') + ' ×' + activeReq + phaseSuffix) +
        '" style="display:inline-block;width:8px;height:8px;border-radius:50%;background:#f59e0b;margin-left:4px;box-shadow:0 0 6px #f59e0b"></span>';
    } else if (s.requestCount > 0) {
      streamIndicator = ' <span title="Idle (last: ' + MA.esc(idl) + ')" style="display:inline-block;width:8px;height:8px;border-radius:50%;background:#94a3b8;margin-left:4px"></span>';
    }
    var sid = s.chatId || s.id;
    var sidLabel = (sid != null && sid !== '')
      ? MA.esc(String(sid).slice(0, 16)) + '…'
      : '-';
    // R1109: роли копии теперь явные. В shared-режиме (slotPlan/parallel>1)
    // у общей копии нет chat-владельца: показываем «общая копия» и инициатора
    // загрузки, но не даём кнопок назначения владельца. В exclusive-режиме
    // не-owner строка показывает фактического владельца, а не пустое поле.
    var ownershipMode = s.ownershipMode || 'exclusive';
    var loadInitiator = s.loadInitiatorChatId || s.loadInitiatorChatKey || '';
    var ownerBadge = '';
    if (ownershipMode === 'shared') {
      var sharedTitle = T('monitor.sessions.sharedCopy');
      if (loadInitiator) {
        sharedTitle += '; ' + T('monitor.sessions.loadInitiator', { chat: loadInitiator });
      }
      sharedTitle += '; ' + T('monitor.sessions.configOperator');
      ownerBadge = ' <span class="badge badge-info session-role-badge" title="' +
        MA.esc(sharedTitle) + '">' + MA.esc(T('monitor.sessions.sharedCopy')) + '</span>';
    } else if (s.isModelOwner) {
      ownerBadge = ' <span class="badge badge-green session-owner-badge" title="' +
        MA.esc(T('monitor.sessions.ownerTitle')) + '">' +
        MA.esc(T('monitor.sessions.owner')) + '</span>';
    } else if (s.modelOwnerChatId) {
      ownerBadge = ' <span class="badge badge-info session-role-badge" title="' +
        MA.esc(T('monitor.sessions.ownerOther', { chat: s.modelOwnerChatId })) + '">' +
        MA.esc(T('monitor.sessions.ownerOther', { chat: String(s.modelOwnerChatId).slice(0, 12) })) + '</span>';
    }
    // R910/R1109: ручное управление владельцем из Monitor. Назначать/освобождать
    // можно только exclusive-чат; shared-копия управляется профилем оператора.
    var ownerActions = '';
    if (ownershipMode !== 'shared' && s.chatKey && s.backendId && s.model && !MA.isCloudModel(s.model)) {
      var ownerAttrs = ' data-owner-backend="' + MA.esc(s.backendId) + '"' +
        ' data-owner-model="' + MA.esc(s.model) + '"' +
        ' data-owner-chat-key="' + MA.esc(s.chatKey) + '"' +
        ' data-owner-chat-id="' + MA.esc(!s.chatId && s.id ? s.id : (s.chatId || '')) + '"';
      if (s.isModelOwner) {
        ownerActions = ' <button type="button" class="owner-action owner-action-shape"' +
          ' data-owner-action="shape"' + ownerAttrs +
          ' title="' + MA.esc(T('monitor.sessions.ownerShapeTitle')) + '">' +
          MA.esc(T('monitor.sessions.ownerShape')) + '</button>' +
          ' <button type="button" class="owner-action owner-action-release"' +
          ' data-owner-action="release"' + ownerAttrs +
          ' title="' + MA.esc(T('monitor.sessions.ownerReleaseTitle')) + '">' +
          MA.esc(T('monitor.sessions.ownerRelease')) + '</button>';
      } else {
        ownerActions = ' <button type="button" class="owner-action owner-action-assign"' +
          ' data-owner-action="assign"' + ownerAttrs +
          ' title="' + MA.esc(T('monitor.sessions.ownerAssignTitle')) + '">' +
          MA.esc(T('monitor.sessions.ownerAssign')) + '</button>';
      }
    }
    return '<tr class="session-child-row" data-session-group-child="' + MA.esc(groupKey) + '">' +
      '<td>' + sidLabel + ownerBadge + ownerActions + '</td>' +
      '<td>' + MA.esc(s.backendId || '—') + streamIndicator + slotBadge + '</td>' +
      '<td>' + modelCell + '</td>' +
      '<td class="col-right">' + (s.requestCount || 0) + '</td>' +
      '<td class="col-right">' + idl + '</td>' +
      '<td><span style="color:' + ipCol + ';font-weight:600">' + MA.esc(s.clientIP || '-') + '</span></td>' +
      '<td>' + ci + ' <span style="color:' + ipCol + '">' + MA.esc(s.clientName || '-') + '</span></td>' +
    '</tr>';
  }

  function renderSessionGroupsTable(tb, visibleSessions) {
    if (!visibleSessions.length) {
      tb.innerHTML = '<tr><td colspan="7" style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</td></tr>';
      return;
    }
    var collapsed = loadCollapsedSessionGroups();
    var groups = groupSessionsByClient(visibleSessions);
    var html = '';
    groups.forEach(function(g) {
      var expanded = !collapsed[g.key];
      var nameText = g.clientName ? MA.esc(g.clientName) : '-';
      var ipText = g.clientIP ? MA.esc(g.clientIP) : '-';
      var ipCol = MA.ipColor(g.clientIP);
      var icon = MA.getCI(g.clientName);
      var activeChats = g.sessions.filter(function(s) {
        return !!(s && (s.hasActiveStream || Number(s.activeRequests) > 0 || Number(s.activeStreams) > 0));
      }).length;
      // Плашка клиента: одна строка на весь стол (colspan=7), внутри —
      // настоящая кнопка с aria-expanded, чтобы работала клавиатура и скринридер.
      html += '<tr class="session-group-row" data-session-group-row="' + MA.esc(g.key) + '">' +
        '<td colspan="7">' +
          '<button type="button" class="session-group-toggle" data-session-group="' + MA.esc(g.key) + '"' +
            ' aria-expanded="' + (expanded ? 'true' : 'false') + '"' +
            ' title="' + MA.esc(T('monitor.sessions.toggle')) + '">' +
            '<span class="session-group-caret" aria-hidden="true">▸</span>' +
            '<span class="session-group-icon" aria-hidden="true">' + icon + '</span>' +
            '<span class="session-group-name" style="color:' + ipCol + '">' + nameText + '</span>' +
            '<span class="session-group-ip" style="color:' + ipCol + '">' + ipText + '</span>' +
            '<span class="session-group-count">' + MA.esc(T('monitor.table.sessionsCount')) + ': ' + g.sessions.length +
              (activeChats > 0 ? ' · ' + MA.esc(T('monitor.sessions.activeCount', { count: activeChats })) : '') +
            '</span>' +
          '</button>' +
        '</td>' +
      '</tr>';
      if (expanded) {
        g.sessions.forEach(function(s) { html += sessionChildRowHtml(s, g.key); });
      }
    });
    tb.innerHTML = html;
  }

  // Делегированный клик по кнопкам плашек: слушатель вешается на tbody один
  // раз, переживает перерисовку innerHTML при каждом опросе.
  function ensureSessionGroupClickHandler(tb) {
    if (!tb || typeof tb.addEventListener !== 'function') return;
    if (tb.__sessionGroupClickBound) return;
    tb.__sessionGroupClickBound = true;
    tb.addEventListener('click', function(e) {
      var node = e && e.target;
      while (node && node !== tb) {
        if (node.getAttribute && node.getAttribute('data-owner-action') != null) {
          if (typeof window.ownerControlAction === 'function') {
            window.ownerControlAction(
              node.getAttribute('data-owner-action') || '',
              node.getAttribute('data-owner-backend') || '',
              node.getAttribute('data-owner-model') || '',
              node.getAttribute('data-owner-chat-key') || '',
              node.getAttribute('data-owner-chat-id') || ''
            );
          }
          return;
        }
        if (node.getAttribute && node.getAttribute('data-session-group') != null) {
          toggleSessionGroup(node.getAttribute('data-session-group'));
          return;
        }
        node = node.parentNode;
      }
    });
  }

  function toggleSessionGroup(key) {
    if (!key) return;
    var collapsed = loadCollapsedSessionGroups();
    if (collapsed[key]) delete collapsed[key];
    else collapsed[key] = true;
    saveCollapsedSessionGroups();
    var tb = document.querySelector('#sessionsTable tbody');
    if (tb) renderSessionGroupsTable(tb, lastVisibleSessions);
  }

  function renderSessions(ss) {
    var visibleSessions = ss.filter(function(s) {
      if (!s) return false;
      if (MA.isTechnicalClient(s.clientName, s.userAgent)) return false;
      var idleMs = s.lastRequestAt ? (Date.now() - new Date(s.lastRequestAt).getTime()) : 999999;
      // Не скрываем сессии с активным streaming или non-stream запросом
      if (s.hasActiveStream || Number(s.activeRequests) > 0 || Number(s.activeStreams) > 0) return true;
      if ((s.requestCount || 0) === 0 && idleMs > 300000) return false;
      return true;
    });

    document.getElementById('sessionCount').textContent = visibleSessions.length;
    var tb = document.querySelector('#sessionsTable tbody');
    if (!tb) return;
    ensureSessionGroupClickHandler(tb);
    lastVisibleSessions = visibleSessions;
    renderSessionGroupsTable(tb, visibleSessions);
  }

  /**
   * Round 18f: hideOllamaOnlyPanels — скрывает Ollama-специфичные панели когда
   * в кластере нет Ollama-бэкендов. Это «Auto-Pull» (Ollama workflow) и
   * «Virtual Models» (Ollama slicer). Для llama.cpp-only setup эти панели
   * бесполезны и засоряют экран.
   *
   * Также скрываем Dispatch panel если routing mode = simple (нет scoring).
   * И AutoPull — если нет активных pulls и нет ollama-бэкендов.
   */
  function hideOllamaOnlyPanels(bk) {
    var hasOllama = bk.some(function (b) {
      var bt = b.backendType || b.BackendType || b.backend_type || b.type || '';
      return bt === 'ollama' || bt === '' || bt === 'ollama_api';
    });
    var hasLlamaCpp = bk.some(function (b) {
      var bt = b.backendType || b.BackendType || b.backend_type || b.type || '';
      return bt === 'llama_cpp';
    });

    // Auto-Pull — только Ollama. Скрываем если нет ollama-бэкендов.
    var autoPullPanel = document.getElementById('panelAutoPull');
    if (autoPullPanel) {
      autoPullPanel.style.display = hasOllama ? '' : 'none';
    }

    // Virtual Models — Ollama-специфичны (slicer). Скрываем если нет ollama-бэкендов.
    var vmPanel = document.getElementById('panelVirtualModels');
    if (vmPanel) {
      vmPanel.style.display = hasOllama ? '' : 'none';
    }

    // Dispatch Stats — generic, но описание modes (P1-P4) специфично для Ollama.
    // Не скрываем — может быть полезно для llama.cpp тоже.
  }


  function renderDiskNetwork(bk) {
    var body = document.getElementById('diskNetworkBody');
    if (!body) return;
    if (!bk.length) { body.innerHTML = '<div style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</div>'; return; }

    // Filter backends that actually have agent system metrics
    var hasSystemMetrics = function(b) {
      var s = b.system || {};
      return (s.diskTotal || s.diskUsed || s.diskFree || s.networkRX || s.networkTX) > 0;
    };
    var validBk = bk.filter(hasSystemMetrics);
    if (!validBk.length) {
      body.innerHTML = '<div style="color:var(--text-secondary);text-align:center;padding:16px">' +
        (T('monitor.diskNetwork.noAgentData') || 'Нет данных агента (disk/network)') +
        '</div>';
      return;
    }

    // Disk and Network cards per backend
    body.innerHTML = '<div style="display:flex;flex-wrap:wrap;gap:10px">' +
      validBk.map(function(b) {
        var s = b.system || {};
        var dTotal = s.diskTotal || 0;
        var dUsed = s.diskUsed || 0;
        var dFree = s.diskFree || 0;
        var nRX = s.networkRX || 0;
        var nTX = s.networkTX || 0;

        // Format bytes to human-readable
        function fmtBytes(bytes) {
          if (!bytes) return '—';
          if (bytes < 1024) return bytes + ' B';
          if (bytes < 1024*1024) return (bytes/1024).toFixed(1) + ' KB';
          if (bytes < 1024*1024*1024) return (bytes/1024/1024).toFixed(1) + ' MB';
          if (bytes < 1024*1024*1024*1024) return (bytes/1024/1024/1024).toFixed(1) + ' GB';
          return (bytes/1024/1024/1024/1024).toFixed(1) + ' TB';
        }
        function fmtNet(bytes) {
          if (!bytes) return '—';
          if (bytes < 1024) return bytes + ' B/s';
          if (bytes < 1024*1024) return (bytes/1024).toFixed(1) + ' KB/s';
          return (bytes/1024/1024).toFixed(1) + ' MB/s';
        }

        // Disk usage percent
        var dPct = dTotal > 0 ? (dUsed / dTotal * 100) : 0;
        var dColor = dPct >= 90 ? 'var(--danger)' : dPct >= 70 ? 'var(--warning)' : 'var(--success)';

        return '<div class="capacity-card" style="min-width:260px;flex:1">' +
          '<h4>' + MA.esc(b.id) + '</h4>' +
          // Disk
          '<div style="margin-bottom:8px">' +
            '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);margin-bottom:2px">💾 ' + T('monitor.diskNetwork.disk') + '</div>' +
            '<div class="capacity-bar"><div class="bar-track-wide"><div class="bar-fill-wide" style="width:' + dPct + '%;background:' + dColor + '"></div></div>' +
            '<span class="capacity-val" title="' + T('monitor.diskNetwork.used') + ': ' + fmtBytes(dUsed) + ' | ' + T('monitor.diskNetwork.free') + ': ' + fmtBytes(dFree) + '">' +
            fmtBytes(dUsed) + ' / ' + fmtBytes(dTotal) + '</span></div>' +
          '</div>' +
          // Network
          '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);margin-bottom:2px">🌐 ' + T('monitor.diskNetwork.network') + '</div>' +
          '<div style="display:flex;gap:16px;font-size:var(--font-size-xs)">' +
            '<div><span style="color:var(--accent)">▼ ' + T('monitor.diskNetwork.rx') + ':</span> <strong>' + fmtNet(nRX) + '</strong></div>' +
            '<div><span style="color:var(--warning)">▲ ' + T('monitor.diskNetwork.tx') + ':</span> <strong>' + fmtNet(nTX) + '</strong></div>' +
          '</div>' +
        '</div>';
      }).join('') + '</div>';
  }

  function renderCandidateBackends(candidates) {
    var countEl = document.getElementById('candidatesCount');
    var tb = document.querySelector('#candidatesTable tbody');
    var priorityLabels = { 1: T('monitor.candidates.p1Loaded'), 2: T('monitor.candidates.p2Warming'), 3: T('monitor.candidates.p3Free'), 4: T('monitor.candidates.p4Fallback') };
    var priorityColors = { 1: 'var(--success)', 2: 'var(--warning)', 3: 'var(--accent)', 4: 'var(--text-secondary)' };

    if (!tb) return; // Panel not rendered

    if (!candidates || candidates.length === 0) {
      if (countEl) countEl.textContent = '0';
      if (tb) tb.innerHTML = '<tr><td colspan="6" style="color:var(--text-secondary);text-align:center;padding:16px">' + T('renderers.no_candidate_data') + '</td></tr>';
      return;
    }

    if (countEl) countEl.textContent = candidates.length;

    tb.innerHTML = candidates.map(function(c) {
      var readyBadge = c.has_ready
        ? '<span class="badge badge-green">✅ ' + T('monitor.candidates.ready') + '</span>'
        : '<span class="badge badge-yellow">⏳ ' + T('monitor.candidates.warming') + '</span>';

      // Build groups HTML
      var groupsHtml = (c.groups || []).map(function(g) {
        var label = g.label || priorityLabels[g.priority] || 'P' + g.priority;
        var color = priorityColors[g.priority] || 'var(--text-secondary)';
        var bks = (g.backend_ids || []).map(function(bid) {
          return '<span class="badge badge-purple">' + MA.esc(bid) + '</span>';
        }).join(' ');
        return '<div style="display:flex;align-items:center;gap:6px;margin:2px 0">' +
          '<span class="badge" style="background:' + color + '20;color:' + color + ';border:1px solid ' + color + '40;font-size:var(--font-size-xs);font-weight:700;min-width:60px;text-align:center">P' + g.priority + ' ' + MA.esc(label) + '</span>' +
          '<span style="font-size:var(--font-size-xs)">' + (bks || '<span style="color:var(--text-secondary)">—</span>') + '</span>' +
          '</div>';
      }).join('');

      return '<tr>' +
        '<td><strong>' + MA.esc(c.model) + '</strong></td>' +
        '<td>' + readyBadge + '</td>' +
        '<td class="col-right">' + c.total + '</td>' +
        '<td style="font-size:var(--font-size-xs)">' + groupsHtml + '</td>' +
        '</tr>';
    }).join('');
  }

  function renderDispatchStats(qs) {
    var da = qs.dispatch_by_affinity || 0;
    var dl = qs.dispatch_by_load || 0;
    var dc = qs.dispatch_by_config || 0;
    var pt = qs.processed_total || (da + dl + dc);

    document.getElementById('dispatchAffinity').textContent = da.toLocaleString();
    document.getElementById('dispatchLoad').textContent = dl.toLocaleString();
    document.getElementById('dispatchConfig').textContent = dc.toLocaleString();
    document.getElementById('dispatchTotal').textContent = pt.toLocaleString();

    var total = da + dl + dc;
    if (total > 0) {
      document.getElementById('dispatchAffinityPct').textContent = (da / total * 100).toFixed(1) + '%';
      document.getElementById('dispatchLoadPct').textContent = (dl / total * 100).toFixed(1) + '%';
      document.getElementById('dispatchConfigPct').textContent = (dc / total * 100).toFixed(1) + '%';
    } else {
      document.getElementById('dispatchAffinityPct').textContent = '—';
      document.getElementById('dispatchLoadPct').textContent = '—';
      document.getElementById('dispatchConfigPct').textContent = '—';
    }
  }

  function renderModelOps(modelOps) {
    var tb = document.querySelector('#modelOpsTable tbody');
    var countEl = document.getElementById('modelOpsCount');
    if (!tb && !countEl) return; // Panel not rendered

    var ops = (modelOps && modelOps.operations) || [];
    if (!Array.isArray(ops)) ops = [];
    // R1221: terminal load/apply operations stay available after the request
    // finishes. Keep active operations first; append completed history.
    var recent = (modelOps && modelOps.recent) || [];
    if (Array.isArray(recent)) ops = ops.concat(recent);

    if (countEl) countEl.textContent = ops.length;

    if (!tb) return;
    if (ops.length === 0) {
      tb.innerHTML = '<tr><td colspan="6" style="color:var(--text-secondary);text-align:center;padding:16px">' + T('monitor.common.noData') + '</td></tr>';
      return;
    }

    tb.innerHTML = ops.map(function(op) {
      var opType = op.operation || '-';
      var modelName = op.modelName || '-';
      var backendId = op.backendId || '-';
      var startedAt = op.startedAt ? new Date(op.startedAt).toLocaleString() : '-';
      var duration = op.duration
        || (op.durationMs != null ? MA.fmtDur(op.durationMs)
          : (op.startedAt ? MA.fmtDur(Date.now() - new Date(op.startedAt).getTime()) : '-'));
      var status = op.status || 'running';

      var badgeClass = 'badge-info';
      if (status === 'running') badgeClass = 'badge-yellow';
      else if (status === 'complete' || status === 'completed') badgeClass = 'badge-green';
      else if (status === 'error' || status === 'failed') badgeClass = 'badge-red';

      // R1232: active operations carry worker progress (R1229); terminal
      // history carries the last snapshot (R1230). Keep it compact under the
      // status badge; the error detail stays in the title.
      var progress = op.progress && typeof op.progress === 'object' ? op.progress : null;
      var progressBits = [];
      if (progress) {
        if (progress.state) progressBits.push(String(progress.state));
        if (progress.elapsedMs) progressBits.push(MA.fmtDur(progress.elapsedMs));
      }
      var progressTitle = progress && progress.error ? String(progress.error) : '';
      var progressHtml = progressBits.length
        ? '<div style="font-size:var(--font-size-xs);color:var(--text-secondary);margin-top:2px"'
          + (progressTitle ? ' title="' + MA.esc(progressTitle) + '"' : '') + '>'
          + MA.esc(progressBits.join(' · ')) + '</div>'
        : '';
      return '<tr>' +
        '<td><span class="badge badge-purple">' + MA.esc(opType) + '</span></td>' +
        '<td><strong>' + MA.esc(modelName) + '</strong></td>' +
        '<td>' + MA.esc(backendId) + '</td>' +
        '<td class="col-right" style="font-size:var(--font-size-xs)">' + startedAt + '</td>' +
        '<td class="col-right" style="font-size:var(--font-size-xs)">' + duration + '</td>' +
        '<td><span class="badge ' + badgeClass + '">' + MA.esc(status) + '</span>' + progressHtml + '</td>' +
        '</tr>';
    }).join('');
  }

  window.updateUI = updateUI;
  window.switchBackendType = switchBackendType;
  window.renderBackendTypeSwitcher = renderBackendTypeSwitcher;
  // R92: текущий ПРИМЕНЯЕМЫЙ тип нужен плотности/топологии и тестам.
  window.getMonitorBackendType = effectiveMonitorType;
  // Сессии: помощники группировки/раскрытия — для тестов и отладки.
  window.MonitorSessions = {
    groupSessions: groupSessionsByClient,
    groupKeyOf: sessionGroupKey,
    toggle: toggleSessionGroup,
    isCollapsed: function(key) { return !!loadCollapsedSessionGroups()[key]; },
    storageKey: SESSION_GROUPS_STORAGE_KEY
  };
})();
