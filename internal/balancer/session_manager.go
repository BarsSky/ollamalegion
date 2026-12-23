package balancer

import (
	"sync"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// SessionManager - менеджер сессий
type SessionManager struct {
	sessions map[string]*types.Session
	mu       sync.RWMutex
	ttl      time.Duration // абсолютный TTL сессии (создания) — страховка, см. cleanup
	idleTTL  time.Duration // TTL простоя (после последнего запроса)
	// zombieThreshold — сколько может «молчать» сессия с активным стримом, прежде
	// чем её сочтут зомби. R251: вынесено в поле и задаётся из конфига
	// (Proxy.getZombieSessionThreshold), а не хардкодом 120 с: у длинного
	// префилла 27B-модели пауза между чанками легально доходит до минут, и
	// жёсткие 120 с удаляли живую сессию.
	zombieThreshold time.Duration
	// activeChecker — R1108: внешний источник «сессия ещё обслуживает
	// in-flight запрос» (реестр stream+non-stream). Пока true, cleanup не
	// удаляет запись по idle TTL; иначе длинный non-stream запрос терял
	// сессию через 5 минут, хотя ответ ещё формировался.
	activeChecker func(string) bool
	// identity — R252: «кто это и какой разговор» по каждому id (см.
	// SessionIdentity). Отдельная карта, а не поля types.Session: наружу
	// (/api/v1/sessions) эти данные не отдаются, и публичный контракт не меняется.
	identity map[string]SessionIdentity
	// chat — R910: стабильная идентичность чата по sessionID. Отдельно от
	// identity, чтобы API/UI могли показать чат без раскрытия prompt-признаков.
	chat   map[string]ChatIdentityR910
	stopCh chan struct{}
}

// NewSessionManager - создание менеджера сессий с дефолтным TTL
func NewSessionManager() *SessionManager {
	return NewSessionManagerWithTTL(15*time.Minute, 5*time.Minute)
}

// NewSessionManagerWithTTL - создание менеджера сессий с заданными TTL
// sessionTTL — абсолютный максимум жизни сессии
// idleTTL — время простоя после последнего запроса до удаления
func NewSessionManagerWithTTL(sessionTTL, idleTTL time.Duration) *SessionManager {
	if sessionTTL <= 0 {
		sessionTTL = 15 * time.Minute
	}
	if idleTTL <= 0 {
		idleTTL = 5 * time.Minute
	}
	sm := &SessionManager{
		sessions:        make(map[string]*types.Session),
		identity:        make(map[string]SessionIdentity, 8),
		chat:            make(map[string]ChatIdentityR910, 8),
		ttl:             sessionTTL,
		idleTTL:         idleTTL,
		zombieThreshold: defaultZombieSessionThreshold,
		stopCh:          make(chan struct{}),
	}
	go sm.cleanupLoop()
	return sm
}

// defaultZombieSessionThreshold — совместимый с прежним хардкодом дефолт.
const defaultZombieSessionThreshold = 120 * time.Second

// SetZombieThreshold — R251: задать порог «молчащей» стрим-сессии из конфига.
//
// Зачем сеттер, а не параметр конструктора: SessionManager создаётся в
// NewProxy до применения конфига в тестах и в лёгких сценариях, а значения
// AdvancedTiming читаются из p.config позже. Значение <= 0 игнорируется
// (остаётся дефолт), чтобы «ноль в конфиге» не означал «удалять сразу».
func (sm *SessionManager) SetZombieThreshold(d time.Duration) {
	if sm == nil || d <= 0 {
		return
	}
	sm.mu.Lock()
	sm.zombieThreshold = d
	sm.mu.Unlock()
}

// SetActiveChecker — R1108: установить внешний признак активного запроса.
func (sm *SessionManager) SetActiveChecker(checker func(string) bool) {
	if sm == nil {
		return
	}
	sm.mu.Lock()
	sm.activeChecker = checker
	sm.mu.Unlock()
}

// SessionIdentity — R252 (2026-10-28): «кто это и какой разговор» для сессии.
//
// ХРАНИТСЯ ОТДЕЛЬНО ОТ types.Session: наружу (/api/v1/sessions) эти данные не
// отдаются, публичный контракт не меняется; живут столько же, сколько запись.
//
// ТЕКСТЫ ХРАНЯТСЯ УСЕЧЁННЫМИ (conversationPartChars символов начала и хвоста), а
// не целиком: признак «это продолжение» нужен на каждом запросе, а копить полные
// простыни (файлы, логи) в карте сессий нельзя — это память на весь кластер.
type SessionIdentity struct {
	IP           string
	Client       string
	Model        string
	EndpointType string
	// SystemHead — начало первого system-сообщения (у Cline в нём workspace и
	// режим): переживает сжатие истории, поэтому служит признаком «та же задача».
	SystemHead string
	// UserHead — начало первого user-сообщения; UserTail — его конец. Хвост нужен,
	// потому что при сжатии начало заменяется сводкой, а конец прежней задачи
	// обычно остаётся в сводке дословно.
	UserHead string
	UserTail string
	// R252.2: дополнительные признаки продолжения (без них «тот же system»
	// сливал две разные последовательные задачи в одном workspace).
	// UserHasSummaryMarker — в прежнем тексте был маркер сжатия истории.
	UserHasSummaryMarker bool
	// TaskID — идентификатор задачи из environment_details («Current Task ID: …»).
	TaskID string
	// ConvKey — отпечаток начала разговора целиком (session_instance.go):
	// точный признак «начало не изменилось вообще». Пусто — отпечаток не строился
	// (короткий промпт), тогда работают только текстовые признаки.
	ConvKey string
	At      time.Time
}

// RecordIdentity — запомнить идентичность сессии.
//
// R252.1: пишет запись НЕЗАВИСИМО от того, создана ли сессия. Раньше вызов до
// SetWithProtocol молча терялся (вызывающий код считает id ДО создания), и первый
// запрос задачи не попадал в карту — «продолжение» узнавалось только со второго,
// то есть первый же сжатый ход после старта всё равно рожал новую сессию.
// Записи без сессии подчищаются в cleanup (см. pruneIdentities).
func (sm *SessionManager) RecordIdentity(sessionID string, ident SessionIdentity) {
	if sm == nil || sessionID == "" {
		return
	}
	if ident.At.IsZero() {
		ident.At = time.Now()
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if sm.identity == nil {
		sm.identity = make(map[string]SessionIdentity, 8)
	}
	sm.identity[sessionID] = ident
}

// IdentityOf — идентичность сессии (пустая, если не записана).
func (sm *SessionManager) IdentityOf(sessionID string) SessionIdentity {
	if sm == nil || sessionID == "" {
		return SessionIdentity{}
	}
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.identity[sessionID]
}

// ResolveID — R252: переиспользовать существующую сессию вместо создания новой.
//
// ЗАЧЕМ. Без явных идентификаторов (Cline их не шлёт) id выводится из отпечатка
// начала разговора (client.go). Сжатие истории меняет начало → новый id: старая
// строка висит в панели до idle TTL, а «кошелёк» admission-очереди (ключ =
// sessionID) обнуляется посреди задачи.
//
// Матчер получает сессию и её идентичность значениями и вызывается ПОД RLock —
// БЕЗ копирования карты в срез на каждый запрос (R252.1: копия всех сессий была
// лишней аллокацией в горячем пути). Поэтому матчеру ЗАПРЕЩЕНО звать методы
// менеджера (IdentityOf/Get/…): это рекурсивный RLock и риск дедлока.
func (sm *SessionManager) ResolveID(candidateID string, matcher func(*types.Session, SessionIdentity) bool) string {
	if sm == nil || candidateID == "" || matcher == nil {
		return candidateID
	}

	sm.mu.RLock()
	defer sm.mu.RUnlock()
	if _, ok := sm.sessions[candidateID]; ok {
		return candidateID
	}
	bestID := ""
	var bestAt time.Time
	for id, s := range sm.sessions {
		if s == nil || id == candidateID {
			continue
		}
		if !matcher(s, sm.identity[id]) {
			continue
		}
		// Детерминированно: самая свежая подходящая сессия.
		if bestID == "" || s.LastRequestAt.After(bestAt) {
			bestID, bestAt = id, s.LastRequestAt
		}
	}
	if bestID != "" {
		return bestID
	}
	return candidateID
}

// pruneIdentities — R252.1: убрать идентичности, которым уже не соответствует ни
// одна сессия (RecordIdentity больше не требует существования сессии, значит
// карта может расти от задач, которые так и не начались).
func (sm *SessionManager) pruneIdentities(now time.Time, maxAge time.Duration) {
	if maxAge <= 0 {
		maxAge = sm.ttl
	}
	for id, ident := range sm.identity {
		if _, ok := sm.sessions[id]; ok {
			continue
		}
		if now.Sub(ident.At) > maxAge {
			delete(sm.identity, id)
		}
	}
}

// Stop - остановка cleanup loop
func (sm *SessionManager) Stop() {
	select {
	case <-sm.stopCh:
	default:
		close(sm.stopCh)
	}
}

// cleanupLoop - цикл очистки сессий
func (sm *SessionManager) cleanupLoop() {
	interval := sm.idleTTL / 3
	if interval < 30*time.Second {
		interval = 30 * time.Second
	}
	if interval > 2*time.Minute {
		interval = 2 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			sm.cleanup()
		case <-sm.stopCh:
			return
		}
	}
}

// cleanup - очистка просроченных сессий.
// Сначала собирает ID для удаления под read-lock, затем удаляет под write-lock.
// Это минимизирует время блокировки записи и не мешает Get/Set во время итерации.
func (sm *SessionManager) cleanup() {
	now := time.Now()

	// Фаза 1: сбор кандидатов на удаление под read-lock (быстро, не блокирует Get/Set)
	sm.mu.RLock()
	toDelete := make([]string, 0, 16)
	for id, session := range sm.sessions {
		// R251 (2026-10-28): АБСОЛЮТНЫЙ TTL БОЛЬШЕ НЕ УБИВАЕТ ЖИВУЮ СЕССИЮ.
		//
		// ЖИВОЙ ДЕФЕКТ (Cline, длинная серия tool-call'ов). Правило
		// `now - CreatedAt > ttl` удаляло запись через 15 минут ОТ СОЗДАНИЯ, даже
		// если клиент работал всё это время: LastRequestAt обновлялся каждым
		// запросом, а CreatedAt — нет. В панели это выглядело как «балансер
		// потерял клиента»: строка сессии исчезала посреди задачи, а вместе с ней
		// терялась привязка к бэкенду. Задача агента (создать файл, прочитать,
		// поправить) идёт десятками минут — это штатный сценарий, а не аномалия.
		//
		// Теперь единственный критерий удаления — ПРОСТОЙ (idleTTL от последнего
		// запроса). Абсолютный TTL остаётся только страховкой от сессий, которые
		// «никогда не простаивают» из-за фонового пинга: он применяется, лишь
		// когда простой уже превысил половину idleTTL, то есть сессия всё равно
		// не живая.
		idle := now.Sub(session.LastRequestAt)
		// R1108: non-stream запрос теперь тоже держит сессию. Проверка идёт
		// до HasActiveStream: иначе после 5 минут сессия исчезала из монитора,
		// хотя запрос всё ещё был в inflight-реестре.
		if sm.activeChecker != nil && sm.activeChecker(id) {
			continue
		}
		if session.HasActiveStream {
			// Порог зомби-сессий использует тот же параметр что и в Proxy.cleanupZombieSessions.
			// Для session_manager нет прямого доступа к p.config, используем поле zombieThreshold
			// которое задаётся при создании (дефолт 120s — совместимо с дефолтом конфига).
			if idle > sm.zombieThreshold {
				toDelete = append(toDelete, id)
			}
			continue
		}
		if idle > sm.idleTTL {
			toDelete = append(toDelete, id)
			continue
		}
		if now.Sub(session.CreatedAt) > sm.ttl && idle > sm.idleTTL/2 {
			toDelete = append(toDelete, id)
		}
	}
	sm.mu.RUnlock()

	// Фаза 2: удаление под write-lock (очень быстро — только delete по собранным ID)
	if len(toDelete) > 0 {
		sm.mu.Lock()
		for _, id := range toDelete {
			delete(sm.sessions, id)
			// R252: идентичность живёт ровно столько же, сколько запись —
			// иначе карта росла бы вместе с числом завершённых задач.
			delete(sm.identity, id)
			delete(sm.chat, id)
		}
		sm.mu.Unlock()
	}

	// R252.1: идентичности без сессии (RecordIdentity пишет и до создания записи)
	// не должны копиться — подчищаем тем же проходом.
	sm.mu.Lock()
	sm.pruneIdentities(now, 0)
	sm.pruneChats(now, 0)
	sm.mu.Unlock()
}

// DetectZombieSessions — возвращает список сессий-зомби:
// HasActiveStream = true, но LastRequestAt > zombieThreshold.
// Вызывающий код должен освободить бэкенды для этих сессий.
func (sm *SessionManager) DetectZombieSessions(zombieThreshold time.Duration) []*types.Session {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	now := time.Now()
	var zombies []*types.Session
	for _, session := range sm.sessions {
		if session.HasActiveStream && now.Sub(session.LastRequestAt) > zombieThreshold {
			zombies = append(zombies, session)
		}
	}
	return zombies
}

// ForceRemove — принудительное удаление сессии (включая активные streaming).
// Используется для освобождения бэкенда при обнаружении зомби.
func (sm *SessionManager) ForceRemove(id string) bool {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if _, exists := sm.sessions[id]; exists {
		delete(sm.sessions, id)
		delete(sm.identity, id)
		delete(sm.chat, id)
		return true
	}
	return false
}

// Get - получение сессии
//
// ВНИМАНИЕ (R66c, 2026-09-22): возвращает ОБЩИЙ указатель. Читать его поля
// без блокировки нельзя — параллельный Set мутирует ту же структуру под sm.mu
// (гонка, которую ловил детектор на TestLoadBalancing_MultipleClients:
// SessionManager.Set vs чтение session.BackendID в proxy.go:751).
// Для чтения полей используйте GetBackendID / GetAllSnapshots.
func (sm *SessionManager) Get(id string) *types.Session {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	return sm.sessions[id]
}

// GetBackendID — снимок поля BackendID под блокировкой (R66c).
//
// Нужен вместо `s := Get(id); s.BackendID`: сессия одна на клиента+модель,
// поэтому два параллельных запроса от одного клиента делят один *Session, и
// второй запрос пишет в него через Set, пока первый читает.
// ProtocolOf — R229: протокол сессии (openai/ollama) под блокировкой; пусто =
// протокол ещё не определён (служебное обновление или старый клиент).
func (sm *SessionManager) ProtocolOf(id string) string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	s, ok := sm.sessions[id]
	if !ok || s == nil {
		return ""
	}
	return s.Protocol
}
func (sm *SessionManager) GetBackendID(id string) (string, bool) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	s, ok := sm.sessions[id]
	if !ok || s == nil {
		return "", false
	}
	return s.BackendID, true
}

