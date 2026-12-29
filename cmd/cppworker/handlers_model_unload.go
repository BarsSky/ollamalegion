package main

import (
	"net/http"
	"time"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// handleUnloadModel выделен из handlers_model.go, чтобы файл оставался
// ниже порога читаемости R628.
func handleUnloadModel(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "name query parameter is required")
		return
	}
	if info, err := backend.GetModel(name); err == nil && info.State == cppbackend.StateUnloading {
		writeModelUnloadingConflictR1255(w, name)
		return
	}

	// Round 51.6 (2026-08-20): safety check — refuse unload если есть активные
	// inference-запросы (use-after-free в C-bridge: in-flight generate вызов
	// продолжает использовать handle который UnloadModel уже освободил).
	//
	// Без этого check (предыдущее поведение) unload посреди генерации мог
	// вызвать:
	//   - crash в C-bridge (SIGABRT) — handle double-free
	//   - 502 connection refused для клиента посреди SSE стрима
	//   - WebUI показывал "успешная выгрузка" хотя клиент получил EOF
	//
	// Теперь возвращаем 409 Conflict с деталями, либо принимаем ?force=true
	// override (логируется как WARN для последующего postmortem).
	force := r.URL.Query().Get("force") == "true"
	if !force {
		if inflight := backend.InFlight(); inflight != nil {
			if n := inflight.Get(name); n > 0 {
				// Собираем детали активных запросов для user_id list
				var userIDs []string
				if gen := backend.ActiveGenerations(); gen != nil {
					for _, e := range gen.Snapshot() {
						if e.Model == name {
							userIDs = append(userIDs, e.UserID)
						}
					}
				}
				logger.Get().Warnw("unload refused: model has active requests",
					"name", name, "active_queries", n, "user_ids", userIDs)
				writeJSON(w, http.StatusConflict, map[string]interface{}{
					"error":          "model is busy with active inference requests",
					"name":           name,
					"active_queries": n,
					"user_ids":       userIDs,
					"hint":           "wait for in-flight requests to complete, or retry with ?force=true to cancel them (will disconnect active clients)",
				})
				return
			}
		}
	} else {
		// force=true: отменяем все активные генерации для этой модели
		if gen := backend.ActiveGenerations(); gen != nil {
			cancelled := gen.CancelByModel("", name)
			if cancelled > 0 {
				logger.Get().Warnw("unload force=true: cancelled active generations",
					"name", name, "cancelled", cancelled)
			}
		}
	}

	logger.Get().Infow("unloading model", "name", name, "force", force)

	// R83 §9.6 D-C (2026-09-26): unload во время ЗАГРУЗКИ — не барьер.
	//
	// Проверка выше смотрит только активные inference-запросы (InFlight), а
	// фоновая загрузка в неё не попадает. Поэтому unload 16 GB модели,
	// которая сейчас читается с диска, отвечал 200 мгновенно: модель удалялась
	// из реестра, а через минуты возвращалась туда фоновой загрузкой —
	// «model loaded в логе, /api/models → count=0», то есть расхождение
	// состояния и 200 OK на операцию, которая фактически не произошла.
	//
	// Честный ответ — 409, как и для активной генерации: вызывающий (WebUI,
	// скрипт) должен знать, что сейчас unload невозможен. force=true
	// продавливает: загрузка не отменяется мгновенно (у неё свои checkpoints),
	// но после неё модель будет выгружена — последовательность команд
	// «unload --force» + «load» даёт предсказуемый результат.
	// R303: мёртвая заявка на загрузку не должна держать unload в 409 «model is
	// currently loading» вечно (живой стенд, D3: «лечится только перезапуском»).
	// Снимаем её, если она провably мёртвая (нет инстанса в состоянии loading).
	if backend.IsLoading(name) {
		reclaimStaleClaimR303(name, "unload")
	}
	if backend.IsLoading(name) {
		claim, haveClaim := claimForModelR303(name)
		if !force {
			logger.Get().Warnw("unload refused: model is loading",
				"name", name,
				"claim_age_sec", claim.AgeSec,
				"claim_requester", claim.Requester,
				"loading_instance", claim.LoadingInstance)
			body := map[string]interface{}{
				"error": "model is currently loading",
				"name":  name,
				"hint": "wait for the load to finish (poll /api/models until state=loaded), " +
					"or retry with ?force=true to CANCEL the load and free VRAM immediately",
			}
			if haveClaim {
				body["claimAgeSec"] = claim.AgeSec
				body["claimRequester"] = claim.Requester
				body["loadingInstance"] = claim.LoadingInstance
				body["staleAfterSec"] = loadStaleAfterR303().Seconds()
			}
			writeJSON(w, http.StatusConflict, body)
			return
		}
		// R215 (2026-10-21): force-выгрузка грузящейся модели = ОТМЕНА загрузки.
		//
		// До этого force означал «дождаться конца загрузки и выгрузить»: веса
		// успевали лечь на GPU мастера и узлов раскладки, и VRAM держалась всё
		// время чтения файла (минуты для крупных моделей). Теперь C-мост
		// получает флаг отмены, progress-callback llama.cpp возвращает false, и
		// загрузка останавливается в пределах одного тензора; частично
		// загруженная модель освобождается самим llama.cpp (включая буферы на
		// узлах).
		aborted := backend.AbortLoad(name)
		logger.Get().Warnw(i18n.T("cppworker.handlers_model.unload_force_cancels_load"),
			"name", name, "abort_requested", aborted)
		// Ждём, пока загрузка реально отпустит: C-мост проверяет флаг не чаще,
		// чем на каждом тензоре, поэтому это сотни миллисекунд, а не мгновение.
		deadline := time.Now().Add(15 * time.Second)
		for backend.IsLoading(name) && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		if !backend.IsLoading(name) {
			// Загрузка завершилась: либо отменена (инстанс удалён), либо успела
			// загрузиться — во втором случае обычный unload ниже её выгрузит.
			if _, err := backend.GetModel(name); err != nil {
				if balancerReg != nil {
					balancerReg.notifyModelUnloaded(name)
				}
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"status":  "load_cancelled",
					"name":    name,
					"message": i18n.T("cppworker.handlers_model.unload_load_cancelled_message"),
					"aborted": aborted,
				})
				return
			}
		}
		if backend.IsLoading(name) {
			// R303: force не помог — загрузка не отпустила за 15 c. Раньше такой
			// запрос молча шёл дальше и получал 404/200 «как будто выгрузили».
			// Теперь отвечаем честно: загрузка зависла, называем её возраст и
			// что делать (её держит C-мост; снять заявку нельзя, пока жив
			// инстанс в состоянии loading — иначе второй LoadModel на тот же
			// файл даёт двойную VRAM/SIGABRT).
			writeLoadInProgressR303(w, name, 15*time.Second)
			return
		}
	}

	if err := backend.UnloadModel(name); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	// R901: cpu_only — состояние ЗАГРУЖЕННОЙ модели. После выгрузки (в т.ч.
	// watchdog) запись не должна оставаться в /api/models и поднимать ложное
	// уведомление «загружена без GPU».
	degradedLoads.clear(name)
	// Round 34 (2026-08-12) Phase 3: notify balancer что модель unloaded.
	// Без этого lastKnownNCtx в NCtxReloadCoordinator остаётся прежним (после
	// `idle_unload_after` 10m), preflight думает модель загружена с большим
	// n_ctx, не триггерит reload → пользователь получает 502 connection refused
	// (модель не загружена). Cline-сессии ломаются.
	if balancerReg != nil {
		balancerReg.notifyModelUnloaded(name)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "unloaded", "name": name})
}

// handleReloadModel ? POST /api/models/reload.
