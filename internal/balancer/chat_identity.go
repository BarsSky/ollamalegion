// chat_identity.go — R910 (2026-12-18): отдельная идентичность ЧАТА и КЛИЕНТА.
//
// ЗАЧЕМ. Внутренний sessionID — это привязка к модели/эндпоинту/бэкенду, он
// зависит от модели и может меняться при сжатии истории. Владелец модели должен
// переживать смену sessionID и различать чаты одного пользователя/клиента.
//
// Ключ чата строится из:
//   - устойчивого client/owner key (пользователь, X-Client-ID+IP или fingerprint);
//   - явного chat_id/разговора, а при его отсутствии — начала разговора
//     (conversation fingerprint) либо, в последнем случае, sessionID.
//
// Ключ НЕ включает модель и эндпоинт: чат — это чат. Он также не включает
// X-Request-ID/X-Tab-ID. Для Cline сжатие истории может поменять fingerprint;
// в этом случае SessionManager хранит уже выданный ChatKey за sessionID и
// переиспользует его (R252 уже умеет переиспользовать сам sessionID).
package balancer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// ChatIdentityR910 — идентичность чата, привязанная к запросу/сессии.
type ChatIdentityR910 struct {
	ID     string `json:"id,omitempty"`
	Key    string `json:"key"`
	Source string `json:"source,omitempty"`
	// ClientKey — стабильный ключ клиента/пользователя (не чат), нужен для
	// будущего владения и диагностики.
	ClientKey    string `json:"clientKey,omitempty"`
	ClientSource string `json:"clientSource,omitempty"`
	// UpdatedAt — только для очистки записей без сессии; наружу не выводится.
	UpdatedAt time.Time `json:"-"`
}

// SessionChatIdentity — запись, которую SessionManager хранит для sessionID.
// Отдельный тип, чтобы API/UI не смешивали её с полной SessionIdentity.
type SessionChatIdentity = ChatIdentityR910

// stableClientKeyR910 — устранимый от sessionID ключ клиента. Порядок:
// явный пользователь → X-Client-ID+IP → устойчивый fingerprint.
func (p *Proxy) stableClientKeyR910(r *http.Request) (string, string) {
	if r == nil {
		return "", ""
	}
	// R1218: never use an ephemeral source port in the stable client key.
	// RemoteAddr includes it; two requests from one explicit X-Client-ID then
	// looked like different owners on every connection.
	ip := ""
	if p != nil {
		ip = p.getClientRealIP(r)
	}
	if ip == "" {
		ip = traceClientAddrR476(r)
	}
	user, _ := requestBodyIdentity(r)
	if h := requestUserIdentity(r); h != "" {
		user = h
	}
	_, clientID := firstIdentityHeaderR378(r, identityClientHeadersR378)
	switch {
	case user != "" && clientID != "":
		return "user:" + user + "|client:" + clientID + "@" + ip, "user+client"
	case user != "":
		return "user:" + user, "user"
	case clientID != "":
		return "client:" + clientID + "@" + ip, "client"
	}
	if p != nil {
		if fp := p.getClientFingerprint(r); fp != "" {
			return "fp:" + fp, "fingerprint"
		}
	}
	return "ip:" + ip, "ip"
}

// chatIdentityR910 вычисляет идентичность чата для запроса. sessionID —
// разрешённый (после R252) routing-ключ; он используется только как
// fallback, когда ни chat_id, ни начала разговора нет.
func (p *Proxy) chatIdentityR910(r *http.Request, clientName, sessionID string) ChatIdentityR910 {
	out := ChatIdentityR910{}
	if r == nil {
		return out
	}
	clientKey, clientSource := p.stableClientKeyR910(r)
	out.ClientKey = clientKey
	out.ClientSource = clientSource

	// 1) Явный chat_id: заголовок или тело/metadata. Заголовок выигрывает.
	chatSource := ""
	chatID := ""
	if _, v := firstIdentityHeaderR378(r, identityChatHeadersR378); v != "" {
		chatID = v
		chatSource = "header"
	}
	if chatID == "" {
		if v := extractChatIDFromBody(r); v != "" {
			chatID = v
			chatSource = "body"
		}
	}
	if chatID != "" {
		out.ID = chatID
		out.Key = chatKeyHashR910("chat", clientKey, chatID)
		out.Source = chatSource
		return out
	}

	// 2) Cline/OpenWebUI без chat_id: начало разговора. Это устойчивее
	// внутреннего номера сессии; R252-переиспользование sessionID сохранит
	// выданный ключ при сжатии истории.
	if conv := conversationFingerprintFromRequest(r); conv != "" {
		out.ID = "conv:" + shortHashR910(conv)
		out.Key = chatKeyHashR910("conv", clientKey, conv)
		out.Source = "conversation"
		return out
	}

	// 3) Последний рубеж. sequence/sessionID — только чтобы не оставить модель
	// без владельца; ключ всё равно отдельный от самого sessionID.
	if sessionID != "" {
		out.ID = "session:" + shortHashR910(sessionID)
		out.Key = chatKeyHashR910("session", clientKey, sessionID)
		out.Source = "session"
	}
	return out
}

