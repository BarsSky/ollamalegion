package balancer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/redact"
)

// proxyRequestLlamaCppNonStream — проксирует запрос к llama.cpp с принудительным
// отключением streaming (для совместимости с клиентами которые ломают streaming).
func (p *Proxy) proxyRequestLlamaCppNonStream(w http.ResponseWriter, r *http.Request, backendID string, bodyBuf []byte) error {
	// R900: same task ledger/contract on the non-streaming path.
	bodyBuf, _ = applyTaskContractR900(r, bodyBuf)
	// R1049: tool-нагрузка + политика строгого помощника для router-пути.
	p.prepareAssistantPolicyR1049(r, backendID, bodyBuf)
	// R664 (шаг A, исправление живого прогона r261120-r679): ход клиента виден
	// планировщику роста окна и на НЕ-стриминговом пути. Preflight этого пути
	// тоже ставит заявку «расти в фоне» (growthBackgroundR664), и исполнять её
	// под обслуживаемым запросом нельзя: unload+load ждёт клиент. endTurn
	// разбирает очередь уже после ответа.
	endTurn := p.beginClientTurnR664(backendID)
	defer endTurn()

	state, ok := p.backends[backendID]
	if !ok {
		return fmt.Errorf("backend %s not found", backendID)
	}

	SetStageR477(r.Context(), stageUpstreamR477)
	targetURL := p.getBackendBaseURL(state.Backend)
	modelFromCtx := ""
	if m, ok := r.Context().Value(modelContextKey).(string); ok {
		modelFromCtx = m
	}

	originalPath := r.URL.Path

	// R858: те же X-Model-* и X-Client-Context-Window, что на streaming-пути.
	// Non-stream /api/chat ранее не отдавал их вовсе, поэтому клиент не видел
	// ни загруженного окна, ни действующего клиентского.
	if modelFromCtx != "" {
		p.addModelCapabilitiesHeaders(w, modelFromCtx)
	}
	if requested := ExtractNumCtxFromBody(bodyBuf); requested > 0 {
		if ceiling := p.workerMaxNCtxFor(backendID); ceiling > 0 && requested > ceiling {
			requested = ceiling
		}
		w.Header().Set("X-Client-Context-Window", strconv.Itoa(requested))
	}

	// R65d (2026-09-20): нативный путь для Ollama-эндпоинтов — см.
	// llamacpp_native_path.go. Путь не переписывается, тело не транслируется,
	// ответ приходит в Ollama-формате и отдаётся как есть.
	nativePath := shouldRouteOllamaNative(originalPath)

	llamacppPath := originalPath
	if !nativePath {
		llamacppPath = translatePathForLlamaCpp(originalPath)
	}
	// R60.5 (2026-09-07): stripStreamFlagForPath с explicit path — management
	// endpoints (load/unload/delete/copy) не принимают поле "stream" в cppworker.
	bodyNoStream := stripStreamFlagForPath(bodyBuf, originalPath)

	// R541 (R2 читаемости): preflight окна n_ctx (синхронный или асинхронный по
	// конфигу) и все его отказы — 413/404/ожидание загрузки/503 — вынесены в
	// nonStreamPreflight. handled=true означает, что ответ уже отправлен.
	if body, preflightHandled := p.nonStreamPreflight(w, r, backendID, modelFromCtx, originalPath, bodyNoStream, bodyBuf); preflightHandled {
		return nil
	} else {
		bodyNoStream = body
	}

	// R54.4 (2026-08-24): AutoTune autonomous reload hook (non-stream path).
	// R230: выполняется ПОСЛЕ ответа (defer): запрос-триггер успевал стать
	// «busy with active inference requests», и unload отклонялся. После ответа
	// модель простаивает — план применяется по-настоящему.
	// Тот же hook что и в proxyRequestLlamaCpp — AutoTune ловит ДРУГИЕ
	// sub-optimal state'ы которые n_ctx preflight пропускает (kv_cache, layers).
	// R541 (R2 читаемости): тело отложенной проверки вынесено в
	// autoTuneOnReturnNonStream.
	defer p.autoTuneOnReturnNonStream(backendID, modelFromCtx)()

	// R541 (R2 читаемости): тело для воркера (перевод, name в query для unload)
	// и URL — одной функцией.
	fullURL, translatedBody := p.prepareNonStreamBody(targetURL, llamacppPath, originalPath, nativePath, bodyNoStream, backendID)
	// R761: переведённое тело — это запрос клиента (промпт). В лог идёт длина и
	// отпечаток; текст — только при явном согласии оператора.
	logger.Get().Debugw("proxyRequestLlamaCppNonStream",
		"backend", backendID, "url", fullURL,
		"translated_body_len", len(translatedBody),
		"translated_body_digest", redact.SummaryBytes(translatedBody),
		"translated_body", redact.Preview(string(translatedBody), 300))

	// R792: повтор того же тела — тот же счётчик, что на стриминговом пути.
	//
	// ЗАЧЕМ ЗДЕСЬ. R758 считал повторы ТОЛЬКО в proxyRequestLlamaCpp (стрим), а
	// /api/chat с "stream":false уходит в этот файл: живая проверка на стенде
	// r806 показала turns_tracked=0 после двух ОДИНАКОВЫХ запросов — секция
	// `repeats` в диагностике была бы всегда пустой именно там, где оператор
	// смотрит на «модель отвечает тем же самым». Клиенты (OpenWebUI) ходят и
	// так, и так, поэтому учёт обязан быть на обоих путях.
	p.noteRequestRepeatR758(RequestSessionKey(r, bodyBuf), modelFromCtx, backendID, originalPath, bodyBuf, 0)

	// R765: строгая сверка контекста клиента и модели ДО отправки воркеру.
	// false — ответ 409 уже отправлен (расхождение доказано и политика strict).
	if !p.guardContextBeforeForwardR765(w, r, backendID, modelFromCtx, bodyBuf) {
		return nil
	}

	// R541 (R2 читаемости): сам запрос к воркеру и его заголовки.
	req, err := p.newNonStreamUpstreamRequest(r, fullURL, translatedBody, llamacppPath, backendID)
	if err != nil {
		return err
	}

	// F.0.4 (2026-06-28): session F — error context + EOF retry для non-streaming.
	//
	// Тот же фикс что и в proxyRequestLlamaCpp: добавляем backend_id, attempt,
	// duration_ms в error message и публикуем EOF event в EventPublisher.
	// R541 (R2 читаемости): отправка и ретраи вынесены в sendNonStreamRequest.
	client := p.client
	nonStreamStart := time.Now()
	resp, nonStreamAttempt, err := p.sendNonStreamRequest(client, req, r, backendID, modelFromCtx, originalPath, fullURL, translatedBody, llamacppPath, nonStreamStart)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// R476/R478: бэкенд в ответ — только после успешного ответа апстрима
	// (до запроса заголовок мог назвать бэкенд, который запрос не обслуживал).
	w.Header().Set("X-Backend-ID", backendID)

	// 2026-07-01: transparent lazy-load retry (см. loading_retry.go).
	//
	// cppworker при первом inference-запросе к незагруженной модели отвечает
	// HTTP 503 с body {"error":"model is loading: <name>","loading":true,...}.
	// Без retry OpenWebUI/Cline видел оборванный JSON-ответ. Теперь:
	//   1. Читаем 503 body.
	//   2. Если loading — polling /api/models/load/progress (llama.cpp) или
	//      /api/ps (ollama) до 30 сек.
	//   3. После успешного polling повторяем client.Do(req) с тем же body.
	// R541 (R2 читаемости): прозрачная ленивая загрузка (503 + polling) —
	// стадия awaitLoadedModelNonStream; ретрай возвращает НОВОЕ тело ответа.
	newResp, loadHandled, loadErr := p.awaitLoadedModelNonStream(w, r, resp, client, state, backendID, modelFromCtx, originalPath, fullURL, translatedBody, llamacppPath, nonStreamStart, nonStreamAttempt)
	if loadErr != nil {
		return loadErr
	}
	if loadHandled {
		return nil
	}
	if newResp != nil && newResp != resp {
		resp = newResp
		defer resp.Body.Close()
	}

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %v", err)
	}

	// R761: тела ответа модели в логе больше нет — это готовый ответ клиенту
	// (текст, аргументы tool-call, размышления). Живая жалоба владельца проекта:
	// «в логах бэкенда появляются записи с частью текстов клиента». Для разбора
	// хватает длины и отпечатка: отпечаток связывает строку с трекером повторов
	// (R758) и с ответом клиенту, но не раскрывает содержимого. Полный текст —
	// только при LB_ALLOW_SENSITIVE_LOG_TEXT=1.
	logger.Get().Infow("proxyRequestLlamaCppNonStream: response",
		"backend", backendID, "status", resp.StatusCode,
		"body_len", len(respBody), "body_digest", redact.SummaryBytes(respBody),
		"body", redact.Preview(string(respBody), 500))

	// R765: запомнить выданный ответ — сверка следующего запроса этой сессии идёт
	// по нему (отпечаток content и tool_calls, без текста).
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		p.noteContextResponseR765(r, modelFromCtx, bodyBuf, respBody)
		// R793: обрезанный НЕ-стриминговый ответ (done_reason/finish_reason=length)
		// — тот же факт, что и на стриме: сообщаем оператору в WebUI. Без этого
		// не-стриминговые клиенты (OpenWebUI так умеет) молча теряли бы причину.
		// R801: тело запроса рядом — по нему видно, не попросил ли клиент
		// намеренно один токен (прогрев): тогда это не обрезание.
		p.noteTruncationFromBodyR793(respBody, modelFromCtx, backendID, originalPath, bodyBuf)
	}

	// R541 (R2 читаемости): нормализация формы ошибки (R335.1), сброс счётчика
	// цикла при успехе, n_ctx-перезагрузка (R83) и ответ на не-2xx
	// (R60.10/R160) — одной функцией. true — ответ клиенту уже отправлен.
	if p.answerNonStreamUpstreamError(w, r, resp, respBody, backendID, modelFromCtx, originalPath, bodyBuf) {
		return nil
	}

	if len(respBody) == 0 {
		// R541 (R2 читаемости): диагностика пустого тела (R60.40) — отдельной
		// функцией; ответ клиенту она отправляет сама.
		p.answerEmptyNonStreamBody(w, backendID, modelFromCtx, originalPath)
		return nil
	}

	// R541 (R2 читаемости): запись ответа клиенту (нативный passthrough, SSE,
	// перевод OpenAI→Ollama) — отдельной функцией.
	p.refreshLoadedWindowHeaderR858(w, backendID, modelFromCtx, bodyBuf)
	return p.writeNonStreamResponse(w, resp, respBody, originalPath, modelFromCtx, nativePath)
}

