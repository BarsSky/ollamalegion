package main

import (
	"encoding/json"

	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// ============================================================
// Generate handlers
// ============================================================

// normalizeGenerateRequest приводит Ollama-формат (options.*, system, raw)
// к единому виду, понятному buildGenerationParams.
//
// Round 16 follow-up fix (2026-07-30): req.* теперь *float64/*int (nil = unset).
// Конвертация из Options.* в req.* использует указатели чтобы отличить
// "Options.Temperature = 0.7" (явно задано) от "Options.Temperature = 0"
// (Ollama-клиент часто не заполняет поле — нужно использовать дефолт).
// Раньше `if Options.X > 0` означало что 0 → "не задано" — баг.
//
// Логика: если req.X == nil И Options.X != 0 → req.X = &Options.X
// (Options.X == 0 трактуем как "клиент не задал" для полей которые по
// дефолту > 0 — temperature, top_p и т.д.).
func normalizeGenerateRequest(req *generateRequest) {
	if req.Temperature == nil && req.Options.Temperature != 0 {
		v := req.Options.Temperature
		req.Temperature = &v
	}
	if req.TopP == nil && req.Options.TopP != 0 {
		v := req.Options.TopP
		req.TopP = &v
	}
	if req.TopK == nil && req.Options.TopK != 0 {
		v := req.Options.TopK
		req.TopK = &v
	}
	if req.MinP == nil && req.Options.MinP != 0 {
		v := req.Options.MinP
		req.MinP = &v
	}
	if req.TypicalP == nil && req.Options.TypicalP != 0 {
		v := req.Options.TypicalP
		req.TypicalP = &v
	}
	if req.TfsZ == nil && req.Options.TfsZ != 0 {
		v := req.Options.TfsZ
		req.TfsZ = &v
	}
	if req.MaxTokens == 0 && req.Options.NumPredict > 0 {
		req.MaxTokens = req.Options.NumPredict
	}
	// R69/R83-v67: max_output_tokens (Cline) — ВЕРХНЯЯ ГРАНИЦА, а не длина ответа.
	//
	// Было (R69): req.MaxTokens = *req.MaxOutputTokens, то есть «клиент примет до
	// 64000» превращалось в «сгенерируй до 64000». На слабой карте это десятки
	// минут генерации, обрыв по клиентскому таймауту и жалоба «пустой ответ».
	//
	// Стало: длину задаёт политика (явный num_predict/max_tokens → профиль →
	// дефолт cppworker, см. ResolveNPredict), а граница клиента может её только
	// УМЕНЬШИТЬ — применяется как min() к финальному num_predict
	// (clampNPredictToClientUpperBound в handlers_openai/buildGenerationParams).
	if req.MaxTokens == 0 && req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		req._upperBoundNumPredict = *req.MaxOutputTokens
		logger.Get().Infow(i18n.T("cppworker.handlers_generate.upper_bound_noted"),
			"model", req.Model, "max_output_tokens", *req.MaxOutputTokens)
	}
	if req.RepeatPenalty == nil && req.Options.RepeatPenalty != 0 {
		v := req.Options.RepeatPenalty
		req.RepeatPenalty = &v
	}
	if req.FrequencyPenalty == nil && req.Options.FrequencyPenalty != 0 {
		v := req.Options.FrequencyPenalty
		req.FrequencyPenalty = &v
	}
	if req.PresencePenalty == nil && req.Options.PresencePenalty != 0 {
		v := req.Options.PresencePenalty
		req.PresencePenalty = &v
	}
	if req.Seed == 0 && req.Options.Seed != 0 {
		req.Seed = req.Options.Seed
	}
	if req.NumCtx == 0 && req.Options.NumCtx > 0 {
		req.NumCtx = req.Options.NumCtx
	}

	// R368 (2026-10-31): подмешивание system и текстовой инструкции рассуждений
	// ПЕРЕЕХАЛО в promptForGenerateR368. Причина: у модели с чат-шаблоном prompt
	// теперь собирается шаблоном (как в Ollama), и подмешивать текст заранее —
	// значит подмешать его дважды (в шаблон и в user-сообщение). Прежнее
	// поведение сохранено там же как fallback для моделей без шаблона.
	// См. generate_chat_template.go.

	// keep_alive: парсим и сохраняем в LastUsedAt (если != 0).
	// Формат Ollama:
	//   "5m", "30s", "1h"   — duration (парсим через time.ParseDuration)
	//   "0" / "0s"          — выгрузить модель сразу после ответа (handled below)
	//   "-1" / ""           — бесконечно (default), но мы ставим 30 минут как разумный fallback
	//
	// ВАЖНО (2026-06-22): раньше это поле игнорировалось полностью (_ = req.KeepAlive).
	// Это означало, что клиенты OpenWebUI/Cline, рассчитывающие на стандартный Ollama-семантик
	// keep_alive, получали выгрузку модели по IdleUnloadManager cppworker (если он включён) или
	// UnloadScheduler балансировщика (если включён) — вне зависимости от того, что они запросили.
	// Теперь keep_alive ПРАВИЛЬНО влияет на время жизни модели в VRAM:
	//   - "5m" → lastUsedAt += 5 минут
	//   - "0"  → unload immediately after response (handled in runGenerateCore caller)
	//   - ""   → дефолт 30 минут
	keepAliveDur := parseKeepAlive(req.KeepAlive)
	req._keepAliveDuration = keepAliveDur
}