// GetAll - получение всех сессий.
//
// ВНИМАНИЕ (R66c): как и Get, возвращает общие указатели — для чтения полей
// используйте GetAllSnapshots.
func (sm *SessionManager) GetAll() []*types.Session {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	sessions := make([]*types.Session, 0, len(sm.sessions))
	for _, s := range sm.sessions {
		sessions = append(sessions, s)
	}
	return sessions
}

// GetAllSnapshots — копии сессий под блокировкой (R66c).
//
// types.Session состоит только из value-полей, поэтому копия — полноценный
// снимок: можно безопасно читать без удержания sm.mu.
func (sm *SessionManager) GetAllSnapshots() []types.Session {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	sessions := make([]types.Session, 0, len(sm.sessions))
	for _, s := range sm.sessions {
		if s == nil {
			continue
		}
		sessions = append(sessions, *s)
	}
	return sessions
}

// GetSnapshot — копия одной сессии под блокировкой (R480).
//
// Живая гонка (CI, -race, TestLoadBalancing_MultipleClients): R480 читал
// s.BackendID / s.LastRequestAt через Get() (общий указатель, см. R66c) в
// proxy.go и session_move_need.go, пока параллельный Set писал те же поля.
// Для точечного чтения полей одного поля мало (GetBackendID есть, LastRequestAt
// — нет), поэтому возвращаем полную копию.
func (sm *SessionManager) GetSnapshot(id string) (types.Session, bool) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	s, ok := sm.sessions[id]
	if !ok || s == nil {
		return types.Session{}, false
	}
	return *s, true
}

