package main

import "context"

// ============================================================
// Dynamic / async model loading (Round 24, 2026-08-04)
//
// Проблема: gemma-4 (5GB) и большие модели загружаются 60-180+ секунд.
// Раньше handleLoadModel блокировал HTTP-запрос на всё время загрузки —
// клиент (curl, OpenWebUI, Cline) рвал соединение по своему таймауту
// (60-180s), и UI показывал "load failed" хотя на cppworker модель
// продолжала грузиться в фоне (CGo-вызов bridge.LoadModel не
// отменяется при разрыве HTTP).
//
// Решение: динамический async load.
//   - По умолчанию handleLoadModel возвращает 202 Accepted СРАЗУ
//     с Location: /api/models/load/progress?model=<name> и
//     estimatedLoadTimeMs (compute from file size + context size).
//   - Реальная загрузка идёт в фоне (goroutine, не привязана к r.Context()).
//   - Клиент (WebUI GgufLoadProgress) полит progress endpoint —
//     состояния loading/loaded/error — и показывает спиннер.
//   - Для legacy Ollama clients (?wait=true&waitTimeoutSec=N) —
//     старый sync-режим: блокируем до готовности, но не дольше
//     waitTimeoutSec. При таймауте — 202 с текущим state.
//
// Dynamic load time estimation (estimateLoadTimeMs):
//   base = sizeBytes / loadSpeedBytesPerSec (~100 MB/s для NVMe SSD)
//   ctxFactor = contextSize / 8192 (KV-cache init, ~0.5s per 4K tokens)
//   overhead = 2s (mmap, metadata parse, locks)
//   estimate = base + ctxFactor + overhead
//
// Для gemma-4-E4B-it-Q4_K_M.gguf (5GB) с 32K ctx:
//   50s + 2s + 2s = ~54s (реально 60-90s, conservative +20%)
//
// Клиент видит эту оценку и расширяет свой таймаут, либо полит progress.
// ============================================================

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// loadSpeedBytesPerSec — оценочная скорость чтения модели с диска для расчёта
// времени загрузки. NVMe SSD типично 1-3 GB/s, но мы используем 100 MB/s
// (запас для медленных дисков, mmap, KV-cache init, GPU upload).
const loadSpeedBytesPerSec = 100 * 1024 * 1024 // 100 MB/s

// loadOverheadSec — фиксированный оверхед на mmapping, парсинг GGUF
// header, инициализацию llama.cpp context, lock'и.
const loadOverheadSec = 2.0

// loadBaseMinMs — минимальная оценка (1 секунда) чтобы клиент не подумал
// что load мгновенный.
const loadBaseMinMs = 1000

// loadCtxInitMsPer4K — миллисекунды на инициализацию KV-cache для 4K
// токенов контекста. Эмпирически ~0.5s per 4K tokens (q4_0 KV).
const loadCtxInitMsPer4K = 500

// parseLoadWaitParams извлекает параметры синхронности из query string.
//
// Поддерживает:
//
//	?wait=true                      → блокирующий режим (legacy Ollama clients)
//	?wait=false                     → async (default)
//	?waitTimeoutSec=N (default 60)  → макс. время ожидания в sync-режиме
//
// Default (без query params) — async, потому что:
//   - WebUI GgufLoadProgress умеет поллить /api/models/load/progress
//   - Не блокируем HTTP worker на 60+ секунд
//   - Клиент получает 202 + estimatedLoadTimeMs и сам решает как ждать
func parseLoadWaitParams(r *http.Request) (wait bool, waitTimeoutMs int) {
	wait = false
	waitTimeoutMs = 60000 // 60s default for sync mode

	q := r.URL.Query()
	if v := q.Get("wait"); v != "" {
		// parseBool понимает "1", "true", "True", "TRUE" как true.
		if parsed, err := strconv.ParseBool(v); err == nil {
			wait = parsed
		}
	}
	if v := q.Get("waitTimeoutSec"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 && sec <= 3600 {
			waitTimeoutMs = sec * 1000
		}
	}
	return wait, waitTimeoutMs
}

