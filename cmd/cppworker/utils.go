package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/slotplan"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// ============================================================
// Middleware
// ============================================================

// authMiddleware проверяет API_TOKEN для защищённых эндпоинтов (PUT/POST/DELETE).
//
// Поддерживает несколько env-имён (в порядке приоритета):
//  1. API_TOKEN            — канонический, используется внутри cppworker
//  2. CPPWORKER_API_TOKEN  — env-имя, через которое токен передаётся в bundled compose
//     (docker-compose.cppworker-bundled.yml, .env.bundled). Раньше cppworker читал
//     только API_TOKEN, из-за чего /api/models/reload от балансировщика стабильно
//     получал HTTP 401 "invalid or missing API token" (см. env_log.txt строки 72, 114,
//     123, 135 — все reload-попытки от балансировщика в этом compose-стеке).
//  3. BALANCER_API_TOKEN   — backward-compat alias.
//
// Принимает токен в одном из двух заголовков (в порядке приоритета):
//  1. Authorization: Bearer <token>  — стандартный путь
//  2. X-API-Token: <token>           — fallback для прокси-цепочек вида
//     WebUI → balancer (auth.go:31) → cppworker. WebUI ставит X-API-Token
//     в window.WEBUI_CONFIG.API_TOKEN (см. webui/js/modules/gguf-api.js:787),
//     balancer проксирует этот заголовок через copyProxyHeaders
//     (internal/api/gguf_backend_proxy.go:287-305), и раньше cppworker его
//     не понимал → HTTP 401 на per-backend save (Session 17 P.3, 2026-07-27).
//
// Если ни одно env-имя не задано, middleware пропускает запрос (legacy-поведение:
// cppworker без токена = открытые защищённые эндпоинты).
func authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := resolveAPIToken()
		if token == "" {
			next(w, r)
			return
		}
		clientToken := extractClientToken(r)
		if clientToken == "" || clientToken != token {
			writeError(w, http.StatusUnauthorized, "invalid or missing API token")
			return
		}
		next(w, r)
	}
}

// extractClientToken — извлекает токен клиента из Authorization: Bearer
// (приоритет) или X-API-Token (fallback). Возвращает "" если ни один не задан
// или Authorization задан без префикса "Bearer ".
func extractClientToken(r *http.Request) string {
	if authHeader := r.Header.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
		if tok := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer ")); tok != "" {
			return tok
		}
	}
	if h := r.Header.Get("X-API-Token"); h != "" {
		return strings.TrimSpace(h)
	}
	return ""
}

// resolveAPIToken возвращает API-токен из первой непустой env-переменной.
// Используется и в authMiddleware, и в тестах.
func resolveAPIToken() string {
	for _, name := range []string{"API_TOKEN", "CPPWORKER_API_TOKEN", "BALANCER_API_TOKEN"} {
		if v := os.Getenv(name); v != "" {
			return v
		}
	}
	return ""
}

// apiTokenSource — R83 (2026-09-28): имя переменной, из которой взят токен, и
// его длина. Нужно для стартового лога: оператор меняет токен в .env и не
// понимает, почему cppworker отвечает 401. Видно, какая переменная победила
// (или что токена нет вовсе), но сам секрет в лог не попадает.
func apiTokenSource() string {
	for _, name := range []string{"API_TOKEN", "CPPWORKER_API_TOKEN", "BALANCER_API_TOKEN"} {
		if v := os.Getenv(name); v != "" {
			return fmt.Sprintf("%s(len=%d)", name, len(strings.TrimSpace(v)))
		}
	}
	return i18n.T("cppworker.utils.token_not_set")
}

// corsMiddleware — Round 22 deferred fix (2026-08-04).
//
// Browser-side: для cross-origin запросов с кастомными headers (X-API-Token,
// X-Request-Id, X-User-Id) и чтения X-Model-* response headers (Round 18 P0.1
// ModelCapabilities) нужен preflight (OPTIONS) с полным набором headers.
//
// Round 22 deferred fix:
//   - Добавлены X-API-Token, X-Request-Id, X-User-Id в Allow-Headers
//   - Access-Control-Max-Age=600 (10 min) — browser кеширует preflight
//   - Access-Control-Expose-Headers для X-Model-* (headers из P0.1)
//
// Allow-Credentials НЕ ставим: --cors-origin="*" несовместимо с credentials
// (W3C CORS spec). Если нужны cookies/auth from browser — ставить конкретный
// origin и Allow-Credentials=true.
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", *allowedOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers",
			"Content-Type, Authorization, X-HF-Token, "+
				"X-API-Token, X-Request-Id, X-User-Id")
		w.Header().Set("Access-Control-Expose-Headers",
			"X-Model-Capabilities, X-Model-Max-Context, X-Model-Architecture, "+
				"X-Request-Id, X-Model-Context-Warning, X-Model-Context-Suggestion, "+
				"X-Model-Adjusted-NPredict")
		w.Header().Set("Access-Control-Max-Age", "600")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// pollingPaths — endpoints that are polled frequently by balancer/agent.
