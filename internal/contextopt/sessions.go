package contextopt

// sessions.go — C2: состояние оптимизатора для сессий, только в памяти.
//
// Решение владельца: никакой персистентности. TTL/LRU удаляют сессии; рестарт
// балансера = сессий нет. Текст сводки хранится только в памяти и НИКОГДА не
// попадает в JSON API/диагностику: наружу отдаются только идентификатор-хеш,
// счётчики, состояние и причина ошибки (код, без текста).

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"
)

// SummaryState — состояние фоновой сводки для сессии.
type SummaryState string

const (
	SummaryNone    SummaryState = "none"
	SummaryPending SummaryState = "pending"
	SummaryReady   SummaryState = "ready"
	SummaryFailed  SummaryState = "failed"
)

// SummaryMeta — обезличенные метаданные завершённой/запущенной сводки.
// Никакого текста переписки здесь нет.
type SummaryMeta struct {
	Executor     string
	Backend      string
	Model        string
	Messages     int
	InputTokens  int
	OutputTokens int
	DurationMs   int64
}

// SessionInfo — безопасное представление сессии для API/WebUI.
// Ключ клиента заменён коротким хешем; текста сводки здесь нет.
type SessionInfo struct {
	ID                  string       `json:"id"`
	Source              string       `json:"source"`
	Model               string       `json:"model"`
	Client              string       `json:"client,omitempty"`
	CreatedAt           time.Time    `json:"createdAt"`
	UpdatedAt           time.Time    `json:"updatedAt"`
	Compactions         int64        `json:"compactions"`
	TokensBefore        int64        `json:"tokensBefore"`
	TokensAfter         int64        `json:"tokensAfter"`
	SummaryState        SummaryState `json:"summaryState"`
	SummaryHash         string       `json:"summaryHash,omitempty"`
	SummaryMessages     int          `json:"summaryMessages"`
	SummaryTokens       int          `json:"summaryTokens"`
	SummaryError        string       `json:"summaryError,omitempty"`
	SummaryExecutor     string       `json:"summaryExecutor,omitempty"`
	SummaryBackend      string       `json:"summaryBackend,omitempty"`
	SummaryModel        string       `json:"summaryModel,omitempty"`
	SummaryDurationMs   int64        `json:"summaryDurationMs,omitempty"`
	SummaryInputTokens  int          `json:"summaryInputTokens,omitempty"`
	SummaryOutputTokens int          `json:"summaryOutputTokens,omitempty"`
}

type sessionEntry struct {
	info sessionInfoInternal

	// Секретные для API поля: ключ сессии (нужен только внутри пакета) и
	// текст сводки. Не сериализуются и не логируются.
	key         string
	summaryText string
}

// sessionInfoInternal — SessionInfo + внутренние поля учёта ходов.
type sessionInfoInternal struct {
	SessionInfo
	lastTurnID          string
	compactionsThisTurn int

	// C3: наблюдение за исходной историей клиента между запросами одной
	// сессии. Хранится только число сообщений, не текст.
	historySeen    bool
	lastHistoryLen int
}

// clientCompactionState — C3: отметка о клиенте, который сам сжимает историю.
// Поля не сериализуются и не содержат переписку.
type clientCompactionState struct {
	at     time.Time
	reason string
}

func newSessionID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// SessionPublicID — безопасный идентификатор для логов/списка сессий.
func SessionPublicID(key string) string {
	return newSessionID(key)
}

func (s *Store) nowLocked() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

// pruneSessionsLocked удаляет истёкшие по TTL и лишние по LRU сессии.
// Вызывается под s.mu. maxSessions<=0 трактуется как дефолт, чтобы
// недозагруженный/тестовый Store не удалял всё подряд.
func (s *Store) pruneSessionsLocked(now time.Time) {
	if s == nil || len(s.sessions) == 0 {
		return
	}
	ttlSec := s.cfg.TTLSec
	if ttlSec > 0 {
		ttl := time.Duration(ttlSec) * time.Second
		for key, entry := range s.sessions {
			if now.Sub(entry.info.UpdatedAt) > ttl {
				delete(s.sessions, key)
			}
		}
	}
	maxSessions := s.cfg.MaxSessions
	if maxSessions <= 0 {
		maxSessions = 512
	}
	if len(s.sessions) <= maxSessions {
		return
	}
	type pair struct {
		key string
		at  time.Time
	}
	pairs := make([]pair, 0, len(s.sessions))
	for key, entry := range s.sessions {
		pairs = append(pairs, pair{key: key, at: entry.info.UpdatedAt})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].at.Equal(pairs[j].at) {
			return pairs[i].key < pairs[j].key
		}
		return pairs[i].at.Before(pairs[j].at)
	})
	remove := len(s.sessions) - maxSessions
	for i := 0; i < remove; i++ {
		delete(s.sessions, pairs[i].key)
	}
}

