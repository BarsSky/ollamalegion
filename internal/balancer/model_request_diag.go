// model_request_diag.go — R910 (2026-12-18): наблюдаемость запросов к моделям
// без изменения их поведения.
//
// ЗАЧЕМ. Оператору нужно повторять проблемный запрос (OpenWebUI / Cline /
// OpenAI API) и видеть в диагностическом архиве не только итоговую загрузку, но
// и то, ЧТО именно прислал клиент: поля num_ctx/parallel/load-параметров,
// reasoning-поля (think, chat_template_kwargs, reasoning_effort), identity-
// заголовки и выбранный chat/user. Без этого снова приходится гадать, дошёл ли
// `think:false` до балансера и какой чат владеет моделью.
//
// ВАЖНО. Здесь только сбор фактов на входе и статуса на выходе. Ни один
// параметр здесь не меняет маршрутизацию/загрузку. Семантика (owner, resolver,
// R901) подключается отдельными этапами и дополняет эти же записи.
package balancer

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const modelRequestDiagRingCapR910 = 32

// diagFieldR910 — значение поля с явным признаком присутствия. Ноль/false
// могут быть осмысленными, поэтому пустое значение нельзя смешивать с «не
// прислали».
type diagFieldR910 struct {
	Present bool        `json:"present"`
	Value   interface{} `json:"value,omitempty"`
}

// modelRequestedDiagR910 — то, что клиент явно прислал в inference-запросе.
type modelRequestedDiagR910 struct {
	NumCtx       diagFieldR910 `json:"num_ctx"`
	Parallel     diagFieldR910 `json:"parallel"`
	BatchSize    diagFieldR910 `json:"batch_size"`
	GPULayers    diagFieldR910 `json:"gpu_layers"`
	KVCacheType  diagFieldR910 `json:"kv_cache_type"`
	FlashAttn    diagFieldR910 `json:"flash_attn"`
	UseMmap      diagFieldR910 `json:"use_mmap"`
	Advanced     diagFieldR910 `json:"advanced,omitempty"`
	ReasoningRaw diagFieldR910 `json:"think,omitempty"`
	ChatTemplate diagFieldR910 `json:"chat_template_kwargs,omitempty"`
	ReasoningEff diagFieldR910 `json:"reasoning_effort,omitempty"`
}

// modelIdentityDiagR910 — кандидаты идентичности, которые видит балансер.
// OwnerKey пока не является управлением: на этапе 0 это только факты для
// проверки реальных заголовков OpenWebUI/Cline.
type modelIdentityDiagR910 struct {
	ClientIP          string `json:"client_ip,omitempty"`
	ClientName        string `json:"client_name,omitempty"`
	ClientFingerprint string `json:"client_fingerprint,omitempty"`
	XClientID         string `json:"x_client_id,omitempty"`
	XClientIDPresent  bool   `json:"x_client_id_present"`
	UserID            string `json:"user_id,omitempty"`
	UserSource        string `json:"user_source,omitempty"`
	ChatID            string `json:"chat_id,omitempty"`
	ChatKey           string `json:"chat_key,omitempty"`
	ChatSource        string `json:"chat_source,omitempty"`
	ClientKey         string `json:"client_key,omitempty"`
	SessionKey        string `json:"session_key,omitempty"`
	SessionSource     string `json:"session_source,omitempty"`
	// R1218: canonical routing/ownership ID. SessionKey above remains the
	// admission/queue key and is intentionally distinct.
	ResolvedSessionID string `json:"resolved_session_id,omitempty"`
}

// modelReasoningDiagR910 — явный reasoning-сигнал запроса. EffectiveSource —
// то, что сработало бы по приоритету R778; фактический выбор worker'а (think
// поверх профиля/модели) остаётся в model/worker логах.
type modelReasoningDiagR910 struct {
	Think        diagFieldR910 `json:"think"`
	EnableThink  diagFieldR910 `json:"enable_thinking"`
	ReasoningEff diagFieldR910 `json:"reasoning_effort"`
	Effective    *bool         `json:"effective,omitempty"`
	Source       string        `json:"source,omitempty"`
}

