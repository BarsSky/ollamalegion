// inflight.go — R1108: единый реестр живых inference-запросов.
//
// ЗАЧЕМ. До R1108 активность запроса была размазана между тремя слоями:
// recentClients (IP+clientName, TTL 60s), SessionManager.HasActiveStream
// (только SSE, TTL 5m) и метриками агента. Non-stream запрос не считался
// активным: сессия удалялась через 5 минут, клиент исчезал из recentClients,
// хотя upstream ещё работал и ответ клиенту приходил полностью.
//
// Здесь один объект на запрос. Он создаётся в serveHTTP для inference-запроса,
// обновляется по stage/сессии/чату и снимается в defer. Сессии, recentClients,
// монитор и shutdown читают этот снимок, а не гадают по трём разным TTL.
package balancer

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/types"
)

type inflightRegistry struct {
	mu        sync.RWMutex
	byID      map[string]*types.InflightRequest
	recent    []types.InflightRequest
	maxRecent int
}

const maxRecentCallsR1123 = 128

type inflightClientActivity struct {
	Requests     int
	Streams      int
	ClientName   string
	ClientIP     string
	UserAgent    string
	Model        string
	LastActivity time.Time
}

func newInflightRegistry() *inflightRegistry {
	return &inflightRegistry{byID: make(map[string]*types.InflightRequest), maxRecent: maxRecentCallsR1123}
}

func (r *inflightRegistry) Begin(rec types.InflightRequest) {
	if r == nil || rec.RequestID == "" {
		return
	}
	now := time.Now()
	if rec.StartedAt.IsZero() {
		rec.StartedAt = now
	}
	rec.LastActivity = now
	if rec.Phase == "" {
		rec.Phase = stageSelectR477
	}
	if r.byID == nil {
		r.byID = make(map[string]*types.InflightRequest)
	}
	r.mu.Lock()
	r.byID[rec.RequestID] = &rec
	r.mu.Unlock()
}

func (r *inflightRegistry) Finish(requestID string) {
	if r == nil || requestID == "" {
		return
	}
	r.mu.Lock()
	delete(r.byID, requestID)
	r.mu.Unlock()
}

// FinishAndSnapshotR1123 — завершить запрос, зафиксировать последний известный
// слот и положить копию в ограниченную ленту recentCalls. Именно эта запись
// показывает уже завершённые вызовы с prompt/completion tokens в Monitor.
func (r *inflightRegistry) FinishAndSnapshotR1123(requestID string, assignments []types.SlotAssignment) (types.InflightRequest, bool) {
	if r == nil || requestID == "" {
		return types.InflightRequest{}, false
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.byID[requestID]
	if rec == nil {
		return types.InflightRequest{}, false
	}
	if slot := findSlotAssignmentR1123(assignments, rec.RequestID, rec.SessionID); slot != nil {
		rec.Slot = slot
	}
	rec.FinishedAt = &now
	if !rec.StartedAt.IsZero() {
		rec.DurationMs = now.Sub(rec.StartedAt).Milliseconds()
	}
	copyRec := *rec
	delete(r.byID, requestID)
	if r.maxRecent <= 0 {
		r.maxRecent = maxRecentCallsR1123
	}
	r.recent = append(r.recent, copyRec)
	if len(r.recent) > r.maxRecent {
		r.recent = append([]types.InflightRequest(nil), r.recent[len(r.recent)-r.maxRecent:]...)
	}
	return copyRec, true
}

// RecentSnapshotR1123 — копии recentCalls, от старых к новым.
func (r *inflightRegistry) RecentSnapshotR1123() []types.InflightRequest {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]types.InflightRequest, len(r.recent))
	copy(out, r.recent)
	return out
}