// Delete - удаление сессии по ID
func (sm *SessionManager) Delete(id string) bool {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if _, exists := sm.sessions[id]; exists {
		delete(sm.sessions, id)
		delete(sm.identity, id)
		delete(sm.chat, id)
		return true
	}
	return false
}

// Clear - удаление всех сессий
func (sm *SessionManager) Clear() {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	sm.sessions = make(map[string]*types.Session)
	if sm.identity != nil {
		sm.identity = make(map[string]SessionIdentity, 8)
	}
	if sm.chat != nil {
		sm.chat = make(map[string]ChatIdentityR910, 8)
	}
}

// Set - установка сессии (с clientName, clientIP и userAgent)
func (sm *SessionManager) Set(id, backendID, model, clientName, clientIP, userAgent string) {
	sm.SetWithProtocol(id, backendID, model, clientName, clientIP, userAgent, "")
}

// SetWithProtocol — R229 (2026-10-22): то же, что Set, но с протоколом запроса
// (openai/ollama). Протокол ПИШЕТСЯ только непустым значением: последующий вызов
// Set (из места, где протокол не определён) не должен стирать уже известный —
// иначе бейдж исчезнет после первого же служебного обновления сессии.
func (sm *SessionManager) SetWithProtocol(id, backendID, model, clientName, clientIP, userAgent, protocol string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	now := time.Now()
	if session, ok := sm.sessions[id]; ok {
		session.BackendID = backendID
		session.Model = model
		session.ClientName = clientName
		session.ClientIP = clientIP
		session.UserAgent = userAgent
		session.LastRequestAt = now
		session.RequestCount++
		if protocol != "" {
			session.Protocol = protocol
		}
		if chat, ok := sm.chat[id]; ok {
			applyChatIdentityToSession(session, chat)
		}
	} else {
		if clientIP == "" {
			// Не используем fingerprint/id как IP — оставляем пустым
			// IP будет заполнен при следующем реальном запросе через getClientRealIP
			clientIP = ""
		}
		session := &types.Session{
			ID:            id,
			BackendID:     backendID,
			Model:         model,
			ClientName:    clientName,
			ClientIP:      clientIP,
			UserAgent:     userAgent,
			Protocol:      protocol,
			CreatedAt:     now,
			LastRequestAt: now,
			RequestCount:  1,
		}
		if chat, ok := sm.chat[id]; ok {
			applyChatIdentityToSession(session, chat)
		}
		sm.sessions[id] = session
	}
}