// sessionEntryLocked возвращает/создаёт запись. Вызывать после prune под s.mu.
// Если создание превысит maxSessions, сначала удаляется самая старая запись.
func (s *Store) sessionEntryLocked(key string, now time.Time) *sessionEntry {
	if s.sessions == nil {
		s.sessions = make(map[string]*sessionEntry)
	}
	if entry := s.sessions[key]; entry != nil {
		entry.info.UpdatedAt = now
		return entry
	}
	maxSessions := s.cfg.MaxSessions
	if maxSessions <= 0 {
		maxSessions = 512
	}
	// pruneSessionsLocked уже удалил истёкшие; если после этого мест нет —
	// освобождаем LRU-слот до вставки.
	if len(s.sessions) >= maxSessions {
		s.pruneSessionsLocked(now)
		if len(s.sessions) >= maxSessions {
			var oldestKey string
			var oldest time.Time
			for k, entry := range s.sessions {
				if oldestKey == "" || entry.info.UpdatedAt.Before(oldest) {
					oldestKey, oldest = k, entry.info.UpdatedAt
				}
			}
			if oldestKey != "" {
				delete(s.sessions, oldestKey)
			}
		}
	}
	entry := &sessionEntry{
		key: key,
		info: sessionInfoInternal{SessionInfo: SessionInfo{
			ID:           newSessionID(key),
			CreatedAt:    now,
			UpdatedAt:    now,
			SummaryState: SummaryNone,
		}},
	}
	s.sessions[key] = entry
	return entry
}

