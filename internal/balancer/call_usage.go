package balancer

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// call_usage.go — R1123: наблюдаемость затрат на уровне вызова, сессии и
// клиента. Балансер не хранит текст промпта/ответа: только счётчики токенов,
// слот, время, статус и (если клиент явно передал) родительскую сессию.
//
// Источники чисел:
//   - initial "estimate" — быстрая оценка ExtractRequestMeta на входе;
//   - "tokenizer" — точный подсчёт preflight (LB_PREFLIGHT_EXACT_TOKENS);
//   - "worker" — факт из usage / prompt_eval_count ответа воркера.
//
// Пер-запросное состояние живёт в inflightRegistry (activeRequestList и
// recentCalls); накопленные суммы — в usageByClient/usageBySession. Всё это
// только память процесса: рестарт балансера очищает историю, а сессии/чаты со
// временем исчезают, как и раньше.

const (
	// parentSessionHeaderR1123 — необязательный явный заголовок родительской
	// сессии (например, от DSH-плагина). Без него spawn-подагент остаётся
	// отдельной сессией без известного родителя; fork-подагент разделяет
	// sessionID с родителем и потому виден под тем же id.
	parentSessionHeaderR1123 = "X-OllamaLegion-Parent-Session"
	parentSessionAltHeader   = "X-Parent-Session-ID"

	maxUsageEntriesR1123 = 2048
)

func parentSessionIDFromRequestR1123(r *http.Request) string {
	if r == nil {
		return ""
	}
	for _, name := range []string{parentSessionHeaderR1123, parentSessionAltHeader} {
		if v := strings.TrimSpace(r.Header.Get(name)); v != "" {
			return v
		}
	}
	return ""
}

// promptEstimateTokensR1123 — быстрая (без tokenizer) оценка размера промпта
// для активной строки Monitor. Использует calibratedEstimateOnly (R302), чтобы
// не обходить калибровку и не создавать лишнюю pending-запись до preflight.
// Точное значение заменит preflight/worker.
func (p *Proxy) promptEstimateTokensR1123(body []byte, path string) (int64, string) {
	if p == nil || len(body) == 0 {
		return 0, ""
	}
	tokens := p.calibratedEstimateOnly(body, path)
	if tokens <= 0 {
		return 0, ""
	}
	return int64(tokens), "estimate"
}

// primePromptEstimateR1123 — поставить стартовую оценку в активный вызов.
func (p *Proxy) primePromptEstimateR1123(r *http.Request, body []byte, path string) {
	if p == nil || r == nil || len(body) == 0 {
		return
	}
	if tokens, source := p.promptEstimateTokensR1123(body, path); tokens > 0 {
		inflightSetPromptTokensFromCtxR1123(r.Context(), tokens, source)
	}
}

// observePromptMetaR1123 — обновить активный вызов точной/калиброванной
// оценкой из preflight. Если запрос не зарегистрирован (read-only/тест), no-op.
func (p *Proxy) observePromptMetaR1123(ctx context.Context, meta *RequestMeta) {
	if p == nil || meta == nil || meta.EstimatedPromptTokens <= 0 || ctx == nil {
		return
	}
	source := meta.PromptTokensSource
	if source == "" {
		source = "estimate"
	}
	inflightSetPromptTokensFromCtxR1123(ctx, int64(meta.EstimatedPromptTokens), source)
}

// recordTokenUsageForRequestR1123 — записать usage и в per-model агрегат, и в
// активный вызов (если он есть). request_id пуст у старых/internal вызовов —
// тогда работает только прежний per-model учёт.
func (p *Proxy) recordTokenUsageForRequestR1123(requestID, model string, promptTokens, completionTokens int64) {
	if p == nil {
		return
	}
	p.recordTokenUsage(model, promptTokens, completionTokens)
	if requestID != "" && p.inflight != nil {
		p.inflight.SetUsageR1123(requestID, promptTokens, completionTokens)
	}
}

// requestIDFromUpstreamResponseR1123 — достать id из upstream-запроса/ответа:
// контекст первичен, заголовок — fallback для тестовых/внутренних клиентов.
func requestIDFromUpstreamResponseR1123(resp *http.Response) string {
	if resp == nil || resp.Request == nil {
		return ""
	}
	if id := RequestIDFromContext(resp.Request.Context()); id != "" {
		return id
	}
	return resp.Request.Header.Get(requestIDHeader)
}

