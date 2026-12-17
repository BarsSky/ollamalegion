// proxy_request_openai_auto_stream.go — Round 31 #1 (2026-08-09):
// workaround для 120-300s timeout на non-streaming /v1/chat/completions.
//
// Проблема: cppworker для non-stream запросов БУФЕРИЗИРУЕТ всю генерацию
// и НЕ отдаёт HTTP headers пока генерация не завершена. Cline/OpenWebUI
// default timeout 120-300s → balancer (и клиент) убивают запрос ДО того как
// cppworker отдал первый байт. Reasoning модели (gemma-4, qwen3.6) +
// длинные prompts = 60-90s генерация, что ломает UX.
//
// Решение (auto-stream workaround): balancer сам конвертирует non-stream в
// upstream-streaming. cppworker СРАЗУ отдаёт 200 + headers + начинает стримить.
// Balancer читает SSE чанки, накапливает content / reasoning / tool_calls.
// На финальном chunk — формирует OpenAI non-stream JSON и отправляет.
//
// Клиент видит 200 ОК мгновенно (через chunked transfer encoding) —
// больше нет 120-300s блокировки на headers.
//
// Активация: env var LB_OPENAI_AUTO_STREAM=true (default false, backward compat).
package balancer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"ollama-loadbalancer/internal/settings"
	"ollama-loadbalancer/pkg/logger"
)

// IsOpenAIAutoStreamEnabled — Round 31 #1 feature flag.
//
// Проверяет env var LB_OPENAI_AUTO_STREAM=true.
// Default false — backward compat (старое blocking поведение).
func IsOpenAIAutoStreamEnabled() bool {
	// R388: реестр горячих настроек — переключатель виден и меняется в WebUI.
	if v, ok := settings.HotInt("LB_OPENAI_AUTO_STREAM"); ok {
		return v > 0
	}
	v := strings.ToLower(strings.TrimSpace(os.Getenv("LB_OPENAI_AUTO_STREAM")))
	return v == "true" || v == "1" || v == "yes"
}