func buildGenerationParams(req generateRequest) bridge.GenerationParams {
	params := bridge.DefaultGenerationParams()
	// Round 16 follow-up fix (2026-07-30): *float64/*int — nil = use default, *0.0 = explicit 0.
	// Раньше `if > 0` ИГНОРИРОВАЛО temperature=0, top_p=0, top_k=0 (no filter)
	// и т.п. от клиента → подставлялся дефолт cppworker → не то что хотел клиент.
	if req.Temperature != nil {
		params.Temperature = float32(*req.Temperature)
	}
	if req.TopP != nil {
		params.TopP = float32(*req.TopP)
	}
	if req.TopK != nil {
		params.TopK = float32(*req.TopK)
	}
	if req.MinP != nil {
		params.MinP = float32(*req.MinP)
	}
	if req.TypicalP != nil {
		params.TypicalP = float32(*req.TypicalP)
	}
	if req.TfsZ != nil {
		params.TfsZ = float32(*req.TfsZ)
		// R862: tfs_z — единственный сэмплер из Ollama-набора, которого нет в
		// llama.cpp b12969 (там удалён tail-free сэмплер). Значение принимается
		// ради совместимости клиентов (OpenWebUI шлёт 1.0 по умолчанию), но
		// применить его НЕЛЬЗЯ — и оператор обязан это видеть, а не думать, что
		// тонкая настройка сработала. Отклонять запрос целиком нельзя:
		// клиенты шлют tfs_z в каждом запросе.
		if *req.TfsZ != 1.0 {
			logger.Get().Warnw("tfs_z is not supported by llama.cpp b12969 (tail-free sampler removed) — value ignored",
				"model", req.Model, "tfs_z", *req.TfsZ)
		}
	}
	// R862: GBNF-грамматика структурированного вывода. Пустая строка = без
	// грамматики; сам разбор и применение — в C-мосте
	// (llama_sampler_init_grammar), невалидная строка даёт предупреждение
	// llama.cpp в логе воркера.
	if req.Grammar != nil && *req.Grammar != "" {
		params.Grammar = *req.Grammar
	}
	// R862: logit_bias — смещения логитов по токенам. Применяются мостом первым
	// фильтром цепочки (llama_sampler_init_logit_bias); невалидные пары
	// отбрасываются с предупреждением, запрос не отклоняется.
	if len(req.LogitBias) > 0 {
		lb, dropped, lbErr := parseLogitBiasR862(req.LogitBias)
		if lbErr != nil {
			logger.Get().Warnw("logit_bias: invalid entries dropped",
				"model", req.Model, "entries", len(req.LogitBias),
				"dropped", dropped, "error", lbErr)
		}
		params.LogitBias = lb
	}
	if req.MaxTokens > 0 {
		params.NPredict = req.MaxTokens
	} else if hit := ResolveNPredict(0, req.Model); hit > params.NPredict {
		// R411 (2026-11-03): ОДНА политика n_predict на оба протокола.
		//
		// ЖИВОЙ ДЕФЕКТ (Cline в VS Code, провайдер Ollama, 2026-11-03). На
		// /api/chat клиент не задаёт num_predict (Cline шлёт только
		// max_output_tokens), поэтому params.NPredict оставался дефолтом моста
		// 4096 — даже для reasoning-модели. Gemma-4 тратила ~2 КБ на thinking,
		// потом обрывалась на 4096-м токене посреди видимого ответа, мы честно
		// отдавали done_reason=length, а Cline трактовал это как «output token
		// limit» и запускал overflow-recovery: compacting → compacted с
		// ПОТЕРЕЙ части переписки (text part … not found). При этом на
		// /v1/chat/completions та же модель давно получала 8192
		// (ResolveNPredict → DefaultNPredictReasoning), то есть протоколы
		// расходились в семантике одного и того же поля.
		params.NPredict = hit
	}
	// R463 (2026-11-06): клиентская ВЕРХНЯЯ ГРАНИЦА может не только уменьшить,
	// но и ПОДНЯТЬ наш дефолт — если клиент явную длину не задавал.
	//
	// ЖИВОЙ ДЕФЕКТ (A10 ×2, Qwen3.8-27B, Cline): клиент присылал
	// max_output_tokens=27392 и не присылал num_predict. Дефолт reasoning-модели
	// 8192 съедался размышлениями → done_reason=length без видимого ответа →
	// клиентская overflow-recovery (compacting) → «text part … not found» и
	// потеря части переписки. Клиент сам сказал, сколько готов принять;
	// упираться в наш дефолт было ошибкой.
	if req.MaxTokens == 0 {
		// Только ПОДНЯТЬ: политика R411/дефолт моста уже посчитаны выше, и R463 не
		// должен их уменьшать (иначе не-reasoning модель получила бы 0 вместо 4096).
		if budget, source := resolveOutputBudgetR463(0, req._upperBoundNumPredict, req.Model); budget > params.NPredict {
			logger.Get().Infow("output budget resolved (R463)",
				"model", req.Model, "source", source, "budget", budget,
				"n_predict_before", params.NPredict,
				"client_upper_bound", req._upperBoundNumPredict,
				"ceiling", maxNPredictCeilingR463())
			params.NPredict = budget
		}
	}
	// R83/v67 (2026-10-02): верхняя граница от клиента (max_output_tokens) может
	// только УМЕНЬШИТЬ длину ответа, но не задать её. Раньше граница попадала в
	// req.MaxTokens, то есть «приму до 64000» = «сгенерируй до 64000».
	if req._upperBoundNumPredict > 0 && params.NPredict > req._upperBoundNumPredict {
		logger.Get().Infow(i18n.T("cppworker.handlers_generate.upper_bound_clamped"),
			"model", req.Model,
			"max_output_tokens", req._upperBoundNumPredict,
			"n_predict_before", params.NPredict)
		params.NPredict = req._upperBoundNumPredict
	}
	if req.RepeatPenalty != nil {
		params.RepeatPenalty = float32(*req.RepeatPenalty)
	}
	if req.FrequencyPenalty != nil {
		params.FrequencyPenalty = float32(*req.FrequencyPenalty)
	}
	if req.PresencePenalty != nil {
		params.PresencePenalty = float32(*req.PresencePenalty)
	}
	if req.Options.RepeatLastN > 0 {
		params.RepeatLastN = req.Options.RepeatLastN
	}
	if req.Options.Mirostat > 0 {
		params.Mirostat = req.Options.Mirostat
	}
	if req.Options.MirostatTau > 0 {
		params.MirostatTau = float32(req.Options.MirostatTau)
	}
	if req.Options.MirostatEta > 0 {
		params.MirostatEta = float32(req.Options.MirostatEta)
	}
	if req.Seed != 0 || req.Options.Seed != 0 {
		params.Seed = req.Seed
		if params.Seed == 0 {
			params.Seed = req.Options.Seed
		}
	}
	if req.NumCtx > 0 {
		params.NCtxOverride = req.NumCtx
	}
	params.Antiprompts = append(params.Antiprompts, parseStopSequences(req.Options.Stop)...)
	params.StopSequences = params.Antiprompts
	return params
}