// estimateLoadTimeMs вычисляет примерное время загрузки модели в миллисекундах
// на основе размера файла и размера контекста.
//
// Round 25 (2026-08-04): использует Backend.EstimatedBytesPerSec (измеренная
// скорость на основе последних N=20 load'ов) если доступна, иначе fallback
// на хардкод 100 MB/s. Для gemma-4 (5GB) реальная скорость ~55-83 MB/s
// (60-90s load), а 100 MB/s хардкод занижает оценку → клиент думает "скоро"
// → timeout. Measured cache даёт реалистичную оценку.
//
// Возвращает 0 если файл недоступен (например, hf: downloader ещё не скачал).
// В этом случае клиент должен поллить progress и не полагаться на оценку.
//
// Формула: max(loadBaseMinMs, size/speed + ctx/4K*initMs + overhead*1000)
// где speed = backend.EstimatedBytesPerSec() ?? 100MB/s (если нет данных).
func estimateLoadTimeMs(modelPath string, ctxSize int) int64 {
	if modelPath == "" {
		return 0
	}
	fi, err := os.Stat(modelPath)
	if err != nil {
		// File not accessible (hf: downloader hasn't downloaded yet, or path typo).
		// Caller should poll progress without relying on estimate.
		return 0
	}
	sizeBytes := fi.Size()
	if sizeBytes <= 0 {
		return 0
	}

	// Round 25: используем measured speed если есть история.
	// Хардкод 100MB/s — fallback для первого load'а (когда история пуста).
	speedBytesPerSec := int64(loadSpeedBytesPerSec)
	if backend != nil {
		if measured := backend.EstimatedBytesPerSec(); measured > 0 {
			speedBytesPerSec = measured
			logger.Get().Debugw("estimateLoadTimeMs: using measured speed",
				"measured_bps", measured,
				"hardcoded_bps", loadSpeedBytesPerSec)
		}
	}

	// Base: disk read time at speed (measured или hardcoded).
	baseMs := int64(float64(sizeBytes) / float64(speedBytesPerSec) * 1000.0)

	// Ctx factor: KV-cache initialization for contextSize tokens.
	ctxMs := int64(0)
	if ctxSize > 0 {
		blocksOf4K := (ctxSize + 4095) / 4096
		ctxMs = int64(blocksOf4K) * loadCtxInitMsPer4K
	}

	overheadMs := int64(loadOverheadSec * 1000.0)

	total := baseMs + ctxMs + overheadMs
	if total < loadBaseMinMs {
		total = loadBaseMinMs
	}
	return total
}

// writeLoadAccepted отвечает HTTP 202 Accepted с Location header и JSON body
// {status: "loading", name, loadingSizeBytes, estimatedLoadTimeMs,
//
//	progressUrl, model: <ModelInfo with state=loading>}.
//
// Используется для async load — клиент полит progressUrl пока state не
// станет "loaded" или "error".
func writeLoadAccepted(w http.ResponseWriter, r *http.Request,
	modelName string, modelPath string, modelSize int64,
	estimatedMs int64, info interface{},
) {
	progressURL := fmt.Sprintf("/api/models/load/progress?model=%s",
		url.QueryEscape(modelName))
	// Build absolute URL for Location header (Location requires absolute or root-relative).
	location := progressURL
	if r.Host != "" {
		// Use r.Host + r.TLS check to build full URL.
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		location = fmt.Sprintf("%s://%s%s", scheme, r.Host, progressURL)
	}
	w.Header().Set("Location", location)
	w.Header().Set("Content-Type", "application/json")

	body := map[string]interface{}{
		"status":              "loading",
		"name":                modelName,
		"path":                modelPath,
		"loadingSizeBytes":    modelSize,
		"estimatedLoadTimeMs": estimatedMs,
		"progressUrl":         progressURL,
		"model":               info,
		"message":             "Model load started in background. Poll progressUrl for state transitions (loading → loaded / error).",
	}
	writeJSON(w, http.StatusAccepted, body)
}