// Logging these at Info floods the log; they are suppressed to Debug level.
var pollingPaths = map[string]bool{
	"/health":                   true,
	"/api/health":               true,
	"/api/v1/cppworker/health":  true,
	"/api/models":               true,
	"/api/models/load/progress": true,
}

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		flusher, _ := w.(http.Flusher)
		lw := &loggingResponseWriter{ResponseWriter: w, statusCode: http.StatusOK, flusher: flusher}
		next.ServeHTTP(lw, r)
		duration := time.Since(start)
		remoteIP := r.RemoteAddr
		if idx := strings.LastIndex(r.RemoteAddr, ":"); idx > 0 {
			remoteIP = r.RemoteAddr[:idx]
		}
		// Suppress frequent poll requests to Debug level to reduce log noise.
		// These endpoints are pinged every 200ms by balancer/agent and generate
		// thousands of log lines that drown out actual request logs.
		if pollingPaths[r.URL.Path] && r.Method == http.MethodGet {
			logger.Get().Debugw("HTTP request",
				"request_id", r.Header.Get("X-Request-Id"),
				"method", r.Method,
				"path", r.URL.Path,
				"status", lw.statusCode,
				"duration", duration.String(),
				"remote", remoteIP)
		} else {
			// R477: ответ 5xx воркера в кольцо — в архиве видно, какой эндпоинт
			// и какой ход (request_id) дали сбой.
			if lw.statusCode >= http.StatusInternalServerError {
				recordWorkerFailureR477(workerFailureR477{
					RequestID:  r.Header.Get("X-Request-Id"),
					Method:     r.Method,
					Path:       r.URL.Path,
					Status:     lw.statusCode,
					DurationMs: duration.Milliseconds(),
				})
			}
			logger.Get().Infow("HTTP request",
				// R476 (2026-11-07): id балансера в КАЖДОЙ строке запроса воркера —
				// по нему ход находится и без сводки /api/chat (например /api/generate).
				"request_id", r.Header.Get("X-Request-Id"),
				"method", r.Method,
				"path", r.URL.Path,
				"status", lw.statusCode,
				"duration", duration.String(),
				"remote", remoteIP)
		}
	})
}

type loggingResponseWriter struct {
	http.ResponseWriter
	statusCode int
	flusher    http.Flusher
}

func (lw *loggingResponseWriter) WriteHeader(code int) {
	lw.statusCode = code
	lw.ResponseWriter.WriteHeader(code)
}

func (lw *loggingResponseWriter) Flush() {
	if lw.flusher != nil {
		lw.flusher.Flush()
	}
}

// ============================================================
// JSON утилиты
// ============================================================

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	body, err := json.Marshal(data)
	if err != nil {
		logger.Get().Errorw("failed to marshal JSON response", "error", err)
		body = []byte(`{"error":"internal marshal error"}`)
	}
	// R873: КТО отдал ответ-ошибку — файл:строка обработчика в логе. Клиент видит
	// только тело; без этого источник ошибки (наша ветка? отказ? чужая ошибка?)
	// ищется по косвенным строкам.
	logErrorResponseSourceR873(status, body)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if _, writeErr := w.Write(body); writeErr != nil {
		logger.Get().Errorw("failed to write JSON response", "error", writeErr)
	}
}