// parseStopSequences нормализует Ollama options.stop (string, []string или []interface{})
// в плоский []string для Antiprompts.
func parseStopSequences(stop interface{}) []string {
	if stop == nil {
		return nil
	}
	switch v := stop.(type) {
	case string:
		if v != "" {
			return []string{v}
		}
	case []string:
		out := make([]string, 0, len(v))
		for _, s := range v {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case []interface{}:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// runGenerateCore — общая часть handleGenerate/handleOllamaGenerate:
// валидация, нормализация Ollama-формата, lazy-load, построение params.
//
// ВАЖНО (2026-06-22): если keep_alive == "0" (клиент явно попросил выгрузить),
// runGenerateCore вызывает backend.UnloadModel(modelName) после успешного инференса
// через caller'а (handleGenerate/handleOllamaGenerate должны вызвать applyKeepAlive).
func runGenerateCore(w http.ResponseWriter, r *http.Request, req generateRequest) (bridge.GenerationParams, string, string, bool) {
	normalizeGenerateRequest(&req)

	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "model is required")
		return bridge.GenerationParams{}, "", "", false
	}
	if req.Prompt == "" {
		writeError(w, http.StatusBadRequest, "prompt is required")
		return bridge.GenerationParams{}, "", "", false
	}

	// R83-политика (2026-10-01): окно загрузки = num_ctx запроса (если задан).
	// R493-12a: длительность загрузки пишется в ячейку контекста запроса и уезжает
	// в done-кадр (клиент иначе не знает, что ждал загрузку модели).
	actualModel, err := loadModelMeasuredR493(r.Context(), req.Model, req.Options.NumCtx)
	if err != nil {
		// R119 (2026-10-15): 404 «модели нет» вместо 500 с пустым телом —
		// живой случай: запрос к llama-3-8b давал Internal Server Error без
		// объяснения, и клиент повторял запрос.
		writeModelLoadError(w, req.Model, err)
		return bridge.GenerationParams{}, "", "", false
	}
	// Заголовок — до первой записи тела: после Flush он уже не уйдёт.
	markLoadHeaderR493(w, r.Context())
	_ = actualModel

	// R368 (2026-10-31): prompt собираем ПОСЛЕ загрузки — шаблон модели доступен
	// только у загруженного инстанса. Модели с шаблоном получают prompt, как в
	// Ollama (system → user + служебные токены начала реплики); без шаблона —
	// прежнее подмешивание system/инструкции в текст.
	promptModel := actualModel
	if promptModel == "" {
		promptModel = req.Model
	}
	thinking := currentConfig != nil && currentConfig.EnableReasoning
	prompt, promptSource := promptForGenerateR368(promptModel, req, thinking)
	if logger.Get() != nil {
		logger.Get().Debugw("generate prompt assembled (R368)",
			"model", promptModel, "source", promptSource,
			"raw", req.Raw, "thinking", thinking,
			"prompt_len", len(prompt))
	}

	params := buildGenerationParams(req)
	ApplyCppCtxHeader(r, &params)
	// R869b: ВОЗВРАЩАЕМ разрешённое имя модели, а не только prompt.
	//
	// ЖИВОЙ ДЕФЕКТ. Клиент просит модель по имени файла (`…Q4_K_M.gguf` — именно
	// это имя отдают /api/models/files и карточка WebUI), а `loadModelMeasuredR493`
	// регистрирует её под КАНОНИЧЕСКИМ именем без `.gguf`. Ниже генерация,
	// токенизация и клампы шли по КЛИЕНТСКОМУ имени → воркер отвечал
	//   "generate failed: model Qwen3-4B-…Q4_K_M.gguf not found"
	// (на `/api/generate` — 500; на стриме — 200 с кадром-ошибкой). Балансер
	// превращал это в 503 «stale metric snapshot … retry» и повторял бесконечно.
	// Возвращаем факт: имя, под которым модель реально поднята.
	return params, prompt, promptModel, true
}

// applyKeepAlive — применяет результат парсинга req.KeepAlive после инференса.
//
// Семантика:
//
//	keep_alive == "0"  → выгружает модель из VRAM (UnloadModel).
//	keep_alive == "5m" → lastUsedAt += 5 минут (через backend.UpdateLastUsed).
//	keep_alive == ""   → дефолт 30 минут (через backend.UpdateLastUsed).
//
// Вызывается в defer-блоке handleGenerate/handleOllamaGenerate ПОСЛЕ успешного
// инференса. Это сохраняет модель в VRAM на запрошенное время даже после отправки
// ответа клиенту.
func applyKeepAlive(modelName string, keepAlive time.Duration) {
	if modelName == "" {
		return
	}
	if keepAlive <= 0 {
		// Клиент явно попросил выгрузить (keep_alive="0").
		logger.Get().Infow("model unload requested via keep_alive=0",
			"name", modelName)
		if err := backend.UnloadModel(modelName); err != nil {
			logger.Get().Warnw("applyKeepAlive: unload failed",
				"name", modelName, "error", err)
		}
		return
	}
	// Продлеваем время жизни модели.
	backend.UpdateLastUsed(modelName, keepAlive)
}

// isEmptyInferenceResult — true, если бэкенд вернул успех, но без текста.
func isEmptyInferenceResult(result *bridge.InferenceResult) bool {
	return result != nil && result.Status == 0 && strings.TrimSpace(result.Output) == ""
}

func handleGenerate(w http.ResponseWriter, r *http.Request) {
	var req generateRequest
	// R106c (2026-10-12): терпимое декодирование клиентского тела — /api/generate
	// клиентский API, незнакомые поля игнорируем, как настоящая Ollama
	// (см. json_decode_client_r106c.go).
	if err := decodeClientJSON(r, types.MaxStreamingBodyBytes, &req, "handleGenerate"); err != nil {
		switch {
		case errors.Is(err, types.ErrBodyEmpty):
			writeError(w, http.StatusBadRequest, "empty request body")
		case errors.Is(err, types.ErrBodyTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		default:
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		}
		return
	}
	modelName := req.Model
	// R347: время жизни модели считаем ЗДЕСЬ, до runGenerateCore. Тот принимает req
	// по значению и нормализует копию; при разборе внутри него `req._keepAliveDuration`
	// здесь оставался нулём, а applyKeepAlive(0) выгружает модель — то есть модель
	// выгружалась после каждого ответа (см. keepAliveOfRequest).
	req._keepAliveDuration = keepAliveOfRequest(req)
	// InFlight counter: защищает активные запросы от reload-обрыва.
	// handleReloadModel ждёт WaitZero перед UnloadModel.
	if modelName != "" && backend.InFlight() != nil {
		backend.InFlight().Inc(modelName)
		defer backend.InFlight().Dec(modelName)
	}

	// Round 18 P0.3 (2026-08-04): per-user parallel admission (fair-share).
	userID := getUserID(r)
	if max := maxParallelPerUser(); max > 0 {
		if !backend.UserTracker().TryAcquire(userID, max) {
			logger.Get().Warnw("handleGenerate: user exceeded MaxParallelPerUser",
				"user_id", userID, "max", max, "model", modelName, "remote", r.RemoteAddr)
			writeError(w, http.StatusTooManyRequests,
				fmt.Sprintf("user %q exceeded MaxParallelPerUser=%d (in-flight requests). Wait for current requests to complete.",
					userID, max))
			return
		}
		defer backend.UserTracker().Release(userID)
	}

	// Round 18 P0.2 (2026-08-03): per-request cancel tracking.
	// re-bind r к child context через setupCancelTracking (фикс первого P0.2-бага —
	// иначе writeGenerateStreamResponse смотрит на parent и не видит отмену).
	r, requestID, cancelCleanup := setupCancelTracking(r, modelName, "cppworker-gpu", "gen")
	defer cancelCleanup()
	// R493-12a: ячейка «сколько ушло на загрузку модели» на этот запрос.
	r = r.WithContext(withLoadScopeR493(r.Context()))
	logger.Get().Debugw("handleGenerate: cancel tracking enabled",
		"request_id", requestID, "model", modelName, "user_id", userID)
	params, prompt, resolvedModel, ok := runGenerateCore(w, r, req)
	if !ok {
		return
	}
	// R869b: дальше работаем с РАЗРЕШЁННЫМ именем (см. runGenerateCore).
	if resolvedModel != "" {
		modelName = resolvedModel
	}

	// Round 26 v0.5.13: n_ctx overflow detection + X-Model-Context-Warning.
	// Cutoff-bug: длинная беседа в OpenWebUI → prompt > n_ctx → reload loop → 413.
	// Pre-emptive: проверяем и clamp n_predict + ставим warning header.
	genWarning, _ := ComputeContextWarning(modelName, prompt, params.NPredict, params.NCtxOverride)
	if genWarning.NPredict != params.NPredict {
		logger.Get().Warnw("handleGenerate: clamping n_predict to fit n_ctx",
			"model", modelName, "old_n_predict", params.NPredict,
			"new_n_predict", genWarning.NPredict, "n_ctx", genWarning.NCtx,
			"prompt_tokens", genWarning.PromptTokens, "used_pct", genWarning.UsedPercent)
		params.NPredict = genWarning.NPredict
	}
	SetContextWarningHeader(w, genWarning)

	// keep_alive: после успешного ответа применяется в defer.
	// Семантика: "0" → unload, "5m" → lastUsedAt += 5 минут, "" → дефолт 30 минут.
	defer func() {
		applyKeepAlive(modelName, req._keepAliveDuration)
	}()

	if req.Stream {
		writeStreamResponse(w, r, modelName, prompt, params)
		return
	}

	start := time.Now()
	// /api/generate endpoint: tools не поддерживаются.
	result, err := generateWithRamFallback(r.Context(), modelName, prompt, params, false)
	// 2026-06-25: записываем snapshot последнего inference для endpoint /debug/last-prompt.
	// Round 16 P2 fix (2026-07-30): closure form (consistent со всеми другими endpoints).
	defer func() {
		recordLastPromptFromError(modelName, "/api/generate", prompt, &params, false, err)
	}()
	if err != nil {
		// 2026-06-24: PromptExceedsNCtxError → HTTP 413 (см. inference.go).
		if handleInferenceError(w, err) {
			return
		}
		statusCode := http.StatusInternalServerError
		if info := bridge.GetLastErrorInfo(); info.Code == bridge.ErrCodeNCtxNeedsReload || info.Code == bridge.ErrCodePromptTooLong || info.Code == bridge.ErrCodeBadRequest {
			statusCode = http.StatusBadRequest
		}
		// Специальная обработка reload-loop-limit (HTTP 413 с понятным message).
		if rllErr, ok := err.(*ReloadLoopLimitError); ok {
			writeReloadLoopLimitResponse(w, rllErr)
			return
		}
		writeCppWorkerErrorWithBridgeInfo(w, statusCode, "generate failed", err)
		return
	}
	if isEmptyInferenceResult(result) {
		// R333 (2026-10-30, поймано живой матрицей API): ПУСТОЙ ВИДИМЫЙ ОТВЕТ
		// ПРИ НЕПУСТЫХ РАЗМЫШЛЕНИЯХ — НЕ ОШИВКА 500.
		//
		// Живой факт: /api/generate с num_predict=16 получал от балансера 502 с
		// телом "upstream returned HTTP 500: {model produced an empty response}",
		// хотя модель честно ответила — просто весь бюджет ушёл в размышления.
		// Для клиента это выглядит поломкой сервера, хотя ответ есть (размышления),
		// и он должен видеть то же пояснение, что на /api/chat (R314).
		reasoning, _, _ := SplitReasoningContent(result.Output)
		if notice := emptyAnswerNoticeForNativeR314("", len(reasoning)); notice != "" {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"model":       modelName,
				"created_at":  time.Now().UTC().Format(time.RFC3339),
				"response":    notice,
				"done":        true,
				"done_reason": "length",
			})
			return
		}
		// R334 (2026-10-30, поймано живой матрицей API): ПУСТОЙ ВЫВОД — НЕ 500.
		//
		// Контракт Ollama: /api/generate отвечает 200 даже когда модель ничего не
		// сгенерировала (response:"", done:true). HTTP 500 здесь — наша выдумка, и
		// клиент читает её как поломку сервера (живой факт: балансер отдавал 502
		// "upstream returned HTTP 500: model produced an empty response").
		logger.Get().Warnw("generate returned empty output (R334: отвечаем 200 с пустым response)",
			"model", modelName)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"model":       modelName,
			"created_at":  time.Now().UTC().Format(time.RFC3339),
			"response":    "",
			"done":        true,
			"done_reason": "stop",
		})
		return
	}
	duration := time.Since(start)
	tokens := countTokens(modelName, result.Output)
	// R108 (2026-10-13): это КЛИЕНТСКИЙ /api/generate (балансер проксирует его
	// нативно), и он раньше отдавал сырой вывод модели: think-блок и служебные
	// токены шаблона попадали прямо в `response`. Разбираем так же, как /api/chat:
	// размышления — отдельным полем `thinking`, ответ — очищенный в `response`.
	response := result.Output
	thinking := ""
	if r, c, has := SplitReasoningContent(result.Output); has {
		response = c
		thinking = r
	}
	resp := generateResponse{
		Model:      modelName,
		Response:   cleanFinalContent(response),
		Thinking:   thinking,
		Done:       true,
		Tokens:     tokens,
		DurationMs: duration.Milliseconds(),
		// R119 (H1): `context` + prompt_eval_count — Ollama-клиент использует их
		// для продолжения беседы и подсчёта usage. Реальный KV-контекст отдать
		// нечем, поэтому по конвенции пустой массив.
		Context:         []int{},
		PromptEvalCount: countTokens(modelName, prompt),
	}
	if duration.Seconds() > 0 {
		resp.TokensPerSec = float64(tokens) / duration.Seconds()
	}
	writeJSON(w, http.StatusOK, resp)
}

