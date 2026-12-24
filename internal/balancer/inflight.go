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
	mu   sync.RWMutex
	byID map[string]*types.InflightRequest
}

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
	return &inflightRegistry{byID: make(map[string]*types.InflightRequest)}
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
	byRequest := make(map[string]types.SlotAssignment, len(assignments))
	bySession := make(map[string]types.SlotAssignment, len(assignments))
	for _, a := range assignments {
		if a.RequestID != "" {
			byRequest[a.RequestID] = a
		}
		if a.SessionID != "" {
			bySession[a.SessionID] = a
		}
	}
	for i := range list {
		var a types.SlotAssignment
		var ok bool
		if list[i].RequestID != "" {
			a, ok = byRequest[list[i].RequestID]
		}
		if !ok && list[i].SessionID != "" {
			a, ok = bySession[list[i].SessionID]
		}
		if ok {
			copyA := a
			list[i].Slot = &copyA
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