// SessionTouch фиксирует активность сессии без изменения TTL/LRU-политики.
func (s *Store) SessionTouch(key, source, model, client string) (SessionInfo, bool) {
	if s == nil || strings.TrimSpace(key) == "" {
		return SessionInfo{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowLocked()
	s.pruneSessionsLocked(now)
	entry := s.sessionEntryLocked(key, now)
	if source != "" {
		entry.info.Source = source
	}
	if model != "" {
		entry.info.Model = model
	}
	if client != "" {
		entry.info.Client = client
	}
	return entry.info.SessionInfo, true
}

// SessionObserveHistory — C3: отметить число сообщений исходной истории
// клиента. Возвращает shrunk=true, если история между запросами сократилась
// при том же ключе сессии (признак самостоятельного сжатия клиентом).
// Хранится только число; текст не записывается.
func (s *Store) SessionObserveHistory(key string, messages int) (shrunk, first bool) {
	if s == nil || strings.TrimSpace(key) == "" || messages <= 0 {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowLocked()
	s.pruneSessionsLocked(now)
	entry := s.sessionEntryLocked(key, now)
	if !entry.info.historySeen {
		entry.info.historySeen = true
		entry.info.lastHistoryLen = messages
		return false, true
	}
	shrunk = messages < entry.info.lastHistoryLen
	entry.info.lastHistoryLen = messages
	return shrunk, false
}

// NoteClientSelfCompaction — C3: запомнить, что клиент сам сжимает историю.
// В auto-режиме это отключает оптимизатор для клиента до истечения TTL.
func (s *Store) NoteClientSelfCompaction(client, reason string) {
	if s == nil {
		return
	}
	client = strings.ToLower(strings.TrimSpace(client))
	if client == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.selfCompactionClients == nil {
		s.selfCompactionClients = make(map[string]clientCompactionState)
	}
	s.selfCompactionClients[client] = clientCompactionState{
		at:     s.nowLocked(),
		reason: reason,
	}
}

// ClientSelfCompaction — C3: активна ли отметка self-compaction для клиента.
func (s *Store) ClientSelfCompaction(client string) (string, bool) {
	if s == nil {
		return "", false
	}
	client = strings.ToLower(strings.TrimSpace(client))
	if client == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowLocked()
	s.pruneSelfCompactionClientsLocked(now)
	entry, ok := s.selfCompactionClients[client]
	if !ok {
		return "", false
	}
	return entry.reason, true
}

func (s *Store) pruneSelfCompactionClientsLocked(now time.Time) {
	if s == nil || len(s.selfCompactionClients) == 0 {
		return
	}
	ttl := s.cfg.TTLSec
	if ttl <= 0 {
		ttl = 1800
	}
	cutoff := now.Add(-time.Duration(ttl) * time.Second)
	for client, entry := range s.selfCompactionClients {
		if entry.at.Before(cutoff) {
			delete(s.selfCompactionClients, client)
		}
	}
}

// selfCompactionWarnings — C3: предупреждения для администратора. Текста
// переписки здесь нет; только имена клиентов и причина.
func (s *Store) selfCompactionWarnings() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSelfCompactionClientsLocked(s.nowLocked())
	if len(s.selfCompactionClients) == 0 {
		return nil
	}
	names := make([]string, 0, len(s.selfCompactionClients))
	for client := range s.selfCompactionClients {
		names = append(names, client)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, client := range names {
		reason := s.selfCompactionClients[client].reason
		out = append(out, "self-compaction обнаружен у клиента "+client+
			" ("+reason+"): auto для него отключён до истечения TTL")
	}
	return out
}

// SessionCanCompact — не превышен ли лимит сжатий для текущего хода сессии.
// turnID — отпечаток последнего пользовательского хода; смена хода сбрасывает
// счётчик. limit<=0 — без отдельного лимита.
func (s *Store) SessionCanCompact(key, turnID string, limit int) bool {
	if s == nil || strings.TrimSpace(key) == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	entry := s.sessions[key]
	if entry == nil || limit <= 0 {
		return true
	}
	if entry.info.lastTurnID == "" || entry.info.lastTurnID != turnID {
		return true
	}
	return entry.info.compactionsThisTurn < limit
}

// SessionNoteCompaction учитывает применённую компакцию (trim и/или сводку).
func (s *Store) SessionNoteCompaction(key, turnID string, before, after int) {
	if s == nil || strings.TrimSpace(key) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowLocked()
	s.pruneSessionsLocked(now)
	entry := s.sessionEntryLocked(key, now)
	if entry.info.lastTurnID != turnID {
		entry.info.lastTurnID = turnID
		entry.info.compactionsThisTurn = 0
	}
	entry.info.compactionsThisTurn++
	entry.info.Compactions++
	entry.info.TokensBefore += int64(before)
	entry.info.TokensAfter += int64(after)
	entry.info.UpdatedAt = now
}

// SessionSummary возвращает готовую сводку только при совпадении хеша
// выброшенного префикса. Текст не сериализуется и не логируется.
func (s *Store) SessionSummary(key, hash string) (text string, state SummaryState, ok bool) {
	if s == nil || key == "" {
		return "", SummaryNone, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	entry := s.sessions[key]
	if entry == nil {
		return "", SummaryNone, false
	}
	if entry.info.SummaryHash != hash {
		return "", SummaryNone, false
	}
	if entry.info.SummaryState == SummaryReady && entry.summaryText != "" {
		return entry.summaryText, SummaryReady, true
	}
	return "", entry.info.SummaryState, false
}

// SessionSummaryPending возвращает true, если для сессии уже идёт сводка.
// hashes — необязательный фильтр: pending=true только для совпавшего hash.
func (s *Store) SessionSummaryPending(key, hash string) bool {
	if s == nil || key == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	entry := s.sessions[key]
	if entry == nil || entry.info.SummaryState != SummaryPending {
		return false
	}
	return hash == "" || entry.info.SummaryHash == hash
}

// SessionMarkSummaryPending резервирует фоновую сводку. Повторный запуск для
// уже идущей сводки запрещён (true только при реальном переходе в pending).
func (s *Store) SessionMarkSummaryPending(key, hash string, meta SummaryMeta) bool {
	if s == nil || key == "" || hash == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowLocked()
	s.pruneSessionsLocked(now)
	entry := s.sessions[key]
	if entry == nil || entry.info.SummaryState == SummaryPending {
		return false
	}
	entry.info.SummaryHash = hash
	entry.info.SummaryState = SummaryPending
	entry.info.SummaryError = ""
	entry.info.SummaryMessages = meta.Messages
	entry.info.SummaryExecutor = meta.Executor
	entry.info.SummaryBackend = meta.Backend
	entry.info.SummaryModel = meta.Model
	entry.summaryText = ""
	entry.info.UpdatedAt = now
	return true
}

// SessionSetSummary сохраняет готовую сводку. Если сессия удалена/пересоздана
// или hash уже не pending — false (поздний ответ не должен воскрешать сессию).
func (s *Store) SessionSetSummary(key, hash, text string, meta SummaryMeta) bool {
	if s == nil || key == "" || hash == "" || text == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowLocked()
	s.pruneSessionsLocked(now)
	entry := s.sessions[key]
	if entry == nil || entry.info.SummaryHash != hash || entry.info.SummaryState != SummaryPending {
		return false
	}
	entry.summaryText = text
	entry.info.SummaryState = SummaryReady
	entry.info.SummaryError = ""
	entry.info.SummaryMessages = meta.Messages
	entry.info.SummaryTokens = lenToksApprox(text)
	entry.info.SummaryExecutor = meta.Executor
	entry.info.SummaryBackend = meta.Backend
	entry.info.SummaryModel = meta.Model
	entry.info.SummaryDurationMs = meta.DurationMs
	entry.info.SummaryInputTokens = meta.InputTokens
	entry.info.SummaryOutputTokens = meta.OutputTokens
	entry.info.UpdatedAt = now
	return true
}

// SessionSummaryRetryAllowed разрешает повторить упавшую сводку только на
// новом ходе. Один и тот же ход с тем же выброшенным префиксом не запускает
// повторный платный вызов; новый ход даёт шанс восстановиться после транзиентной
// ошибки без рестарта/сброса сессии.
func (s *Store) SessionSummaryRetryAllowed(key, hash, turnID string) bool {
	if s == nil || key == "" || hash == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	entry := s.sessions[key]
	if entry == nil || entry.info.SummaryState != SummaryFailed || entry.info.SummaryHash != hash {
		return false
	}
	return entry.info.lastTurnID != turnID
}

// SessionFailSummary фиксирует ошибку кодом (без текста переписки).
func (s *Store) SessionFailSummary(key, hash, reason string) {
	if s == nil || key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowLocked()
	s.pruneSessionsLocked(now)
	entry := s.sessions[key]
	if entry == nil || (hash != "" && entry.info.SummaryHash != hash) {
		return
	}
	if entry.info.SummaryState == SummaryPending {
		entry.info.SummaryState = SummaryFailed
		entry.info.SummaryError = reason
		entry.info.UpdatedAt = now
	}
}

// Sessions возвращает безопасный снимок сессий (новые сначала).
func (s *Store) Sessions() []SessionInfo {
	if s == nil {
		return []SessionInfo{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	out := make([]SessionInfo, 0, len(s.sessions))
	for _, entry := range s.sessions {
		out = append(out, entry.info.SessionInfo)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// SessionCount — число живых сессий (после TTL/LRU).
func (s *Store) SessionCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	return len(s.sessions)
}

// SessionPreviewByID — admin-only чтение состояния и готового текста сводки
// для dry-run preview. Ключ сессии и текст не попадают в обычные API-ответы:
// этот метод вызывается только handler'ом предпросмотра (admin).
func (s *Store) SessionPreviewByID(id string) (SessionInfo, string, bool) {
	if s == nil || strings.TrimSpace(id) == "" {
		return SessionInfo{}, "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	for _, entry := range s.sessions {
		if entry.info.ID != id {
			continue
		}
		text := ""
		if entry.info.SummaryState == SummaryReady {
			text = entry.summaryText
		}
		return entry.info.SessionInfo, text, true
	}
	return SessionInfo{}, "", false
}

// DeleteSession закрывает одну сессию по её публичному ID-хешу.
func (s *Store) DeleteSession(id string) bool {
	if s == nil || strings.TrimSpace(id) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	for key, entry := range s.sessions {
		if entry.info.ID == id {
			delete(s.sessions, key)
			return true
		}
	}
	return false
}

// DeleteAllSessions закрывает все сессии и возвращает их число.
func (s *Store) DeleteAllSessions() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneSessionsLocked(s.nowLocked())
	n := len(s.sessions)
	s.sessions = make(map[string]*sessionEntry)
	return n
}

// lenToksApprox — только для внутреннего счётчика SummaryTokens; точный
// токенизатор не нужен, наружу это число не влияет на решения.
func lenToksApprox(text string) int {
	// Тот же консервативный порядок, что и в tokencount: 3 байта/токен + 1.
	n := len(text)/3 + 1
	if n < 1 {
		n = 1
	}
	return n
}