// respondWhileAnotherLoadInProgress — ответ, когда загрузку этой модели уже
// выполняет другой запрос (наш TryLockLoad не взял лок).
//
// R83 §9.6 D-A (2026-09-27). ЧТО БЫЛО: обе ветки сначала вызывали
// WaitForLoad(name) и только потом смотрели на waitSync. WaitForLoad ждёт
// канал загрузки без таймаута, поэтому при `?wait=false` (default!) ответ
// приходит не сразу, а после ЧУЖОЙ загрузки — в логе это выглядело как
// `status:202 duration:9m6.6s`, то есть «асинхронность» была только на бумаге,
// а клиент с коротким таймаутом отваливался, хотя у него уже был progressUrl.
//
// ТЕПЕРЬ: в async-режиме отвечаем 202 немедленно (state=loading) и не ждём
// ничего — это ровно тот контракт, который рекламирует writeLoadAccepted.
// Блокирующее ожидание осталось только для sync-режима (?wait=true), где оно
// и является смыслом запроса.
//
// ВАЖНО: этот путь НЕ запускает вторую загрузку. Лок держит другой запрос,
// прогресс виден в /api/models/load/progress, а сам клиент дополлит его по
// progressUrl. Возвращать здесь 503 нельзя: у клиента нет способа отличить
// «уже грузится» от «сломалось».
func respondWhileAnotherLoadInProgress(w http.ResponseWriter, r *http.Request,
	modelName, modelPath string, estimatedMs int64, loadStart time.Time, waitSync bool,
) {
	if !waitSync {
		// Async: 202 сразу, без ожидания чужой загрузки.
		logger.Get().Infow("model is already being loaded by another request; returning 202 immediately",
			"name", modelName)
		lm := cppbackend.ModelInfo{
			Name:  modelName,
			Path:  modelPath,
			State: cppbackend.StateLoading,
		}
		writeLoadAccepted(w, r, modelName, modelPath, 0, estimatedMs, lm)
		return
	}

	// Sync (?wait=true): клиент сознательно ждёт — ждём и мы.
	//
	// R303: ожидание ОГРАНИЧЕНО (CPPWORKER_LOAD_WAIT_MAX_SEC, default 90 c).
	// Было WaitForLoad без таймаута: если заявка на загрузку осталась от умершей
	// горутины (C-мост завис на узле раскладки), запрос висел МИНУТАМИ без
	// ответа (живой стенд: 260 c, в логе ни строки — писатель лога ждёт
	// завершения запроса). Теперь по истечении предела клиент получает
	// типизированный ответ с возрастом заявки.
	logger.Get().Infow("model is already being loaded by another request; waiting (wait=true)",
		"name", modelName, "wait_limit_sec", loadWaitMaxR303().Seconds())
	loaded, timedOut := waitLoadBoundedR303(modelName)
	if timedOut {
		writeLoadInProgressR303(w, modelName, time.Since(loadStart))
		return
	}
	if loaded {
		// R303.1: «loaded» приходит из waitLoadBoundedR303, где успех теперь значит
		// именно StateLoaded. Проверяем состояние ЕЩЁ раз здесь: между ожиданием и
		// ответом модель могла начать выгружаться, а клиенту нельзя отдавать
		// `loaded_by_other` с `state:loading` (живой дефект: клиент начинал слать
		// запросы на модель, которой ещё нет в памяти).
		if info, getErr := backend.GetModel(modelName); getErr == nil && info != nil && info.State == cppbackend.StateLoaded {
			logger.Get().Infow("load finished while we waited (concurrent request)",
				"name", modelName, "duration_ms", time.Since(loadStart).Milliseconds())
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"status":         "loaded_by_other",
				"model":          info,
				"loadDurationMs": time.Since(loadStart).Milliseconds(),
			})
			return
		}
	}
	// Загрузка закончилась неудачей (или модель так и не появилась) — отдаём
	// понятную ошибку вместо «202, который никогда не станет loaded».
	writeLoadingResponse(w, modelName, errModelIsLoading)
}

