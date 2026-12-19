package balancer

// context_optimizer_summary.go — C2: asynchronous compaction summary.
//
// Контракт:
//   - сводка НИКОГДА не выполняется в синхронном пути ответа клиенту;
//   - это прямой HTTP-вызов к выбранному cppworker (same_backend или
//     dedicated), а не self-proxy через балансер: поэтому нет рекурсии в
//     оптимизатор, guard и трекер повторов;
//   - в логах/диагностике только коды/числа, без текста переписки и сводки;
//   - dedicated выбирается по Backend.Labels (optimizer), здоровью и загруженной
//     модели; при недоступности — fallback на backend запроса с событием.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/tokencount"
	"ollama-loadbalancer/pkg/types"
)

const (
	contextOptSummaryReserveTokens = 128
	contextOptSummaryHTTPTimeout   = 5 * time.Minute
	contextOptSummaryMaxBodyBytes  = 2 << 20
	contextOptSummaryMinOutTokens  = 32
	contextOptSummaryWindowDefault = 4096
)

// Английская инструкция: живой локальный Qwen3-4B-Instruct-2507 на русской
// инструкции возвращал пустой content (completion_tokens=0), хотя на английской
// той же модели — нормальную сводку. Язык фрагмента сохраняется просьбой
// «use the language of the excerpt»; это не влияет на язык UI/справки.
const contextOptSummarySystemPrompt = "You compress conversation context. Summarize this " +
	"conversation excerpt briefly and factually. Preserve facts, decisions, names, " +
	"identifiers, agreements and open questions; do not invent details. Use the " +
	"language of the excerpt. Return only the summary text, with no preamble."

// contextOptSummaryTarget — выбранный исполнитель сводки.
type contextOptSummaryTarget struct {
	backendID string
	model     string
	token     string
	baseURL   string
	window    int
	executor  string
}

func contextOptHasOptimizerLabel(labels []string) bool {
	for _, label := range labels {
		switch strings.ToLower(strings.TrimSpace(label)) {
		case "optimizer", "purpose:optimizer", "role:optimizer":
			return true
		}
	}
	return false
}

func contextOptLoadedModelPresent(names []string, model string) bool {
	model = strings.TrimSpace(model)
	for _, name := range names {
		if strings.EqualFold(strings.TrimSpace(name), model) {
			return true
		}
	}
	return false
}

// contextOptBackendWindow — окно для бюджета сводки. 0 в конфиге означает
// «взять у выбранного бэкенда/модели». Если поллер ещё не сообщил окно, берём
// безопасный дефолт, чтобы не отправить заведомо переполненный запрос.
func (p *Proxy) contextOptBackendWindow(cfg contextopt.Config, backendID, model string) int {
	if cfg.Window > 0 {
		return cfg.Window
	}
	if p != nil {
		if w := p.loadedPerSeqNCtx(backendID, model); w > 0 {
			return w
		}
		if w := p.loadedWindowNCtx(backendID, model); w > 0 {
			return w
		}
	}
	return contextOptSummaryWindowDefault
}

// contextOptSameSummaryWindow — для same_backend/fallback берём фактическое
// окно запроса (если оно известно), даже если в конфиге задано окно dedicated.
// Ошибка в сторону меньшего окна безопаснее переполнения сводчика.
func (p *Proxy) contextOptSameSummaryWindow(cfg contextopt.Config, backendID, model string) int {
	loaded := 0
	if p != nil {
		if w := p.loadedPerSeqNCtx(backendID, model); w > 0 {
			loaded = w
		} else if w := p.loadedWindowNCtx(backendID, model); w > 0 {
			loaded = w
		}
	}
	if loaded > 0 {
		if cfg.Window > 0 && cfg.Window < loaded {
			return cfg.Window
		}
		return loaded
	}
	if cfg.Window > 0 {
		return cfg.Window
	}
	return contextOptSummaryWindowDefault
}