// findSlotAssignmentR1123 — назначение слота конкретному запросу. Сначала по
// request_id; совпадение только по session — fallback для старых воркеров, у
// которых request_id в ActiveSlots отсутствовал.
func findSlotAssignmentR1123(assignments []types.SlotAssignment, requestID, sessionID string) *types.SlotAssignment {
	var bySession *types.SlotAssignment
	sessionMatches := 0
	for i := range assignments {
		a := assignments[i]
		if requestID != "" && a.RequestID == requestID {
			c := a
			return &c
		}
		if sessionID != "" && a.SessionID == sessionID {
			sessionMatches++
			c := a
			bySession = &c
		}
	}
	// Fallback по сессии допустим только когда в ней ровно один активный слот:
	// иначе приписать вызов к чужому slot нельзя (лучше пусто, чем неверно).
	if sessionMatches == 1 {
		return bySession
	}
	return nil
}

func (r *inflightRegistry) SetSession(requestID, sessionID string) {
	if r == nil || requestID == "" || sessionID == "" {
		return
	}
	r.mu.Lock()
	if rec := r.byID[requestID]; rec != nil {
		rec.SessionID = sessionID
		rec.LastActivity = time.Now()
	}
	r.mu.Unlock()
}

func (r *inflightRegistry) SetChat(requestID string, chat ChatIdentityR910) {
	if r == nil || requestID == "" || (chat.ID == "" && chat.Key == "") {
		return
	}
	r.mu.Lock()
	if rec := r.byID[requestID]; rec != nil {
		rec.ChatID = chat.ID
		rec.ChatKey = chat.Key
		rec.ChatSource = chat.Source
		rec.LastActivity = time.Now()
	}
	r.mu.Unlock()
}

func (r *inflightRegistry) SetPhase(requestID, phase string) {
	if r == nil || requestID == "" || phase == "" {
		return
	}
	r.mu.Lock()
	if rec := r.byID[requestID]; rec != nil {
		rec.Phase = phase
		rec.LastActivity = time.Now()
	}
	r.mu.Unlock()
}

func (r *inflightRegistry) SetBackend(requestID, backendID string) {
	if r == nil || requestID == "" || backendID == "" {
		return
	}
	r.mu.Lock()
	if rec := r.byID[requestID]; rec != nil {
		rec.BackendID = backendID
		rec.LastActivity = time.Now()
	}
	r.mu.Unlock()
}

// SetPromptTokensR1123 — оценка/точный prompt, известные до ответа воркера.
func (r *inflightRegistry) SetPromptTokensR1123(requestID string, prompt int64, source string) {
	if r == nil || requestID == "" || prompt <= 0 {
		return
	}
	r.mu.Lock()
	if rec := r.byID[requestID]; rec != nil {
		rec.PromptTokens = prompt
		if source != "" {
			rec.PromptTokensSource = source
		}
		rec.TotalTokens = rec.PromptTokens + rec.CompletionTokens
		rec.LastActivity = time.Now()
	}
	r.mu.Unlock()
}

// SetUsageR1123 — фактический usage воркера (prompt/completion) для запроса.
func (r *inflightRegistry) SetUsageR1123(requestID string, prompt, completion int64) {
	if r == nil || requestID == "" || (prompt <= 0 && completion <= 0) {
		return
	}
	r.mu.Lock()
	if rec := r.byID[requestID]; rec != nil {
		if prompt > 0 {
			rec.PromptTokens = prompt
			rec.PromptTokensSource = "worker"
		}
		if completion > 0 {
			rec.CompletionTokens = completion
		}
		rec.TotalTokens = rec.PromptTokens + rec.CompletionTokens
		rec.LastActivity = time.Now()
	}
	r.mu.Unlock()
}

// SetStatusR1123 — HTTP-статус, известный к концу запроса (до Finish).
func (r *inflightRegistry) SetStatusR1123(requestID string, status int) {
	if r == nil || requestID == "" || status <= 0 {
		return
	}
	r.mu.Lock()
	if rec := r.byID[requestID]; rec != nil {
		rec.Status = status
	}
	r.mu.Unlock()
}