// ============================================================================
// R541 (R2 читаемости): стадии не-потокового транспорта.
//
// proxyRequestLlamaCppNonStream был 907 строк / 318 операторов (третья по
// размеру функция репозитория). Ниже — preflight окна, подготовка тела и URL,
// создание запроса и отправка с ретраями. Поведение перенесено дословно:
// порядок проверок, тексты отказов, заголовки и ретраи прежние.
// ============================================================================

// nonStreamPreflight — стадия preflight не-потокового пути.
//
// Стратегия по умолчанию (PreflightSyncEnabled=true): СИНХРОННО ждём завершения
// reload (до PreflightSyncTimeoutMs, default 60s), затем проксируем. Round-trip
// один — клиент не получает EOF. При таймауте fallback на async 503 +
// Retry-After: 15. Для streaming-клиентов остаётся старая async логика.
//
// Возвращает тело для отправки воркеру и признак «ответ клиенту уже отправлен».
func (p *Proxy) nonStreamPreflight(w http.ResponseWriter, r *http.Request, backendID, modelFromCtx, originalPath string, bodyNoStream, bodyBuf []byte) ([]byte, bool) {
	var preflightOK bool
	var preflightMsg string
	var preflightStatus int
	var retryAfter int = 30 // Round 23 (2026-08-04): 5 → 30 (реальное время reload)
	var preflightBody []byte
	// R447: слот под числа вердикта R301/R385 (см. growth_numbers_ctx.go).
	preflightCtx, _ := growthNumbersSlotR447(r.Context())
	if p.config != nil && p.config.Balancing.PreflightSyncEnabled {
		preflightBody, preflightOK, preflightMsg, preflightStatus, retryAfter =
			p.preflightNCtxReloadIfNeededSync(preflightCtx, backendID, modelFromCtx, bodyNoStream, originalPath)
		if preflightOK {
			bodyNoStream = preflightBody
			logger.Get().Debugw("proxyRequestLlamaCppNonStream: preflight n_ctx sync-reload applied",
				"backend", backendID, "model", modelFromCtx, "new_body_len", len(bodyNoStream))
		}
	} else {
		preflightBody, preflightOK, preflightMsg, preflightStatus =
			p.preflightNCtxReloadIfNeeded(preflightCtx, backendID, modelFromCtx, bodyNoStream, originalPath)
		if preflightOK {
			bodyNoStream = preflightBody
			logger.Get().Debugw("proxyRequestLlamaCppNonStream: preflight n_ctx reload applied",
				"backend", backendID, "model", modelFromCtx, "new_body_len", len(bodyNoStream))
		}
	}
	if preflightOK || (preflightMsg == "" && preflightStatus == http.StatusOK) {
		// R858: после sync-reload заголовок loaded должен отражать ФАКТ, а не
		// состояние до перезагрузки (иначе клиент видит старые 2048 при уже
		// поднятых 4096).
		loaded := p.loadedPerSeqNCtx(backendID, modelFromCtx)
		if p.nctxReload != nil {
			if last := p.nctxReload.LastKnownNCtxForModel(backendID, modelFromCtx); last > loaded {
				loaded = last
			}
		}
		if requested := ExtractNumCtxFromBody(bodyNoStream); requested > loaded {
			if actual := p.actualLoadedPerSeqR858(backendID, modelFromCtx); actual > loaded {
				loaded = actual
			}
		}
		if loaded > 0 {
			w.Header().Set("X-Model-Context-Length", strconv.Itoa(loaded))
		}
		return bodyNoStream, false
	}

	// R901: preflight отказал (pinned-модель/занятый донор) — это терминальный
	// отказ. Раньше 409 проваливался ниже, ждал «готовности» уже загруженной
	// модели, отправлял запрос и провоцировал реактивный n_ctx-reload, который
	// поднимал pinned-модель на клиентском окне.
	if preflightStatus == http.StatusConflict {
		// R910: owner-window отказ приходит готовым JSON-телом с blocking[].
		if trimmed := strings.TrimSpace(preflightMsg); strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(trimmed))
			return nil, true
		}
		writeNCtxJSONError(w, http.StatusConflict, preflightMsg, "pinned")
		return nil, true
	}

	// R118.7 (2026-10-14): окно ФИЗИЧЕСКИ недостижимо (cppworker уже отвечал
	// 422 n_ctx_infeasible, потолок запомнен). Ждать нечего и проксировать
	// нельзя: запрос ушёл бы на бэкенд с меньшим окном слота, и клиент получил
	// бы 200 с окном меньше запрошенного — ровно то, на что жаловались.
	// Отдаём понятный отказ с числами и причиной от cppworker'а.
	if preflightStatus == http.StatusRequestEntityTooLarge {
		logger.Get().Infow(i18n.T("balancer.llamacpp_transport_nonstream.window_unreachable_413_info"),
			"backend", backendID, "model", modelFromCtx, "msg", preflightMsg)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-NCtx-Reload-Decision", "infeasible")
		body := []byte(fmt.Sprintf(`{"error":%q,"decision":"n_ctx_infeasible"}`, preflightMsg))
		// R858: client_context_window_exceeded уже приходит ГОТОВЫМ JSON-телом
		// с requested/client/loaded/model_max/slots. Не оборачиваем его в
		// строку error — иначе клиент видит не код, а экранированный JSON.
		if trimmed := strings.TrimSpace(preflightMsg); strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
			body = []byte(trimmed)
			w.Header().Set("X-NCtx-Reload-Decision", "client-window-exceeded")
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write(body)
		return nil, true
	}

	// R119 (2026-10-15): модели НЕТ на бэкенде — терминальный 404 с причиной и
	// списком доступных моделей (см. model_missing.go). Живой дефект:
	// запрос к llama-3-8b через балансер не отвечал более 4 минут, клиент
	// падал по своему таймауту с «Internal Server Error».
	//
	// awaitModelMissing закрывает гонку: фоновая загрузка отсутствующей модели
	// падает за миллисекунды, а запись в реестр появляется чуть позже решения
	// preflight'а. Ждём её коротко, чтобы САМЫЙ ПЕРВЫЙ запрос получил 404, а не
	// 503 «повтори через 30 с».
	if p.awaitModelMissing(backendID, modelFromCtx, 500*time.Millisecond) {
		reason, available, _ := p.modelMissingFor(backendID, modelFromCtx)
		logger.Get().Warnw(i18n.T("balancer.llamacpp_transport_nonstream.model_missing_404_warn"),
			"backend", backendID, "model", modelFromCtx,
			"msg", preflightMsg, "available_models", len(available))
		writeModelMissingResponseFor(w, originalPath, modelFromCtx, reason, available)
		return nil, true
	}

	// R115 (2026-10-14): СНАЧАЛА ЖДЁМ ЗАГРУЗКУ, И ТОЛЬКО ПОТОМ 503.
	//
	// Живой случай (Ollama-поверхность :18080, клиент OpenWebUI, модель не
	// загружена): лог балансера показывал
	//   "detected n_ctx mismatch ... loaded_n_ctx=0 requested_n_ctx=32768
	//    loaded_n_ctx_is_zero=true" → "returning 503 ... retry in 30s".
	// То есть при ПУСТОМ бэкенде балансер решал «надо перезагрузить» и сразу
	// отдавал 503, хотя модель в этот момент только начинала грузиться
	// (27B на раскладке — 256-485 с, а советовали подождать 30). OpenWebUI,
	// в отличие от Cline, 503 не повторяет — пользователь видел ошибку.
	//
	// Потоковым клиентам повезло: у них есть stream dialog с keepalive и
	// ожиданием без капа. Нестриминговый путь ожидания не имел вовсе —
	// теперь имеет: ждём появления модели на бэкенде (want=1 означает «модель
	// загружена», конкретный n_ctx выставит тот самый reload, который уже
	// запущен в фоне), и только по исчерпании бюджета отдаём прежний 503.
	wait := AutoLoadWaitTimeout()
	if p.waitForBackendNCtx(r.Context(), backendID, modelFromCtx, 1, wait) {
		logger.Get().Infow(i18n.T("balancer.llamacpp_transport_nonstream.model_ready_after_reload_info"),
			"backend", backendID, "model", modelFromCtx,
			"waited_sec", int(wait.Seconds()), "preflight_msg", preflightMsg)
		return bodyNoStream, false
	}
	// Reload запущен в фоне (async) ИЛИ sync timeout — отдаём 503.
	logger.Get().Infow("proxyRequestLlamaCppNonStream: preflight n_ctx reload, returning 503",
		"backend", backendID, "model", modelFromCtx,
		"msg", preflightMsg, "status", preflightStatus, "retry_after", retryAfter)
	// R299 (2026-10-29): единое тело отказа (см. growth_guard.go) вместо
	// самописного `{"decision":"async_reload",...}`. Причина та же: клиент
	// должен разбирать один формат, а не угадывать по строке.
	w.Header().Set("X-NCtx-Reload-Decision", "async-reload")
	writePreflightDeferredR299Ctx(w, p, preflightCtx, backendID, modelFromCtx, bodyBuf, originalPath, preflightMsg, retryAfter)
	return nil, true
}