func (p *Proxy) contextOptSameSummaryTarget(requestBackendID, requestModel string, cfg contextopt.Config) (contextOptSummaryTarget, bool) {
	if p == nil || strings.TrimSpace(requestBackendID) == "" || strings.TrimSpace(requestModel) == "" {
		return contextOptSummaryTarget{}, false
	}
	b, ok := p.GetBackendSnapshot(requestBackendID)
	if !ok || b == nil || p.backendDisabled(requestBackendID) || b.Status != types.StatusHealthy || !p.isLlamaCppBackend(b) {
		return contextOptSummaryTarget{}, false
	}
	return contextOptSummaryTarget{
		backendID: requestBackendID,
		model:     requestModel,
		token:     b.CppWorkerApiToken,
		baseURL:   p.getBackendBaseURL(b),
		window:    p.contextOptSameSummaryWindow(cfg, requestBackendID, requestModel),
		executor:  "same_backend",
	}, true
}

// contextOptDedicatedUnavailableReason — код причины, почему dedicated нельзя
// использовать. Пустая строка = доступен.
func (p *Proxy) contextOptDedicatedUnavailableReason(cfg contextopt.Config) string {
	if p == nil {
		return "no_proxy"
	}
	b, ok := p.GetBackendSnapshot(cfg.Backend)
	if !ok || b == nil {
		return "backend_not_found"
	}
	if p.backendDisabled(cfg.Backend) {
		return "backend_disabled"
	}
	if b.Status != types.StatusHealthy {
		return "backend_unhealthy"
	}
	if !p.isLlamaCppBackend(b) {
		return "backend_not_openai_compatible"
	}
	if !contextOptHasOptimizerLabel(b.Labels) {
		return "backend_label_missing"
	}
	if !contextOptLoadedModelPresent(p.LoadedModelNames(cfg.Backend), cfg.Model) {
		return "model_not_loaded"
	}
	return ""
}

// resolveContextOptSummaryTarget выбирает исполнителя: dedicated по метке
// optimizer и загруженной модели, иначе same_backend запроса. Второе значение —
// код fallback (пустой, если dedicated не требовался или использован).
func (p *Proxy) resolveContextOptSummaryTarget(requestBackendID, requestModel string, cfg contextopt.Config) (contextOptSummaryTarget, string, bool) {
	if cfg.Executor == contextopt.ExecutorDedicated {
		if reason := p.contextOptDedicatedUnavailableReason(cfg); reason == "" {
			b, _ := p.GetBackendSnapshot(cfg.Backend)
			return contextOptSummaryTarget{
				backendID: cfg.Backend,
				model:     cfg.Model,
				token:     b.CppWorkerApiToken,
				baseURL:   p.getBackendBaseURL(b),
				window:    p.contextOptBackendWindow(cfg, cfg.Backend, cfg.Model),
				executor:  "dedicated",
			}, "", true
		} else {
			if same, ok := p.contextOptSameSummaryTarget(requestBackendID, requestModel, cfg); ok {
				return same, reason, true
			}
			return contextOptSummaryTarget{}, reason, false
		}
	}
	same, ok := p.contextOptSameSummaryTarget(requestBackendID, requestModel, cfg)
	return same, "", ok
}

func contextOptSummaryRequestBody(model, transcript string, maxTokens int) ([]byte, error) {
	if maxTokens < 1 {
		maxTokens = 1
	}
	body := map[string]interface{}{
		"model":       model,
		"stream":      false,
		"temperature": 0.2,
		"max_tokens":  maxTokens,
		"messages": []map[string]string{
			{"role": "system", "content": contextOptSummarySystemPrompt},
			{"role": "user", "content": transcript},
		},
	}
	return json.Marshal(body)
}