func chatKeyHashR910(kind, clientKey, value string) string {
	sum := sha256.Sum256([]byte(kind + "|" + clientKey + "|" + value))
	return kind + ":" + hex.EncodeToString(sum[:16])
}

func shortHashR910(s string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return hex.EncodeToString(sum[:6])
}

// attachChatIdentityR910 — брать уже сохранённый ChatKey для sessionID, иначе
// вычислить и сохранить. Так один чат не теряет владельца при смене fingerprint
// (Cline compaction), пока R252 переиспользует sessionID.
func (p *Proxy) attachChatIdentityR910(r *http.Request, clientName, sessionID string) ChatIdentityR910 {
	id := p.chatIdentityR910(r, clientName, sessionID)
	if p == nil || p.sessionMgr == nil || sessionID == "" {
		return id
	}
	if stored, ok := p.sessionMgr.ChatIdentityOf(sessionID); ok {
		return stored
	}
	if id.UpdatedAt.IsZero() {
		id.UpdatedAt = time.Now()
	}
	p.sessionMgr.SetChatIdentity(sessionID, id)
	return id
}

// bindSessionChatR910 — привязать identity чата к разрешённому sessionID и
// положить её в request-scoped holder (generic/Ollama-путь). Возвращает
// identity; owner-аренда продлевается, если чат уже владеет моделью.
func (p *Proxy) bindSessionChatR910(r *http.Request, clientName, model, sessionID string) ChatIdentityR910 {
	if p == nil || sessionID == "" {
		return ChatIdentityR910{}
	}
	chat := p.attachChatIdentityR910(r, clientName, sessionID)
	if chat.Key != "" {
		setChatIdentityInContextR910(r.Context(), chat)
		inflightSetChatFromCtxR1108(r.Context(), chat)
		p.touchOwnerForChatModelR910(chat.Key, model)
	}
	return chat
}

// sessionChatIdentityOf — для API/диагностики: identity по sessionID.
func (p *Proxy) sessionChatIdentityOf(sessionID string) (SessionChatIdentity, bool) {
	if p == nil || p.sessionMgr == nil || sessionID == "" {
		return SessionChatIdentity{}, false
	}
	return p.sessionMgr.ChatIdentityOf(sessionID)
}

// ensure ChatIdentity fields are available on Session snapshots.
func applyChatIdentityToSession(s *types.Session, id SessionChatIdentity) {
	if s == nil {
		return
	}
	s.ChatID = id.ID
	s.ChatKey = id.Key
	s.ChatSource = id.Source
}

// chatScopeR910 — изменяемый держатель identity в контексте запроса. Нужен,
// чтобы resolveInferenceKeys (в котором уже известен sessionID) мог обновить
// ранее вычисленный кандидат, а ensure/холодная загрузка — прочитать его из
// opts.Ctx без протаскивания полей через все сигнатуры.
type chatScopeR910 struct {
	mu sync.RWMutex
	id ChatIdentityR910
}

type chatScopeCtxKeyR910 struct{}

func withChatScopeR910(r *http.Request) *http.Request {
	if r == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), chatScopeCtxKeyR910{}, &chatScopeR910{}))
}

func setChatIdentityInContextR910(ctx context.Context, id ChatIdentityR910) {
	if ctx == nil {
		return
	}
	scope, _ := ctx.Value(chatScopeCtxKeyR910{}).(*chatScopeR910)
	if scope == nil {
		return
	}
	scope.mu.Lock()
	scope.id = id
	scope.mu.Unlock()
}

func chatIdentityFromContextR910(ctx context.Context) (ChatIdentityR910, bool) {
	if ctx == nil {
		return ChatIdentityR910{}, false
	}
	scope, _ := ctx.Value(chatScopeCtxKeyR910{}).(*chatScopeR910)
	if scope == nil {
		return ChatIdentityR910{}, false
	}
	scope.mu.RLock()
	defer scope.mu.RUnlock()
	if scope.id.Key == "" {
		return ChatIdentityR910{}, false
	}
	return scope.id, true
}

// captureChatIdentityR910 — ранний кандидат identity до выбора sessionID.
// Нужен generic-путям и R659, которые не вызывают resolveInferenceKeysR378.
func (p *Proxy) captureChatIdentityR910(r *http.Request) {
	if r == nil {
		return
	}
	if _, ok := chatIdentityFromContextR910(r.Context()); ok {
		return
	}
	id := p.chatIdentityR910(r, p.getClientName(r), "")
	if id.Key != "" {
		setChatIdentityInContextR910(r.Context(), id)
	}
}
