// demo-mode.js — R232 (2026-10-24): ДЕМО-РЕЖИМ WebUI.
//
// ЗАЧЕМ. Оператору нужно показать панель «как она работает» человеку без доступа
// к стенду: подключение клиентов, распределение запросов балансером, очередь,
// назначение донора (RPC-раскладка) и работу AutoTune. Показывать реальные
// данные нельзя (их нет / они приватные), а статичный скриншот не объясняет
// процессы.
//
// КАК ВКЛЮЧАЕТСЯ. ТОЛЬКО через env: `WEBUI_DEMO_MODE=1` у контейнера webui
// (entrypoint.sh пишет `DEMO_MODE: true` в config.js). В самом интерфейсе
// переключателя нет: это режим развёртывания, а не пользовательская настройка.
//
// ЧТО ДЕЛАЕТ. При включённом режиме:
//   1. перехватывает ВСЕ same-origin `/api/`-запросы и отвечает синтетикой
//      (реальный балансер не опрашивается, мутации запрещены — 403 read-only);
//   2. подставляет гостевую сессию (viewer): вход не запрашивается, админские
//      действия скрыты штатной ролевой логикой auth.js;
//   3. гоняет детерминированный сценарий (цикл 150 с): старт кластера и загрузка
//      qwen3.8 → клиенты Cline/Open WebUI/curl → очередь → назначение донора по
//      RPC → AutoTune (рекомендация, reload, проверка) → стабильная работа;
//   4. показывает баннер «ДЕМО» и панель «Демо-сценарий» с текущей фазой,
//      счётчиками и лентой событий;
//   5. шлёт синтетические `ws-message` (autotune_reload_triggered/succeeded),
//      чтобы тосты AutoTune тоже были видны.
//
// ВАЖНО: числа сценария согласованы с живым замером R231 (qwen3.8 27B Q4,
// ctx 16384, мастер 8 ГБ + донор 8 ГБ): 20/66 слоёв на GPU до донора, 48/66
// после (26 CUDA0 + 22 RPC0), скорость 0.71 → 2.08 tok/s. Время в демо
// УСКОРЕНО (иначе один ответ шёл бы 2 минуты) — это честно подписано в баннере.
(function () {
  'use strict';

  function flag(v) {
    if (v === true || v === 1) { return true; }
    return /^(1|true|yes|on)$/i.test(String(v === undefined || v === null ? '' : v));
  }

  var CFG = (typeof window !== 'undefined' && window.WEBUI_CONFIG) || {};
  var ENABLED = flag(CFG.DEMO_MODE);
  var CYCLE_SEC = 150;
  var MODEL = 'Qwen3.8-27B-UD-Q4_K_M';
  var GEMMA = 'gemma-4-E4B-it-Q4_K_M';
  var DONOR_NODE = 'donor.local:50052';
  var startedAt = Date.now();

  // --- сценарий -----------------------------------------------------------

  var CLIENTS = [
    { key: 'cline-1', name: 'Cline', ip: '192.0.2.55', model: MODEL, join: 3, leave: 138 },
    { key: 'owui-1', name: 'Open WebUI', ip: '192.0.2.100', model: GEMMA, join: 9, leave: 143 },
    { key: 'cline-2', name: 'Cline', ip: '192.0.2.100', model: MODEL, join: 16, leave: 146 },
    { key: 'curl-1', name: 'curl/8.5', ip: '192.0.2.42', model: MODEL, join: 24, leave: 120 }
  ];

  var DONOR_AT = 45;       // донор входит в раскладку
  var TUNE_REC_AT = 80;    // AutoTune увидел sub-optimal
  var TUNE_RELOAD_AT = 86; // reload (unload+load)
  var TUNE_DONE_AT = 94;   // конфигурация применена и подтверждена
  var TUNE_OK_AT = 96;     // анализ: optimal

  function simNow() {
    var ms = (Date.now() - startedAt) % (CYCLE_SEC * 1000);
    if (ms < 0) { ms = 0; }
    return { t: ms / 1000, cycle: Math.floor((Date.now() - startedAt) / (CYCLE_SEC * 1000)) };
  }

  function iso(t, base) {
    return new Date((base || startedAt) + t * 1000).toISOString();
  }

  function round(n) { return Math.round(n); }

  // tr — перевод строки демо-UI через общий каталог WebUI. Фолбэк — русская
  // строка: демо должно работать и на странице без i18n (тесты/урезанный образ).
  function tr(key, params, fallback) {
    try {
      if (typeof window !== 'undefined' && window.I18N && window.I18N.t) {
        var v = window.I18N.t(key, params);
        if (v && v !== key) { return v; }
      }
    } catch (e) { /* ignore */ }
    return fallback;
  }

  function phaseAt(t) {
    if (t < 8) {
      return { id: 'boot', titleKey: 'demo.phase.boot.title', noteKey: 'demo.phase.boot.note',
        title: 'Загрузка модели на мастер', note: 'qwen3.8 · 15.3 GB · ctx 16384 · KV q8_0' };
    }
    if (t < 14) {
      return { id: 'clients', titleKey: 'demo.phase.clients.title', noteKey: 'demo.phase.clients.note',
        title: 'Клиенты подключаются', note: 'один адрес балансера — клиенты не знают, где модель' };
    }
    if (t < DONOR_AT) {
      return { id: 'queue', titleKey: 'demo.phase.queue.title', noteKey: 'demo.phase.queue.note',
        title: 'Очередь и распределение', note: 'слот один: запросы ждут, балансер ведёт очередь' };
    }
    if (t < TUNE_REC_AT) {
      return { id: 'donor', titleKey: 'demo.phase.donor.title', noteKey: 'demo.phase.donor.note',
        title: 'Назначение донора (RPC)', note: '22 слоя уходят на донора; CPU-слоёв 46 → 18' };
    }
    if (t < TUNE_DONE_AT) {
      return { id: 'autotune', titleKey: 'demo.phase.autotune.title', noteKey: 'demo.phase.autotune.note',
        title: 'AutoTune: анализ и применение', note: 'KV q4_0 → f16; проверка бюджета 8.0 GB' };
    }
    if (t < 128) {
      return { id: 'steady', titleKey: 'demo.phase.steady.title', noteKey: 'demo.phase.steady.note',
        title: 'Стабильная работа', note: 'AutoTune: optimal · очередь пуста · донор в раскладке' };
    }
    return { id: 'cooldown', titleKey: 'demo.phase.cooldown.title', noteKey: 'demo.phase.cooldown.note',
      title: 'Завершение демо-цикла', note: 'через несколько секунд сценарий повторится' };
  }

  // arrivalTimes — детерминированные моменты прихода запросов (ускоренно).
  function arrivalTimes(tEnd) {
    var list = [];
    var t = 14;
    while (t <= 132 && list.length < 200) {
      list.push(t);
      var interval = t < 44 ? 2.5 : (t < TUNE_DONE_AT ? 4 : 6);
      t += interval;
    }
    return list.filter(function (a) { return a <= tEnd + 0.0001; });
  }

  function activeClients(t) {
    return CLIENTS.filter(function (c) { return t >= c.join && t < c.leave; });
  }

  // computeState — вся картина «на момент t секунд сценария».
  function computeState(tSec) {
    var t = Math.max(0, Math.min(CYCLE_SEC, Number(tSec) || 0));
    var donorOn = t >= DONOR_AT;
    var tuned = t >= TUNE_DONE_AT;

    var slots = donorOn ? [{ id: 'master', name: 'cppworker-gpu', free: 0 }, { id: 'donor', name: 'rpc-donor', free: 0 }]
                        : [{ id: 'master', name: 'cppworker-gpu', free: 0 }];
    var duration = tuned ? 5 : (donorOn ? 6 : 9);
    var arrivals = arrivalTimes(t);
    var requests = [];
    var cycleClients = activeClients(t);
    for (var i = 0; i < arrivals.length; i++) {
      var arrival = arrivals[i];
      var slot = slots[0];
      for (var s = 1; s < slots.length; s++) {
        if (slots[s].free < slot.free) { slot = slots[s]; }
      }
      var start = Math.max(arrival, slot.free);
      var end = start + duration;
      slot.free = end;
      var client = CLIENTS[i % CLIENTS.length];
      requests.push({
        id: 'req-' + String(i + 1).padStart(3, '0'),
        arrival: arrival,
        start: start,
        end: end,
        backend: slot.id,
        backendName: slot.name,
        model: client.model,
        client: client,
        sessionId: 'sess-' + client.key,
        waitMs: round((start - arrival) * 1000)
      });
    }

    var pending = requests.filter(function (r) { return r.start > t + 0.0001; });
    var processing = requests.filter(function (r) { return r.start <= t + 0.0001 && r.end > t; });
    var done = requests.filter(function (r) { return r.end <= t + 0.0001; });

    // R238: монитор показывает «живые» цифры, а не только раскладку слоёв.
    // Считаем те же величины, что отдаёт настоящий балансер:
    //   activeRequests    — сколько запросов бэкенд держит прямо сейчас;
    //   requestsPerSecond — сколько ответов он отдал за последние RATE_WIN с;
    //   recentRequests/recentResponses — последние назначения и завершения,
    //     из них canvas-conveyor рисует частицы запроса и ОТВЕТА (с подписями),
    //     поэтому конвейер отражает реальный путь backend -> балансер -> клиент.
    //
    // Окно 10 с, а не 6: до донора один слот выдаёт ответ раз в ~9 с, и в окне
    // 6 с событие часто не попадало вовсе — конвейер выглядел пустым, а RPS
    // показывал 0 между завершениями.
    var RATE_WIN = 10;
    var startedRecent = requests.filter(function (r) {
      return r.start <= t + 0.0001 && r.start > t - RATE_WIN;
    });
    var doneRecent = done.filter(function (r) { return r.end > t - RATE_WIN; });
    function ratePerSec(list) { return Number((list.length / RATE_WIN).toFixed(2)); }

    var loaded = t >= 8 && !(t >= TUNE_RELOAD_AT && t < TUNE_DONE_AT);
    var loading = (t >= 0 && t < 8) || (t >= TUNE_RELOAD_AT && t < TUNE_DONE_AT);
    var loadProgress = t < 8 ? round((t / 8) * 100) : (t >= TUNE_RELOAD_AT && t < TUNE_DONE_AT ? round(((t - TUNE_RELOAD_AT) / (TUNE_DONE_AT - TUNE_RELOAD_AT)) * 100) : 100);

    var layers = donorOn
      ? [{ device: 'CPU', from: 0, to: 17, count: 18 },
         { device: 'CUDA0', from: 18, to: 43, count: 26 },
         { device: 'RPC0', from: 44, to: 65, count: 22, node: DONOR_NODE }]
      : [{ device: 'CPU', from: 0, to: 45, count: 46 },
         { device: 'CUDA0', from: 46, to: 65, count: 20 }];
    var gpuLayers = donorOn ? 48 : 20;
    var rpcLayers = donorOn ? 22 : 0;

    var modelInfo = {
      name: MODEL,
      path: '/demo/models/' + MODEL + '.gguf',
      size: 16464440224,
      vramUsage: donorOn ? 5571 : 5172,
      ramUsage: donorOn ? 8750 : 10184,
      contextLength: 16384,
      batchSize: 512,
      numGpuLayers: gpuLayers,
      quantization: 'Q4_K_M',
      state: loaded ? 'loaded' : (loading ? 'loading' : 'loaded'),
      architecture: 'qwen35moe',
      nLayers: 66,
      nEmbd: 5120,
      nKvHeads: 8,
      headDimK: 128,
      maxContext: 131072,
      kvCacheType: tuned ? 'f16' : 'q4_0',
      feasibleMaxContext: 131072,
      loadedAt: iso(loaded ? 8 : 0),
      deviceLayersExact: layers,
      deviceLayers: layers
    };

    var activeMaster = processing.filter(function (r) { return r.backend === 'master'; }).length;
    var activeDonor = processing.filter(function (r) { return r.backend === 'donor'; }).length;
    var gpuUsageMaster = round(Math.min(99, 34 + activeMaster * 42 + (pending.length > 0 ? 8 : 0)));
    var gpuUsageDonor = donorOn ? round(Math.min(99, 22 + activeDonor * 46)) : 0;
    var vramUsedMaster = donorOn ? 7420 : 7560;
    var vramFreeMaster = 8191 - vramUsedMaster;
    var tokS = donorOn ? (tuned ? 2.15 : 2.08) : 0.71;
    // RPS — не «красивое число», а реальная скорость завершений в сценарии:
    // сколько запросов доработало до ответа за последние RATE_WIN секунд.
    var masterRps = ratePerSec(doneRecent.filter(function (r) { return r.backend === 'master'; }));
    var donorRps = donorOn ? ratePerSec(doneRecent.filter(function (r) { return r.backend === 'donor'; })) : 0;
    var rps = Number((masterRps + donorRps).toFixed(2));

    var modelOps = [];
    if (t < 8) {
      modelOps.push({ operation: 'load', modelName: MODEL, backendId: 'cppworker-gpu-bundled-agent', startedAt: iso(0), duration: round(t) + 's', status: 'running', progress: loadProgress });
    }
    if (t >= TUNE_RELOAD_AT && t < TUNE_DONE_AT) {
      modelOps.push({ operation: 'reload', modelName: MODEL, backendId: 'cppworker-gpu-bundled-agent', startedAt: iso(TUNE_RELOAD_AT), duration: round(t - TUNE_RELOAD_AT) + 's', status: 'running', progress: loadProgress });
    }

    function backendBase(id, name, host, type, status, role) {
      return {
        id: id, name: name, host: host, type: type, backendType: type, status: status,
        role: role, weight: 1, labels: role === 'donor' ? ['rpc:donor', 'gpu:sm_120'] : ['gpu:sm_86'],
        // R238: монитор читает activeRequests/maxConcurrentRequests (стат-бар,
        // блок балансера, плитки бэкендов и конвейер). Без них поле Active было
        // всегда 0, а частицы «запрос/ответ» не рождались вовсе.
        activeRequests: 0, maxConcurrentRequests: 1, freeSlots: 1,
        requestsPerSecond: 0,
        maxConcurrentReqs: 1, maxModels: 1, apiStyle: 'openai', gpuMode: 'auto',
        score: role === 'donor' ? 0.78 : 0.91,
        ollama: { requestsPerSecond: 0, backendCapacity: { freeVram: 1024, loadableModelCount: 1, guaranteedVram: 512, mode: 'gpu', availableModels: [] } }
      };
    }

    var master = backendBase('cppworker-gpu-bundled-agent', tr('demo.backend.master', null, 'cppworker GPU (мастер)'), '127.0.0.1', 'llama_cpp', 'healthy', 'main');
    master.gpu = { usagePercent: gpuUsageMaster, memoryTotal: 8191, memoryUsed: vramUsedMaster, memoryFree: vramFreeMaster, temperature: 64, powerUsage: 180, powerLimit: 350, gpuClock: 1800, memClock: 7000 };
    master.vram = { usagePercent: round((vramUsedMaster / 8191) * 100), totalGB: 8, usedGB: Number((vramUsedMaster / 1024).toFixed(2)) };
    master.system = { cpuUsagePercent: donorOn ? 34 : 62, memoryUsagePercent: donorOn ? 52 : 74, diskTotal: 500472979456, diskUsed: 209089773568, diskFree: 291383205888, networkRX: 1842176 + processing.length * 1048576, networkTX: 1024512 + processing.length * 524288 };
    master.models = loaded ? [MODEL] : [];
    master.loadedModels = (loaded || loading) ? [Object.assign({}, modelInfo, { state: loaded ? 'loaded' : 'loading' })] : [];
    master.rpcEnabled = donorOn;
    master.rpcServersActive = donorOn ? [DONOR_NODE] : [];
    master.rpcServers = donorOn ? [DONOR_NODE] : [];
    master.rpcLayout = { enabled: donorOn, mode: 'auto', servers: donorOn ? [DONOR_NODE] : [], degraded: false, reason: '' };
    master.rpcLink = { mbps: 8947, node: 'cppworker-gpu:18092', measuredAt: iso(2), source: 'lb-rpc-link-probe' };
    master.rpcNode = { enabled: false, running: false, listening: false };
    master.loadingModels = loading ? [Object.assign({}, modelInfo, { state: 'loading', progress: loadProgress })] : [];
    master.loadingModelCount = loading ? 1 : 0;
    master.loadedModelCount = loaded ? 1 : 0;
    master.autoTune = autoTuneAt(t);
    master.activeRequests = activeMaster;
    master.freeSlots = Math.max(0, 1 - activeMaster);
    master.requestsPerSecond = masterRps;
    master.ollama.requestsPerSecond = masterRps;

    var donor = backendBase('rpc-donor', tr('demo.backend.donor', null, 'donor (узел RPC)'), 'donor.local', 'llama_cpp', donorOn ? 'healthy' : 'offline', 'donor');
    donor.gpu = { usagePercent: gpuUsageDonor, memoryTotal: 8123, memoryUsed: donorOn ? 6200 : 1090, memoryFree: donorOn ? 1923 : 7033, temperature: 58, powerUsage: donorOn ? 95 : 18, powerLimit: 140, gpuClock: 2100, memClock: 7000 };
    donor.vram = { usagePercent: donorOn ? 76 : 13, totalGB: 8, usedGB: donorOn ? 6.05 : 1.06 };
    donor.system = { cpuUsagePercent: donorOn ? 22 : 6, memoryUsagePercent: donorOn ? 38 : 12, diskTotal: 1000965890048, diskUsed: 322122547200, diskFree: 678843342848, networkRX: donorOn ? 8947 * 1048576 / 8 : 0, networkTX: donorOn ? 8947 * 1048576 / 8 : 0 };
    donor.models = [];
    donor.loadedModels = [];
    donor.rpcEnabled = false;
    donor.rpcServersActive = [];
    donor.autoTune = { autoTuneEnabled: true, overallSeverity: 'ok', overallSummary: tr('demo.autotune.summary_none', null, 'no models loaded'), models: [] };
    donor.activeRequests = activeDonor;
    donor.freeSlots = donorOn ? Math.max(0, 1 - activeDonor) : 0;
    donor.requestsPerSecond = donorRps;
    donor.ollama.requestsPerSecond = donorRps;

    var image = backendBase('imageworker', 'imageworker', '127.0.0.1', 'image_cpp', 'healthy', 'standalone');
    image.gpu = { usagePercent: 0, memoryTotal: 8191, memoryUsed: 1200, memoryFree: 6991 };
    image.vram = { usagePercent: 15, totalGB: 8, usedGB: 1.17 };
    image.system = { cpuUsagePercent: 4, memoryUsagePercent: 18, diskTotal: 500472979456, diskUsed: 409089773568, diskFree: 91383205888, networkRX: 0, networkTX: 0 };
    image.models = [];
    image.loadedModels = [];

    var backends = [master, donor, image];

    var sessions = CLIENTS.filter(function (c) { return t >= c.join; }).map(function (c) {
      var mine = requests.filter(function (r) { return r.client.key === c.key; });
      var last = mine[mine.length - 1];
      var busy = processing.filter(function (r) { return r.client.key === c.key; }).length;
      return {
        id: c.ip + '::' + c.name + '::' + c.model,
        backendId: last ? (last.backend === 'donor' ? 'rpc-donor' : 'cppworker-gpu-bundled-agent') : '',
        model: c.model,
        clientIP: c.ip,
        clientName: c.name,
        requestCount: mine.length,
        activeRequests: busy,
        hasActiveStream: busy > 0,
        lastRequestAt: iso(last ? last.start : c.join),
        protocol: c.name === 'Open WebUI' ? 'ollama' : 'openai',
        active: t < c.leave
      };
    });

    var queueAll = pending.map(function (r, idx) {
      return {
        model: r.model, target: null, status: 'pending',
        enqueued: iso(r.arrival), sessionId: r.sessionId, requestId: r.id, position: idx + 1,
        waitMs: round((t - r.arrival) * 1000)
      };
    }).concat(processing.map(function (r) {
      return {
        model: r.model, target: r.backendName, status: 'processing',
        enqueued: iso(r.arrival), sessionId: r.sessionId, requestId: r.id, waitMs: r.waitMs
      };
    }));

    var history = done.slice(-10).reverse().map(function (r) {
      return {
        model: r.model, backend: r.backendName, status: 'done',
        waitMs: r.waitMs, processedAt: iso(r.end), requestId: r.id, sessionId: r.sessionId,
        durationMs: round((r.end - r.start) * 1000)
      };
    });

    var avgWait = pending.length
      ? round(pending.reduce(function (sum, r) { return sum + (t - r.arrival) * 1000; }, 0) / pending.length)
      : 0;

    var queueStats = {
      current_size: pending.length,
      pending_count: pending.length,
      processing_count: processing.length,
      processed_total: 1240 + simNow().cycle * 40 + done.length,
      max_size: 100,
      avg_wait_time_ms: avgWait,
      workers: 4,
      timeout_sec: 30,
      dispatch_by_affinity: 8750 + done.length,
      dispatch_by_load: 4520 + (donorOn ? 12 : 0),
      dispatch_by_config: 2150
    };

    var events = buildEvents(t, requests, pending, processing, done);

    // recentClients — кто недавно слал запросы (canvas-conveyor: discovery-частицы
    // с подписью клиента, как «HTTP-запросы вообще» в живом мониторе).
    var recentByClient = {};
    requests.forEach(function (r) {
      if (r.arrival <= t - 12 || r.arrival > t) { return; }
      var k = r.client.key;
      var e = recentByClient[k];
      if (!e) {
        e = recentByClient[k] = {
          clientName: r.client.name, clientIP: r.client.ip, model: r.model,
          requestCount: 0, lastRequestAt: iso(r.arrival)
        };
      }
      e.requestCount += 1;
      e.lastRequestAt = iso(r.arrival);
    });
    var recentClients = Object.keys(recentByClient).map(function (k) { return recentByClient[k]; });

    // recentRequests / recentResponses — точные события сценария для конвейера:
    // первая даёт частицу «клиент → балансер → бэкенд», вторая — ОТВЕТ
    // «бэкенд → балансер → клиент» (та самая обратная ветка, которой раньше не было).
    var recentRequests = startedRecent.map(function (r) {
      return {
        requestId: r.id, sessionId: r.sessionId, clientName: r.client.name, clientIP: r.client.ip,
        model: r.model, backend: r.backend, backendName: r.backendName,
        // backendId — id бэкенда, как его знает /api/v1/backends. Конвейер ищет
        // узел по id и не может промахнуться из-за «человеческого» backendName.
        backendId: r.backend === 'donor' ? 'rpc-donor' : 'cppworker-gpu-bundled-agent',
        at: iso(r.start), waitMs: r.waitMs
      };
    });
    var recentResponses = doneRecent.map(function (r) {
      return {
        requestId: r.id, sessionId: r.sessionId, clientName: r.client.name, clientIP: r.client.ip,
        model: r.model, backend: r.backend, backendName: r.backendName,
        backendId: r.backend === 'donor' ? 'rpc-donor' : 'cppworker-gpu-bundled-agent',
        at: iso(r.end), durationMs: round((r.end - r.start) * 1000), waitMs: r.waitMs
      };
    });

    return {
      t: t, cycle: simNow().cycle, phase: phaseAt(t),
      donorOn: donorOn, tuned: tuned, loaded: loaded, loading: loading, loadProgress: loadProgress,
      model: modelInfo, layers: layers, gpuLayers: gpuLayers, rpcLayers: rpcLayers,
      tokS: tokS, rps: rps, requests: requests, pending: pending, processing: processing, done: done,
      totalRequests: queueStats.processed_total,
      recentClients: recentClients, recentRequests: recentRequests, recentResponses: recentResponses,
      // Модель в warming-состоянии — конвейер рисует оранжевые частицы загрузки.
      warmingUpModels: loading ? [MODEL] : [],
      backends: backends, sessions: sessions, queueAll: queueAll, history: history,
      queueStats: queueStats, avgWait: avgWait,
      autoTune: autoTuneAt(t), events: events, modelOps: modelOps,
      clients: activeClients(t), clientCount: activeClients(t).length
    };
  }

  function buildEvents(t, requests, pending, processing, done) {
    var list = [];
    if (t >= CLIENTS[0].join) {
      // «Сводка по клиентам» держит категорию client в ленте даже тогда, когда
      // подключения остались далеко в прошлом (иначе панель в steady-фазе
      // показывает только последние queue/assign-события).
      list.push({ at: t, icon: '👥', kind: 'client',
        text: tr('demo.ev.clientsActive', { count: activeClients(t).length }, 'клиентов в работе: ' + activeClients(t).length) });
    }
    CLIENTS.forEach(function (c) {
      if (t >= c.join) {
        list.push({ at: c.join, icon: '👤', kind: 'client',
          text: tr('demo.ev.clientJoin', { name: c.name, ip: c.ip }, 'клиент ' + c.name + ' подключился (' + c.ip + ')') });
      }
      if (t >= c.leave) {
        list.push({ at: c.leave, icon: '👋', kind: 'client',
          text: tr('demo.ev.clientLeave', { name: c.name }, 'клиент ' + c.name + ' отключился') });
      }
    });
    requests.forEach(function (r) {
      if (r.arrival > t) { return; }
      if (r.start > r.arrival + 0.01) {
        list.push({ at: r.arrival, icon: '⏳', kind: 'queue',
          text: tr('demo.ev.queued', { id: r.id, model: r.model }, 'запрос ' + r.id + ' встал в очередь (' + r.model + ')') });
      }
      if (r.start <= t) {
        var layerKey = r.backend === 'donor' ? 'demo.layers.donor' : (t >= DONOR_AT ? 'demo.layers.localDonor' : 'demo.layers.local');
        var layerFallback = r.backend === 'donor' ? '22 слоя на доноре' : (t >= DONOR_AT ? '26 слоёв локально' : '20 слоёв локально');
        list.push({
          at: r.start, icon: r.backend === 'donor' ? '🔗' : '⚖️', kind: 'assign',
          text: tr('demo.ev.assigned', { backend: r.backendName, model: r.model, layers: tr(layerKey, null, layerFallback) },
            'балансер → ' + r.backendName + ' · ' + r.model + ' · ' + layerFallback)
        });
      }
    });
    if (t >= DONOR_AT) {
      list.push({ at: DONOR_AT, icon: '🔗', kind: 'donor',
        text: tr('demo.ev.donor', null, 'донор подключён: RPC0 · 22 слоя (донабор VRAM ~5.6 GB)') });
    }
    if (t >= TUNE_REC_AT) {
      list.push({ at: TUNE_REC_AT, icon: '🛠', kind: 'autotune',
        text: tr('demo.ev.autotuneRec', null, 'AutoTune: рекомендация — KV q4_0 → f16 + все слои (бюджет 8.0 GB)') });
    }
    if (t >= TUNE_RELOAD_AT) {
      list.push({ at: TUNE_RELOAD_AT, icon: '🔄', kind: 'autotune',
        text: tr('demo.ev.autotuneReload', { model: MODEL }, 'AutoTune: reload модели (' + MODEL + ')') });
    }
    if (t >= TUNE_DONE_AT) {
      list.push({ at: TUNE_DONE_AT, icon: '✅', kind: 'autotune',
        text: tr('demo.ev.autotuneApplied', null, 'AutoTune: конфигурация применена и подтверждена (f16, 48/66 слоёв)') });
      list.push({ at: TUNE_OK_AT, icon: '🟢', kind: 'autotune',
        text: tr('demo.ev.autotuneOptimal', null, 'AutoTune: анализ — optimal, рекомендаций нет') });
    }
    list.sort(function (a, b) { return b.at - a.at; });
    return list.slice(0, 12);
  }

  function autoTuneAt(t) {
    if (t >= TUNE_OK_AT) {
      return {
        autoTuneEnabled: true, overallSeverity: 'ok',
        overallSummary: tr('demo.autotune.summary_optimal', null, '1 models, all optimal'),
        models: [{ modelName: MODEL, isSubOptimal: false, autoTuneEnabled: true, recommendations: [] }]
      };
    }
    if (t >= TUNE_REC_AT) {
      return {
        autoTuneEnabled: true, overallSeverity: 'warning',
        overallSummary: tr('demo.autotune.summary_suboptimal', null, '1 models, 1 sub-optimal'),
        models: [{
          modelName: MODEL, isSubOptimal: true, autoTuneEnabled: true,
          analysisReasoning: tr('demo.autotune.reasoning', { model: MODEL }, 'Найдено 2 проблемы для ' + MODEL),
          recommendations: [
            {
              severity: 'warning', category: 'kv_cache',
              message: tr('demo.autotune.kv_message', null,
                "KV cache 'q4_0' — sub-optimal, рекомендуется 'f16'"),
              suggestion: tr('demo.autotune.kv_suggestion', null,
                'Перезагрузить с kvCacheType=f16: f16 KV (1.2GB) для n_ctx=16384 влезает в бюджет 8.0GB (free+usage модели, model=3.9GB, резерв=0.4GB) → f16 (лучшее качество)'),
              currentKvCache: 'q4_0', recommendedKvCache: 'f16'
            },
            {
              severity: 'info', category: 'layers',
              message: tr('demo.autotune.layers_message', null,
                'num_gpu_layers=48 — sub-optimal, рекомендуется -1'),
              suggestion: tr('demo.autotune.layers_suggestion', null,
                'model=3.9GB + KV_f16(1.2GB) + резерв(0.4GB) влезают в бюджет 8.0GB — рекомендуем -1 (all layers)'),
              currentNumGpuLayers: 48, recommendedNumGpuLayers: -1
            }
          ],
          optimalKvCacheType: 'f16', optimalNumGpuLayers: -1
        }]
      };
    }
    return {
      autoTuneEnabled: true, overallSeverity: 'ok',
      overallSummary: tr('demo.autotune.summary_optimal', null, '1 models, all optimal'),
      models: [{ modelName: MODEL, isSubOptimal: false, autoTuneEnabled: true, recommendations: [] }]
    };
  }

  // --- API-роутер ---------------------------------------------------------

  // ORIGIN — свой origin страницы. Нужен, чтобы отличать СВОЙ абсолютный URL
  // (monitor/api.js склеивает `location.origin + '/api/...'`) от чужого: чужие
  // запросы демо не трогает. Пустая строка в Node-тестах/без window.
  function pageOrigin() {
    try {
      if (typeof window !== 'undefined' && window.location && window.location.origin) { return String(window.location.origin); }
    } catch (e) { /* ignore */ }
    return '';
  }
  var ORIGIN = pageOrigin();

  function stripBase(url) {
    var u = String(url || '');
    if (u.indexOf('http') === 0) {
      try {
        var parsed = new URL(u);
        if (ORIGIN && parsed.origin !== ORIGIN) { return null; }
        u = parsed.pathname + parsed.search;
      } catch (e) { return null; }
    }
    var base = String(CFG.API_BASE || '');
    if (base && u.indexOf(base) === 0) { u = u.slice(base.length); }
    u = u.split('#')[0];
    var q = u.indexOf('?');
    if (q >= 0) { u = u.slice(0, q); }
    return u;
  }

  function responseBody(path, method, st) {
    if (method !== 'GET' && method !== 'HEAD') {
      return { status: 403, body: { error: tr('demo.readonly', null, 'demo mode: read-only (изменения запрещены)'), demo: true } };
    }
    var p = path;
    if (p === '/api/v1/auth/me') {
      return { status: 200, body: { authenticated: true, usersConfigured: true, tokenAuth: false, csrf: 'demo-csrf', user: { name: 'demo-guest', role: 'viewer' }, demo: true } };
    }
    if (p === '/api/v1/auth/logout') { return { status: 200, body: { success: true, demo: true } }; }
    if (p === '/api/v1/cluster') {
      return { status: 200, body: {
        backends: st.backends, rps: Number(st.rps), totalRequests: st.totalRequests,
        // R238: монитор берёт отсюда recentClients/recentRequests/recentResponses
        // (частицы конвейера с подписями) и warmingUpModels (загрузка модели).
        recentClients: st.recentClients, recentRequests: st.recentRequests,
        recentResponses: st.recentResponses, warmingUpModels: st.warmingUpModels,
        backendEngine: 'llama_cpp', effectiveBackendType: 'llama_cpp', queue: { max_size: 100 }, timestamp: iso(st.t), demo: true } };
    }
    if (p === '/api/v1/backends') {
      return { status: 200, body: { backends: st.backends, totalBackends: st.backends.length, healthyBackends: st.backends.filter(function (b) { return b.status === 'healthy'; }).length, timestamp: iso(st.t), demo: true } };
    }
    if (p === '/api/v1/backends/roles' || p === '/api/v1/backends/metrics') {
      return { status: 200, body: { backends: st.backends, demo: true } };
    }
    if (p === '/api/v1/queue/stats') { return { status: 200, body: Object.assign({}, st.queueStats, { demo: true }) }; }
    if (p === '/api/v1/queue/details') {
      return { status: 200, body: { pending_count: st.pending.length, processing_count: st.processing.length, current_size: st.pending.length, processed_total: st.queueStats.processed_total, all: st.queueAll, demo: true } };
    }
    if (p === '/api/v1/queue/history') { return { status: 200, body: { history: st.history, demo: true } }; }
    if (p === '/api/v1/sessions') { return { status: 200, body: { sessions: st.sessions, demo: true } }; }
    if (p === '/api/v1/placement') {
      return { status: 200, body: { enabled: true, models: [{ model: MODEL, strategy: st.donorOn ? 'sharded' : 'single', reason: st.donorOn ? tr('demo.placement.reason_sharded', null, '48/66 слоёв на GPU (26 локально + 22 на доноре)') : tr('demo.placement.reason_single', null, '20/66 слоёв на GPU, остальные в RAM'), degraded: false }], demo: true } };
    }
    if (p === '/api/v1/candidates') {
      return { status: 200, body: [{
        model: MODEL, groups: [{ priority: 1, label: 'LOADED', backend_ids: ['cppworker-gpu-bundled-agent'] }],
        total: 1, has_ready: st.loaded
      }, {
        model: GEMMA, groups: [{ priority: 1, label: 'LOADED', backend_ids: ['cppworker-gpu-bundled-agent'] }],
        total: 1, has_ready: true
      }] };
    }
    if (p === '/api/v1/virtualmodels') { return { status: 200, body: { enabled: false, count: 0, models: [], demo: true } }; }
    if (p === '/api/v1/models/operations') { return { status: 200, body: { operations: st.modelOps, demo: true } }; }
    if (p === '/api/v1/admin/autotune') { return { status: 200, body: { backends: { 'cppworker-gpu-bundled-agent': st.autoTune }, demo: true } }; }
    if (p === '/api/v1/admin/autotune/history') {
      var hist = [];
      if (st.t >= TUNE_REC_AT) { hist.push({ timestamp: iso(TUNE_REC_AT), type: 'recommendation', backendId: 'cppworker-gpu-bundled-agent', model: MODEL, message: tr('demo.autotune.history_recommendation', null, 'KV q4_0 → f16 + все слои (бюджет 8.0 GB)') }); }
      if (st.t >= TUNE_RELOAD_AT) { hist.push({ timestamp: iso(TUNE_RELOAD_AT), type: 'reload_triggered', backendId: 'cppworker-gpu-bundled-agent', model: MODEL, message: tr('demo.autotune.history_reload', null, 'AutoTune reload') }); }
      if (st.t >= TUNE_DONE_AT) { hist.push({ timestamp: iso(TUNE_DONE_AT), type: 'reload_succeeded', backendId: 'cppworker-gpu-bundled-agent', model: MODEL, message: tr('demo.autotune.history_applied', null, 'конфигурация применена и подтверждена') }); }
      return { status: 200, body: { events: hist, demo: true } };
    }
    if (p === '/api/v1/autopull') { return { status: 200, body: { enabled: false, demo: true } }; }
    if (p === '/api/v1/autopull/status') { return { status: 200, body: { running: false, demo: true } }; }
    if (p === '/api/v1/agents/stats') { return { status: 200, body: { agents: [], total: 0, demo: true } }; }
    if (p === '/api/v1/config' || p === '/api/v1/cluster/config') {
      // initialized: true — иначе в демо вылезает «Мастер настройки» первого
      // запуска и закрывает собой сценарий (app.js спрашивает
      // SetupWizard.isInitialized → Api.config → GET /api/v1/cluster/config).
      return { status: 200, body: {
        initialized: true, backendType: 'llama_cpp',
        modelAffinity: true, sessionStickiness: true,
        useEnhancedScoring: true, predictionFiltering: true,
        gpuMaxUsage: 90, vramMaxUsage: 85, cpuMaxUsage: 80, ramMaxUsage: 85, minFreeDisk: 10,
        backendEngine: 'llama_cpp', demo: true
      } };
    }
    if (p === '/api/v1/cluster/models/loaded') {
      var loaded = st.loaded ? [{
        name: MODEL, model: MODEL, backendId: 'cppworker-gpu-bundled-agent', backend_id: 'cppworker-gpu-bundled-agent',
        size: 16450000000, sizeVram: 9200000000, contextLength: 16384, kvCacheType: st.model.kvCacheType
      }] : [];
      return { status: 200, body: { count: loaded.length, models: loaded, modelsPerBackend: { 'cppworker-gpu-bundled-agent': loaded.length }, demo: true } };
    }
    if (p === '/api/v1/cluster/models/loading') {
      return { status: 200, body: { count: st.loading ? 1 : 0, models: st.loading ? [{ name: MODEL, progress: st.loadProgress }] : [], demo: true } };
    }
    if (p === '/api/v1/proxy/logs' || p === '/api/v1/logs') {
      var logs = st.events.slice(0, 10).map(function (e) {
        return { timestamp: iso(e.at), level: e.kind === 'autotune' ? 'warn' : 'info', message: e.text, demo: true };
      });
      return { status: 200, body: { logs: logs, demo: true } };
    }
    if (p === '/api/v1/metrics' || p === '/api/v1/cluster/state') {
      return { status: 200, body: { backends: st.backends, demo: true } };
    }
    return { status: 200, body: { demo: true } };
  }

  function route(method, url, stOpt) {
    var path = stripBase(url);
    if (!path || path.indexOf('/api/') !== 0) { return null; }
    var st = stOpt || computeState(simNow().t);
    return responseBody(path, String(method || 'GET').toUpperCase(), st);
  }

  // --- перехват fetch (только same-origin /api/) --------------------------

  function installFetch() {
    if (typeof window === 'undefined' || typeof window.fetch !== 'function') { return; }
    if (window.__demoFetchInstalled) { return; }
    window.__demoFetchInstalled = true;
    var orig = window.fetch.bind(window);
    window.fetch = function (input, init) {
      var url = typeof input === 'string' ? input : ((input && input.url) || '');
      var method = String((init && init.method) || (input && input.method) || 'GET').toUpperCase();
      var path = stripBase(url);
      if (path === null || path.indexOf('/api/') !== 0) { return orig(input, init); }
      var res = responseBody(path, method, computeState(simNow().t));
      var body = JSON.stringify(res.body);
      var ResponseCtor = window.Response || (typeof Response !== 'undefined' ? Response : null);
      if (ResponseCtor) {
        return Promise.resolve(new ResponseCtor(body, {
          status: res.status,
          headers: { 'Content-Type': 'application/json', 'X-OllamaLegion-Demo': '1' }
        }));
      }
      return Promise.resolve({
        ok: res.status >= 200 && res.status < 300,
        status: res.status,
        headers: { get: function () { return 'application/json'; } },
        json: function () { return Promise.resolve(res.body); },
        text: function () { return Promise.resolve(body); }
      });
    };
  }

  // --- WebSocket-заглушка (никаких реальных соединений) -------------------

  function installWebSocket() {
    if (typeof window === 'undefined' || typeof window.WebSocket !== 'function') { return; }
    if (window.__demoWsInstalled) { return; }
    window.__demoWsInstalled = true;

    function DemoWebSocket(url) {
      var self = this;
      this.url = url;
      this.readyState = 0;
      this.onopen = null; this.onmessage = null; this.onclose = null; this.onerror = null;
      this._listeners = {};
      this._closed = false;
      setTimeout(function () {
        if (self._closed) { return; }
        self.readyState = 1;
        self._fire('open', {});
      }, 120);
    }
    DemoWebSocket.prototype._fire = function (type, ev) {
      var handler = this['on' + type];
      var listeners = this._listeners[type] || [];
      try { if (typeof handler === 'function') { handler(ev); } } catch (e) { /* ignore */ }
      for (var i = 0; i < listeners.length; i++) {
        try { listeners[i].call(this, ev); } catch (e2) { /* ignore */ }
      }
    };
    DemoWebSocket.prototype.addEventListener = function (type, fn) {
      (this._listeners[type] = this._listeners[type] || []).push(fn);
    };
    DemoWebSocket.prototype.removeEventListener = function (type, fn) {
      var arr = this._listeners[type] || [];
      var i = arr.indexOf(fn);
      if (i >= 0) { arr.splice(i, 1); }
    };
    DemoWebSocket.prototype.send = function () { /* read-only demo */ };
    DemoWebSocket.prototype.close = function () {
      if (this._closed) { return; }
      this._closed = true;
      this.readyState = 3;
      this._fire('close', { code: 1000, reason: 'demo' });
    };
    DemoWebSocket.CONNECTING = 0; DemoWebSocket.OPEN = 1; DemoWebSocket.CLOSING = 2; DemoWebSocket.CLOSED = 3;
    DemoWebSocket.prototype.CONNECTING = 0; DemoWebSocket.prototype.OPEN = 1; DemoWebSocket.prototype.CLOSING = 2; DemoWebSocket.prototype.CLOSED = 3;
    window.WebSocket = DemoWebSocket;
  }

  function announceWs() {
    if (typeof window === 'undefined' || typeof window.dispatchEvent !== 'function') { return; }
    try {
      window.dispatchEvent(new CustomEvent('ws-status', { detail: { connected: true } }));
    } catch (e) { /* CustomEvent недоступен (тесты) */ }
  }

  // Синтетические тосты AutoTune в момент фаз перезагрузки.
  var wsPhase = { reloadSent: false, doneSent: false, lastCycle: -1 };
  function pumpWsEvents(st) {
    if (typeof window === 'undefined' || typeof window.dispatchEvent !== 'function') { return; }
    if (wsPhase.lastCycle !== st.cycle) { wsPhase = { reloadSent: false, doneSent: false, lastCycle: st.cycle }; }
    function send(detail) {
      try { window.dispatchEvent(new CustomEvent('ws-message', { detail: detail })); } catch (e) { /* ignore */ }
    }
    if (st.t >= TUNE_RELOAD_AT && !wsPhase.reloadSent) {
      wsPhase.reloadSent = true;
      send({ eventType: 'autotune_reload_triggered', backendId: 'cppworker-gpu-bundled-agent', model: MODEL, severity: 'info', message: 'AutoTune: reload (KV q4_0 → f16)' });
    }
    if (st.t >= TUNE_DONE_AT && !wsPhase.doneSent) {
      wsPhase.doneSent = true;
      send({ eventType: 'autotune_reload_succeeded', backendId: 'cppworker-gpu-bundled-agent', model: MODEL, severity: 'info', message: 'AutoTune: конфигурация применена и подтверждена' });
    }
  }

  // --- EventSource-заглушка (SSE /api/v1/events) --------------------------
  //
  // notifications.js открывает `new EventSource('/api/v1/events?token=...')`.
  // EventSource не проходит через перехват fetch, поэтому без заглушки демо
  // страница всё равно стучится в балансер (гость получает 401, а стенд —
  // лишние запросы). Подменяем на локальный поток с теми же событиями, что
  // видит панель демо-сценария.

  var esInstances = [];
  var lastNotified = null;

  function installEventSource() {
    if (typeof window === 'undefined' || typeof window.EventSource !== 'function') { return; }
    if (window.__demoEventSourceInstalled) { return; }
    window.__demoEventSourceInstalled = true;

    function DemoEventSource(url) {
      var self = this;
      this.url = url;
      this.readyState = 0;
      this.onopen = null; this.onmessage = null; this.onerror = null;
      this._listeners = {};
      this._closed = false;
      esInstances.push(this);
      setTimeout(function () {
        if (self._closed) { return; }
        self.readyState = 1;
        self._fire('open', {});
      }, 100);
    }
    DemoEventSource.prototype._fire = function (type, ev) {
      var handler = this['on' + type];
      var listeners = (this._listeners[type] || []).slice();
      try { if (typeof handler === 'function') { handler(ev); } } catch (e) { /* ignore */ }
      for (var i = 0; i < listeners.length; i++) {
        try { listeners[i].call(this, ev); } catch (e2) { /* ignore */ }
      }
    };
    DemoEventSource.prototype.addEventListener = function (type, fn) {
      (this._listeners[type] = this._listeners[type] || []).push(fn);
    };
    DemoEventSource.prototype.removeEventListener = function (type, fn) {
      var arr = this._listeners[type] || [];
      var i = arr.indexOf(fn);
      if (i >= 0) { arr.splice(i, 1); }
    };
    DemoEventSource.prototype.close = function () {
      this._closed = true;
      this.readyState = 2;
      var i = esInstances.indexOf(this);
      if (i >= 0) { esInstances.splice(i, 1); }
    };
    DemoEventSource.CONNECTING = 0; DemoEventSource.OPEN = 1; DemoEventSource.CLOSED = 2;
    DemoEventSource.prototype.CONNECTING = 0; DemoEventSource.prototype.OPEN = 1; DemoEventSource.prototype.CLOSED = 2;
    window.EventSource = DemoEventSource;
  }

  // Синтетические уведомления: только значимые события (клиент, донор, AutoTune),
  // чтобы колокольчик не забивался очередью.
  function pumpNotifications(st) {
    if (!esInstances.length) { return; }
    var ev = st.events && st.events[0];
    if (!ev) { return; }
    var key = ev.kind + '@' + ev.at + ':' + ev.text;
    if (key === lastNotified) { return; }
    lastNotified = key;
    if (ev.kind !== 'client' && ev.kind !== 'donor' && ev.kind !== 'autotune') { return; }
    var payload = JSON.stringify({
      type: 'notification',
      id: 'demo-' + ev.kind + '-' + Math.round(ev.at),
      timestamp: iso(ev.at),
      severity: ev.kind === 'autotune' ? 'warning' : 'info',
      category: ev.kind,
      message: ev.text
    });
    var list = esInstances.slice();
    for (var i = 0; i < list.length; i++) {
      if (list[i]._closed) { continue; }
      try { list[i]._fire('message', { data: payload, type: 'message' }); } catch (e) { /* ignore */ }
    }
  }

  // --- UI: баннер + панель «Демо-сценарий» -------------------------------

  function esc(s) {
    return String(s === null || s === undefined ? '' : s).replace(/[&<>"]/g, function (c) {
      return ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c];
    });
  }

  // syncBannerHeight — отдать CSS реальную высоту баннера.
  //
  // Зачем: на телефоне текст «ДЕМО-РЕЖИМ · имитация… · данные синтетические…»
  // переносится на две-три строки, а body.demo-mode имел фиксированный
  // padding-top:34px. В итоге баннер накрывал шапку и кнопку-бургер, а бургер
  // оказывался под баннером (z-index баннера выше). Измеряем фактическую высоту
  // и через --demo-banner-h двигаем padding, сайдбар и бургер.
  function syncBannerHeight() {
    if (typeof document === 'undefined' || !document.body) { return; }
    var b = document.getElementById('demoModeBanner');
    if (!b) { return; }
    var h = 0;
    try {
      h = Math.round(b.getBoundingClientRect ? b.getBoundingClientRect().height : 0);
    } catch (e) { h = 0; }
    if (!h && b.offsetHeight) { h = b.offsetHeight; }
    if (h > 0 && document.body.style && document.body.style.setProperty) {
      document.body.style.setProperty('--demo-banner-h', h + 'px');
    }
  }

  // isIframe — monitor.html открывается и как отдельная страница, и внутри
  // index.html через iframe. В iframe баннер/панель демо уже нарисованы внешней
  // страницей: дублировать их нельзя, иначе в области монитора оказываются две
  // плашки и сдвинутый контент.
  function isIframe() {
    try {
      return typeof window !== 'undefined' && window.top && window.self && window.top !== window.self;
    } catch (e) { return true; }
  }

  function ensureUI() {
    if (typeof document === 'undefined' || !document.body) { return; }
    if (isIframe()) { return; }
    if (document.body.classList) { document.body.classList.add('demo-mode'); }
    if (!document.getElementById('demoModeBanner')) {
      var banner = document.createElement('div');
      banner.id = 'demoModeBanner';
      banner.className = 'demo-banner';
      banner.innerHTML = '<b data-i18n="demo.bannerTitle">🔶 ДЕМО-РЕЖИМ</b> · ' +
        '<span data-i18n="demo.bannerSubtitle">имитация кластера для гостевого просмотра</span> · ' +
        '<span data-i18n="demo.bannerNote">данные синтетические, только чтение, время ускорено</span>';
      if (document.body.insertBefore) { document.body.insertBefore(banner, document.body.firstChild); }
      else { document.body.appendChild(banner); }
      if (window.I18N && I18N.apply) { I18N.apply(banner); }
      syncBannerHeight();
    }
    if (!document.getElementById('demoScenario')) {
      var panel = document.createElement('div');
      panel.id = 'demoScenario';
      panel.className = 'demo-scenario';
      panel.innerHTML =
        '<div class="demo-scenario-head">' +
          '<span class="demo-scenario-title" data-i18n="demo.panelTitle">Демо-сценарий</span>' +
          '<button type="button" id="demoScenarioToggle" class="demo-scenario-toggle" data-i18n-title="demo.collapse" title="Свернуть">–</button>' +
        '</div>' +
        '<div class="demo-scenario-phase"><b id="demoPhase">…</b><span id="demoPhaseNote"></span></div>' +
        '<div class="demo-scenario-counters">' +
          '<span><span data-i18n="demo.clients">клиенты</span> <b id="demoClients">0</b></span>' +
          '<span><span data-i18n="demo.queue">очередь</span> <b id="demoQueue">0</b></span>' +
          '<span><span data-i18n="demo.gpu">GPU</span> <b id="demoGpu">0/0</b></span>' +
          '<span><span data-i18n="demo.donor">донор</span> <b id="demoRpc">0</b></span>' +
          '<span><span data-i18n="demo.tps">tok/s</span> <b id="demoTps">0</b></span>' +
          '<span><span data-i18n="demo.autotune">AutoTune</span> <b id="demoTune">ok</b></span>' +
        '</div>' +
        '<ol class="demo-scenario-feed" id="demoFeed"></ol>' +
        '<div class="demo-scenario-foot" data-i18n-html="demo.foot">Демо включается только через env <code>WEBUI_DEMO_MODE=1</code>.</div>';
      document.body.appendChild(panel);
      if (window.I18N && I18N.apply) { I18N.apply(panel); }
      var toggle = document.getElementById('demoScenarioToggle');
      if (toggle && toggle.addEventListener) {
        toggle.addEventListener('click', function () {
          if (panel.classList.toggle) { panel.classList.toggle('collapsed'); }
          toggle.textContent = (panel.classList && panel.classList.contains('collapsed')) ? '+' : '–';
        });
      }
      // R238: на телефоне панель по умолчанию свёрнута — развёрнутая она
      // занимала половину экрана и перекрывала счётчики/топологию. Гость
      // раскрывает её сам кнопкой «+».
      if (typeof window !== 'undefined' && window.innerWidth && window.innerWidth < 720) {
        if (panel.classList) { panel.classList.add('collapsed'); }
        if (toggle) { toggle.textContent = '+'; }
      }
    }
  }

  // hideNonDemoPages — служебные страницы (health/rpc-status/tp-pipeline/
  // virtual-models) не участвуют в демо (у них свои запросы и своя вёрстка),
  // поэтому в демо-режиме не показываем ссылки на них: гость не должен
  // попадать в страницы, где нет синтетики.
  function hideNonDemoPages() {
    if (typeof document === 'undefined' || !document.querySelectorAll) { return; }
    var links = document.querySelectorAll('a[href]');
    for (var i = 0; i < links.length; i++) {
      var href = String(links[i].getAttribute('href') || '');
      if (/^(health|rpc-status|tp-pipeline)\.html/i.test(href)) {
        links[i].style.display = 'none';
        links[i].setAttribute('data-demo-hidden', '1');
      }
    }
  }

  function setText(id, value) {
    var el = typeof document !== 'undefined' ? document.getElementById(id) : null;
    if (el) { el.textContent = String(value); }
  }

  function renderUI(st) {
    if (typeof document === 'undefined') { return; }
    ensureUI();
    setText('demoPhase', tr(st.phase.titleKey, null, st.phase.title));
    setText('demoPhaseNote', tr(st.phase.noteKey, null, st.phase.note));
    setText('demoClients', st.clientCount);
    setText('demoQueue', st.queueStats.current_size);
    setText('demoGpu', st.gpuLayers + '/' + st.model.nLayers);
    setText('demoRpc', st.rpcLayers);
    setText('demoTps', st.tokS.toFixed(2));
    setText('demoTune', st.autoTune.overallSeverity === 'ok'
      ? tr('demo.tune.optimal', null, 'optimal')
      : (st.autoTune.overallSeverity === 'warning'
        ? tr('demo.tune.recommendation', null, 'рекомендация')
        : tr('demo.tune.analysis', null, 'анализ')));
    var feed = document.getElementById('demoFeed');
    if (feed) {
      feed.innerHTML = st.events.slice(0, 8).map(function (e) {
        var mm = Math.floor(e.at / 60); var ss = Math.floor(e.at % 60);
        var ts = (mm < 10 ? '0' : '') + mm + ':' + (ss < 10 ? '0' : '') + ss;
        return '<li class="demo-ev demo-ev-' + esc(e.kind) + '"><span class="demo-ev-ts">' + ts + '</span>' +
          '<span class="demo-ev-icon">' + esc(e.icon) + '</span>' +
          '<span class="demo-ev-text">' + esc(e.text) + '</span></li>';
      }).join('');
    }
  }

  // refreshAppOnPhaseChange — демо идёт быстрее штатного опроса, поэтому на
  // смене фазы просим приложение перерисовать дашборд из уже полученных данных:
  // счётчики (модели, очередь) не отстают от ускоренного сценария на такт.
  var lastPhase = null;
  function refreshAppOnPhaseChange(st) {
    var key = st.phase.id + '#' + st.cycle;
    if (key === lastPhase) { return; }
    lastPhase = key;
    try {
      var app = (typeof window !== 'undefined') ? window.App : null;
      if (app && app.context && typeof app.context.refreshPage === 'function') {
        app.context.refreshPage('dashboard');
      }
    } catch (e) { /* демо не должно ломать страницу */ }
  }

  // hideIframeChrome — в iframe (monitor внутри index.html) не дублируем
  // служебные плашки внешней страницы: пользователь уже видит «гостя» и кнопку
  // «Выйти» в шапке WebUI, второй такой же блок в области монитора только
  // засоряет картинку.
  function hideIframeChrome() {
    if (typeof document === 'undefined') { return; }
    ['authUserChip', 'authBanner'].forEach(function (id) {
      var el = document.getElementById(id);
      if (el && el.style) { el.style.display = 'none'; }
    });
  }

  function startLoop() {
    if (typeof window === 'undefined') { return; }
    var st = computeState(simNow().t);
    ensureUI();
    if (isIframe()) {
      // auth.js создаёт чип асинхронно — прячем и сразу, и после первого ответа.
      hideIframeChrome();
      setTimeout(hideIframeChrome, 600);
      setTimeout(hideIframeChrome, 1500);
    }
    hideNonDemoPages();
    renderUI(st);
    announceWs();
    setTimeout(announceWs, 400);
    // Баннер меряем ещё раз после загрузки шрифтов/переносов, и следим за
    // поворотом экрана/ресайзом: от его высоты зависят отступ контента,
    // позиция сайдбара и бургера (см. syncBannerHeight).
    setTimeout(syncBannerHeight, 0);
    setTimeout(syncBannerHeight, 300);
    if (typeof window.addEventListener === 'function') {
      window.addEventListener('resize', syncBannerHeight);
    }
    setInterval(function () {
      var s = computeState(simNow().t);
      refreshAppOnPhaseChange(s);
      renderUI(s);
      pumpWsEvents(s);
      pumpNotifications(s);
    }, 1000);
  }

  // --- публичный объект ---------------------------------------------------

  var DemoMode = {
    enabled: ENABLED,
    cycleSec: CYCLE_SEC,
    state: function (tSec) { return computeState(tSec === undefined ? simNow().t : tSec); },
    route: route,
    responseBody: responseBody,
    phaseAt: phaseAt,
    autoTuneAt: autoTuneAt,
    _clients: CLIENTS,
    _timeline: { donorAt: DONOR_AT, recommendAt: TUNE_REC_AT, reloadAt: TUNE_RELOAD_AT, doneAt: TUNE_DONE_AT, okAt: TUNE_OK_AT }
  };
  try { window.DemoMode = DemoMode; } catch (e) { /* no window (tests) */ }

  if (!ENABLED) { return; }

  installFetch();
  installWebSocket();
  installEventSource();
  // R238d: язык переключили в WebUI — переводим баннер/панель и перерисовываем
  // ленту событий (иначе демо-UI оставался на прежнем языке).
  if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
    window.addEventListener('i18n:changed', function () {
      if (typeof document === 'undefined') { return; }
      if (window.I18N && I18N.apply) { I18N.apply(document); }
      renderUI(computeState(simNow().t));
    });
  }
  if (typeof document !== 'undefined') {
    if (document.readyState === 'loading' && typeof document.addEventListener === 'function') {
      document.addEventListener('DOMContentLoaded', startLoop);
    } else {
      startLoop();
    }
  }
})();