// prepareNonStreamBody — тело для воркера (перевод в OpenAI-формат для ненативных
// путей, перенос `name` в query для unload) и полный URL.
func (p *Proxy) prepareNonStreamBody(targetURL, llamacppPath, originalPath string, nativePath bool, bodyNoStream []byte, backendID string) (fullURL string, translatedBody []byte) {
	translatedBody = bodyNoStream
	if !nativePath {
		if tb, err := translateOllamaBodyToOpenAI(originalPath, bodyNoStream); err == nil {
			translatedBody = tb
		}
	}

	// R60.9 (2026-09-07): для /api/models/unload cppworker требует ?name= в
	// QUERY STRING, не в body. Ollama-стиль клиенты (OpenWebUI, webui) шлют
	// `{"name":"foo"}` в body → cppworker возвращает 400 "name query parameter
	// is required". Извлекаем name из body и добавляем в query string.
	fullURL = targetURL + llamacppPath
	if originalPath == "/api/models/unload" {
		name, modBody := extractNameFromBody(translatedBody)
		if name != "" {
			translatedBody = modBody
			fullURL = fullURL + "?name=" + url.QueryEscape(name)
			logger.Get().Debugw("proxyRequestLlamaCppNonStream: moved name to query (R60.9 unload fix)",
				"backend", backendID, "model", name)
		}
	}
	return fullURL, translatedBody
}

// newNonStreamUpstreamRequest — запрос к воркеру: заголовки клиента (кроме
// Content-Type/Accept/Content-Length/Host) и токен административных ручек R307.
func (p *Proxy) newNonStreamUpstreamRequest(r *http.Request, fullURL string, translatedBody []byte, llamacppPath, backendID string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, fullURL, bytes.NewReader(translatedBody))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %v", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for key, values := range r.Header {
		lowerKey := strings.ToLower(key)
		if lowerKey == "content-type" || lowerKey == "accept" || lowerKey == "content-length" || lowerKey == "host" {
			continue
		}
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	// R307: административные ручки воркера закрыты токеном. Клиентский токен
	// (для балансера) воркеру не годится — подставляем токен ЭТОГО воркера.
	applyWorkerAdminTokenR307(req.Header, llamacppPath, p.workerAdminToken(backendID))
	return req, nil
}