// ChatIdentityOf — R910: сохранённая идентичность чата для sessionID.
func (sm *SessionManager) ChatIdentityOf(id string) (ChatIdentityR910, bool) {
	if sm == nil || id == "" {
		return ChatIdentityR910{}, false
	}
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	chat, ok := sm.chat[id]
	return chat, ok
}

// SetChatIdentity — R910: запомнить чат и применить его к уже созданной сессии.
func (sm *SessionManager) SetChatIdentity(id string, chat ChatIdentityR910) {
	if sm == nil || id == "" {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if sm.chat == nil {
		sm.chat = make(map[string]ChatIdentityR910, 8)
	}
	sm.chat[id] = chat
	if s := sm.sessions[id]; s != nil {
		applyChatIdentityToSession(s, chat)
	}
}

// pruneChats — R910: чистим идентичности чатов, для которых сессия так и не
// была создана или уже удалена. Записи без сессии старше maxAge удаляются.
func (sm *SessionManager) pruneChats(now time.Time, maxAge time.Duration) {
	if maxAge <= 0 {
		maxAge = sm.ttl
	}
	for id, chat := range sm.chat {
		if _, ok := sm.sessions[id]; ok {
			continue
		}
		if chat.UpdatedAt.IsZero() || now.Sub(chat.UpdatedAt) > maxAge {
			delete(sm.chat, id)
		}
	}
}

// SetStreamActive — помечает сессию как имеющую активный streaming
func (sm *SessionManager) SetStreamActive(id string, active bool) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if session, ok := sm.sessions[id]; ok {
		session.HasActiveStream = active
		if !active {
			session.LastRequestAt = time.Now()
		}
	}
}

// HeartbeatStream — обновляет LastRequestAt для сессии с активным streaming
// чтобы предотвратить удаление по idle TTL во время долгого streaming-запроса
func (sm *SessionManager) HeartbeatStream(id string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if session, ok := sm.sessions[id]; ok {
		session.LastRequestAt = time.Now()
	}
}