// ModelRequestDiagR910 — одна запись кольца. Тексты сообщений/промпты не
// сохраняются: только имена полей, значения параметров, идентификаторы и
// итог маршрутизации.
type ModelRequestDiagR910 struct {
	RequestID    string                 `json:"request_id"`
	Time         time.Time              `json:"time"`
	Method       string                 `json:"method"`
	Path         string                 `json:"path"`
	Surface      string                 `json:"surface,omitempty"`
	Model        string                 `json:"model,omitempty"`
	Stream       bool                   `json:"stream"`
	Requested    modelRequestedDiagR910 `json:"requested"`
	Reasoning    modelReasoningDiagR910 `json:"reasoning"`
	Identity     modelIdentityDiagR910  `json:"identity"`
	Backend      string                 `json:"backend,omitempty"`
	Status       int                    `json:"status"`
	Stage        string                 `json:"stage,omitempty"`
	StageFinal   string                 `json:"stage_final,omitempty"`
	DurationMs   int64                  `json:"duration_ms"`
	Error        string                 `json:"error,omitempty"`
	Decision     string                 `json:"decision,omitempty"`
	LoadOrigin   string                 `json:"load_origin,omitempty"`
	Resolved     map[string]interface{} `json:"resolved,omitempty"`
	ResolvedFrom map[string]string      `json:"resolved_from,omitempty"`
	Owner        map[string]interface{} `json:"owner,omitempty"`
}

// modelRequestDiagCtxKey — держатель записи, создаваемый ДО request trace.
//
// Почему держатель, а не сама запись: finishTrace замыкает исходный r, тогда
// как parsed body появляется только после повторного WithContext. Указатель в
// контексте позволяет стартовой точке заполнить запись позже, а финишу — взять
// её из исходного контекста.
type modelRequestDiagCtxKey struct{}

type modelRequestDiagHolderR910 struct {
	mu sync.Mutex
	d  *ModelRequestDiagR910
}

func withModelRequestDiagHolderR910(r *http.Request) *http.Request {
	if r == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), modelRequestDiagCtxKey{}, &modelRequestDiagHolderR910{}))
}

func modelRequestDiagHolderFromContextR910(ctx context.Context) *modelRequestDiagHolderR910 {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(modelRequestDiagCtxKey{}).(*modelRequestDiagHolderR910)
	return h
}

func modelRequestDiagR910FromContext(ctx context.Context) *ModelRequestDiagR910 {
	h := modelRequestDiagHolderFromContextR910(ctx)
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.d
}

// modelRequestDiagRingR910 — кольцо последних записей. Пакетный объект, как и
// RecentFailuresR477: диагностика не должна расти вместе с числом Proxy в тестах.
var modelRequestDiagRingR910 = struct {
	mu    sync.Mutex
	items []ModelRequestDiagR910
}{}

// recordModelRequestDiagR910 сохраняет запись в кольце, обновляя её итог.
func recordModelRequestDiagR910(d *ModelRequestDiagR910) {
	upsertModelRequestDiagR910(d, false)
}

// updateModelRequestDiagR910 — заменить уже сохранённую на ingress запись тем
// же request_id (если tracing выключен, финиш не вызывается и остаётся
// ingress-снимок с request/identity-полями).
func updateModelRequestDiagR910(d *ModelRequestDiagR910) {
	upsertModelRequestDiagR910(d, true)
}

func upsertModelRequestDiagR910(d *ModelRequestDiagR910, replace bool) {
	if d == nil {
		return
	}
	cp := *d
	modelRequestDiagRingR910.mu.Lock()
	defer modelRequestDiagRingR910.mu.Unlock()
	if replace {
		for i := len(modelRequestDiagRingR910.items) - 1; i >= 0; i-- {
			if modelRequestDiagRingR910.items[i].RequestID == cp.RequestID {
				modelRequestDiagRingR910.items[i] = cp
				return
			}
		}
	}
	modelRequestDiagRingR910.items = append(modelRequestDiagRingR910.items, cp)
	if len(modelRequestDiagRingR910.items) > modelRequestDiagRingCapR910 {
		modelRequestDiagRingR910.items = modelRequestDiagRingR910.items[len(modelRequestDiagRingR910.items)-modelRequestDiagRingCapR910:]
	}
}

// ModelRequestDiagnosticsR910 — последние записи (не более limit) для
// /api/v1/diag/summary. Копия: потребитель не должен держать lock.
func ModelRequestDiagnosticsR910(limit int) []ModelRequestDiagR910 {
	if limit <= 0 {
		limit = 16
	}
	modelRequestDiagRingR910.mu.Lock()
	defer modelRequestDiagRingR910.mu.Unlock()
	n := len(modelRequestDiagRingR910.items)
	if n > limit {
		n = limit
	}
	out := make([]ModelRequestDiagR910, 0, n)
	if n > 0 {
		out = append(out, modelRequestDiagRingR910.items[len(modelRequestDiagRingR910.items)-n:]...)
	}
	return out
}