// sendNonStreamRequest — отправка и ретраи не-потокового запроса.
//
// 2026-07-10: connection-level error retry with exponential backoff.
//
// cppworker может быть в recreate-фазе (docker restart, build deploy):
//   - Порт 18092 ещё не listening → dial tcp: connection refused
//   - Контейнер запускается, но init не закончен → connection reset
//   - DNS не резолвится (редко) → no such host
//
// Раньше balancer делал мгновенный retry (attempt=1, attempt=2 без задержки),
// что приводило к OpenWebUI ошибкам "connection_refused" в transition window.
// Теперь: 3 retry с backoff 1s, 2s, 4s (cap 7s total) перед тем как сдаться.
// Только для connection-level ошибок — HTTP ошибки (5xx, 4xx) идут через
// существующий 503/loading_retry путь без backoff.
//
// Возвращает ответ, число попыток (используется в логах 503-пути) и ошибку.
func (p *Proxy) sendNonStreamRequest(client *http.Client, req *http.Request, r *http.Request, backendID, modelFromCtx, originalPath, fullURL string, translatedBody []byte, llamacppPath string, nonStreamStart time.Time) (*http.Response, int, error) {
	nonStreamAttempt := 1
	resp, err := client.Do(req)
	if err != nil && isConnectionLevelError(err) {
		maxConnectionRetries := 3
		connectionBackoffs := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}
		for retryIdx := 0; retryIdx < maxConnectionRetries; retryIdx++ {
			backoff := connectionBackoffs[retryIdx]
			logger.Get().Warnw("proxyRequestLlamaCppNonStream: connection-level error, backing off before retry",
				"backend", backendID,
				"model", modelFromCtx,
				"attempt", nonStreamAttempt,
				"retry_idx", retryIdx+1,
				"max_retries", maxConnectionRetries,
				"backoff_ms", backoff.Milliseconds(),
				"error", err)
			// Respect request context cancellation during backoff
			select {
			case <-time.After(backoff):
			case <-r.Context().Done():
				durationMs := time.Since(nonStreamStart).Milliseconds()
				return nil, nonStreamAttempt, fmt.Errorf("llama.cpp request failed [backend=%s, attempt=%d, duration_ms=%d, error_type=%s, cancelled_during_backoff]: %v",
					backendID, nonStreamAttempt, durationMs, determineErrorType(err, r.Context()), err)
			}
			nonStreamAttempt++
			// Recreate req body reader (it's been consumed)
			req2, reqErr := http.NewRequestWithContext(r.Context(), r.Method, fullURL, bytes.NewReader(translatedBody))
			if reqErr != nil {
				return nil, nonStreamAttempt, fmt.Errorf("failed to create retry request: %v", reqErr)
			}
			req2.Header.Set("Content-Type", "application/json")
			req2.Header.Set("Accept", "application/json")
			// R307: административная ручка воркера закрыта токеном — ретрай тоже.
			applyWorkerAdminTokenR307(req2.Header, llamacppPath, p.workerAdminToken(backendID))
			resp, err = client.Do(req2)
			if err == nil {
				break // success
			}
			if !isConnectionLevelError(err) {
				// Если ошибка изменилась на non-connection-level, выходим из retry loop
				break
			}
		}
	}
	if err == nil {
		return resp, nonStreamAttempt, nil
	}
	durationMs := time.Since(nonStreamStart).Milliseconds()
	errType := determineErrorType(err, r.Context())
	logger.Get().Errorw("proxyRequestLlamaCppNonStream: upstream Do() failed",
		"backend", backendID,
		"model", modelFromCtx,
		"url", fullURL,
		"attempt", nonStreamAttempt,
		"duration_ms", durationMs,
		"error_type", errType,
		"error", err)
	if errType == "unexpected_eof" {
		p.publishTransportEOF(backendID, modelFromCtx, originalPath, err, time.Duration(durationMs)*time.Millisecond)
	}
	// Если после всех retry connection_refused — помечаем backend unhealthy.
	// Это предотвращает routing новых запросов к мёртвому backend до следующего healthcheck.
	if errType == "connection_refused" {
		p.markBackendConnectionFailed(backendID)
	}
	return nil, nonStreamAttempt, fmt.Errorf("llama.cpp request failed [backend=%s, attempt=%d, duration_ms=%d, error_type=%s]: %v",
		backendID, nonStreamAttempt, durationMs, errType, err)
}

// autoTuneOnReturnNonStream — отложенная проверка AutoTune не-потокового пути
// (R54.4/R230): метрики кластера → triggerAutoTuneReload, результат только в лог.
// Возвращает функцию для `defer`, чтобы имя модели читалось в момент выполнения.
func (p *Proxy) autoTuneOnReturnNonStream(backendID, modelFromCtx string) func() {
	return func() {
		if modelFromCtx == "" {
			return
		}
		var freeVRAM, freeRAM, totalVRAM uint64
		if p.metricsMgr != nil {
			// R230: метрики в МБ → байты (triggerAutoTuneReload ждёт байты).
			clusterState := p.GetClusterState()
			for _, b := range clusterState.Backends {
				if b.ID == backendID {
					totalVRAM = mbToBytes(b.GPU.MemoryTotal)
					if b.GPU.MemoryFree > 0 {
						freeVRAM = mbToBytes(b.GPU.MemoryFree)
					}
					freeRAM = mbToBytes(b.System.MemoryFree)
					break
				}
			}
		}
		autoTuneRes := p.triggerAutoTuneReload(backendID, modelFromCtx, freeVRAM, freeRAM, totalVRAM)
		if autoTuneRes != nil && autoTuneRes.Triggered {
			logger.Get().Infow("proxyRequestLlamaCppNonStream: AutoTune async reload triggered",
				"backend", backendID, "model", modelFromCtx,
				"reason", autoTuneRes.Plan.Reason)
		} else if autoTuneRes != nil && autoTuneRes.SkippedReason != "" {
			logger.Get().Debugw("proxyRequestLlamaCppNonStream: AutoTune check",
				"backend", backendID, "model", modelFromCtx,
				"skipped_reason", autoTuneRes.SkippedReason)
		}
	}
}