// writeCppWorkerErrorWithBridgeInfo — структурированный JSON-ответ об ошибке.
//
// R493 (2026-11-17): нули больше не выдаются за факт.
//
// ЖИВОЙ ДЕФЕКТ (архив второго стенда): клиент получал
//
//	bridge_info: {current_n_ctx: 0, required_n_ctx: 0, max_vram_n_ctx: 443530}
//
// при том, что узел в тот же момент показывал `maxVramNCtx=156444` (bundled) и
// `41472` (A10). Причина: `bridge.GetLastErrorInfo()` отдаёт данные ПОСЛЕДНЕЙ
// ошибки C-моста, а эта функция вызывается и для ошибок, которые родились ВНЕ
// моста (llama_decode вернул ненулевой код, отказ по n_ctx на Go-стороне,
// таймаут). Тогда числа — нули и чужие значения из прошлой ошибки, но в JSON
// они лежат рядом с настоящим `code` и читаются как измерение: «окно 0».
//
// Теперь у блока есть явный `known`: false, когда мост чисел не дал, плюс
// `note` с объяснением и `bridge_error_seq` — номер той ошибки моста, из
// которой взяты числа (0 = ни одной). Ключи с числами остаются (совместимость с
// разбором на стороне балансера), но сопровождаются признаком достоверности.
func writeCppWorkerErrorWithBridgeInfo(w http.ResponseWriter, status int, prefix string, err error) {
	info := bridge.GetLastErrorInfo()
	known := info.CurrentNCtx > 0 || info.RequiredNCtx > 0 || info.ActualTokens > 0 || info.NPredict > 0
	bridgeInfo := map[string]interface{}{
		"code":           info.Code,
		"current_n_ctx":  info.CurrentNCtx,
		"required_n_ctx": info.RequiredNCtx,
		"actual_tokens":  info.ActualTokens,
		"n_predict":      info.NPredict,
		"n_ctx_override": info.NCtxOverride,
		"max_vram_n_ctx": info.MaxVRAMNCtx,
		// R593 (2026-11-19): справочная «тень» резерва VRAM. Решение по окну
		// принимается по max_vram_n_ctx выше; эти два числа показывают, сколько
		// осталось бы, если оставить буферам CPPWORKER_VRAM_OVERHEAD_MB.
		"max_vram_n_ctx_reserved": info.MaxVRAMNCtxReserved,
		"vram_reserve_mb":         info.MaxVRAMNCtxReserveMB,
		"message":                 info.Message,
		"known":                   known,
	}
	if !known {
		// Числа НЕ измерены: ошибка пришла не из моста (или мост не успел
		// записать факты). Ноль в current_n_ctx — не «окно 0», а «неизвестно».
		bridgeInfo["note"] = "числа n_ctx неизвестны: ошибка пришла не из C-моста " +
			"(llama_decode/таймаут/проверка на стороне Go); смотрите /api/models и лог воркера"
		logger.Get().Warnw("error without bridge numbers: n_ctx values are unknown, not zero",
			"prefix", prefix, "error", err.Error(), "code", info.Code,
			"last_bridge_message", info.Message,
			"hint", "нули в bridge_info раньше читались как «окно 0» — см. R493")
	}
	body := map[string]interface{}{
		"error":       prefix + ": " + err.Error(),
		"code":        info.Code,
		"bridge_info": bridgeInfo,
	}
	writeJSON(w, status, body)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	// R521 (§8.3.5): ошибка декода уносит последние строки лога llama.cpp.
	// Клиент видел «code 1» и не мог понять причину, хотя мост эти строки
	// перехватывает (CUDA OOM был прямо в них).
	msg = cppbackend.AppendDecodeTailToMessage(msg)
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeModelLoadError — R119 (2026-10-15): ЕДИНАЯ точка перевода ошибки догрузки
// модели в HTTP-ответ.
//
// ЗАЧЕМ. Все хендлеры (/api/generate, /api/chat, /api/embeddings, /v1/*) писали
// `writeError(w, 500, "model load failed: "+err)` — то есть ЛЮБАЯ причина
// выглядела как «внутренняя ошибка сервера» и, что хуже, уходила с пустым телом.
// Живой случай: клиент просит модель, которой нет на диске → 500 без объяснения,
// OpenWebUI повторяет запрос, оператор видит «Internal Server Error» и не знает,
// что модель просто не найдена.
//
// Правило:
//   - модель ещё грузится → 503 + Retry-After (writeLoadingResponse);
//   - файла модели нет / имя не разрешилось → 404 + понятное тело
//     (Ollama-совместимые клиенты показывают `error` как есть);
//   - всё остальное → 500, как раньше.
//
// Возвращает true, если ответ уже записан (вызывающий обязан сделать return).
func writeModelLoadError(w http.ResponseWriter, modelName string, err error) bool {
	if err == nil {
		return false
	}
	switch {
	case isModelLoadingError(err):
		writeLoadingResponse(w, modelName, err)
	case errors.Is(err, errDonorCannotHostModelsR304):
		// R304 (2026-10-30): отказ донора. Без отдельной ветки он ушёл бы в
		// default как 500 «model load failed», то есть как ПОЛОМКА воркера, хотя
		// это осознанный запрет по роли. 409 + машинный код: панель и балансер
		// показывают «донор», а не «внутренняя ошибка».
		writeDonorRefusalR304(w, donorMarkR304())
	case errors.Is(err, ErrModelFileNotFound):
		// Тело намеренно совместимо с Ollama: `error` — человекочитаемое
		// сообщение (его показывают OpenWebUI/Cline), `code` — машинный код для
		// инструментов и авто-ретраев, `model` — что именно просили.
		writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": fmt.Sprintf("model %q not found: %s", modelName, err.Error()),
			"code":  "model_file_not_found",
			"model": modelName,
			"hint":  i18n.T("cppworker.utils.hint_model_not_found"),
		})
	default:
		writeError(w, http.StatusInternalServerError, "model load failed: "+err.Error())
	}
	return true
}

// writeReloadLoopLimitResponse — пишет HTTP 413 с детальным JSON-ответом,
// когда cppworker отказывается делать reload из-за превышения лимита попыток.
// Используется всеми handler'ами после генерации (если err это *ReloadLoopLimitError).
//
// Формат ответа:
//
//	{
//	  "error": "RAM fallback reload limit reached...",
//	  "code": "reload_loop_limit",
//	  "model": "...",
//	  "attempts": 3,
//	  "elapsed_seconds": 47.2,
//	  "suggestion": "Reduce tools/prompt size, or save a model profile with larger context_length"
//	}
//
// HTTP 413 — payload too large (стандартный код для "request не помещается в ресурсы").
func writeReloadLoopLimitResponse(w http.ResponseWriter, err *ReloadLoopLimitError) {
	body := map[string]interface{}{
		"error":            err.Error(),
		"code":             "reload_loop_limit",
		"model":            err.Model,
		"attempts":         err.Count,
		"elapsed_seconds":  err.Elapsed.Seconds(),
		"suggestion":       "Reduce tools/prompt size, or save a model profile with larger context_length",
		"profile_endpoint": "/api/v1/cppworker/model-profiles",
	}
	writeJSON(w, http.StatusRequestEntityTooLarge, body)
}