// proxyRequestOpenAIStreamAsNonStream — Round 31 #1 workaround.
//
// clientReqBody: исходный body клиента (с stream=false).
// upstreamURL: target URL cppworker.
// Возвращает ошибку только в случае системных сбоев; HTTP-ошибки проксируются.
//
// Важно: НЕ retry'им при ошибках — пусть клиент повторит сам (Cline умеет).
// retry может привести к дублированию генерации в cppworker.
func (p *Proxy) proxyRequestOpenAIStreamAsNonStream(
	w http.ResponseWriter,
	r *http.Request,
	clientReqBody []byte,
	upstreamURL string,
	backendID string,
) error {
	// Парсим body клиента
	var clientReq map[string]interface{}
	if err := json.Unmarshal(clientReqBody, &clientReq); err != nil {
		return fmt.Errorf("failed to parse client body: %w", err)
	}
	modelName, _ := clientReq["model"].(string)

	// Модифицируем body для upstream: stream=true
	upstreamBodyMap := make(map[string]interface{}, len(clientReq))
	for k, v := range clientReq {
		upstreamBodyMap[k] = v
	}
	upstreamBodyMap["stream"] = true
	upstreamBody, err := json.Marshal(upstreamBodyMap)
	if err != nil {
		return fmt.Errorf("failed to marshal modified body: %w", err)
	}

	// Создаём upstream request
	upstreamReq, err := http.NewRequestWithContext(
		r.Context(),
		http.MethodPost,
		upstreamURL,
		bytes.NewReader(upstreamBody),
	)
	if err != nil {
		return fmt.Errorf("failed to create upstream request: %w", err)
	}
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Accept", "text/event-stream, application/json")
	upstreamReq.ContentLength = int64(len(upstreamBody))
	// Копируем XFF
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		upstreamReq.Header.Set("X-Forwarded-For", xff)
	}
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		upstreamReq.Header.Set("X-Real-IP", xri)
	}

	// Streaming client — НЕ ждёт body, только headers
	clientForReq := p.streamingClient
	if firstByte := p.getModelFirstByteTimeout(modelName); firstByte > 0 {
		clientForReq = p.newStreamingClientWithResponseHeaderTimeout(firstByte)
	}

	logger.Get().Infow("Round 31 #1: auto-stream workaround active",
		"backend", backendID, "upstream_url", upstreamURL, "model", modelName)

	// R142: точка отсчёта для duration_ms — момент ОТПРАВКИ апстрим-запроса.
	//
	// Почему не время создания аккумулятора (ниже по коду): аккумулятор
	// создаётся после получения заголовков ответа, а на этом стенде тело
	// приходит целиком, поэтому его часы давали duration_ms=0 (живой замер: 0
	// против 2033 мс у воркера). Окно «отправка → последний чанк» покрывает
	// работу воркера над запросом и НЕ включает очередь/ожидание слота на самом
	// балансере — именно то разделение, которое нужно для честного tokens/s.
	upstreamStartedAt := time.Now()

	upstreamResp, err := clientForReq.Do(upstreamReq)
	if err != nil {
		return fmt.Errorf("upstream request failed: %w", err)
	}
	defer upstreamResp.Body.Close()

	// Если upstream сразу вернул non-200 — проксируем как есть.
	if upstreamResp.StatusCode < 200 || upstreamResp.StatusCode >= 300 {
		body, _ := io.ReadAll(upstreamResp.Body)
		for k, v := range upstreamResp.Header {
			kLower := strings.ToLower(k)
			if kLower == "transfer-encoding" || kLower == "content-length" || kLower == "connection" {
				continue
			}
			for _, vv := range v {
				w.Header().Add(k, vv)
			}
		}
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.WriteHeader(upstreamResp.StatusCode)
		_, _ = w.Write(body)
		return nil
	}

	// === Headers получены → сразу отдаём 200 клиенту (chunked transfer) ===
	//
	// R258 (2026-10-28): если клиент готов принимать SSE, копить не нужно —
	// отдаём поток кадрами. Это снимает ровно ту жалобу, из-за которой клиент
	// агента упирался в свой таймаут: «замер, потом всё сразу».
	if clientAcceptsSSE(r) {
		return p.streamUpstreamSSEToClient(w, r, upstreamResp, backendID, modelName, upstreamStartedAt)
	}

	// R258: буферизация остаётся (клиент ждёт цельный JSON), но честная:
	// один warn с параметрами + пределы по времени и размеру.
	maxWait, maxBytes := autoStreamLimits()
	warnAutoStreamBuffering(backendID, modelName, clientReqBody, hasClientTools(clientReqBody))

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Round-31-1-Workaround", "non-stream-to-upstream-stream")
	// R272: клиент (и оператор через "curl -D") должны видеть, что тело будет
	// "дышать" — иначе непонятно, почему при не-стриме ответ приходит не сразу.
	if kaPeriod := autoStreamKeepaliveInterval(); kaPeriod > 0 {
		w.Header().Set("X-LB-Auto-Stream-Keepalive-Sec", fmt.Sprintf("%d", int(kaPeriod.Seconds())))
	}
	p.addModelCapabilitiesHeaders(w, modelName)
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	// R272 (2026-10-29): пока копим ответ, тело обязано «дышать».
	//
	// Живой дефект: клиент на OpenAI-порту (18079) не получал НИ ОДНОГО байта
	// до конца генерации и отваливался по своему таймауту, хотя модель писала
	// ответ минутами. Заголовки уходили сразу (chunked), а тело молчало — этого
	// достаточно, чтобы aiohttp/httpx/undici и большинство самописных клиентов
	// закрыли соединение. Пишем пробельный байт раз в период: JSON после
	// ведущих пробелов остаётся валидным (RFC 8259: ws value ws).
	keepalive := startBodyKeepalive(w, autoStreamKeepaliveInterval(), backendID, modelName)
	defer keepalive.Stop()
	if keepalive != nil {
		logger.Get().Debugw("auto-stream buffered: body keepalive enabled",
			"backend", backendID, "model", modelName,
			"period_sec", autoStreamKeepaliveInterval().Seconds())
	}

	// === Аккумулируем SSE чанки ===
	accum := newOpenAIStreamAccumulator(modelName)
	// R142: часы ответа считаем от отправки апстрим-запроса, а не от создания
	// аккумулятора — иначе клиент получает duration_ms=0 и считает tokens/s по
	// своим часам (см. комментарий у upstreamStartedAt).
	accum.startedAt = upstreamStartedAt

	// R548 (T-4 аудита): сторож ТИШИНЫ на пути буферизации.
	//
	// ДО R548 единственной защитой от зависшего воркера здесь был предел
	// длительности 300 с — и он же рубил законную длинную генерацию (27B на A10:
	// минуты на ответ; клиент рвёт на ~480 с, то есть балансер ошибался раньше
	// клиента). Теперь разделено по смыслу: ДЛИТЕЛЬНОСТЬ по умолчанию не
	// ограничена, ТИШИНА — ограничена тем же сторожем, что на стриминговых путях
	// (R297). Чтение из upstream блокирующее, поэтому onStall закрывает тело —
	// только так можно разбудить `scanner.Scan()`.
	stallWatch := newStreamStallWatch(streamStallAbortTimeout(), streamFirstFrameAbortTimeout(), func(ev stallEvent) {
		logger.Get().Errorw("R548: тишина upstream при буферизации non-stream ответа — закрываем тело, чтобы не ждать вечно",
			"backend", backendID, "model", modelName,
			"stalled_sec", int(ev.stalled.Seconds()), "prefill", ev.prefill)
		_ = upstreamResp.Body.Close()
	})
	stallWatch.Start()
	defer stallWatch.Stop()

	scanner := bufio.NewScanner(upstreamResp.Body)
	// SSE строки могут быть длинными (reasoning chunks)
	scanner.Buffer(make([]byte, 0, 64*1024), streamMaxLineBytes()) // R264: один лимит строки на все пути (R259) // до 4MB на строку

	for scanner.Scan() {
		// Context cancellation check
		select {
		case <-r.Context().Done():
			logger.Get().Warnw("Round 31 #1: client cancelled during accumulation",
				"backend", backendID,
				"elapsed_sec", time.Since(accum.startedAt).Seconds(),
				"chunks_processed", accum.chunksProcessed)
			return nil
		default:
		}

		// R258: пределы буферизации. Проверяем на каждом кадре, потому что и
		// время, и объём растут монотонно, а «зависший» воркер вообще не пришлёт
		// кадров — от этого случая защищает таймаут ниже по циклу.
		if maxWait > 0 && time.Since(accum.startedAt) > maxWait {
			logger.Get().Errorw("R258: non-stream buffering exceeded time limit — отдаём понятную ошибку",
				"backend", backendID, "model", accum.model,
				"elapsed_sec", time.Since(accum.startedAt).Seconds(),
				"max_sec", maxWait.Seconds(),
				"chunks_processed", accum.chunksProcessed)
			keepalive.Stop()
			_, _ = w.Write(autoStreamErrorBody("auto_stream_timeout",
				fmt.Sprintf("exceeded %s while buffering", maxWait)))
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		}
		if maxBytes > 0 && accum.sizeBytes() > maxBytes {
			logger.Get().Errorw("R258: non-stream buffering exceeded size limit — отдаём понятную ошибку",
				"backend", backendID, "model", accum.model,
				"bytes", accum.sizeBytes(), "max_bytes", maxBytes,
				"chunks_processed", accum.chunksProcessed)
			keepalive.Stop()
			_, _ = w.Write(autoStreamErrorBody("auto_stream_too_large",
				fmt.Sprintf("response exceeded %d bytes while buffering", maxBytes)))
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		}

		line := scanner.Text()
		if line == "" || !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			break
		}
		accum.addChunk(payload)
		// R548: пришли данные — сбросить отсчёт тишины сторожа.
		//
		// R816: пока в чанках нет содержания, тишина — это prefill промпта, а не
		// зависший upstream (живой обрыв на ASTRA-I9: prefill 65k токенов при
		// 13/32 слоёв на GPU дольше 300 с — сторож рвал живую генерацию).
		if frameHasContentR816([]byte(payload)) {
			stallWatch.TouchContent()
		} else {
			stallWatch.Touch()
		}
	}

	if ev, ok := stallWatch.Fired(); ok {
		// R548: не «пустой ответ» и не общий scanner error, а прямое объяснение:
		// стрим молчал. Тело уже закрыл сторож, поэтому чтение разблокировалось.
		keepalive.Stop()
		logger.Get().Errorw("R548: upstream молчал дольше порога — отдаём понятную ошибку",
			"backend", backendID, "model", modelName,
			"stalled_sec", int(ev.stalled.Seconds()), "prefill", ev.prefill,
			"chunks_processed", accum.chunksProcessed)
		_, _ = w.Write(autoStreamErrorBody("auto_stream_stalled",
			fmt.Sprintf("upstream was silent for %s while buffering", ev.stalled.Round(time.Second))))
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	if err := scanner.Err(); err != nil {
		logger.Get().Errorw("Round 31 #1: scanner error",
			"backend", backendID, "error", err,
			"chunks_processed", accum.chunksProcessed)
		// R220 (2026-10-22): «ноль чанков» — это НЕ пустой ответ модели, а
		// оборванный апстрим (живой случай: узел раскладки умер посреди сессии —
		// воркер убит abort'ом RPC, поток кончился unexpected EOF). Раньше сюда
		// писали accum.toNonStreamResponse(false), и клиент получал HTTP 200 с
		// пустым content, пустым finish_reason и пустым id: ошибка выглядела как
		// успешный пустой ответ. Теперь отдаём явную ошибку.
		keepalive.Stop()
		body := accum.orEmptyUpstreamError(err)
		_, _ = w.Write(body)
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	// === Финальный чанк: формируем non-stream JSON ===
	if accum.isEmpty() {
		// Поток завершился без единого чанка с данными: та же ситуация, что выше.
		logger.Get().Errorw("Round 31 #1: upstream stream ended with no data — "+
			"отдаём ошибку вместо пустого 200",
			"backend", backendID, "model", accum.model)
		keepalive.Stop()
		_, _ = w.Write(accum.orWorkerStreamError())
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}
	// R261 (2026-10-28): если весь текст ответа ушёл в размышления, клиент
	// получал `content:""` — «ничего не пришло», хотя модель ответила. Правило то
	// же, что в стриме: объяснить причину, а не молчать. Вызывается ДО сборки
	// ответа, чтобы объяснение попало в content.
	accum.applyEmptyAnswerNotice()
	finalResp := accum.toNonStreamResponse(false)
	// R249 (2026-10-28): ремонт аргументов инструмента на СОБРАННОМ ответе.
	//
	// Живой дефект: стриминговый путь аргументы чинит (это видно по
	// delta.tool_calls), а auto-stream workaround собирал ответ здесь и раньше
	// отдавал аргументы как есть. Клиент получал
	// {"content":"{\"content\":...}"} без обязательного path и не мог применить
	// инструмент — «модель не редактирует файлы».
	finalResp = repairAssembledToolCalls(finalResp, clientReqBody)
	keepalive.Stop()
	// R765-fix: запомнить выданный ответ — без этой записи сверка следующего хода
	// на OpenAI-поверхности не с чем сравнивать (журнал остаётся пустым, и защита
	// молча не работает). Берём СОБРАННЫЕ content/tool_calls: отпечаток и длины,
	// без текста (R761).
	p.noteContextAccumulatedR765(r, accum.model, clientReqBody,
		accum.content.String(), accum.toolCalls)
	if _, err := w.Write(finalResp); err != nil {
		logger.Get().Errorw("Round 31 #1: failed to write final response",
			"backend", backendID, "error", err)
		return err
	}
	if flusher != nil {
		flusher.Flush()
	}
	logger.Get().Infow("Round 31 #1: workaround complete",
		"backend", backendID, "model", accum.model,
		"content_len", len(accum.content.String()),
		"reasoning_len", len(accum.reasoning.String()),
		"tool_calls_count", len(accum.toolCalls),
		"usage_present", accum.usage != nil,
		"elapsed_sec", time.Since(accum.startedAt).Seconds())
	return nil
}

// openAIStreamAccumulator — собирает SSE чанки от cppworker для финального
// non-stream OpenAI JSON.
type openAIStreamAccumulator struct {
	model           string
	created         int64
	role            string
	content         strings.Builder
	reasoning       strings.Builder
	toolCalls       []map[string]interface{}
	finishReason    string
	streamError     string
	usage           map[string]interface{}
	id              string
	object          string
	startedAt       time.Time
	chunksProcessed int
}

func newOpenAIStreamAccumulator(model string) *openAIStreamAccumulator {
	return &openAIStreamAccumulator{
		model:     model,
		created:   time.Now().Unix(),
		object:    "chat.completion",
		startedAt: time.Now(),
	}
}

func (a *openAIStreamAccumulator) addChunk(payload string) {
	a.chunksProcessed++
	var chunk map[string]interface{}
	if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
		return
	}
	// R909: воркер отдаёт explicit error-чанк при пустом выводе модели
	// (finish_reason=error + error="..."). Раньше поле терялось, и клиент
	// получал общий empty_upstream_stream без причины. Сохраняем текст, чтобы
	// финальный empty-путь отдал его как upstream_stream_error.
	if e, ok := chunk["error"].(string); ok && strings.TrimSpace(e) != "" {
		a.streamError = e
	}
	if v, ok := chunk["id"].(string); ok && a.id == "" {
		a.id = v
	}
	if v, ok := chunk["model"].(string); ok && a.model == "" {
		a.model = v
	}
	if v, ok := chunk["created"].(float64); ok && a.created == 0 {
		a.created = int64(v)
	}
	// R142 (2026-10-16): object собранного non-stream ответа — ВСЕГДА
	// "chat.completion". Раньше значение перезатиралось последним SSE-чанком
	// ("chat.completion.chunk"), и клиент получал НЕ-стриминговый ответ, помеченный
	// как стриминговый чанк. Строгие OpenAI-SDK выбирают разбор по object, так что
	// это не косметика. Апстрим в режиме auto-stream отвечает чанками всегда —
	// значит перезатирание срабатывало на каждом запросе.
	if v, ok := chunk["object"].(string); ok && !strings.HasSuffix(v, ".chunk") {
		a.object = v
	}
	if u, ok := chunk["usage"].(map[string]interface{}); ok {
		a.usage = u
	}
	choices, ok := chunk["choices"].([]interface{})
	if !ok || len(choices) == 0 {
		return
	}
	choice, ok := choices[0].(map[string]interface{})
	if !ok {
		return
	}
	if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
		a.finishReason = fr
	}
	delta, ok := choice["delta"].(map[string]interface{})
	if !ok {
		return
	}
	if r, ok := delta["role"].(string); ok && r != "" {
		a.role = r
	}
	if c, ok := delta["content"].(string); ok && c != "" {
		a.content.WriteString(c)
	}
	// Round 31 #1: reasoning content для reasoning моделей.
	// Пробрасываем в message.reasoning (Ollama-стиль) для Cline/OpenWebUI.
	if rc, ok := delta["reasoning_content"].(string); ok && rc != "" {
		a.reasoning.WriteString(rc)
	}
	if tc, ok := delta["tool_calls"].([]interface{}); ok && len(tc) > 0 {
		for _, rawTC := range tc {
			if tcMap, ok := rawTC.(map[string]interface{}); ok {
				a.toolCalls = append(a.toolCalls, tcMap)
			}
		}
	}
}