// writeLoadWaitTimeout отвечает HTTP 202 Accepted когда sync-режим (?wait=true)
// исчерпал waitTimeoutMs. По сути то же что writeLoadAccepted, но с другим
// status-полем, чтобы клиент понял: "load ещё идёт, дождись сам".
func writeLoadWaitTimeout(w http.ResponseWriter, r *http.Request,
	modelName string, modelPath string, modelSize int64,
	waitedMs int64, estimatedMs int64, info interface{},
) {
	progressURL := fmt.Sprintf("/api/models/load/progress?model=%s",
		url.QueryEscape(modelName))
	location := progressURL
	if r.Host != "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		location = fmt.Sprintf("%s://%s%s", scheme, r.Host, progressURL)
	}
	w.Header().Set("Location", location)
	w.Header().Set("Content-Type", "application/json")

	body := map[string]interface{}{
		"status":              "loading_after_timeout",
		"name":                modelName,
		"path":                modelPath,
		"loadingSizeBytes":    modelSize,
		"waitedMs":            waitedMs,
		"estimatedLoadTimeMs": estimatedMs,
		"progressUrl":         progressURL,
		"model":               info,
		"message":             fmt.Sprintf("Load not finished after %dms wait. Poll progressUrl.", waitedMs),
	}
	writeJSON(w, http.StatusAccepted, body)
}