// writeReloadDisabledForToolsResponse — пишет HTTP 413 когда reload отключён
// для tools-запроса (см. inference.go:ReloadDisabledForToolsError).
// Причина: при tools каждая итерация диалога добавляет tool definitions + tool calls
// + tool results в prompt — reload не поможет, prompt будет только расти.
// Вместо reload клиент получает actionable-сообщение с предложением уменьшить
// tools/history или увеличить n_ctx в профиле модели.
//
// Формат ответа:
//
//	{
//	  "error": "RAM fallback reload disabled for tools-request...",
//	  "code": "tools_reload_disabled",
//	  "model": "...",
//	  "suggestion": "Reduce the number of tools, chat history length, or increase n_ctx in the model profile."
//	}
func writeReloadDisabledForToolsResponse(w http.ResponseWriter, err *ReloadDisabledForToolsError) {
	body := map[string]interface{}{
		"error":            err.Error(),
		"code":             "tools_reload_disabled",
		"model":            err.Model,
		"reason":           "each chat iteration adds tool results to context, reload would not help",
		"suggestion":       "Reduce the number of tools, chat history length, or increase n_ctx in the model profile.",
		"profile_endpoint": "/api/v1/cppworker/model-profiles",
	}
	writeJSON(w, http.StatusRequestEntityTooLarge, body)
}

// writePromptExceedsNCtxResponse — пишет HTTP 413 когда prompt (actual_tokens)
// превышает n_ctx даже с учётом минимального n_predict floor (512).
//
// Корневая причина (2026-06-24): Cline на gemma-4-E4B-it-Q4_K_M получал пустой
// ответ с done_reason="stop", потому что clampNPredictToFitContext молча клампил
// n_predict до 512 → модель эмитила только <end_of_turn> и завершалась.
//
// После фикса (2026-06-24): clampNPredictToFitContext возвращает
// *PromptExceedsNCtxError, и этот handler транслирует его в HTTP 413
// с actionable-сообщением: "увеличь n_ctx или уменьши history/tools/system prompt".
//
// Формат ответа:
//
//	{
//	  "error": "prompt exceeds n_ctx even with minimum n_predict floor: ...",
//	  "code": "prompt_exceeds_n_ctx",
//	  "model": "gemma-4-E4B-it-Q4_K_M",
//	  "actual_prompt_tokens": 9391,
//	  "n_ctx": 8196,
//	  "deficit_tokens": 1708,
//	  "min_n_predict_floor": 512,
//	  "suggestion": "Increase n_ctx (save model profile with larger context_length and reload), or reduce conversation history / tools[] / system prompt",
//	  "profile_endpoint": "/api/v1/cppworker/model-profiles"
//	}
//
// HTTP 413 — payload too large (стандартный код для "request не помещается в ресурсы").
// handleInferenceError — единая точка обработки ошибок инференса.
// Возвращает true, если ошибка была обработана (handler должен return).
// Поддерживает:
//   - *PromptExceedsNCtxError → HTTP 413 (prompt>n_ctx даже с min floor)
//   - *ReloadLoopLimitError → HTTP 413 (reload-cycle-limit)
//   - *ReloadDisabledForToolsError → HTTP 413 (tools-запрос с большим prompt)
//
// Любая другая ошибка: возвращает false, caller сам решает что делать
// (как правило, writeCppWorkerErrorWithBridgeInfo).
func handleInferenceError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	var perr *PromptExceedsNCtxError
	if errors.As(err, &perr) {
		writePromptExceedsNCtxResponse(w, perr)
		return true
	}
	// R1101: ошибки плана слотов — с числами, без generic 500.
	var slotNoFit *slotplan.NoSlotFitsError
	if errors.As(err, &slotNoFit) {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error":      slotNoFit.Error(),
			"code_str":   "slot_plan_no_fit",
			"slot_need":  slotNoFit.Need,
			"slot_cap":   slotNoFit.MaxCap,
			"slot_class": slotNoFit.Class,
		})
		return true
	}
	if errors.Is(err, slotplan.ErrUnknownClass) {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error":    err.Error(),
			"code_str": "slot_plan_unknown_class",
		})
		return true
	}
	if errors.Is(err, slotplan.ErrAllSlotsBusy) {
		w.Header().Set("Retry-After", "3")
		writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
			"error":    err.Error(),
			"code_str": "slot_plan_all_slots_busy",
		})
		return true
	}
	var rllErr *ReloadLoopLimitError
	if errors.As(err, &rllErr) {
		writeReloadLoopLimitResponse(w, rllErr)
		return true
	}
	var rdtErr *ReloadDisabledForToolsError
	if errors.As(err, &rdtErr) {
		writeReloadDisabledForToolsResponse(w, rdtErr)
		return true
	}
	// R114 (2026-10-13): узел раскладки недоступен — 503 + Retry-After, а не 500.
	//
	// 503 (а не 500) важен для балансера: он трактует его как «бэкенд временно
	// недоступен» и выбирает другой/повторяет, вместо того чтобы отдать клиенту
	// «внутреннюю ошибку» на состоянии, которое исправится поднятием узла.
	var rpcErr *cppbackend.RPCNodeUnreachableError
	if errors.As(err, &rpcErr) {
		w.Header().Set("Retry-After", "10")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"error":      rpcErr.Error(),
			"code":       "rpc_node_unreachable",
			"endpoint":   rpcErr.Endpoint,
			"retryAfter": 10,
			"hint":       i18n.T("cppworker.utils.hint_rpc_node_unreachable"),
		})
		return true
	}
	// R224 (2026-10-22): сессия с узлом раскладки потеряна ВО ВРЕМЯ генерации.
	//
	// Отдельно от rpc_node_unreachable (тот — про отказ ДО запроса): здесь модель
	// уже работала, узел ушёл, мастер выгружает её и просит повторить. 503 +
	// Retry-After: для балансера это «бэкенд временно недоступен», то есть
	// повтор/переключение, а не внутренняя ошибка.
	var sessLost *cppbackend.RPCSessionLostError
	if errors.As(err, &sessLost) {
		w.Header().Set("Retry-After", "5")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"error":      sessLost.Error(),
			"code":       "rpc_session_lost",
			"endpoint":   sessLost.Endpoint,
			"retryAfter": 5,
			"hint":       i18n.T("cppworker.utils.hint_rpc_session_lost"),
		})
		return true
	}
	// 2026-06-25: AutoTuneNCtx exhausted (n_ctx не помещается даже cpu-only + mmap в RAM).
	// Транслируем в HTTP 413 + InsufficientResourcesResponse со всеми details.
	var atErr *AutoTuneError
	if errors.As(err, &atErr) {
		writeInsufficientResourcesResponse(w, &InsufficientResourcesError{
			Model:              atErr.Model,
			RequestedNCtx:      atErr.RequestedNCtx,
			MaxViableNCtx:      atErr.MaxViableNCtx,
			AvailableRAMMB:     atErr.AvailableRAMMB,
			ModelSizeBytes:     atErr.ModelSizeBytes,
			GPULayersAttempted: 0, // cpu-only после auto_tune
		})
		return true
	}
	var irErr *InsufficientResourcesError
	if errors.As(err, &irErr) {
		writeInsufficientResourcesResponse(w, irErr)
		return true
	}
	// R304 (2026-10-30): отказ донора, всплывший во время генерации.
	//
	// Отдельной веткой — потому что 500 здесь был бы ложью: запрос не сломался,
	// воркер отказал по роли (RAM-fallback пытался поднять копию на доноре).
	// Клиент и балансер обязаны увидеть причину, а не «внутреннюю ошибку».
	if errors.Is(err, errDonorCannotHostModelsR304) {
		writeDonorRefusalR304(w, donorMarkR304())
		return true
	}
	return false
}