// isEmpty — был ли поток без данных (ни content, ни reasoning, ни tool_calls).
// Такое состояние означает оборванный апстрим либо explicit error-чанк, а не
// обычный ответ. R220-контракт сохраняем: пустой поток не отдаём как 200.
func (a *openAIStreamAccumulator) isEmpty() bool {
	return a.content.Len() == 0 && a.reasoning.Len() == 0 && len(a.toolCalls) == 0
}

// orEmptyUpstreamError — тело явной ошибки вместо пустого 200.
//
// R220 (2026-10-22). Живой случай: узел раскладки умер посреди сессии, воркер
// был убит abort'ом RPC, поток кончился «unexpected EOF» с 0 чанков. Балансер
// сформировал non-stream ответ из пустого аккумулятора: HTTP 200,
// message.content="", finish_reason="", id="" — клиент видел «успешный пустой
// ответ» и не мог отличить сбой инфраструктуры от пустого ответа модели.
func (a *openAIStreamAccumulator) orEmptyUpstreamError(cause error) []byte {
	msg := "upstream stream ended with no data: узел раскладки/воркер оборвал ответ до первого чанка. " +
		"Проверьте узел раскладки (rpc-server) и состояние воркера, повторите запрос"
	if cause != nil {
		msg += " (" + cause.Error() + ")"
	}
	body, _ := json.Marshal(map[string]interface{}{
		"error": map[string]interface{}{
			"message": msg,
			"type":    "upstream_error",
			"code":    "empty_upstream_stream",
		},
	})
	return body
}