// runAsyncLoad запускает реальную загрузку в background goroutine.
//
// По завершении вызывает backend.UnlockLoad(modelName) чтобы concurrent
// load-запросы могли получить info о загруженной модели.
//
// ВАЖНО: горутина НЕ привязана к r.Context() — клиент может отвалиться
// по таймауту, но load продолжится. CGo-вызов bridge.LoadModel не
// отменяется через context, поэтому единственный способ "отменить"
// загрузку — это дождаться её завершения или убить процесс.
// R91 (2026-10-09): backend передаётся ЯВНО (be), а не читается из пакетной
// переменной. Причина — гонка, найденная go test -race ./cmd/cppworker/:
// тестовые стенды подменяют пакетный ackend и восстанавливают его в cleanup
// (defer func() { backend = oldBackend }()), а фоновая горутина читала глобал —
// DATA RACE «write backend (cleanup)» против «read backend (runAsyncLoad)».
// Снимок берётся в вызывающем (в его же горутине) и дальше используется только он.
func runAsyncLoad(modelName, modelPath string, opts cppbackend.LoadModelOpts,
	balancerReg balancerRegNotifier, be *cppbackend.Backend) {
	// R304 (2026-10-30): ВТОРОЙ ЭШЕЛОН запрета «донор не поднимает копий».
	//
	// Обработчики уже проверили роль (donorLoadGuard), поэтому сюда нормальный
	// путь не доходит. Защита нужна от гонки и от будущих вызывающих: роль
	// объявляют МЕЖДУ приёмом запроса и стартом фоновой горутины, а новая ручка
	// загрузки обязана упереться в тот же запрет, даже если её автор забыл про
	// гард. Цена ошибки несимметрична: лишняя проверка — наносекунды, а копия на
	// доноре отнимает память у мастера, который по ней уже спланировал раскладку.
	if refused, mark := donorOwnCopyRefusedR304("async-load"); refused {
		// Провал записываем в реестр причин: клиент уже получил 202 и поллит
		// прогресс — без записи он видел бы вечное «грузится» (см. load_failures.go).
		loadFailures.record(modelName, donorRefusalErrorR304(mark))
		// Заявку на загрузку освобождаем сами: её занял вызывающий, а освободить
		// должен именно фон (runAsyncLoad отвечает за UnlockLoad целиком).
		if be != nil {
			be.UnlockLoad(modelName)
		}
		return
	}
	start := time.Now()
	logger.Get().Infow("runAsyncLoad: starting background load",
		"name", modelName, "path", modelPath,
		"ctxSize", opts.ContextSize,
		"gpuLayers", opts.GPULayers)

	// R60.57: async load uses context.Background() — фоновая горутина,
	// не привязанная к HTTP request (HTTP запрос уже вернул 202 Accepted).
	// ctx.Done() не сработает; abort возможен только через explicit Cancel
	// (если будет добавлен в будущем) или через cppworker shutdown.
	loadErr := be.LoadModelWithOpts(context.Background(), modelName, modelPath, opts)
	duration := time.Since(start)

	if loadErr != nil {
		logger.Get().Errorw("runAsyncLoad: background load failed",
			"name", modelName, "error", loadErr, "duration_ms", duration.Milliseconds())
		// R66d: запоминаем причину — иначе провалившаяся async-загрузка
		// неотличима от «ещё грузится» (см. load_failures.go), и клиент
		// получает бесконечное «подожди 90 секунд».
		// R697 (2026-11-24): причина пишется вместе с диагностикой (архитектура +
		// сборка llama.cpp) — из неё балансер строит текст уведомления оператору.
		recordLoadFailureR697(modelName, loadErr)
		// Backend already cleaned up b.models[name] in LoadModelWithOpts error path
		// (line ~646 in backend.go). The instance is removed.
	} else {
		loadFailures.clear(modelName)
		// R83 §9.4 шаг 1б (2026-09-26): режим загрузки (обычный / CPU-only).
		// Вердикт здесь не пересчитываем: считаем по факту — ноль слоёв на GPU
		// при ненулевом размере модели и есть осознанный CPU-only. Это делает
		// запись достоверной и для путей, где memfit не вызывался вовсе
		// (явный gpuLayers=0 от оператора).
		//
		// R815 (2026-11-30): та же причина, что в runAsyncReload — факт главнее
		// плана. Живой замер на локальном стенде: запрос 28672 при занятой карте
		// дал вердикт `stage=degraded, max_vram_n_ctx=21798`, а загрузчик после
		// выгрузки соседней модели поднял все 28/28 слоёв (`stage=partial_offload`,
		// `vramAvailableMB=3267`). Запись «деградировано» по плану разошлась бы с
		// реальностью, и балансер считал бы раскладку неверно.
		var appliedInfo *cppbackend.ModelInfo
		if got, err := be.GetModel(modelName); err == nil && got != nil {
			appliedInfo = got
		}
		report := reloadReportForR815(opts, appliedInfo)
		noteLoadDegradation(modelName, report.appliedOptsR815(opts), be)
		if report.Discrepancy {
			logger.Get().Warnw("runAsyncLoad: план раскладки и факт разошлись (R815)",
				"name", modelName,
				"gpu_layers", report.AppliedGPULayers,
				"planned_gpu_layers", report.PlannedGPULayers,
				"n_ctx", report.AppliedNCtx,
				"planned_n_ctx", report.PlannedNCtx,
				"note", "загрузчик пересчитал раскладку после освобождения VRAM; "+
					"регистр деградации и уведомление балансера считаются по факту")
		}
		logger.Get().Infow("runAsyncLoad: background load complete",
			"name", modelName, "duration_ms", duration.Milliseconds())
		// R870: фактическая раскладка по устройствам — чтобы «сколько слоёв ушло
		// донору» было видно в логе, а не выяснялось по /api/models.
		logDeviceSplitR870("load", modelName, appliedInfo)
		// Notify balancer so the model becomes "ready" for routing.
		if balancerReg != nil {
			if info, err := be.GetModel(modelName); err == nil {
				// Round 34 (2026-08-12): передаём runtime params (kvCacheType,
				// flashAttnType, useMmap) для profile mismatch detection в
				// balancer preflight_nctx (Phase 2).
				balancerReg.notifyModelLoaded(modelName, info.Path, info.SizeBytes,
					info.ContextSize, info.GPULayers,
					info.KVCacheType, info.FlashAttnType, info.UseMmap)
			}
		}
	}
	// Always unlock so other load requests can proceed.
	be.UnlockLoad(modelName)
}