// writePromptExceedsNCtxResponse — пишет HTTP 413 когда prompt (actual_tokens)
// превышает n_ctx даже с учётом минимального n_predict floor (512).
//
// Корневая причина (2026-06-24): Cline на gemma-4-E4B-it-Q4_K_M получал пустой
// ответ с done_reason="stop", потому что clampNPredictToFitContext молча клампил
// n_predict до 512 → модель эмитила только <end_of_turn> и завершалась.
//
// После фикса (2026-06-24): clampNPredictToFitContext возвращает
// *PromptExceedsNCtxError, и этот handler транслирует его в HTTP 413
// с actionable-сообщением: "увеличь n_ctx или уменьши history/tools/system prompt".
//
// ВАЖНО (2026-06-24): чтобы балансировщик мог перехватить этот ответ и
// выполнить auto-reload (см. internal/balancer/llamacpp_error.go:ParseCppWorkerError),
// в JSON-ответе ОБЯЗАТЕЛЬНО должны быть top-level "code" (int = bridge.ErrCodePromptTooLong = 3)
// и "bridge_info" с полями current_n_ctx / required_n_ctx / actual_tokens / n_predict.
// Балансировщик по error code 3 вызывает NCtxReloadCoordinator.DecideReloadBackend,
// который reload'ит модель на n_ctx = required и повторяет запрос. Без этих полей
// балансировщик не сможет выполнить auto-reload и просто пробросит 413 клиенту.
//
// Формат ответа:
//
//	{
//	  "error": "prompt exceeds n_ctx even with minimum n_predict floor: ...",
//	  "code": 3,
//	  "code_str": "prompt_exceeds_n_ctx",
//	  "bridge_info": {
//	    "code": 3,
//	    "current_n_ctx": 8196,
//	    "required_n_ctx": 9391,
//	    "actual_tokens": 9391,
//	    "n_predict": 512,
//	    "n_ctx_override": 8196,
//	    "max_vram_n_ctx": 131072,
//	    "message": "..."
//	  },
//	  "model": "gemma-4-E4B-it-Q4_K_M",
//	  "deficit_tokens": 1708,
//	  "min_n_predict_floor": 512,
//	  "suggestion": "..."
//	}
//
// HTTP 413 — payload too large.
func writePromptExceedsNCtxResponse(w http.ResponseWriter, err *PromptExceedsNCtxError) {
	deficit := err.ActualTokens + err.MinNPredictFloor + 1 - err.NCtx
	required := err.ActualTokens + err.MinNPredictFloor + 1

	// required_n_ctx = actual_tokens + min_floor + 1, roundUpPow2.
	requiredRoundUp := roundUpPow2Local(required)

	// currentNCtxOverride (n_ctx_override) — что клиент прислал в options.num_ctx.
	// 0, если не задан. Берём из err (если есть) или 0.
	currentOverride := err.NCtxOverride

	body := map[string]interface{}{
		"error":    err.Error(),
		"code":     bridge.ErrCodePromptTooLong, // int=3, чтобы балансер сработал
		"code_str": "prompt_exceeds_n_ctx",
		"bridge_info": map[string]interface{}{
			"code":           bridge.ErrCodePromptTooLong,
			"current_n_ctx":  err.NCtx,
			"required_n_ctx": requiredRoundUp,
			"actual_tokens":  err.ActualTokens,
			"n_predict":      err.MinNPredictFloor, // min floor, который пытались использовать
			"n_ctx_override": currentOverride,
			"max_vram_n_ctx": err.MaxVRAMNCtx, // 0 если неизвестно — пусть балансер применит fallback
			"message":        err.Error(),
		},
		"model":                err.ModelName,
		"actual_prompt_tokens": err.ActualTokens,
		"n_ctx":                err.NCtx,
		"deficit_tokens":       deficit,
		"min_n_predict_floor":  err.MinNPredictFloor,
		"requested_n_predict":  err.RequestedNPredict,
		"suggestion":           "Increase n_ctx (save model profile with larger context_length and reload via POST /api/v1/cppworker/model-profiles/{name}/apply), or reduce conversation history / tools[] / system prompt",
		"profile_endpoint":     "/api/v1/cppworker/model-profiles",
	}
	writeJSON(w, http.StatusRequestEntityTooLarge, body)
}