// writeStreamResponse — streaming ответ в формате NDJSON (application/x-ndjson).
func writeStreamResponse(w http.ResponseWriter, r *http.Request, modelName, prompt string, params bridge.GenerationParams) {
	// 2026-06-24: preflight n_ctx check BEFORE flushing headers — он пишет свой
	// статус и тело, поэтому до создания писателя потока.
	if err := clampNPredictToFitContext(modelName, prompt, &params); err != nil {
		var perr *PromptExceedsNCtxError
		if errors.As(err, &perr) {
			writePromptExceedsNCtxResponse(w, perr)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// R493 (этап 7): поток пишется через общий writer — обрыв клиента виден
	// в debug/last-stream и RecordStreamBreak.
	sw, ok := newStreamWriterR493(w, r, "writeStreamResponse", modelName, "application/x-ndjson")
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	sw.Flush()
	ctx := r.Context()
	// R63 (2026-09-15): per-infer AbortWatcher создаётся внутри GenerateStream
	// (inference.go:521), там где доступен abortFlag от C-bridge. Удаляем
	// старый per-model watcher (R60.58) — был race condition для
	// параллельных infers одной модели.
	tokens := 0
	var outputBuf strings.Builder
	start := time.Now()
	createdAt := time.Now().UTC().Format(time.RFC3339)
	// 2026-06-25: snapshot для /api/generate streaming.
	var streamErr error
	defer func() {
		recordLastPromptFromError(modelName, "/api/generate", prompt, &params, false, streamErr)
	}()
	// R108 (2026-10-13): разбор reasoning'а и здесь — клиентский /api/generate
	// раньше отдавал сырые токены, поэтому think-блок и служебные маркеры
	// шаблона уезжали клиенту как текст ответа. Политика — reasoning_content.go.
	genParser := NewReasoningStreamState()
	// R216: шаблон мог открыть блок размышлений в ПРОМПТЕ.
	genParser.SetImpliedOpen(PromptOpensReasoning(prompt))
	var contentSeen strings.Builder
	callback := func(token string) bool {
		select {
		case <-ctx.Done():
			return false
		default:
		}
		outputBuf.WriteString(token)
		thinkingDelta, responseDelta := genParser.Feed(token)
		if thinkingDelta != "" {
			tc := map[string]interface{}{
				"model":    modelName,
				"thinking": sanitizeStreamText(thinkingDelta),
				"done":     false,
			}
			tcJSON, _ := json.Marshal(tc)
			sw.Writef("%s\n", tcJSON)
			sw.Flush()
		}
		if responseDelta != "" {
			contentSeen.WriteString(responseDelta)
			chunk := map[string]interface{}{
				"model":    modelName,
				"response": sanitizeStreamText(responseDelta),
				"done":     false,
			}
			jsonData, _ := json.Marshal(chunk)
			sw.Writef("%s\n", jsonData)
			sw.Flush()
		}
		tokens++
		return true
	}
	// /api/generate streaming: tools не поддерживаются.
	streamErr = generateStreamWithRamFallback(ctx, modelName, prompt, params, callback, false)
	if streamErr != nil {
		maybeRestartOnMemorySlotError(streamErr, modelName)
		errChunk := map[string]interface{}{
			"model":       modelName,
			"created_at":  createdAt,
			"response":    "",
			"done":        true,
			"done_reason": "error",
			"error":       streamErr.Error(),
		}
		errJSON, _ := json.Marshal(errChunk)
		sw.Writef("%s\n", errJSON)
		sw.Flush()
		return
	}
	fullOutput := outputBuf.String()
	// R402 (2026-11-05): токены считаем ТОКЕНИЗАТОРОМ по сырому выводу, а не
	// инкрементом в callback'е.
	//
	// ЖИВОЙ ДЕФЕКТ (класс R394). `tokens++` в callback'е — это число ВЫЗОВОВ
	// callback'а: один вызов может принести несколько токенов, поэтому
	// eval_count занижался, а решение «упёрлись в бюджет» не срабатывало —
	// обрезанный ответ уходил с done_reason="stop". Клиент считал ход
	// законченным и не продолжал. Здесь же число уходит в eval_count и в
	// tokens_per_second, чтобы usage и причина завершения были об одном числе.
	generatedTokens := countTokensSafe(modelName, fullOutput)
	// R108 (2026-10-13): выпускаем удержанный хвост парсера (возможный неполный
	// маркер) — иначе последние символы ответа потеряются.
	if thinkingTail, responseTail := genParser.FinalizeForStream(); thinkingTail != "" || responseTail != "" {
		if thinkingTail != "" {
			tc := map[string]interface{}{"model": modelName, "thinking": sanitizeStreamText(thinkingTail), "done": false}
			tcJSON, _ := json.Marshal(tc)
			sw.Writef("%s\n", tcJSON)
			sw.Flush()
		}
		if responseTail != "" {
			contentSeen.WriteString(responseTail)
			rc := map[string]interface{}{"model": modelName, "response": sanitizeStreamText(responseTail), "done": false}
			rcJSON, _ := json.Marshal(rc)
			sw.Writef("%s\n", rcJSON)
			sw.Flush()
		}
	}
	if snap := genParser.Snapshot(); snap.HasReasoning {
		logger.Get().Debugw(i18n.T("cppworker.handlers_generate.reasoning_split"),
			"model", modelName,
			"reasoning_chars", snap.ReasoningChars,
			"visible_chars", contentSeen.Len(),
			"raw_len", len(fullOutput))
	}
	// 2026-06-24: проверка на пустой ответ после cleanFinalContent (gemma antiprompt).
	if strings.TrimSpace(cleanFinalContent(fullOutput)) == "" {
		errChunk := map[string]interface{}{
			"model":       modelName,
			"created_at":  createdAt,
			"response":    "",
			"done":        true,
			"done_reason": "error",
			"error":       "model produced an empty response (inference succeeded but output is empty). This may indicate n_ctx too small, prompt too long, or model issue.",
		}
		errJSON, _ := json.Marshal(errChunk)
		sw.Writef("%s\n", errJSON)
		sw.Flush()
		return
	}
	duration := time.Since(start)
	tps := float64(0)
	if duration.Seconds() > 0 {
		tps = float64(generatedTokens) / duration.Seconds()
	}
	// R231: незакрытый блок размышлений = ответ не дописан (см.
	// FinalizeForStream) — честный done_reason=length.
	doneReason := "stop"
	if genParser.Snapshot().Unclosed {
		doneReason = "length"
	}
	// R402: исчерпанный клиентский бюджет тоже даёт length (как R394 в /api/chat).
	if doneReason == "stop" && toolsBudgetExhaustedR394(params.NPredict, generatedTokens) {
		doneReason = "length"
	}
	doneChunk := map[string]interface{}{
		"model":             modelName,
		"created_at":        createdAt,
		"response":          "",
		"done":              true,
		"done_reason":       doneReason,
		"total_duration":    duration.Microseconds() * 1000,
		"load_duration":     loadDurationNsR493(r.Context()),
		"eval_count":        generatedTokens,
		"eval_duration":     duration.Microseconds() * 1000,
		"tokens_per_second": tps,
		// R119 (H1): `context` + prompt_eval_count в ФИНАЛЬНОМ чанке стрима —
		// Ollama-клиент читает их именно отсюда. Чанк остаётся единственным
		// done=true (инвариант R51.3/R53.1) — ключи только добавляются.
		"context":           []int{},
		"prompt_eval_count": countTokens(modelName, prompt),
	}
	doneJSON, _ := json.Marshal(doneChunk)
	sw.Writef("%s\n", doneJSON)
	sw.Flush()
}

// handleOllamaGenerate — Ollama /api/ollama/generate и /api/generate (Ollama-формат).
func handleOllamaGenerate(w http.ResponseWriter, r *http.Request) {
	// R493-12a: ячейка «сколько ушло на загрузку модели» на этот запрос (та же,
	// что в handleGenerate: кадры /api/generate и /api/ollama/generate должны
	// нести одинаковую статистику).
	r = r.WithContext(withLoadScopeR493(r.Context()))
	var req generateRequest
	// R60.16 (2026-09-08): use BOM-stripping decoder (Windows PowerShell
	// Out-File default adds EF BB BF BOM → 400 without this).
	if err := decodeJSONRequest(r, &req, 0); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	modelName := req.Model
	// R347: то же, что в handleGenerate — считаем до runGenerateCore, иначе
	// _keepAliveDuration в этом req остаётся нулём и модель выгружается сразу
	// после ответа (keepAliveOfRequest).
	req._keepAliveDuration = keepAliveOfRequest(req)
	// InFlight counter: защищает активные запросы от reload-обрыва.
	if modelName != "" && backend.InFlight() != nil {
		backend.InFlight().Inc(modelName)
		defer backend.InFlight().Dec(modelName)
	}
	params, prompt, resolvedModel, ok := runGenerateCore(w, r, req)
	if !ok {
		return
	}
	// R869b: дальше работаем с РАЗРЕШЁННЫМ именем (см. runGenerateCore).
	if resolvedModel != "" {
		modelName = resolvedModel
	}

	// keep_alive: после успешного ответа применяется в defer.
	defer func() {
		applyKeepAlive(modelName, req._keepAliveDuration)
	}()

	if req.Stream {
		writeOllamaStream(w, r, modelName, prompt, params)
		return
	}
	start := time.Now()
	// /api/generate (Ollama) — tools не поддерживаются, reload разрешён при n_ctx overflow.
	result, err := generateWithRamFallback(r.Context(), modelName, prompt, params, false)
	// 2026-06-25: записываем snapshot последнего inference для endpoint /debug/last-prompt.
	// Round 16 P2 fix (2026-07-30): closure form (consistent со всеми другими endpoints).
	defer func() {
		recordLastPromptFromError(modelName, "/api/ollama/generate", prompt, &params, false, err)
	}()
	if err != nil {
		// 2026-06-24: PromptExceedsNCtxError → HTTP 413 (см. inference.go).
		if handleInferenceError(w, err) {
			return
		}
		statusCode := http.StatusInternalServerError
		if info := bridge.GetLastErrorInfo(); info.Code == bridge.ErrCodeNCtxNeedsReload || info.Code == bridge.ErrCodePromptTooLong || info.Code == bridge.ErrCodeBadRequest {
			statusCode = http.StatusBadRequest
		}
		// Специальная обработка reload-loop-limit (HTTP 413 с понятным message).
		if rllErr, ok := err.(*ReloadLoopLimitError); ok {
			writeReloadLoopLimitResponse(w, rllErr)
			return
		}
		writeCppWorkerErrorWithBridgeInfo(w, statusCode, "generate failed", err)
		return
	}
	if isEmptyInferenceResult(result) {
		// R333: см. комментарий у первой ветки — размышления есть, ответа нет.
		reasoning, _, _ := SplitReasoningContent(result.Output)
		if notice := emptyAnswerNoticeForNativeR314("", len(reasoning)); notice != "" {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"model":       modelName,
				"created_at":  time.Now().UTC().Format(time.RFC3339),
				"response":    notice,
				"done":        true,
				"done_reason": "length",
			})
			return
		}
		// R334: см. комментарий у первой ветки — пустой вывод это не 5xx.
		logger.Get().Warnw("ollama generate returned empty output (R334: отвечаем 200)",
			"model", modelName)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"model":       modelName,
			"created_at":  time.Now().UTC().Format(time.RFC3339),
			"response":    "",
			"done":        true,
			"done_reason": "stop",
		})
		return
	}
	promptEvalCount := countTokens(modelName, prompt)
	// R493-12a (2026-11-12): `load_duration` — время, потраченное НА ЗАГРУЗКУ в
	// этом запросе (Ollama-семантика). Раньше здесь отдавался возраст модели
	// (`time.Since(LoadedAt)`): клиент видел «загрузку» длиной в часы работы
	// стенда, а реальные 40 с ленивой загрузки оставались невидимыми.
	loadDuration := loadDurationNsR493(r.Context())
	duration := time.Since(start)
	tokens := countTokens(modelName, result.Output)

	// 2026-07-01: разделяем output на (reasoning, response) и кладём в отдельные
	// поля. Ollama API использует `thinking` (не `reasoning`!), OpenAI —
	// `reasoning_content`. Здесь используем `thinking` для совместимости с
	// Ollama-клиентами (Cline/OpenWebUI).
	//
	// R108 (2026-10-13): разбор безусловный — по тегам формата, а не по имени
	// модели. Раньше здесь стоял гейт IsReasoningModel(modelName), из-за чего
	// модель вне whitelist отдавала размышления прямо в `response`. См. «Политика
	// отдачи reasoning» в reasoning_content.go.
	response := result.Output
	thinking := ""
	if r, c, has := SplitReasoningContent(result.Output); has {
		response = c
		thinking = r
	}

	resp := map[string]interface{}{
		"model": modelName,
		// R108 (2026-10-13): видимый ответ чистим от хвостовых служебных токенов
		// шаблона — так же, как /api/chat и OpenAI-поверхности.
		"response":             cleanFinalContent(response),
		"done":                 true,
		"context":              []int{},
		"total_duration":       duration.Microseconds() * 1000,
		"load_duration":        loadDuration,
		"prompt_eval_count":    promptEvalCount,
		"prompt_eval_duration": duration.Microseconds() * 1000,
		"eval_count":           tokens,
		"eval_duration":        duration.Microseconds() * 1000,
	}
	if thinking != "" {
		resp["thinking"] = thinking
	}
	writeJSON(w, http.StatusOK, resp)
}