// assembleSSEToOllamaBody — R541 (R2 читаемости): собрать тело Ollama-ответа из
// SSE-потока воркера (не-потоковый путь, а воркер ответил событиями): content,
// reasoning_content, tool_calls и finish_reason собираются в один JSON.
//
// R264: тот же лимит строки, что и на стриминговых путях (см. R259). Здесь
// оставался хардкод 1 МиБ — один большой SSE-чанк (крупный аргумент tool-call,
// длинная строка) ронял сканер, и ответ молча обрывался на середине, без ошибки
// клиенту и без следа в логе. Превышение НАШЕГО лимита не выдаётся за обрыв
// воркера: логируем причину с числами и отдаём то, что успели собрать.
func assembleSSEToOllamaBody(respBody []byte, originalPath, modelFromCtx string) []byte {
	var fullContent string
	var fullReasoning string // 2026-07-01: для reasoning-моделей собираем reasoning_content
	var modelName = modelFromCtx
	var finishReason = "stop"
	toolAccum := make(map[int]*accumulatedToolCall)
	scanner := bufio.NewScanner(bytes.NewReader(respBody))
	// R264: тот же лимит строки, что и на стриминговых путях (R259).
	//
	// Здесь оставался хардкод 1 МиБ — то есть не-стрим путь сохранил ровно тот
	// дефект, который R259 убрал в стриме: один большой SSE-чанк (крупный
	// аргумент tool-call, длинная строка) ронял сканер, и ответ молча
	// обрывался на середине — без ошибки клиенту и без следа в логе.
	scanner.Buffer(make([]byte, 0), streamMaxLineBytes())
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk map[string]interface{}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if choices, ok := chunk["choices"].([]interface{}); ok && len(choices) > 0 {
			if choice, ok := choices[0].(map[string]interface{}); ok {
				if delta, ok := choice["delta"].(map[string]interface{}); ok {
					// Извлекаем tool_calls из delta (инкрементально)
					accumulateToolCallsFromDelta(delta, toolAccum)
					if c, ok := delta["content"].(string); ok {
						fullContent += c
					}
					// 2026-07-01: reasoning-парсер (qwen3.5/qwen3.6/deepseek-r1/gemma-4).
					// cppworker эмитит отдельный SSE-чанк с delta.reasoning_content, аккумулируем.
					if r, ok := delta["reasoning_content"].(string); ok && r != "" {
						fullReasoning += r
					}
				} else if msg, ok := choice["message"].(map[string]interface{}); ok {
					if c, ok := msg["content"].(string); ok {
						// Детектируем JSON tool calls в content для non-stream
						if detectedTC, remainingTC, found := detectAndExtractToolCallsFromContent(c); found && len(detectedTC) > 0 {
							logger.Get().Infow("proxyRequestLlamaCppNonStream: detected tool_calls in content",
								"tool_calls_count", len(detectedTC))
							// Clean remaining: remove service tokens, duplicate tool calls, role markers
							cleanedTC := stripServiceTokens(remainingTC)
							cleanedTC = cleanContentAfterToolCallExtraction(cleanedTC)
							fullContent += cleanedTC
							// Конвертируем детектированные tool_calls в accumulatedToolCall формат
							for i, rawTC := range detectedTC {
								if tcMap, ok := rawTC.(map[string]interface{}); ok {
									acc := &accumulatedToolCall{
										index:    len(toolAccum) + i,
										function: make(map[string]interface{}),
									}
									if id, ok := tcMap["id"].(string); ok && id != "" {
										acc.id = id
									}
									if fn, ok := tcMap["function"].(map[string]interface{}); ok {
										for k, v := range fn {
											acc.function[k] = v
										}
									}
									toolAccum[len(toolAccum)] = acc
								}
							}
						} else {
							fullContent += c
						}
					}
					// Проверяем tool_calls в message (если чанк — это уже готовый message)
					if tc, ok := msg["tool_calls"].([]interface{}); ok && len(tc) > 0 {
						for _, rawTC := range tc {
							if tcMap, ok := rawTC.(map[string]interface{}); ok {
								idx := len(toolAccum)
								acc := &accumulatedToolCall{
									index:    idx,
									function: make(map[string]interface{}),
								}
								if id, ok := tcMap["id"].(string); ok && id != "" {
									acc.id = id
								}
								if fn, ok := tcMap["function"].(map[string]interface{}); ok {
									for k, v := range fn {
										acc.function[k] = v
									}
								}
								toolAccum[idx] = acc
							}
						}
					}
				}
				if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
					finishReason = fr
				}
			}
		}
		if m, ok := chunk["model"].(string); ok && m != "" {
			modelName = m
		}
	}
	// R264: превышение НАШЕГО лимита строки — не вина воркера и не повод
	// молча отдать обрезанный ответ. Логируем причину с числами и отдаём то,
	// что успели собрать (клиент получит корректный JSON, а не «пустоту»).
	if serr := scanner.Err(); serr != nil && errors.Is(serr, bufio.ErrTooLong) {
		logger.Get().Warnw(i18n.T("balancer.nonstream_stream_limit.line_too_long"),
			"model", modelName,
			"limit_bytes", streamMaxLineBytes(),
			"reason", "our_limit",
			"content_len", len(fullContent))
	}
	var ollamaBody []byte
	if originalPath == "/api/generate" {
		// Round 51.3 (2026-08-20): done:true для ЛЮБОГО непустого finish_reason.
		// Раньше done:true только для "stop" и "tool_calls" → Cline (ollama npm)
		// валился с "Did not receive done or success response" для finish_reason="length".
		resp := map[string]interface{}{
			"model":       modelName,
			"created_at":  time.Now().UTC().Format(time.RFC3339),
			"response":    fullContent,
			"done":        finishReason != "",
			"done_reason": finishReason,
		}
		// 2026-07-01: для reasoning-моделей (qwen3.5/qwen3.6/deepseek-r1/gemma-4) добавляем
		// поле `thinking` (Ollama API) с накопленным reasoning_content.
		if fullReasoning != "" {
			resp["thinking"] = fullReasoning
		}
		ollamaBody, _ = json.Marshal(resp)
	} else {
		msgMap := map[string]interface{}{
			"role":    "assistant",
			"content": fullContent,
		}
		// 2026-07-01: для reasoning-моделей добавляем поле `reasoning` (Ollama API).
		if fullReasoning != "" {
			msgMap["reasoning"] = fullReasoning
		}
		// Добавляем накопленные tool_calls в финальный ответ
		if len(toolAccum) > 0 {
			toolCallsArr := make([]map[string]interface{}, 0, len(toolAccum))
			for i := 0; i < len(toolAccum); i++ {
				acc, ok := toolAccum[i]
				if !ok {
					continue
				}
				tcMap := map[string]interface{}{
					"type":     "function",
					"function": acc.function,
				}
				if acc.id != "" {
					tcMap["id"] = acc.id
				}
				toolCallsArr = append(toolCallsArr, tcMap)
			}
			msgMap["tool_calls"] = toolCallsArr
		}
		// Round 51.3 (2026-08-20): done:true для ЛЮБОГО непустого finish_reason.
		// См. комментарий выше для /api/generate — та же логика для /api/chat.
		resp := map[string]interface{}{
			"model":       modelName,
			"created_at":  time.Now().UTC().Format(time.RFC3339),
			"done":        finishReason != "",
			"done_reason": finishReason,
			"message":     msgMap,
		}
		ollamaBody, _ = json.Marshal(resp)
	}
	return ollamaBody
}

