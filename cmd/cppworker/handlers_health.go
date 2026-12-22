package main

import (
	"net/http"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/version"
)

// ============================================================
// Health & Info handlers
// ============================================================

func handleHealth(w http.ResponseWriter, r *http.Request) {
	version := "initializing"
	if backend != nil {
		version = backend.Version()
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"version": version,
	})
}

// collectInfoStatus — снимок /api/info без записи в HTTP.
//
// R476 (2026-11-07): тот же снимок входит в диагностический архив
// (/api/v1/cppworker/debug/bundle), поэтому сборка данных отделена от
// транспорта: одна логика — два потребителя.
func collectInfoStatus() map[string]interface{} {
	// Диагностика не должна падать раньше, чем бэкенд создан: архив просят и в
	// момент «стенд не поднялся». Пусть будет честный минимум, а не SIGSEGV.
	if backend == nil {
		return map[string]interface{}{
			"status": "backend not initialized",
			"build":  version.Get().String(),
		}
	}
	status := backend.Status()
	// R1101: ручные планы слотов и живая occupancy — в /api/info, чтобы
	// диагностика видела не только общий context_per_seq.
	if loaded := backend.ListModels(); len(loaded) > 0 {
		slotPlans := make(map[string]interface{})
		for _, m := range loaded {
			if m.SlotPlan == nil {
				continue
			}
			slotPlans[m.Name] = map[string]interface{}{
				"plan":       m.SlotPlan,
				"classes":    m.SlotClasses,
				"kv_unified": m.KVUnified,
			}
		}
		if len(slotPlans) > 0 {
			status["slot_plans"] = slotPlans
		}
	}
	// R448 (2026-11-05): сведения о СБОРКЕ — в /api/info, а не только в шапке
	// логов. Живой факт: после раскатки стенда отличить «правка не сработала» от
	// «в контейнере старый образ» можно было лишь через `docker inspect`; у
	// оператора с WebUI/удалённым доступом такого способа нет. Коммит печётся в
	// бинарник (`-X .../pkg/version.Commit`), теперь он виден по HTTP.
	if about := version.Get(); about.String() != "" {
		for k, v := range about.Fields() {
			status[k] = v
		}
	}
	// 2026-06-24: heartbeat reload_pending — балансировщик читает это поле
	// и НЕ пытается дёргать LoadModel API, пока reload не завершён.
	// Решает race condition: балансировщик polling'ом видел state=loading,
	// дёргал /api/models/load, оба потока упирались в TryLockLoad друг друга.
	if reloadModel := backend.GetReloadPending(); reloadModel != "" {
		startedAt := backend.ReloadStartedAt()
		reloadInfo := map[string]interface{}{
			"model":     reloadModel,
			"startedAt": startedAt.Format(time.RFC3339Nano),
			"elapsedMs": time.Since(startedAt).Milliseconds(),
		}
		status["reload_pending"] = reloadInfo
	}
	// Также прокинем in-flight counter для диагностики.
	if inflight := backend.InFlight(); inflight != nil {
		snap := inflight.Snapshot()
		if len(snap) > 0 {
			status["in_flight_requests"] = snap
			// R303: возраст самого старого активного запроса. Без него «зависший»
			// in-flight не отличить от нормальной длинной генерации — именно эту
			// неотличимость оператор описал как «в мониторе мусор, лечится
			// перезапуском» (D3). Возраст делает состояние наблюдаемым.
			if model, ageSec := inflight.OldestAgeR303(); ageSec > 0 {
				status["in_flight_oldest_model"] = model
				status["in_flight_oldest_sec"] = ageSec
			}
			status["in_flight_age_sec"] = inflight.AgesR303()
		}
	}
	// R303: заявки на загрузку/перезагрузку с возрастом и владельцем. Пока
	// заявка жива, IsLoading=true, unload отвечает 409, а новые load-запросы
	// ждут. Возраст и наличие живого инстанса — единственный способ отличить
	// «реально грузится» от «заявка осталась от умершей горутины».
	if claims := backend.LoadClaimsR303(); len(claims) > 0 {
		status["load_claims"] = claims
		status["loading"] = true
	}
	// R362 (2026-10-31, аудит abort A6): возможность отмены генерации этой сборки.
	//
	// В stub-сборке abort-флаг всегда nil, отмена физически невозможна, но
	// POST /api/cancel отвечал «cancelled: N». Теперь потребитель (балансер, WebUI,
	// оператор) видит это ДО нажатия Stop, а не догадывается по поведению.
	status["cancel_supported"] = bridge.InferAbortSupported()

	status["load_wait_limit_sec"] = loadWaitMaxR303().Seconds()
	status["load_stale_after_sec"] = loadStaleAfterR303().Seconds()
	// R857 (2026-12-04): жёсткий потолок окна загрузки (CPPWORKER_MAX_N_CTX).
	// Балансер читает его из /api/models (поллер), а /api/info оставляет
	// оператору видимое число: «почему клиент просит 65536, а модель встаёт
	// на 32768» без похода в env контейнера. 0 = потолок не задан.
	status["max_n_ctx"] = maxNCtxCapR833()
	// R135 (2026-10-16): несовпадение CUDA-арок образа и карт. Причина видна
	// ЗАРАНЕЕ и одним полем, а не выясняется по стеку SIGABRT: на карте, чьей
	// архитектуры нет в образе, первое же ядро убивает процесс вместе с
	// загруженной моделью (живой случай: sm_75 против образа под sm_86/sm_120).
	// R185 (2026-10-20): несовпадение арок - ЯВНЫМИ полями, а не только текстом.
	//
	// ЗАЧЕМ. Живой разбор: образ был собран под 86;120, карта оказалась sm_75.
	// Страж предупредил в логе, но потребители (балансер/WebUI) видели только
	// свободный текст внутри одного поля и не могли ни показать значок, ни
	// ОТКАЗАТЬСЯ от загрузки заранее - в итоге клиент крутил перезагрузки, а
	// процесс падал по SIGABRT на первом ядре.
	status["cuda_arch_built"] = cppbackend.BuiltCUDAArches()
	status["cuda_arch_ok"] = backend.CUDAArchWarning() == ""
	if warn := backend.CUDAArchWarning(); warn != "" {
		status["cuda_arch_warning"] = warn
	}
	// R166 (2026-10-17): факты о сети бэкенда (интерфейс, MTU, скорость линка, если
	// ядро её отдаёт). Это НЕ замер пропускной способности: настоящую цифру даёт
	// авто-замер балансера (/api/rpc-link-probe). Панель показывает их раздельно,
	// чтобы «detected» не выдавалось за «measured».
	status["net"] = detectNetLinkFacts()
	// R167 (2026-10-17): факт и намерение по llama.cpp РАЗДЕЛЬНО. env легко
	// расходится с бинарником (на стенде так и было), а слои раскладки обязаны
	// ехать на одном коммите — пусть расхождение будет видно в панели, а не
	// выясняется отказом загрузки.
	//
	// R862: идентичность сборки — ТОЛЬКО из образа. Поля env оставлены для
	// обратной совместимости панелей (llama_build_env, llama_build_mismatch), но
	// mismatch больше не зависит от env: при запечённом коммите он всегда false,
	// а заданная переменная помечается llama_build_env_ignored=true.
	if facts := currentLlamaBuildFacts(); facts.Binary != "" {
		status["llama_build"] = facts.Binary
		status["llama_build_mismatch"] = !facts.Compatible
		status["llama_build_source"] = factsLlamaBuildSourceR486()
		if facts.Env != "" {
			status["llama_build_env"] = facts.Env
		}
		if facts.EnvIgnored {
			status["llama_build_env_ignored"] = true
		}
		// R305 (2026-10-30): дата коммита llama.cpp. Пустая строка = образ её не
		// запекал (старая сборка) — это честное «неизвестно», а не сегодняшняя дата.
		if facts.Date != "" {
			status["llama_build_date"] = facts.Date
		}
	}
	return status
}

func handleInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, collectInfoStatus())
}

func handleGPUInfo(w http.ResponseWriter, r *http.Request) {
	metrics := backend.GetGPUMetrics()
	devices := backend.GetGPUDevices()
	result := make([]map[string]interface{}, len(devices))
	for i, dev := range devices {
		result[i] = map[string]interface{}{
			"index":       dev.Index,
			"name":        dev.Name,
			"vramTotalMB": dev.VRAMTotalMB,
			"vramFreeMB":  dev.VRAMFreeMB,
		}
		if i < len(metrics) {
			for k, v := range metrics[i] {
				result[i][k] = v
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"gpuCount": backend.GetGPUCount(),
		"devices":  result,
	})
}

func handleCppWorkerVersion(w http.ResponseWriter, r *http.Request) {
	out := map[string]interface{}{
		"version": backend.Version(),
	}
	// R486: воркер обязан отдавать ту же идентичность сборки, что и балансер.
	// Раньше /api/version воркера нёс только версию моста, и на вопрос «какой
	// коммит крутится на узле» отвечал лишь /api/info.
	about := version.Get()
	if about.String() != "" {
		out["build"] = about.String()
	}
	for k, v := range about.Fields() {
		out[k] = v
	}
	writeJSON(w, http.StatusOK, out)
}