// currentModelInfo — локальный snapshot типа *cppbackend.ModelInfo, чтобы
// runAsyncReload мог знать старые параметры для rollback при ошибке.
type currentModelInfo struct {
	Name          string
	Path          string
	GPULayers     int
	BatchSize     int
	FlashAttnType int
	NUMA          bool
	UseMmap       bool
	TensorSplit   []float32
	ContextSize   int
}

// runAsyncReload — фоновая перезагрузка модели (unload + load) с новыми
// параметрами. Используется в handleReloadModel при async-режиме
// (?wait=false, default).
//
// Round 24 (2026-08-04): Bug #1 fix — раньше WebUI settings UI зависал
// на 30-60+ секунд при reload'е reasoning-модели (gemma-4 5GB).
// Теперь HTTP-запрос завершается за миллисекунды с 202 + Location,
// реальный reload идёт в фоне. Клиент polls /api/models/load/progress.
//
// При ошибке load — пытаемся rollback к старым параметрам.
// R869: заявку load/reload берёт и освобождает вызывающий (handleReloadModel);
// эта функция лок НЕ трогает, иначе снимет чужую заявку.
//
// degradedStage (R83 §9.4 шаг 1б, 2026-09-26) — стадия деградации, уже
// вычисленная хендлером по вердикту memfit до старта фоновой загрузки. Пустая
// строка = обычная загрузка. Передаётся сюда, потому что заголовок ответа
// ставится в 202, а запись в регистр — уже после фактической загрузки, и оба
// места должны говорить об одном и том же (иначе UI покажет деградацию там,
// где её нет, или наоборот).
// R91 (2026-10-09): см. комментарий у runAsyncLoad — backend приходит параметром,
// чтобы подмена пакетной переменной в тестах (и любой будущий перезапуск) не
// гоняли с фоновой работой.
func runAsyncReload(modelName, modelPath string, opts cppbackend.LoadModelOpts,
	current *cppbackend.ModelInfo, balancerReg balancerRegNotifier, degradedStage string, be *cppbackend.Backend) {
	start := time.Now()
	logger.Get().Infow("runAsyncReload: starting background reload",
		"name", modelName, "path", modelPath,
		"new_ctx", opts.ContextSize, "new_gpu_layers", opts.GPULayers)

	// Защита от nil: функция читает пакетный backend (InFlight, UnloadModel,
	// LoadModelWithOpts) из фоновой горутины, а он меняется при
	// переинициализации (и в тестах). Раньше это давало панику всего процесса
	// (nil pointer в InFlight) вместо пропущенного reload — фоновый сбой ронял
	// cppworker, обслуживающий живые запросы.
	if be == nil {
		logger.Get().Errorw(i18n.T("cppworker.handlers_model_async.backend_nil"),
			"name", modelName)
		return
	}

	// R304 (2026-10-30): второй эшелон (см. runAsyncLoad) — reload тоже поднимает
	// копию. Порядок важен: выгрузку старых весов НЕ начинаем, иначе донор
	// потерял бы работающую модель, не получив права поднять новую.
	if refused, mark := donorOwnCopyRefusedR304("async-reload"); refused {
		loadFailures.record(modelName, donorRefusalErrorR304(mark))
		// R869: заявку освобождает вызывающий (handleReloadModel держит её до
		// конца фоновой работы) — здесь лок не наш.
		return
	}

	// Wait for in-flight requests to drain (graceful unload).
	//
	// R83/v60 (2026-10-01): ожидание ОГРАНИЧЕНО. Было WaitZero(modelName, 0) —
	// «0 = ждать вечно»: async-путь (wait=false, default) запускается из
	// handleReloadModel, и если по модели шла генерация, фон висел на ней
	// бесконечно, а оператор в WebUI видел вечный прогресс «применяю профиль».
	// Теперь хендлер до запуска этой горутины либо отвечает 409 busy (без force),
	// либо обрывает генерации (force=true) — здесь остаётся только короткое окно
	// на дренаж уже отменённых запросов.
	if inflight := be.InFlight(); inflight != nil {
		if n := inflight.Get(modelName); n > 0 {
			logger.Get().Infow(i18n.T("cppworker.handlers_model_async.drain_wait"),
				"name", modelName, "in_flight", n)
			if !inflight.WaitZero(modelName, 10*time.Second) {
				logger.Get().Warnw(i18n.T("cppworker.handlers_model_async.drain_timeout"),
					"name", modelName, "in_flight", inflight.Get(modelName))
			}
		}
	}

	// Unload old model.
	if err := be.UnloadModel(modelName); err != nil {
		logger.Get().Errorw("runAsyncReload: unload failed",
			"name", modelName, "error", err)
		return
	}

	// R179 (2026-10-19): ОКНО ЗАВЕРШЕНИЯ ПРЕДЫДУЩЕЙ СЕССИИ УЗЛА.
	//
	// Пауза НЕ является причиной потери раскладки: причина была в SplitMode=0 (R179).
	// Оставлена как защита для узла, который обслуживает одно соединение:
	// даём ему закрыть сокет прошлой модели до рукопожатия новой, иначе первая
	// же рукопожатие может уйти в очередь accept и упереться в таймаут.
	// (В R179 исправлена настоящая причина — см. reloadSplitMode.)

	//
	// Пауза измеряется и логируется: молчаливое ожидание - то же самое, что его
	// отсутствие, только медленнее.
	if len(be.ActiveRPCServers()) > 0 {
		settle := 800 * time.Millisecond
		logger.Get().Infow(i18n.T("cppworker.handlers_model_async.settle_pause"),
			"name", modelName, "servers", be.ActiveRPCServers(), "sleep_ms", settle.Milliseconds())
		time.Sleep(settle)
	}

	// Load with new opts.
	// Load with new opts.
	// R60.57: async reload — context.Background() (фон, не привязан к request).
	loadErr := be.LoadModelWithOpts(context.Background(), modelName, modelPath, opts)
	duration := time.Since(start)

	if loadErr != nil {
		logger.Get().Errorw("runAsyncReload: load with new params failed",
			"name", modelName, "error", loadErr)
		// R66d: помним причину провала reload (см. load_failures.go).
		// R697: с диагностикой — reload мог упереться в неподдерживаемую архитектуру.
		recordLoadFailureR697(modelName, loadErr)
		// Rollback: try to reload with old params.
		oldOpts := cppbackend.LoadModelOpts{
			GPULayers:     current.GPULayers,
			ContextSize:   current.ContextSize,
			BatchSize:     current.BatchSize,
			FlashAttnType: current.FlashAttnType,
			NUMA:          current.NUMA,
			UseMmap:       current.UseMmap,
			TensorSplit:   current.TensorSplit,
			OperatorLoad:  current.OperatorLoad,
		}
		if rollbackErr := be.LoadModelWithOpts(context.Background(), modelName, modelPath, oldOpts); rollbackErr != nil {
			logger.Get().Errorw("runAsyncReload: rollback failed (model is no longer loaded!)",
				"name", modelName, "rollback_error", rollbackErr)
		}
		return
	}

	logger.Get().Infow("runAsyncReload: background reload complete",
		"name", modelName, "duration_ms", duration.Milliseconds())
	// R66d: успешный reload снимает запись о провале.
	loadFailures.clear(modelName)
	// R83 §9.4 шаг 1б (2026-09-26): и обновляет запись о режиме загрузки —
	// успешный reload мог снять деградацию (например, оператор уменьшил n_ctx)
	// или, наоборот, создать её.
	//
	// R815 (2026-11-30): ФАКТ загрузки — единственный источник отчёта.
	//
	// ЧТО БЫЛО СЛОМАНО (живой факт ASTRA-I9, 10:34:28). План хендлера говорил
	// cpu_only/gpu_layers=0: вердикт memfit считался ДО выгрузки текущей копии,
	// когда её VRAM ещё была занята (usable_vram_mb=0). Загрузчик после выгрузки
	// пересчитал раскладку по освободившейся памяти, поднял 13 слоёв на GPU и
	// отработал штатно. А подтверждение и регистр деградации остались от плана:
	//
	//	runAsyncReload: подтверждена деградированная загрузка gpu_layers=0 stage=cpu_only
	//	model loaded ... gpuLayers=13
	//
	// Два разных числа об одной загрузке — балансер читал «на GPU ничего», хотя
	// 13/32 слоёв работали на карте. Теперь отчёт берётся из фактических
	// параметров загруженной модели, а расхождение с планом называется явно.
	appliedOpts := opts
	appliedKnown := false
	var info *cppbackend.ModelInfo
	if got, err := be.GetModel(modelName); err == nil && got != nil {
		info = got
		appliedKnown = true
	}
	report := reloadReportForR815(opts, info)
	appliedOpts = report.appliedOptsR815(opts)
	noteLoadDegradation(modelName, appliedOpts, be)
	// R870: фактическая раскладка по устройствам после reload (тот же контракт,
	// что у загрузки: сколько слоёв локально, сколько на RPC-узлах).
	logDeviceSplitR870("reload", modelName, info)
	if degradedStage != "" || report.Discrepancy {
		fields := []interface{}{
			"name", modelName, "stage", degradedStage,
			"gpu_layers", report.AppliedGPULayers,
			"planned_gpu_layers", report.PlannedGPULayers,
			"n_ctx", report.AppliedNCtx,
			"planned_n_ctx", report.PlannedNCtx,
		}
		if !appliedKnown {
			fields = append(fields, "applied_params_unknown", true)
		}
		if report.Discrepancy {
			fields = append(fields, "note",
				"план раскладки и факт разошлись: загрузчик пересчитал слои после выгрузки старой копии; "+
					"отчёт и регистр деградации считаются по факту (R815)")
		}
		logger.Get().Warnw(i18n.T("cppworker.handlers_model_async.degraded_confirmed"), fields...)
	}

	if balancerReg != nil {
		if info, err := be.GetModel(modelName); err == nil {
			// Round 34 (2026-08-12): передаём runtime params для profile
			// mismatch detection.
			balancerReg.notifyModelLoaded(modelName, info.Path, info.SizeBytes,
				info.ContextSize, info.GPULayers,
				info.KVCacheType, info.FlashAttnType, info.UseMmap)
		}
	}
	// R869: UnlockLoad делает вызывающий (handleReloadModel), который взял
	// заявку до 202 и держит её весь фон. Второй unlock здесь мог бы снять
	// заявку, уже взятую следующим load/reload.
}