// awaitLoadedModelNonStream — R541 (R2 читаемости): прозрачная ленивая
// загрузка не-потокового пути (см. loading_retry.go).
//
// cppworker при первом inference-запросе к незагруженной модели отвечает HTTP 503
// с body {"error":"model is loading: <name>","loading":true,...}. Без retry
// OpenWebUI/Cline видел оборванный JSON-ответ. Теперь:
//  1. Читаем 503 body.
//  2. Если loading — polling /api/models/load/progress (llama.cpp) или
//     /api/ps (ollama) до 30 сек.
//  3. После успешного polling повторяем client.Do(req) с тем же body.
//
// Возвращает новое тело ответа (nil — не менялось), признак «ответ клиенту
// уже отправлен» и ошибку. Тело ответа ретрая закрывает вызывающий.
func (p *Proxy) awaitLoadedModelNonStream(w http.ResponseWriter, r *http.Request, resp *http.Response,
	client *http.Client, state *BackendState, backendID, modelFromCtx, originalPath, fullURL string,
	translatedBody []byte, llamacppPath string, nonStreamStart time.Time, attempt int) (*http.Response, bool, error) {
	if resp.StatusCode != http.StatusServiceUnavailable {
		return nil, false, nil
	}
	var err error
	loadingBody, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		loadingBody = []byte(fmt.Sprintf(`{"error":"upstream read error: %v"}`, readErr))
	}
	isLoading, loadingModelName, _ := loadingSignalFromBody(resp.StatusCode, loadingBody)
	if isLoading {
		if loadingModelName == "" {
			loadingModelName = modelFromCtx
		}
		logger.Get().Infow("proxyRequestLlamaCppNonStream: 503 'model is loading', polling for load completion",
			"backend", backendID, "model", loadingModelName,
			"duration_ms", time.Since(nonStreamStart).Milliseconds())

		loaded, waitErr := p.waitForBackendModelLoaded(r.Context(), state.Backend, loadingModelName, backendID)
		if waitErr != nil {
			logger.Get().Warnw("proxyRequestLlamaCppNonStream: waitForBackendModelLoaded error",
				"backend", backendID, "model", loadingModelName, "error", waitErr)
		}
		if loaded {
			attempt++
			// Пересоздаём req: body — это bytes.NewReader(translatedBody) (т.к. translateOllamaBodyToOpenAI выше).
			req2, reqErr := http.NewRequestWithContext(r.Context(), r.Method, fullURL, bytes.NewReader(translatedBody))
			if reqErr != nil {
				return nil, false, fmt.Errorf("failed to create retry request: %v", reqErr)
			}
			req2.Header.Set("Content-Type", "application/json")
			req2.Header.Set("Accept", "application/json")
			for key, values := range r.Header {
				lowerKey := strings.ToLower(key)
				if lowerKey == "content-type" || lowerKey == "accept" || lowerKey == "content-length" || lowerKey == "host" {
					continue
				}
				for _, value := range values {
					req2.Header.Add(key, value)
				}
			}
			// R307: административная ручка воркера закрыта токеном — ретрай тоже.
			applyWorkerAdminTokenR307(req2.Header, llamacppPath, p.workerAdminToken(backendID))
			resp, err = client.Do(req2)
			if err != nil {
				durationMs := time.Since(nonStreamStart).Milliseconds()
				errType := determineErrorType(err, r.Context())
				logger.Get().Errorw("proxyRequestLlamaCppNonStream: upstream Do() failed after loading retry",
					"backend", backendID, "model", modelFromCtx, "attempt", attempt,
					"duration_ms", durationMs, "error_type", errType, "error", err)
				if errType == "unexpected_eof" {
					p.publishTransportEOF(backendID, modelFromCtx, originalPath, err, time.Duration(durationMs)*time.Millisecond)
				}
				return nil, false, fmt.Errorf("llama.cpp request failed after load retry [backend=%s, attempt=%d, duration_ms=%d, error_type=%s]: %v",
					backendID, attempt, durationMs, errType, err)
			}
			// Тело ответа закрывает вызывающий (defer зарегистрирован там же).
			logger.Get().Infow("proxyRequestLlamaCppNonStream: retry after load successful",
				"backend", backendID, "model", modelFromCtx,
				"attempt", attempt, "duration_ms", time.Since(nonStreamStart).Milliseconds())
		} else {
			// Polling исчерпан — отдаём 503 клиенту с понятным сообщением.
			logger.Get().Warnw("proxyRequestLlamaCppNonStream: load wait timeout, returning 503 to client",
				"backend", backendID, "model", loadingModelName)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "5")
			w.Header().Set("X-Model-Loading-Retry", "exhausted")
			errBody, _ := json.Marshal(map[string]interface{}{
				"error":        fmt.Sprintf("model is still loading after %ds: %s", p.loadingRetryBudgetSeconds(loadingModelName), loadingModelName),
				"loading":      true,
				"model":        loadingModelName,
				"retryAfterMs": 5000,
			})
			w.Header().Set("Content-Length", strconv.Itoa(len(errBody)))
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write(errBody)
			return nil, true, nil
		}
	} else {
		// 503 без признака loading — восстанавливаем body и идём по обычному пути.
		resp = &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       io.NopCloser(bytes.NewReader(loadingBody)),
			Header:     make(http.Header),
		}
	}
	return resp, false, nil
}