// ResetModelRequestDiagnosticsR910 — тестовая очистка кольца. В production не
// вызывается: диагностика должна переживать отдельные запросы.
func ResetModelRequestDiagnosticsR910() {
	modelRequestDiagRingR910.mu.Lock()
	modelRequestDiagRingR910.items = nil
	modelRequestDiagRingR910.mu.Unlock()
}

// newModelRequestDiagR910 собирает запись на входе, когда тело уже разобрано.
// Ничего не мутирует в запросе и не требует бэкенда.
func newModelRequestDiagR910(p *Proxy, r *http.Request, parsed *parsedRequest, rid string) *ModelRequestDiagR910 {
	if r == nil || parsed == nil {
		return nil
	}
	d := &ModelRequestDiagR910{
		RequestID: rid,
		Time:      time.Now().UTC(),
		Method:    r.Method,
		Path:      r.URL.Path,
		Surface:   diagSurfaceR910(r.URL.Path),
		Model:     parsed.Model,
		Stream:    parsed.Stream,
		Requested: diagRequestedR910(parsed.RawBody, parsed.NumCtx),
		Reasoning: diagReasoningR910(parsed.RawBody),
		Identity:  diagIdentityR910(p, r, parsed.RawBody),
	}
	return d
}

// captureModelRequestDiagR910 — хук ServeHTTP: запись создаётся только для
// POST с именем модели и корректным телом. Read-only/служебные запросы не
// засоряют кольцо.
func (p *Proxy) captureModelRequestDiagR910(r *http.Request, parsed *parsedRequest, rid string) *http.Request {
	if r == nil || parsed == nil || parsed.Model == "" || parsed.TooLarge || r.Method != http.MethodPost {
		return r
	}
	h := modelRequestDiagHolderFromContextR910(r.Context())
	if h == nil {
		return r
	}
	d := newModelRequestDiagR910(p, r, parsed, rid)
	if d == nil {
		return r
	}
	if chat, ok := chatIdentityFromContextR910(r.Context()); ok {
		d.Identity.ChatID = chat.ID
		d.Identity.ChatKey = chat.Key
		d.Identity.ChatSource = chat.Source
		d.Identity.ClientKey = chat.ClientKey
	}
	h.mu.Lock()
	h.d = d
	h.mu.Unlock()
	// R910: ingress-снимок сохраняется сразу. При LB_REQUEST_TRACE=off финиш
	// не вызывается, но request/identity/chat-поля уже есть в диагностике;
	// при включённой трассировке финиш заменит запись статусом/бэкендом.
	recordModelRequestDiagR910(d)
	return r
}

// finishModelRequestDiagR910 — финальные факты ответа. Вызывается из
// request trace (до записи в кольцо), поэтому код/бэкенд/стадия всегда есть.
func finishModelRequestDiagR910(r *http.Request, status int, backend, stage, stageFinal string, duration time.Duration) {
	d := modelRequestDiagR910FromContext(r.Context())
	if d == nil {
		return
	}
	d.Status = status
	d.Backend = backend
	d.Stage = stage
	d.StageFinal = stageFinal
	d.DurationMs = duration.Milliseconds()
	if id := requestIdentitySessionIDR1218(r); id != "" {
		d.Identity.ResolvedSessionID = id
	}
	if status >= http.StatusBadRequest {
		d.Error = "http " + strconv.Itoa(status)
	}
	updateModelRequestDiagR910(d)
}

func diagSurfaceR910(path string) string {
	p := strings.ToLower(path)
	switch {
	case strings.Contains(p, "/v1/"):
		return "openai"
	case strings.HasPrefix(p, "/api/"):
		return "ollama"
	default:
		return ""
	}
}