// roundUpPow2Local — локальная копия roundUpPow2 для использования в writePromptExceedsNCtxResponse
// (не импортируем internal/balancer — это приведёт к циклической зависимости).
func roundUpPow2Local(v int) int {
	if v <= 0 {
		return 512
	}
	if v < 512 {
		return 512
	}
	p := 1
	for p < v {
		p <<= 1
	}
	return p
}

// ============================================================
// InsufficientResourcesError — недостаточно VRAM и RAM для загрузки модели
// с запрошенным n_ctx, даже после каскада (RAM fallback → partial offload →
// cpu-only + auto_tune n_ctx).
//
// Возвращается из tryRamFallbackReload, когда:
//  1. requested n_ctx не помещается в VRAM с текущим gpu_layers;
//  2. partial offload через mmap в RAM не помог;
//  3. cpu-only (gpu_layers=0) тоже не влезает (либо mmap весов модели
//     не помещается в RAM, либо KV-cache для requested n_ctx не помещается
//     даже в VRAM при cpu-only).
//
// HTTP 413 (как и PromptExceedsNCtxError), но с другим code (6) и bridge_info
// со всеми деталями ресурсов — балансер проксирует клиенту без изменений.
// Клиент (Cline/OpenWebUI) видит actionable JSON и может показать
// пользователю «уменьшите num_ctx / используйте меньшую модель».
//
// 2026-06-25: добавлен как часть каскадного auto-fallback (см. CHANGELOG,
// docs/operations/runbook-tools.md сценарий G, .clinerules Section 4 + 17).
type InsufficientResourcesError struct {
	Model              string
	RequestedNCtx      int
	MaxViableNCtx      int
	AvailableVRAMMB    int64
	AvailableRAMMB     int64
	ModelSizeBytes     int64
	KVCacheRequiredMB  int64
	GPULayersAttempted int
	// R83 §9.4 шаг 1б (2026-09-26): машиночитаемая причина и подсказка из
	// вердикта memfit (not_enough_ram / weights_exceed_vram / kv_too_large).
	// Пустые — прежнее поведение (общая формулировка в write...Response),
	// поэтому уже существующие вызовы ничего не меняют.
	Reason     string
	Suggestion string
}

// Error — human-readable message (используется в логах и в generic 5xx fallback).
func (e *InsufficientResourcesError) Error() string {
	return fmt.Sprintf(
		"insufficient resources for model %q: requested n_ctx=%d does not fit in "+
			"%d MB VRAM + %d MB RAM (model size %d MB, KV-cache %d MB, gpu_layers=%d). "+
			"Max viable n_ctx: %d. Reduce num_ctx in request or use a smaller model.",
		e.Model, e.RequestedNCtx, e.AvailableVRAMMB, e.AvailableRAMMB,
		e.ModelSizeBytes/(1024*1024), e.KVCacheRequiredMB, e.GPULayersAttempted,
		e.MaxViableNCtx)
}

// writeInsufficientResourcesResponse — HTTP 413 + structured JSON.
//
// Формат совместим с ParseCppWorkerError в балансере:
//   - top-level "code" = 6 (ErrCodeInsufficientResources)
//   - "bridge_info" со всеми details для диагностики
//
// Балансер проксирует этот JSON клиенту как есть (код 6 — не n_ctx-reloadable,
// клиент сам решит, уменьшать n_ctx или нет).
func writeInsufficientResourcesResponse(w http.ResponseWriter, err *InsufficientResourcesError) {
	// Подсказка и причина: если путь (memfit-вердикт) их дал — используем их,
	// иначе прежняя общая формулировка. Клиент (Cline/OpenWebUI) показывает
	// suggestion как есть, поэтому конкретика («не влезает в RAM») важнее.
	reason := err.Reason
	if reason == "" {
		reason = "insufficient_resources"
	}
	suggestion := err.Suggestion
	if suggestion == "" {
		suggestion = "Reduce num_ctx to " + strconv.Itoa(err.MaxViableNCtx) + " or use a smaller model. You can also save a per-model profile via POST /api/v1/cppworker/model-profiles/{name} with smaller contextSize."
	}
	body := map[string]interface{}{
		"error":   "insufficient_resources",
		"reason":  reason,
		"code":    6,
		"message": err.Error(),
		"details": err.Error(),
		"bridge_info": map[string]interface{}{
			"code":                 6,
			"reason":               reason,
			"requested_n_ctx":      err.RequestedNCtx,
			"max_viable_n_ctx":     err.MaxViableNCtx,
			"available_vram_mb":    err.AvailableVRAMMB,
			"available_ram_mb":     err.AvailableRAMMB,
			"model_size_mb":        err.ModelSizeBytes / (1024 * 1024),
			"kv_cache_required_mb": err.KVCacheRequiredMB,
			"gpu_layers_attempted": err.GPULayersAttempted,
			"model":                err.Model,
			"suggestion":           suggestion,
		},
		"http_status": 413,
	}
	writeJSON(w, http.StatusRequestEntityTooLarge, body)
}