// finishInflightRequestR1123 — завершающий defer serveHTTP: слот, recentCalls и
// накопительные суммы по клиенту/сессии.
func (p *Proxy) finishInflightRequestR1123(requestID string) {
	if p == nil || p.inflight == nil || requestID == "" {
		return
	}
	rec, ok := p.inflight.FinishAndSnapshotR1123(requestID, p.slotAssignmentsR1113())
	if !ok {
		return
	}
	p.recordCompletedCallUsageR1123(rec)
}

func (p *Proxy) recordCompletedCallUsageR1123(rec types.InflightRequest) {
	if p == nil {
		return
	}
	p.usageMu.Lock()
	defer p.usageMu.Unlock()
	p.ensureUsageMapsLockedR1123()
	now := time.Now()
	if rec.FinishedAt != nil && !rec.FinishedAt.IsZero() {
		now = *rec.FinishedAt
	}
	// В cost-агрегаты попадают только успешные вызовы: 413/4xx/5xx — это
	// попытка, её видно в recentCalls, но потребление токенов не состоялось.
	success := rec.Status == 0 || rec.Status < http.StatusBadRequest
	update := func(m map[string]*types.UsageTotals, key, kind string) {
		if key == "" {
			return
		}
		u, ok := m[key]
		if !ok {
			if len(m) >= maxUsageEntriesR1123 {
				evictOldestUsageR1123(m)
			}
			u = &types.UsageTotals{Key: key, Kind: kind}
			m[key] = u
		}
		if kind == "client" {
			u.ClientKey = rec.ClientKey
			u.ClientName = rec.ClientName
			u.ClientIP = rec.ClientIP
		} else {
			u.SessionID = rec.SessionID
			u.ParentSessionID = rec.ParentSessionID
			u.ChatID = rec.ChatID
			u.ClientKey = rec.ClientKey
			u.ClientName = rec.ClientName
			u.ClientIP = rec.ClientIP
		}
		u.Model = rec.Model
		u.Requests++
		if success {
			u.PromptTokens += rec.PromptTokens
			u.CompletionTokens += rec.CompletionTokens
			u.TotalTokens += rec.PromptTokens + rec.CompletionTokens
		}
		u.LastSeen = now
	}
	clientKey := rec.ClientKey
	if clientKey == "" {
		clientKey = strings.TrimSpace(rec.ClientName) + "|" + strings.TrimSpace(rec.ClientIP)
		if clientKey == "|" {
			clientKey = ""
		}
	}
	update(p.usageByClient, clientKey, "client")
	if rec.SessionID != "" {
		update(p.usageBySession, rec.SessionID, "session")
	}
}

func (p *Proxy) ensureUsageMapsLockedR1123() {
	if p.usageByClient == nil {
		p.usageByClient = make(map[string]*types.UsageTotals)
	}
	if p.usageBySession == nil {
		p.usageBySession = make(map[string]*types.UsageTotals)
	}
}

func evictOldestUsageR1123(m map[string]*types.UsageTotals) {
	var oldestKey string
	var oldest time.Time
	for k, v := range m {
		if oldestKey == "" || v.LastSeen.Before(oldest) {
			oldestKey, oldest = k, v.LastSeen
		}
	}
	if oldestKey != "" {
		delete(m, oldestKey)
	}
}

// GetRecentCallsR1123 — последние завершённые вызовы (до maxRecentCallsR1123).
func (p *Proxy) GetRecentCallsR1123() []types.InflightRequest {
	if p == nil || p.inflight == nil {
		return nil
	}
	return p.inflight.RecentSnapshotR1123()
}

// GetUsageTotalsR1123 — накопленные суммы по клиентам и сессиям (сортировка по
// общему числу токенов, затем по ключу — стабильная выдача Monitor).
func (p *Proxy) GetUsageTotalsR1123() (clients, sessions []types.UsageTotals) {
	if p == nil {
		return nil, nil
	}
	p.usageMu.RLock()
	for _, v := range p.usageByClient {
		clients = append(clients, *v)
	}
	for _, v := range p.usageBySession {
		sessions = append(sessions, *v)
	}
	p.usageMu.RUnlock()
	sortUsageTotalsR1123(clients)
	sortUsageTotalsR1123(sessions)
	return clients, sessions
}

func sortUsageTotalsR1123(in []types.UsageTotals) {
	sort.Slice(in, func(i, j int) bool {
		if in[i].TotalTokens != in[j].TotalTokens {
			return in[i].TotalTokens > in[j].TotalTokens
		}
		if in[i].PromptTokens != in[j].PromptTokens {
			return in[i].PromptTokens > in[j].PromptTokens
		}
		return in[i].Key < in[j].Key
	})
}