func diagRequestedR910(body []byte, numCtx int) modelRequestedDiagR910 {
	out := modelRequestedDiagR910{}
	if numCtx > 0 {
		out.NumCtx = diagFieldR910{Present: true, Value: numCtx}
	}
	fields := ExtractRequestLoadParams(body)
	if fields.Parallel != nil {
		out.Parallel = diagFieldR910{Present: true, Value: *fields.Parallel}
	}
	if fields.BatchSize != nil {
		out.BatchSize = diagFieldR910{Present: true, Value: *fields.BatchSize}
	}
	if fields.GPULayers != nil {
		out.GPULayers = diagFieldR910{Present: true, Value: *fields.GPULayers}
	}
	if fields.KVCacheType != nil {
		out.KVCacheType = diagFieldR910{Present: true, Value: *fields.KVCacheType}
	}
	if fields.FlashAttn != nil {
		out.FlashAttn = diagFieldR910{Present: true, Value: *fields.FlashAttn}
	}
	if fields.UseMmap != nil {
		out.UseMmap = diagFieldR910{Present: true, Value: *fields.UseMmap}
	}
	if fields.Advanced != nil && !fields.Advanced.IsZero() {
		out.Advanced = diagFieldR910{Present: true, Value: fields.Advanced}
	}
	// Сырые reasoning-поля сохраняем отдельно от нормализованного вывода:
	// диагностика должна показывать, что именно прислал клиент.
	if body != nil {
		var root map[string]json.RawMessage
		if json.Unmarshal(body, &root) == nil {
			if raw, ok := root["think"]; ok && len(bytes.TrimSpace(raw)) > 0 {
				out.ReasoningRaw = diagRawFieldR910(raw)
			}
			if raw, ok := root["chat_template_kwargs"]; ok && len(bytes.TrimSpace(raw)) > 0 {
				out.ChatTemplate = diagRawFieldR910(raw)
			}
			if raw, ok := root["reasoning_effort"]; ok && len(bytes.TrimSpace(raw)) > 0 {
				out.ReasoningEff = diagRawFieldR910(raw)
			}
		}
	}
	return out
}

func diagRawFieldR910(raw json.RawMessage) diagFieldR910 {
	var v interface{}
	if json.Unmarshal(raw, &v) == nil {
		return diagFieldR910{Present: true, Value: v}
	}
	return diagFieldR910{Present: true, Value: strings.TrimSpace(string(raw))}
}

// diagReasoningR910 сохраняет сырые reasoning-поля запроса и вычисляет
// кандидата тем же разбором, что и владелец модели. Фактический worker-режим
// (после профиля/env/owner-default) остаётся в worker-диагностике; здесь —
// только явный сигнал запроса, чтобы не выдавать его за итоговое состояние.
func diagReasoningR910(body []byte) modelReasoningDiagR910 {
	out := modelReasoningDiagR910{}
	if len(body) == 0 {
		return out
	}
	var req struct {
		Think              json.RawMessage `json:"think"`
		ChatTemplateKwargs json.RawMessage `json:"chat_template_kwargs"`
		ReasoningEffort    json.RawMessage `json:"reasoning_effort"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return out
	}
	if len(bytes.TrimSpace(req.Think)) > 0 {
		out.Think = diagRawFieldR910(req.Think)
	}
	if len(bytes.TrimSpace(req.ChatTemplateKwargs)) > 0 {
		out.EnableThink = diagRawFieldR910(req.ChatTemplateKwargs)
	}
	if len(bytes.TrimSpace(req.ReasoningEffort)) > 0 {
		out.ReasoningEff = diagRawFieldR910(req.ReasoningEffort)
	}
	if v, src := clientReasoningR910(body, "openai"); v != nil {
		out.Effective = v
		out.Source = src
	}
	return out
}

func diagIdentityR910(p *Proxy, r *http.Request, body []byte) modelIdentityDiagR910 {
	if r == nil {
		return modelIdentityDiagR910{}
	}
	out := modelIdentityDiagR910{
		ClientIP:   traceClientAddrR476(r),
		ClientName: p.getClientName(r),
		SessionKey: RequestSessionKey(r, body),
	}
	out.SessionSource = SessionIdentitySource(out.SessionKey)
	if p != nil {
		out.ClientFingerprint = p.getClientFingerprint(r)
	}
	if _, v := firstIdentityHeaderR378(r, identityClientHeadersR378); v != "" {
		out.XClientID = v
		out.XClientIDPresent = true
	}
	// user/chat из существующего единого разбора тела/заголовков. requestBodyIdentity
	// читает r.Body, но parseRequestBody уже восстановил body; заголовки быстрее.
	if name, u := firstIdentityHeaderR378(r, identityUserHeadersR378); u != "" {
		out.UserID = u
		out.UserSource = "header:" + name
	}
	if _, c := firstIdentityHeaderR378(r, identityChatHeadersR378); c != "" {
		out.ChatID = c
	}
	if out.UserID == "" || out.ChatID == "" {
		u, c := requestBodyIdentity(r)
		if out.UserID == "" && u != "" {
			out.UserID = u
			out.UserSource = "body"
		}
		if out.ChatID == "" && c != "" {
			out.ChatID = c
		}
	}
	if out.ChatID == "" {
		out.ChatID = extractChatIDFromBody(r)
	}
	return out
}