// ============================================================
// Хелперы
// ============================================================

func defaultBoolPtr(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

func defaultIntPtr(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}

// currentReasoningPtr — R83/v67 (2026-10-02): снимок действующего per-model
// reasoning в виде *bool для LoadModelOpts при reload.
//
// Зачем: reload строит LoadModelOpts заново, и nil в EnableReasoning означает
// «наследовать cfg.DefaultEnableReasoning» (false). То есть перезагрузка ради
// другого окна молча выключала размышления, которые оператор включил в WebUI.
// Передаём текущее состояние явно, чтобы reload сохранял его.
func currentReasoningPtr(info *cppbackend.ModelInfo) *bool {
	if info == nil {
		return nil
	}
	v := info.ReasoningEnabled
	return &v
}

// advancedOrCurrent — R861 (2026-12-07): расширенные параметры llama.cpp при
// reload.
//
// ЗАЧЕМ. reload строит LoadModelOpts заново, и nil в Advanced означает «взять
// дефолты llama.cpp». То есть перезагрузка ради другого окна (preflight,
// n_ctx-координатор, AutoTune) молча сбрасывала бы n_ubatch / load_mode /
// kv_unified / rope-yarn, выставленные оператором: в WebUI настройка есть, а
// инстанс живёт на дефолтах.
//
// Семантика:
//   - req != nil и непустой  → применить запрошенное;
//   - req != nil и пустой {} → ЯВНО снять (вернуть дефолты) — так «Применить
//     профиль» убирает настройки, которых в профиле больше нет;
//   - req == nil             → наследовать запрошенные при последней загрузке (info.Advanced).
func advancedOrCurrent(req *types.LlamaAdvanced, info *cppbackend.ModelInfo) *types.LlamaAdvanced {
	if req != nil {
		if req.IsZero() {
			return nil
		}
		return req
	}
	if info == nil || info.Advanced == nil || info.Advanced.IsZero() {
		return nil
	}
	return info.Advanced.Clone()
}

// isValidKVCacheType — true, если value соответствует одному из
// поддерживаемых llama.cpp kv_cache_type значений: "f16"/"q8_0"/"q4_0".
//
// Используется в handleReloadModel и handleLoadWithParams для валидации
// поля kvCacheType в Per-Model Profile / запросе reload. Невалидные
// значения (typo или устаревший формат) логируются и отбрасываются —
// cppbackend.LoadModelWithOpts в этом случае fallback'нет на default F16,
// но для явной ошибки пользователю мы предпочитаем warning + skip.
//
// Session 16 (2026-06-27): Per-Model Profiles — kv_cache_type (Q8_0 -50% VRAM).
func isValidKVCacheType(value string) bool {
	switch value {
	case "f16", "q8_0", "q4_0":
		return true
	default:
		return false
	}
}

// kvCacheTypeToBridgeInt — маппинг строкового kvCacheType из Per-Model Profile
// в int, который ожидает C-bridge (см. c/bridge/bridge.c::bridge_load_model
// switch на ctx_params->type_k / type_v):
//
//	"" / "f16" → 0  (default, F16/F16 из llama_context_default_params)
//	"q8_0"     → 1  (GGML_TYPE_Q8_0, -50% VRAM)
//	"q4_0"     → 2  (GGML_TYPE_Q4_0, -75% VRAM)
//
// Используется только для логирования/диагностики; реальный маппинг в
// GGML_TYPE enum делается в bridge.c. cppbackend.LoadModelWithOpts принимает
// строковое значение напрямую и кладёт его в bridge.ModelConfig.KVCacheType.
func kvCacheTypeToBridgeInt(value string) int {
	switch value {
	case "", "f16":
		return 0
	case "q8_0":
		return 1
	case "q4_0":
		return 2
	default:
		return 0 // safe default
	}
}

// isMemorySlotError — определяет, является ли ошибка llama.cpp "memory slot" leak.
func isMemorySlotError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "failed to find a memory slot") ||
		strings.Contains(msg, "memory slot") ||
		strings.Contains(msg, "no slot")
}

// maybeRestartOnMemorySlotError — если err связан с memory slot leak.
func maybeRestartOnMemorySlotError(err error, modelName string) {
	if !isMemorySlotError(err) {
		return
	}
	logger.Get().Errorw("CRITICAL: memory slot leak detected in llama.cpp; restarting process to recover",
		"model", modelName, "error", err.Error())
	time.Sleep(200 * time.Millisecond)
	os.Exit(1)
}