// SetSlotR1123 — сохранить последний слот, увиденный в снимке Monitor. Нужен
// как fallback, если метрики воркера не успели дожить до завершения запроса.
func (r *inflightRegistry) SetSlotR1123(requestID string, slot types.SlotAssignment) {
	if r == nil || requestID == "" {
		return
	}
	r.mu.Lock()
	if rec := r.byID[requestID]; rec != nil {
		c := slot
		rec.Slot = &c
	}
	r.mu.Unlock()
}

// Snapshot — копии живых запросов, сначала самые старые (их дольше всех ждут).
func (r *inflightRegistry) Snapshot() []types.InflightRequest {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]types.InflightRequest, 0, len(r.byID))
	for _, rec := range r.byID {
		out = append(out, *rec)
	}
	r.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].RequestID < out[j].RequestID
		}
		return out[i].StartedAt.Before(out[j].StartedAt)
	})
	return out
}

// HasSession — активный ли сейчас хотя бы один запрос этой сессии.
func (r *inflightRegistry) HasSession(sessionID string) bool {
	if r == nil || sessionID == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, rec := range r.byID {
		if rec.SessionID == sessionID {
			return true
		}
	}
	return false
}

// SessionActivity — агрегат по chat/session для /api/v1/sessions.
func (r *inflightRegistry) SessionActivity() map[string]types.SessionActivity {
	if r == nil {
		return nil
	}
	out := make(map[string]types.SessionActivity)
	r.mu.RLock()
	for _, rec := range r.byID {
		if rec.SessionID == "" {
			continue
		}
		a := out[rec.SessionID]
		a.ActiveRequests++
		if rec.Stream {
			a.ActiveStreams++
		}
		if rec.LastActivity.After(a.LastActivity) {
			a.LastActivity = rec.LastActivity
			a.Phase = rec.Phase
		}
		out[rec.SessionID] = a
	}
	r.mu.RUnlock()
	return out
}

// ClientActivity — агрегат для recentClients: non-stream и stream активны
// одинаково, даже если LastRequestAt старше TTL.
func (r *inflightRegistry) ClientActivity() map[string]inflightClientActivity {
	if r == nil {
		return nil
	}
	out := make(map[string]inflightClientActivity)
	r.mu.RLock()
	for _, rec := range r.byID {
		key := rec.ClientIP + "::" + rec.ClientName
		a := out[key]
		a.Requests++
		if rec.Stream {
			a.Streams++
		}
		if a.ClientName == "" {
			a.ClientName = rec.ClientName
		}
		if a.ClientIP == "" {
			a.ClientIP = rec.ClientIP
		}
		if a.UserAgent == "" {
			a.UserAgent = rec.UserAgent
		}
		if rec.Model != "" {
			a.Model = rec.Model
		}
		if rec.LastActivity.After(a.LastActivity) {
			a.LastActivity = rec.LastActivity
		}
		out[key] = a
	}
	r.mu.RUnlock()
	return out
}

func (r *inflightRegistry) ActiveCount() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	n := len(r.byID)
	r.mu.RUnlock()
	return n
}

func (r *inflightRegistry) ActiveStreams() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	n := 0
	for _, rec := range r.byID {
		if rec.Stream {
			n++
		}
	}
	r.mu.RUnlock()
	return n
}

// ---- request-scoped context ----

type inflightCtxKeyR1108 struct{}

type inflightRefR1108 struct {
	registry  *inflightRegistry
	requestID string
}

func withInflightRequestR1108(r *http.Request, reg *inflightRegistry, requestID string) *http.Request {
	if r == nil || reg == nil || requestID == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), inflightCtxKeyR1108{},
		&inflightRefR1108{registry: reg, requestID: requestID}))
}

func inflightRefFromCtxR1108(ctx context.Context) *inflightRefR1108 {
	if ctx == nil {
		return nil
	}
	ref, _ := ctx.Value(inflightCtxKeyR1108{}).(*inflightRefR1108)
	if ref == nil || ref.registry == nil || ref.requestID == "" {
		return nil
	}
	return ref
}