// contextOptSummaryTranscript — читаемое представление выброшенных сообщений.
// Это только вход для модели-сводчика; в диагностику/логи не попадает.
func contextOptSummaryTranscript(messages []json.RawMessage) string {
	var b strings.Builder
	for _, raw := range messages {
		var doc struct {
			Role       string          `json:"role"`
			Name       string          `json:"name"`
			Content    json.RawMessage `json:"content"`
			ToolCalls  json.RawMessage `json:"tool_calls"`
			ToolCallID string          `json:"tool_call_id"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		role := strings.TrimSpace(doc.Role)
		if role == "" {
			role = "message"
		}
		b.WriteString("[" + role)
		if doc.Name != "" {
			b.WriteString(" " + doc.Name)
		}
		if doc.ToolCallID != "" {
			b.WriteString(" tool_call_id=" + doc.ToolCallID)
		}
		b.WriteString("]\n")
		b.WriteString(contextOptContentText(doc.Content))
		if len(bytes.TrimSpace(doc.ToolCalls)) > 0 && string(bytes.TrimSpace(doc.ToolCalls)) != "null" {
			b.WriteString("\ntool_calls: ")
			b.Write(bytes.TrimSpace(doc.ToolCalls))
		}
		b.WriteString("\n\n")
	}
	return strings.TrimSpace(b.String())
}

func contextOptContentText(raw json.RawMessage) string {
	if len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(p.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return string(bytes.TrimSpace(raw))
}

// shrinkContextOptTranscript уменьшает вход сводки, сохраняя начало и конец.
// Это вынужденная мера для слишком большого выброшенного куска; полная история
// остаётся у клиента.
func shrinkContextOptTranscript(s string) string {
	runes := []rune(s)
	if len(runes) <= 64 {
		return ""
	}
	keep := len(runes) * 85 / 100
	head := keep / 2
	tail := keep - head
	const note = "\n…[balancer: summary input truncated to fit executor window]…\n"
	return string(runes[:head]) + note + string(runes[len(runes)-tail:])
}

// contextOptSummarize выполняет один прямой вызов выбранного исполнителя.
// Возвращает готовую строку (с обязательной шапкой) либо код ошибки.
func (p *Proxy) contextOptSummarize(cfg contextopt.Config, target contextOptSummaryTarget, dropped []json.RawMessage,
	messagesRemoved, toolOutputsTrimmed int) (text string, inputTokens, outputTokens int, errCode string) {
	fullTranscript := contextOptSummaryTranscript(dropped)
	if fullTranscript == "" {
		return "", 0, 0, "summary_empty_input"
	}
	sourceTokens := tokencount.EstimateBytes([]byte(fullTranscript))
	desiredOut := contextopt.SummaryBudgetTokens(sourceTokens, cfg.KeepRelevancePct)
	if desiredOut < 1 {
		return "", 0, 0, "summary_budget_zero"
	}
	window := target.window
	if window <= 0 {
		window = contextOptSummaryWindowDefault
	}
	transcript := fullTranscript
	maxOut := desiredOut
	var reqBody []byte
	for {
		var err error
		reqBody, err = contextOptSummaryRequestBody(target.model, transcript, maxOut)
		if err != nil {
			return "", 0, 0, "summary_request_build"
		}
		inTokens := tokencount.EstimateBytes(reqBody)
		if inTokens+maxOut+contextOptSummaryReserveTokens <= window {
			inputTokens = inTokens
			break
		}
		shrunk := shrinkContextOptTranscript(transcript)
		if shrunk != transcript {
			transcript = shrunk
			continue
		}
		// Вход уже пуст/минимален — уменьшаем только бюджет вывода.
		allowed := window - inTokens - contextOptSummaryReserveTokens
		if allowed < contextOptSummaryMinOutTokens {
			return "", inTokens, 0, "summary_window_too_small"
		}
		if allowed >= maxOut {
			return "", inTokens, 0, "summary_window_too_small"
		}
		maxOut = allowed
	}
	if len(reqBody) == 0 {
		return "", 0, 0, "summary_request_build"
	}
	url := strings.TrimRight(target.baseURL, "/") + "/v1/chat/completions"
	ctx, cancel := context.WithTimeout(context.Background(), contextOptSummaryHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
	if err != nil {
		return "", inputTokens, 0, "summary_request_build"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Balancer-Internal", "contextopt-summary")
	if target.token != "" {
		req.Header.Set("X-API-Token", target.token)
		req.Header.Set("Authorization", "Bearer "+target.token)
	}
	client := &http.Client{Timeout: contextOptSummaryHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", inputTokens, 0, "summary_transport_error"
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, contextOptSummaryMaxBodyBytes))
	if err != nil {
		return "", inputTokens, 0, "summary_read_error"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", inputTokens, 0, fmt.Sprintf("summary_http_%d", resp.StatusCode)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", inputTokens, 0, "summary_bad_response"
	}
	if len(parsed.Choices) == 0 {
		return "", inputTokens, 0, "summary_empty_choices"
	}
	content := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if content == "" {
		return "", inputTokens, 0, "summary_empty"
	}
	if parsed.Usage.PromptTokens > 0 {
		inputTokens = parsed.Usage.PromptTokens
	}
	if parsed.Usage.CompletionTokens > 0 {
		outputTokens = parsed.Usage.CompletionTokens
	} else {
		outputTokens = tokencount.EstimateBytes([]byte(content))
	}
	header := contextopt.SummaryHeader(messagesRemoved, toolOutputsTrimmed)
	return header + "\n" + content, inputTokens, outputTokens, ""
}

// startContextOptSummary запускает фоновую сводку и резервирует состояние
// pending в памяти сессии. Возвращает true, если задача реально поставлена.
func (p *Proxy) startContextOptSummary(store *contextopt.Store, sessionKey, hash string, cfg contextopt.Config,
	requestBackendID, requestModel string, dropped []json.RawMessage, messagesRemoved, toolOutputsTrimmed int,
	requestDone context.Context) bool {
	if store == nil || sessionKey == "" || hash == "" || len(dropped) == 0 {
		return false
	}
	target, fallbackReason, ok := p.resolveContextOptSummaryTarget(requestBackendID, requestModel, cfg)
	if !ok {
		logger.Get().Debugw("contextopt: summary target unavailable",
			"fallback", fallbackReason, "request_backend", requestBackendID, "request_model", requestModel)
		return false
	}
	meta := contextopt.SummaryMeta{
		Executor: target.executor,
		Backend:  target.backendID,
		Model:    target.model,
		Messages: messagesRemoved,
	}
	if !store.SessionMarkSummaryPending(sessionKey, hash, meta) {
		return false
	}
	if fallbackReason != "" {
		contextopt.RecordSummaryFallback(fallbackReason)
		logger.Get().Debugw("contextopt: summary fell back to same_backend",
			"reason", fallbackReason, "backend", target.backendID, "model", target.model)
	}
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				store.SessionFailSummary(sessionKey, hash, "summary_panic")
				contextopt.RecordSummaryCall(false, 0, 0, 0, "summary_panic")
				logger.Get().Debugw("contextopt: summary panic recovered", "session", contextopt.SessionPublicID(sessionKey))
			}
		}()
		// Ждём завершения текущего HTTP-запроса: при same_backend фоновая
		// сводка не должна отбирать слот у ответа клиенту. requestDone==nil —
		// прямой unit-вызов; стартуем сразу.
		if requestDone != nil {
			<-requestDone.Done()
		}
		start := time.Now()
		text, inTok, outTok, code := p.contextOptSummarize(cfg, target, dropped, messagesRemoved, toolOutputsTrimmed)
		if code != "" {
			store.SessionFailSummary(sessionKey, hash, code)
			contextopt.RecordSummaryCall(false, inTok, outTok, time.Since(start), code)
			logger.Get().Debugw("contextopt: summary failed",
				"code", code, "executor", target.executor, "backend", target.backendID, "model", target.model)
			return
		}
		stored := store.SessionSetSummary(sessionKey, hash, text, contextopt.SummaryMeta{
			Executor:     target.executor,
			Backend:      target.backendID,
			Model:        target.model,
			Messages:     messagesRemoved,
			InputTokens:  inTok,
			OutputTokens: outTok,
			DurationMs:   time.Since(start).Milliseconds(),
		})
		contextopt.RecordSummaryCall(true, inTok, outTok, time.Since(start), "")
		logger.Get().Debugw("contextopt: summary ready",
			"executor", target.executor, "backend", target.backendID, "model", target.model,
			"stored", stored, "messages", messagesRemoved, "input_tokens", inTok, "output_tokens", outTok)
	}()
	return true
}