// isModelLoadingError — true, если модель сейчас в процессе загрузки.
func isModelLoadingError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "model is loading")
}

// loadingInfoFor — хелпер: возвращает loading-метаданные для UI из ошибки.
func loadingInfoFor(_ error) (elapsedMs int64, retryAfterMs int) {
	return 0, 3000
}

// parseInt парсит строку в int с дефолтным значением.
func parseInt(s string, defaultVal int) (int, error) {
	if s == "" {
		return defaultVal, nil
	}
	val := 0
	_, err := fmt.Sscanf(s, "%d", &val)
	if err != nil {
		return defaultVal, err
	}
	return val, nil
}

// parseBoolEnv парсит env-значение в bool.
func parseBoolEnv(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "true" || s == "1" || s == "yes" || s == "on"
}

// isFlagSet — возвращает true, если флаг был явно передан.
func isFlagSet(name string) bool {
	found := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

// applyRAMFallbackFromEnv — R60.18 F4: единый helper для CPPWORKER_RAM_FALLBACK_*
// env vars. Используется в startup path (main.go) И в reload path
// (handlers_config.go), чтобы избежать silent state divergence.
//
// Background: до R60.18 эти vars обрабатывались в 3 местах с разной логикой
// (startup path имел isFlagSet() check, reload path — нет). В результате
// CLI flag мог быть перезаписан env на /config/reload без лога.
//
// Семантика:
//   - skipN, skipGPU, skipMax = true означает "соответствующий CLI flag был
//     явно задан → env НЕ применять". Caller передаёт результат isFlagSet().
//   - Invalid env values (parse error / out of range) silently ignored,
//     текущее значение *target сохраняется.
//   - Логирует каждое применение для visibility оператора.
//
// Рекомендуемая обёртка (для прямого вызова в startup/reload):
//
//	applyRAMFallbackFromEnv(&ramFallbackNCtx, &ramFallbackGpuLayers, &ramFallbackMaxNCtx)
//
// Рекомендуемая обёртка (для reload path с флаговым приоритетом):
//
//	applyRAMFallbackFromEnvWithSkip(&ramFallbackNCtx, ...,
//	    isFlagSet("ram-fallback-n-ctx"), isFlagSet("ram-fallback-gpu-layers"),
//	    isFlagSet("ram-fallback-max-n-ctx"))
func applyRAMFallbackFromEnv(nCtx *bool, gpuLayers *int, maxNCtx *int) {
	applyRAMFallbackFromEnvWithSkip(nCtx, gpuLayers, maxNCtx, false, false, false)
}

func applyRAMFallbackFromEnvWithSkip(nCtx *bool, gpuLayers *int, maxNCtx *int, skipN, skipGPU, skipMax bool) {
	if !skipN {
		if envVal := os.Getenv("CPPWORKER_RAM_FALLBACK_N_CTX"); envVal != "" {
			if b, ok := parseBoolEnvSafe(envVal); ok {
				*nCtx = b
				logger.Get().Infow("applied CPPWORKER_RAM_FALLBACK_N_CTX from env", "value", b)
			}
		}
	}
	if !skipGPU {
		if envVal := os.Getenv("CPPWORKER_RAM_FALLBACK_GPU_LAYERS"); envVal != "" {
			if v, err := strconv.Atoi(envVal); err == nil && v >= -1 {
				*gpuLayers = v
				logger.Get().Infow("applied CPPWORKER_RAM_FALLBACK_GPU_LAYERS from env", "value", v)
			}
		}
	}
	if !skipMax {
		if envVal := os.Getenv("CPPWORKER_RAM_FALLBACK_MAX_N_CTX"); envVal != "" {
			if v, err := strconv.Atoi(envVal); err == nil && v >= 512 {
				*maxNCtx = v
				logger.Get().Infow("applied CPPWORKER_RAM_FALLBACK_MAX_N_CTX from env", "value", v)
			}
		}
	}
}

// parseBoolEnvSafe — parse bool env value, returns (value, true) on success.
// В отличие от parseBoolEnv (который для invalid input возвращает false silent),
// этот возвращает (false, false) при parse error — caller может отличить
// "false задан" от "invalid значение".
func parseBoolEnvSafe(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

// convertFlashAttn converts flash-attn flag value to FlashAttnType.
func convertFlashAttn(flagVal int) int {
	if flagVal == -2 {
		if currentConfig != nil {
			return currentConfig.DefaultFlashAttnType
		}
		return -1
	}
	if flagVal < -1 {
		return -1
	}
	if flagVal > 1 {
		return 1
	}
	return flagVal
}

// runHealthCheck выполняет одноразовый probe на /health и завершает процесс.
func runHealthCheck() {
	probePort := *port
	if !isFlagSet("port") {
		if envPort := os.Getenv("CPPWORKER_PORT"); envPort != "" {
			if p, err := strconv.Atoi(envPort); err == nil && p > 0 && p <= 65535 {
				probePort = p
			}
		}
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/health", probePort)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck failed: HTTP %d from %s\n", resp.StatusCode, url)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stdout, "healthcheck passed")
	os.Exit(0)
}