func inflightSetPhaseFromCtxR1108(ctx context.Context, phase string) {
	if ref := inflightRefFromCtxR1108(ctx); ref != nil {
		ref.registry.SetPhase(ref.requestID, phase)
	}
}

func inflightSetSessionFromCtxR1108(ctx context.Context, sessionID string) {
	if ref := inflightRefFromCtxR1108(ctx); ref != nil {
		ref.registry.SetSession(ref.requestID, sessionID)
	}
}

func inflightSetChatFromCtxR1108(ctx context.Context, chat ChatIdentityR910) {
	if ref := inflightRefFromCtxR1108(ctx); ref != nil {
		ref.registry.SetChat(ref.requestID, chat)
	}
}

func inflightSetPromptTokensFromCtxR1123(ctx context.Context, prompt int64, source string) {
	if ref := inflightRefFromCtxR1108(ctx); ref != nil {
		ref.registry.SetPromptTokensR1123(ref.requestID, prompt, source)
	}
}

func inflightSetStatusFromCtxR1123(ctx context.Context, status int) {
	if ref := inflightRefFromCtxR1108(ctx); ref != nil {
		ref.registry.SetStatusR1123(ref.requestID, status)
	}
}

// slotAssignmentsR1113 — плоский снимок занятых слотов из последних метрик
// воркеров. Используется только для наблюдаемости (какая сессия какой слот
// заняла); scheduling по этому снимку не принимает решений.
func (p *Proxy) slotAssignmentsR1113() []types.SlotAssignment {
	if p == nil || p.metricsMgr == nil {
		return nil
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	var out []types.SlotAssignment
	for _, lm := range p.metricsMgr.llamaMetrics {
		if lm == nil {
			continue
		}
		for _, m := range lm.LoadedModels {
			for _, cl := range m.SlotClasses {
				for _, a := range cl.ActiveSlots {
					if a.Class == "" {
						a.Class = cl.Name
					}
					if a.Ctx == 0 {
						a.Ctx = cl.Ctx
					}
					out = append(out, a)
				}
			}
		}
	}
	return out
}

// GetActiveRequestListR1108 — публичный снимок для /api/v1/cluster и диагностики.
func (p *Proxy) GetActiveRequestListR1108() []types.InflightRequest {
	if p == nil || p.inflight == nil {
		return nil
	}
	list := p.inflight.Snapshot()
	assignments := p.slotAssignmentsR1113()
	if len(assignments) == 0 || len(list) == 0 {
		return list
	}
	for i := range list {
		if a := findSlotAssignmentR1123(assignments, list[i].RequestID, list[i].SessionID); a != nil {
			list[i].Slot = a
			if list[i].RequestID != "" {
				p.inflight.SetSlotR1123(list[i].RequestID, *a)
			}
		}
	}
	return list
}

func (p *Proxy) InflightActiveCountR1108() int {
	if p == nil || p.inflight == nil {
		return 0
	}
	return p.inflight.ActiveCount()
}

func (p *Proxy) InflightActiveStreamsR1108() int {
	if p == nil || p.inflight == nil {
		return 0
	}
	return p.inflight.ActiveStreams()
}

func (p *Proxy) GetSessionActivityR1108() map[string]types.SessionActivity {
	if p == nil || p.inflight == nil {
		return nil
	}
	activity := p.inflight.SessionActivity()
	assignments := p.slotAssignmentsR1113()
	for _, a := range assignments {
		if a.SessionID == "" {
			continue
		}
		act, ok := activity[a.SessionID]
		if !ok {
			continue
		}
		act.Slots = append(act.Slots, a)
		activity[a.SessionID] = act
	}
	return activity
}

// waitInflightEmptyR1108 — ждать, пока реестр опустеет, либо истечёт ctx.
// Нужен Shutdown: non-stream запросы не входят в activeStreams.WaitGroup,
// но их ответы тоже нельзя обрывать раньше времени.
func (p *Proxy) waitInflightEmptyR1108(ctx context.Context) {
	if p == nil || p.inflight == nil {
		return
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if p.inflight.ActiveCount() == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