// answerNonStreamUpstreamError — R541 (R2 читаемости): всё, что транспорт
// делает с ошибочным ответом воркера: нормализация формы ошибки (R335.1),
// сброс счётчика цикла при успехе, перехват n_ctx-ошибки с адресной
// перезагрузкой (R83), passthrough 4xx (R60.10), устаревший снимок модели
// (R160) и обёртка 5xx. true — ответ клиенту уже отправлен.
func (p *Proxy) answerNonStreamUpstreamError(w http.ResponseWriter, r *http.Request, resp *http.Response,
	respBody []byte, backendID, modelFromCtx, originalPath string, bodyBuf []byte) bool {
	// R335.1 (2026-10-30, поймано стаб-матрицей): форма ошибки нормализуется и на
	// НЕ-потоковых handler-путях.
	//
	// Живой класс: воркер отвечает на неизвестный путь своим http.NotFound —
	// текстом "404 page not found". R332 нормализовал такие ответы только в
	// generic-прокси, и на путях вида /v1/completions (их обслуживает handler и
	// этот транспорт) текстовый 404 уходил клиенту как есть: клиент, разбирающий
	// тело ошибки как JSON, снова не мог её показать.
	if resp.StatusCode >= 400 && !jsonBodyLooksLikeJSON(respBody) {
		resp2 := normalizeUpstreamErrorBodyR332(originalPathOrPath(r), resp)
		if resp2 != nil && resp2.Body != nil {
			if raw, err := io.ReadAll(resp2.Body); err == nil {
				respBody = raw
				resp.StatusCode = resp2.StatusCode
				for key, values := range resp2.Header {
					for _, v := range values {
						resp.Header.Set(key, v)
					}
				}
			}
		}
	}

	// ==== Сброс cycle counter при успешном ответе ====
	// Если upstream вернул 200 OK — это инференс без n_ctx ошибки.
	// Сбрасываем счётчик cycle detection, чтобы stale failures не накапливались.
	if resp.StatusCode == http.StatusOK && len(respBody) > 0 {
		if p.nctxReload != nil {
			p.nctxReload.ResetCycleCounterForModel(backendID, modelFromCtx)
		}
	}

	// ==== n_ctx auto-reload: перехват структурированной ошибки от cppworker ====
	// cppworker при n_ctx overflow отвечает HTTP 400 (Bad Request) с JSON
	// {error, code: 2 (N_CTX_NEEDS_RELOAD), bridge_info: {...}}. Если
	// auto-reload включён — перезагружаем модель с большим n_ctx и повторяем.
	if resp.StatusCode >= 400 {
		if nctxErr := ParseCppWorkerError(respBody, resp.StatusCode, backendID); nctxErr != nil {
			if errors.Is(nctxErr, bridge.ErrNCtxNeedsReload) || errors.Is(nctxErr, bridge.ErrPromptTooLong) {
				logger.Get().Infow("proxyRequestLlamaCppNonStream: detected n_ctx error from cppworker, invoking auto-reload",
					"backend", backendID, "model", modelFromCtx,
					"status", resp.StatusCode,
					"is_n_ctx", errors.Is(nctxErr, bridge.ErrNCtxNeedsReload),
					"is_prompt_too_long", errors.Is(nctxErr, bridge.ErrPromptTooLong))
				p.handleNCtxReload(r.Context(), w, r, backendID, modelFromCtx, nctxErr, bodyBuf)
				return true
			}
		}
	}

	// R60.10 (2026-09-07): upstream 4xx — pass through AS-IS.
	//
	// Pre-R60.10: balancer ALWAYS wrapped upstream errors in 502 + Ollama format.
	// OpenAI clients (openai-python, OpenWebUI OpenAI mode) calling
	// /v1/models/{id} etc. получали 502 + `{"done":true,"done_reason":"error",...}`
	// что ломает их retry-логику (OpenAI клиент retry-ит на 502 но не на 404).
	//
	// Post-R60.10:
	//   - 4xx (400/404/413/etc) → preserve upstream status + body AS-IS
	//     (upstream уже отдаёт OpenAI-формат `{"error":{"message":...}}` для /v1/*)
	//   - 5xx (500/502/503) → wrap in 502 with format matching originalPath
	//     (OpenAI format for /v1/*, Ollama format for /api/*)
	//
	// 408/429 (transient) pass through too — client should retry.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		isTransient4xx := resp.StatusCode == http.StatusRequestTimeout ||
			resp.StatusCode == http.StatusTooManyRequests
		if resp.StatusCode < 500 && (resp.StatusCode >= 400 || isTransient4xx) {
			// Pass through upstream body AS-IS.
			ct := resp.Header.Get("Content-Type")
			if ct == "" {
				ct = "application/json"
			}
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Content-Length", strconv.Itoa(len(respBody)))
			// Pass through key headers (X-Request-Id from upstream cppworker).
			if upstreamReqID := resp.Header.Get("X-Request-Id"); upstreamReqID != "" {
				w.Header().Set("X-Upstream-Request-Id", upstreamReqID)
			}
			w.WriteHeader(resp.StatusCode)
			w.Write(respBody)
			logger.Get().Debugw("proxyRequestLlamaCppNonStream: passed through upstream 4xx (R60.10)",
				"backend", backendID, "status", resp.StatusCode,
				"original_path", originalPath, "body_len", len(respBody))
			return true
		}

		// R160 (2026-10-17): устаревший снимок «модель загружена» — не 502.
		// Живой случай: балансер знал модель загруженной на доноре, донор её не
		// знал ("model ... not found"), клиент получал 502 за 13 мс. Вместо
		// «плохого шлюза» — обновить снимок, запустить загрузку, ответить 503
		// с Retry-After (см. stale_model_snapshot.go).
		if isUpstreamModelAbsent(resp.StatusCode, respBody) && modelFromCtx != "" {
			p.handleStaleModelSnapshot(w, r, backendID, modelFromCtx, resp.StatusCode, respBody)
			return true
		}

		// 5xx (or other non-2xx): wrap in 502 with format matching originalPath.
		var errBody []byte
		if isOpenAIPath(originalPath) {
			// OpenAI-style error: {"error": {"message": ..., "type": "upstream_error", "code": N}}
			errBody, _ = json.Marshal(map[string]interface{}{
				"error": map[string]interface{}{
					"message": fmt.Sprintf("upstream returned HTTP %d: %s",
						resp.StatusCode, string(respBody)),
					"type": "upstream_error",
					"code": resp.StatusCode,
				},
			})
		} else {
			// Ollama-style error: {model, created_at, done, done_reason:error, error, message}
			errBody, _ = json.Marshal(map[string]interface{}{
				"model":       modelFromCtx,
				"created_at":  time.Now().UTC().Format(time.RFC3339),
				"done":        true,
				"done_reason": "error",
				"error": fmt.Sprintf("upstream returned HTTP %d: %s",
					resp.StatusCode, string(respBody)),
				"message": map[string]interface{}{
					"role":    "assistant",
					"content": "",
				},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(errBody)))
		w.WriteHeader(http.StatusBadGateway)
		w.Write(errBody)
		return true
	}
	return false
}

// answerEmptyNonStreamBody — R541 (R2 читаемости): body пустой при 200 — это
// обычно означает, что cppworker ещё загружает модель (или вернул мусор).
// Отвечаем 502 с явной диагностикой, чтобы OpenWebUI не рендерил «пустое
// сообщение ассистента» (R60.40): числа feasible/gguf, Retry-After и подсказка.
func (p *Proxy) answerEmptyNonStreamBody(w http.ResponseWriter, backendID, modelFromCtx, originalPath string) {
	// загружает модель (или вернул мусор). Возвращаем 502 с явной диагностикой,
	// чтобы OpenWebUI не рендерил "пустое сообщение ассистента".
	//
	// R60.40 (2026-09-11): empty body — это именно случай когда OpenWebUI
	// показывает "Unexpected token '<html>'" потому что upstream молча
	// вернул 200 OK с пустым телом. Теперь добавляем:
	//   - bridge_info (если cppworker имел last error с n_ctx overflow)
	//   - feasible_max_context / gguf_max_context (для actionable suggestion)
	//   - Retry-After header (отсутствие его вызывало cascade retry loops)
	//   - suggestion: "Reduce num_predict OR save profile with larger n_ctx"
	//
	// ВАЖНО: устанавливаем Content-Length явно — предотвращает TransferEncodingError.
	logger.Get().Warnw("proxyRequestLlamaCppNonStream: empty body from upstream",
		"backend", backendID, "model", modelFromCtx)
	// Build diagnostic response.
	diag := ServiceUnavailableDiagnostic{
		Error:         "upstream returned empty response (model may still be loading or n_ctx too small for prompt)",
		RetryAfterSec: 30,
		Model:         modelFromCtx,
		BackendID:     backendID,
	}
	if p != nil {
		diag.FeasibleMaxContext = p.getMaxVRAMNCtxFromMetrics(backendID)
	}
	if mm := p.GetMetricsManager(); mm != nil {
		// R245: снапшот, а не живой указатель (см. metrics_manager.go).
		if lm, ok := mm.SnapshotLlamaCppMetrics(backendID); ok && lm != nil {
			diag.GGUFMaxContext = lm.GGUFMaxContext
		}
	}
	diag.Suggestion = fmt.Sprintf(
		"Model '%s' returned empty response. This usually means: "+
			"(1) model is still loading after a reload (wait %d sec); "+
			"(2) prompt exceeds n_ctx (reduce num_predict or set higher n_ctx in your request); "+
			"(3) feasible_max_context=%d, gguf_max_context=%d — pick n_ctx within these limits.",
		modelFromCtx, diag.RetryAfterSec, diag.FeasibleMaxContext, diag.GGUFMaxContext)

	// OpenAI-compatible format (для /v1/chat/completions) и Ollama-format (для /api/chat).
	if isOpenAIPath(originalPath) {
		// OpenAI-style: {"error": {"message": ..., "type": "upstream_error"}}
		openAI := map[string]interface{}{
			"error": map[string]interface{}{
				"message":              diag.Error,
				"type":                 "upstream_error",
				"code":                 http.StatusBadGateway,
				"model":                modelFromCtx,
				"target_n_ctx":         diag.TargetNCtx,
				"feasible_max_context": diag.FeasibleMaxContext,
				"gguf_max_context":     diag.GGUFMaxContext,
				"retry_after":          diag.RetryAfterSec,
				"suggestion":           diag.Suggestion,
			},
		}
		errBody, _ := json.Marshal(openAI)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(errBody)))
		w.Header().Set("Retry-After", strconv.Itoa(diag.RetryAfterSec))
		w.WriteHeader(http.StatusBadGateway)
		w.Write(errBody)
		return
	}
	// Ollama-style: {model, created_at, done, done_reason:error, error, message, suggestion}
	ollama := map[string]interface{}{
		"model":                modelFromCtx,
		"created_at":           time.Now().UTC().Format(time.RFC3339),
		"done":                 true,
		"done_reason":          "error",
		"error":                diag.Error,
		"target_n_ctx":         diag.TargetNCtx,
		"feasible_max_context": diag.FeasibleMaxContext,
		"gguf_max_context":     diag.GGUFMaxContext,
		"retry_after":          diag.RetryAfterSec,
		"suggestion":           diag.Suggestion,
		"message": map[string]interface{}{
			"role":    "assistant",
			"content": "",
		},
	}
	errBody, _ := json.Marshal(ollama)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(errBody)))
	w.Header().Set("Retry-After", strconv.Itoa(diag.RetryAfterSec))
	w.WriteHeader(http.StatusBadGateway)
	w.Write(errBody)
	return
}