// orWorkerStreamError — explicit error-чанк от воркера (например, пустой
// вывод модели) без потери его текста. Если воркер причину не назвал,
// возвращаем общий R220-ответ.
func (a *openAIStreamAccumulator) orWorkerStreamError() []byte {
	if a == nil || strings.TrimSpace(a.streamError) == "" {
		return a.orEmptyUpstreamError(nil)
	}
	body, _ := json.Marshal(map[string]interface{}{
		"error": map[string]interface{}{
			"message": a.streamError,
			"type":    "upstream_error",
			"code":    "upstream_stream_error",
		},
	})
	return body
}

// toNonStreamResponse — финальный OpenAI non-stream JSON.
func (a *openAIStreamAccumulator) toNonStreamResponse(fallback bool) []byte {
	role := a.role
	if role == "" {
		role = "assistant"
	}
	message := map[string]interface{}{
		"role":    role,
		"content": a.content.String(),
	}
	if a.reasoning.Len() > 0 {
		// R216 (2026-10-21): reasoning_content — поле OPENAI-поверхности, и
		// именно его читают клиенты /v1 (deepseek harness, OpenWebUI).
		//
		// Раньше здесь было только `reasoning` (имя Ollama-поверхности), и через
		// балансер размышления ИСЧЕЗАЛИ: живая проверка — прямой ответ воркера
		// содержит reasoning_content (171 символ), а тот же запрос через
		// балансер приходил с пустым reasoning. Клиент видел только ответ.
		// Отдаём оба имени: reasoning — совместимость с Ollama-клиентами.
		message["reasoning_content"] = a.reasoning.String()
		message["reasoning"] = a.reasoning.String()
	}
	if len(a.toolCalls) > 0 {
		message["tool_calls"] = a.toolCalls
	}
	resp := map[string]interface{}{
		"id":      a.id,
		"object":  a.object,
		"created": a.created,
		"model":   a.model,
		"choices": []map[string]interface{}{
			{
				"index":         0,
				"message":       message,
				"finish_reason": a.finishReason,
			},
		},
	}
	// R142 (2026-10-16): отдаём длительность инференса — так же, как её отдаёт
	// сам воркер в своём non-stream ответе (поле duration_ms).
	//
	// Живой дефект: через балансер поле терялось (в режиме auto-stream ответ
	// собирается из чанков, а у чанков его нет), и клиент считал tokens/s по
	// СВОИМ часам. В эти часы попадает всё, что балансер делал до и вокруг
	// инференса — очередь, ожидание перезагрузки модели (на стенде 65 с на
	// запросе во время reload), сеть. Отсюда «нереальный расчёт токенов/с»:
	// на одном и том же ответе цифра зависела от того, что происходило с
	// моделью, а не от скорости генерации.
	//
	// startedAt — момент ОТПРАВКИ апстрим-запроса (см. proxyRequestOpenAIStreamAsNonStream);
	// окно покрывает работу воркера над запросом, но не очередь и не ожидание слота
	// на самом балансере.
	if !a.startedAt.IsZero() {
		if ms := time.Since(a.startedAt).Milliseconds(); ms >= 0 {
			resp["duration_ms"] = ms
		}
	}
	if a.usage != nil {
		resp["usage"] = a.usage
	}
	body, _ := json.Marshal(resp)
	return body
}