// balancerRegNotifier — локальный интерфейс чтобы не зависеть от точного типа
// balancerReg (он определён в balancer_register.go). Это позволяет нам передать
// либо настоящий регистратор, либо nil в тестах.
//
// Сигнатура соответствует (*balancerRegistration).notifyModelLoaded в
// balancer_register.go: (string, string, uint64, int, int, string, int, bool).
// Round 34 (2026-08-12): добавлены runtime params (kvCacheType, flashAttnType,
// useMmap) для profile mismatch detection в balancer preflight (Phase 2).
// R60.4 (2026-09-04): добавлен modelPath для передачи в webui через notify
// (path нужен webui для отображения имени файла, size, quantization).
// Добавлен notifyModelUnloaded (Phase 3) для сброса stale state в coordinator.
type balancerRegNotifier interface {
	notifyModelLoaded(name string, modelPath string, sizeBytes uint64, ctxSize, gpuLayers int, kvCacheType string, flashAttnType int, useMmap bool)
	notifyModelUnloaded(name string)
}

// derefIntPtr — маленький хелпер чтобы не писать if x != nil { *x } else 0.
func derefIntPtr(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// derefBoolPtr — аналог derefIntPtr для bool.
func derefBoolPtr(p *bool) bool {
	if p == nil {
		return false
	}
	return *p
}