// writeNonStreamResponse — R541 (R2 читаемости): запись ответа не-потокового
// пути: нативный passthrough (R65d/R66), сборка из SSE и перевод OpenAI→Ollama.
// Возвращает только ошибку записи; ответ клиенту уже отправлен.
func (p *Proxy) writeNonStreamResponse(w http.ResponseWriter, resp *http.Response, respBody []byte, originalPath, modelFromCtx string, nativePath bool) error {
	reqID := requestIDFromUpstreamResponseR1123(resp)
	// Если пришёл SSE (вдруг), собираем — с поддержкой tool_calls
	contentType := resp.Header.Get("Content-Type")
	// R66+ (2026-09-21): native Ollama path passthrough.
	//
	// Когда shouldRouteOllamaNative(originalPath) = true (см. R65d,
	// ll-core/native_path.go), балансер отправил cppworker'у НАТИВНЫЙ запрос
	// (/api/chat, /api/generate, /api/embed*, без перевода в OpenAI-формат).
	// cppworker'овский handlers_chat.go / handlers_generate.go отвечает
	// ОЛЛАМА-форматом JSON, а НЕ OpenAI ({model, message, done, ...}).
	//
	// Pre-R66 баг: код ниже всё равно гонял respBody через
	// translateOpenAIResponseToOllama, который ищет OpenAI-схему
	// (choices[].message.content). Для Ollama-тела не находил choices
	// → fallback branch ("no choices and no error") → синтетический
	// 502 `{"error":"upstream returned empty response",...}` вместо реального
	// ответа модели. OpenWebUI и ollama-CLI видели пустое сообщение.
	//
	// Репро 2026-09-21 на Qwen3.8-27B-UD-Q4_K_M (16 GB, partial offload на
	// RTX 3070): OpenAI-путь /v1/chat/completions → "Меня зовут Qwen.",
	// Ollama-путь /api/chat → "upstream returned empty response" с тем же телом.
	//
	// Fix: для nativePath просто пробрасываем тело as-is. Content-type upstream
	// сохраняется (cppworker отдаёт либо application/json для non-stream, либо
	// application/x-ndjson для streamed). Если уж up прислал SSE несмотря на
	// native-path — тоже не трогаем, нативный SSE-passthrough уже работает в
	// streaming-пути (proxyRequestLlamaCpp), и эти байты одинаково валидны для
	// Ollama-клиента (NDJSON внутри SSE-чанков не бывает для native).
	if nativePath {
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "application/json"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", strconv.Itoa(len(respBody)))
		forwardUpstreamWarningHeaders(w, resp)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBody)
		// Native Ollama token usage (prompt_eval_count / eval_count) — это
		// единственное место где они парсятся для /api/chat native path; без
		// этого дашборды показывают нулевой usage для Ollama-клиентов.
		if resp.StatusCode < 400 {
			var nativeResp map[string]interface{}
			if json.Unmarshal(respBody, &nativeResp) == nil {
				prompt := int64(intFromMap(nativeResp, "prompt_eval_count"))
				completion := int64(intFromMap(nativeResp, "eval_count"))
				if prompt > 0 || completion > 0 {
					p.recordTokenUsageForRequestR1123(reqID, modelFromCtx, prompt, completion)
				}
			}
		}
		return nil
	}

	if strings.Contains(contentType, "text/event-stream") || bytes.HasPrefix(respBody, []byte("data:")) {
		// R541 (R2 читаемости): разбор SSE-потока и сборка тела Ollama —
		// отдельной функцией (assembleSSEToOllamaBody).
		ollamaBody := assembleSSEToOllamaBody(respBody, originalPath, modelFromCtx)
		// R65d (2026-09-20): метрики токенов для нативного non-stream пути.
		// Нативный /api/chat отдаёт Ollama-поля prompt_eval_count / eval_count
		// (а не OpenAI usage), поэтому общий блок ниже их не видел.
		if resp.StatusCode < 400 {
			var nativeResp map[string]interface{}
			if json.Unmarshal(ollamaBody, &nativeResp) == nil {
				prompt := int64(intFromMap(nativeResp, "prompt_eval_count"))
				completion := int64(intFromMap(nativeResp, "eval_count"))
				if prompt > 0 || completion > 0 {
					p.recordTokenUsageForRequestR1123(reqID, modelFromCtx, prompt, completion)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(ollamaBody)))
		// R65d: проброс предупреждений cppworker (context warning / adjusted
		// n_predict / Retry-After) — строго до WriteHeader.
		forwardUpstreamWarningHeaders(w, resp)
		w.WriteHeader(resp.StatusCode)
		w.Write(ollamaBody)
		return nil
	}

	translatedResp, err := translateOpenAIResponseToOllama(originalPath, respBody, modelFromCtx)
	if err != nil {
		translatedResp = respBody
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(translatedResp)))
	// R65d: проброс предупреждений cppworker (см. выше).
	forwardUpstreamWarningHeaders(w, resp)
	w.WriteHeader(resp.StatusCode)
	w.Write(translatedResp)

	// Round 31 #7 (2026-08-09): record token usage для мониторинга.
	// Парсим raw OpenAI body (respBody) — usage стандартный OpenAI формат.
	if resp.StatusCode < 400 {
		var openaiResp map[string]interface{}
		if json.Unmarshal(respBody, &openaiResp) == nil {
			if usage, ok := openaiResp["usage"].(map[string]interface{}); ok {
				var prompt, completion int64
				if v, ok := usage["prompt_tokens"].(float64); ok {
					prompt = int64(v)
				}
				if v, ok := usage["completion_tokens"].(float64); ok {
					completion = int64(v)
				}
				if prompt > 0 || completion > 0 {
					p.recordTokenUsageForRequestR1123(reqID, modelFromCtx, prompt, completion)
				}
			}
		}
	}
	return nil
}