func writeOllamaStream(w http.ResponseWriter, r *http.Request, modelName, prompt string, params bridge.GenerationParams) {
	// 2026-06-24: preflight n_ctx check BEFORE flushing headers.
	if err := clampNPredictToFitContext(modelName, prompt, &params); err != nil {
		var perr *PromptExceedsNCtxError
		if errors.As(err, &perr) {
			writePromptExceedsNCtxResponse(w, perr)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// R493 (этап 7): общий writer потока.
	sw, ok := newStreamWriterR493(w, r, "writeOllamaStream", modelName, "application/x-ndjson")
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	// Round 32 (2026-08-09): emit immediate prefill heartbeat для /api/generate.
	// NDJSON {"done":false} — клиент видит что запрос "пошёл" сразу,
	// не дожидаясь 5-30s C-bridge prefill. См. handlers_chat.go для подробностей.
	prefillHB := map[string]interface{}{"done": false}
	prefillHBJSON, _ := json.Marshal(prefillHB)
	sw.Writef("%s\n", prefillHBJSON)
	sw.Flush()
	// R63: per-infer AbortWatcher создаётся внутри GenerateStream (inference.go:521).
	tokens := 0
	var outputBuf strings.Builder
	start := time.Now()
	createdAt := time.Now().UTC().Format(time.RFC3339)
	// 2026-06-25: snapshot для /api/ollama/generate streaming.
	var streamErr error
	defer func() {
		recordLastPromptFromError(modelName, "/api/ollama/generate", prompt, &params, false, streamErr)
	}()
	// 2026-07-01: reasoning-парсер.
	//
	// R108 (2026-10-13): безусловный разбор по тегам (имя модели больше не
	// гейтит emit) — см. «Политика отдачи reasoning» в reasoning_content.go.
	ogParser := NewReasoningStreamState()
	// R216: шаблон мог открыть блок размышлений в ПРОМПТЕ.
	ogParser.SetImpliedOpen(PromptOpensReasoning(prompt))

	callback := func(token string) bool {
		select {
		case <-r.Context().Done():
			return false
		default:
		}
		outputBuf.WriteString(token)
		thinkingDelta, responseDelta := ogParser.Feed(token)
		if thinkingDelta != "" {
			tc := map[string]interface{}{"model": modelName, "thinking": thinkingDelta, "done": false}
			tcJSON, _ := json.Marshal(tc)
			sw.Writef("%s\n", tcJSON)
			sw.Flush()
		}
		if responseDelta != "" {
			rc := map[string]interface{}{"model": modelName, "response": responseDelta, "done": false}
			rcJSON, _ := json.Marshal(rc)
			sw.Writef("%s\n", rcJSON)
			sw.Flush()
		}
		tokens++
		return true
	}
	// R63 (2026-09-15): ctx нужен для streamWithAbort → NewAbortWatcher.
	ctx := r.Context()
	// /api/generate streaming: tools не поддерживаются.
	streamErr = generateStreamWithRamFallback(ctx, modelName, prompt, params, callback, false)
	if streamErr != nil {
		maybeRestartOnMemorySlotError(streamErr, modelName)
		errJSON, _ := json.Marshal(map[string]interface{}{
			"model":       modelName,
			"created_at":  createdAt,
			"response":    "",
			"done":        true,
			"done_reason": "error",
			"error":       streamErr.Error(),
		})
		sw.Writef("%s\n", errJSON)
		sw.Flush()
		return
	}
	fullOutput := outputBuf.String()
	// R402 (2026-11-05): как и в writeStreamResponse — токены считаем
	// токенизатором по сырому выводу, а не инкрементом callback'а. Иначе
	// eval_count занижается, а обрыв по бюджету не распознаётся (уходил
	// done_reason=stop на обрезанном ответе).
	generatedTokens := countTokensSafe(modelName, fullOutput)
	// R83/v67 (2026-10-02): финальный сброс reasoning-парсера — выпускаем
	// удержанный хвост (возможный неполный think-тег), иначе последние символы
	// ответа потеряются (см. ReasoningStreamState.Finalize).
	// R108 (2026-10-13): безусловно (разбор — по тегам, не по имени модели).
	{
		thinkingTail, responseTail := ogParser.FinalizeForStream()
		if thinkingTail != "" {
			tc := map[string]interface{}{"model": modelName, "thinking": sanitizeStreamText(thinkingTail), "done": false}
			tcJSON, _ := json.Marshal(tc)
			sw.Writef("%s\n", tcJSON)
			sw.Flush()
		}
		if responseTail != "" {
			rc := map[string]interface{}{"model": modelName, "response": sanitizeStreamText(responseTail), "done": false}
			rcJSON, _ := json.Marshal(rc)
			sw.Writef("%s\n", rcJSON)
			sw.Flush()
		}
	}
	// 2026-06-24: проверка на пустой ответ после cleanFinalContent (gemma antiprompt).
	if strings.TrimSpace(cleanFinalContent(fullOutput)) == "" {
		errJSON, _ := json.Marshal(map[string]interface{}{
			"model":       modelName,
			"created_at":  createdAt,
			"response":    "",
			"done":        true,
			"done_reason": "error",
			"error":       "model produced an empty response (inference succeeded but output is empty). This may indicate n_ctx too small, prompt too long, or model issue.",
		})
		sw.Writef("%s\n", errJSON)
		sw.Flush()
		return
	}
	duration := time.Since(start)
	tps := float64(0)
	if duration.Seconds() > 0 {
		tps = float64(generatedTokens) / duration.Seconds()
	}
	// R231: незакрытый блок размышлений = ответ не дописан — done_reason=length
	// (см. FinalizeForStream; дубль размышлений в response больше не отдаём).
	doneReason := "stop"
	if ogParser.Snapshot().Unclosed {
		doneReason = "length"
	}
	// R402: исчерпанный клиентский бюджет тоже даёт length (как R394 в /api/chat).
	if doneReason == "stop" && toolsBudgetExhaustedR394(params.NPredict, generatedTokens) {
		doneReason = "length"
	}
	doneJSON, _ := json.Marshal(map[string]interface{}{
		"model": modelName, "done": true, "done_reason": doneReason,
		"created_at":        createdAt,
		"total_duration":    duration.Microseconds() * 1000,
		"load_duration":     loadDurationNsR493(r.Context()),
		"eval_count":        generatedTokens,
		"eval_duration":     duration.Microseconds() * 1000,
		"tokens_per_second": tps,
		// R119 (H1): та же конвенция, что и в негстрим-ответе
		// /api/ollama/generate (см. handleOllamaGenerate) — финальный чанк
		// стрима тоже обязан нести `context`.
		"context":           []int{},
		"prompt_eval_count": countTokens(modelName, prompt),
	})
	sw.Writef("%s\n", doneJSON)
	sw.Flush()
}

// defaultKeepAliveDuration — дефолтное значение keep_alive, если клиент его
// не задал (пустая строка) или задал "-1" / "0" без явной просьбы выгрузить.
// 30 минут — разумный баланс между «модель живёт для текущей сессии» и
// «не занимает VRAM вечно, если пользователь забыл выгрузить».
const defaultKeepAliveDuration = 30 * time.Minute

// parseKeepAlive парсит Ollama-стиль keep_alive в time.Duration.
//
// Поддерживаемые форматы:
//
//	"5m", "30s", "1h"  — duration через time.ParseDuration
//	"0", "0s", "0ms"   — 0 (выгрузить модель сразу после ответа, handled separately)
//	"-1", ""           — дефолт defaultKeepAliveDuration (30 минут)
//
// Возвращает 0 только если клиент ЯВНО попросил выгрузить (keep_alive="0").
// Иначе возвращает положительную длительность.
func parseKeepAlive(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" || s == "-1" {
		return defaultKeepAliveDuration
	}
	if s == "0" || s == "0s" || s == "0ms" {
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		logger.Get().Warnw("parseKeepAlive: invalid keep_alive value, using default",
			"keep_alive", s, "error", err, "default", defaultKeepAliveDuration.String())
		return defaultKeepAliveDuration
	}
	if d < 0 {
		return defaultKeepAliveDuration
	}
	return d
}

// keepAliveOfRequest — время жизни модели ПОСЛЕ ответа для этого запроса (R347).
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ, А НЕ ПАРСИНГ ВНУТРИ runGenerateCore.
//
// Живой дефект (поймано при проверке донора на стенде). runGenerateCore принимает
// req ПО ЗНАЧЕНИЮ и нормализует СВОЮ копию — поэтому `req._keepAliveDuration` в
// самом обработчике оставался нулевым. А applyKeepAlive(0) означает «клиент
// попросил выгрузить»: модель выгружалась после КАЖДОГО ответа /api/generate,
// независимо от keep_alive клиента (в том числе при "30m").
//
// Цена: следующий запрос платил полную загрузку. Замер на стенде (gemma-4-E4B-it,
// ctx 32768): загрузка 58.7 с; запрос «из тёплого» 2.7 с и 27.6 tok/s, следующий
// (уже после выгрузки) — 78-80 с и 3.2 tok/s; в RPC-раскладке из двух узлов —
// ~100 с на запрос. Клиент видел «модель стала в 30 раз медленнее».
//
// Вызывается в обработчике СРАЗУ после декодирования тела, до runGenerateCore:
// тогда значение живёт в том req, чей defer вызывает applyKeepAlive.
func keepAliveOfRequest(req generateRequest) time.Duration {
	return parseKeepAlive(req.KeepAlive)
}
