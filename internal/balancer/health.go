package balancer

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// HealthCheckResult - результат проверки здоровья
type HealthCheckResult struct {
	BackendID string        `json:"backendId"`
	Healthy   bool          `json:"healthy"`
	Latency   time.Duration `json:"latency"`
	Error     string        `json:"error,omitempty"`
	Timestamp time.Time     `json:"timestamp"`
}

// HealthChecker - проверка здоровья бэкендов
type HealthChecker struct {
	proxy     *Proxy
	interval  time.Duration
	threshold int
	mu        sync.Mutex
	results   map[string]*HealthStatus
	stopChan  chan struct{}
	wg        sync.WaitGroup
}

// HealthStatus - статус здоровья бэкенда
type HealthStatus struct {
	Healthy          bool          `json:"healthy"`
	ConsecutiveFails int           `json:"consecutiveFails"`
	LastCheck        time.Time     `json:"lastCheck"`
	LastSuccess      time.Time     `json:"lastSuccess"`
	LastFailure      time.Time     `json:"lastFailure"`
	AvgLatency       time.Duration `json:"avgLatency"`
	LastLatency      time.Duration `json:"lastLatency"`
	LastError        string        `json:"lastError,omitempty"`
}

// NewHealthChecker - создание проверщика здоровья
func NewHealthChecker(proxy *Proxy, interval time.Duration, threshold int) *HealthChecker {
	hc := &HealthChecker{
		proxy:     proxy,
		interval:  interval,
		threshold: threshold,
		results:   make(map[string]*HealthStatus),
		stopChan:  make(chan struct{}),
	}

	// Инициализация статусов
	for id := range proxy.backends {
		hc.results[id] = &HealthStatus{
			Healthy: true,
		}
	}

	return hc
}

// Start - запуск цикла проверок
func (hc *HealthChecker) Start() {
	// R66d (2026-09-22): wg.Add(1) обязан быть ЗДЕСЬ, до запуска горутины.
	// Раньше он вызывался внутри checkLoop, то есть параллельно с wg.Wait()
	// в Stop() — это и запрещено в sync.WaitGroup (Add после/во время Wait),
	// и ловилось детектором гонок как
	//   Write at ... HealthChecker.Stop health.go:73 (wg.Wait)
	//   Previous read at ... checkLoop health.go:78 (wg.Add)
	// Плюс был реальный баг: Stop(), вызванный до того, как горутина успела
	// стартовать, возвращался мгновенно, не дожидаясь проверки.
	hc.wg.Add(1)
	go hc.checkLoop()
}

// Stop - остановка проверок с ожиданием завершения checkLoop
func (hc *HealthChecker) Stop() {
	close(hc.stopChan)
	hc.wg.Wait()
}

// checkLoop - основной цикл проверок
func (hc *HealthChecker) checkLoop() {
	defer hc.wg.Done()

	ticker := time.NewTicker(hc.interval)
	defer ticker.Stop()

	// Первая проверка сразу
	hc.checkAll()

	for {
		select {
		case <-ticker.C:
			hc.checkAll()
		case <-hc.stopChan:
			return
		}
	}
}

// checkAll - проверка всех бэкендов
func (hc *HealthChecker) checkAll() {
	hc.proxy.mu.RLock()
	backendIDs := make([]string, 0, len(hc.proxy.backends))
	for id := range hc.proxy.backends {
		backendIDs = append(backendIDs, id)
	}
	hc.proxy.mu.RUnlock()

	for _, id := range backendIDs {
		hc.checkBackend(id)
	}
}

// checkBackend - проверка конкретного бэкенда
func (hc *HealthChecker) checkBackend(backendID string) {
	hc.proxy.mu.RLock()
	state, ok := hc.proxy.backends[backendID]
	if !ok {
		hc.proxy.mu.RUnlock()
		return
	}

	backend := state.Backend
	hc.proxy.mu.RUnlock()

	// R-MultiHost (2026-10-07): бэкенд с НЕОДНОЗНАЧНЫМ host'ом по HTTP проверять
	// нельзя. Если такой же Host объявлен ещё одним бэкендом, принадлежащим
	// другому узлу, то URL ведёт на чужую машину (имя контейнера разрешается в
	// локальный контейнер балансера), и проверка всегда будет успешной — даже
	// когда машина выключена.
	//
	// Наблюдалось на живой паре: после выключения 192.0.2.11 запись
	// IMAGEWORKER-34 (host=imageworker) оставалась healthy по health-check'у
	// ЛОКАЛЬНОГО контейнера, хотя её агент замолчал, — и в UI продолжали висеть
	// её замороженные метрики.
	//
	// Единственное достоверное свидетельство для такой записи — её собственный
	// агент: пока он шлёт heartbeat, бэкенд жив; замолчал — считаем недоступным.
	// Это тот же критерий, что и для ветки «агент жив, но движок не отвечает»
	// ниже (StatusOllamaUnavailable).
	if hc.proxy.HasAmbiguousHost(backendID) {
		agentAlive := backend.HasAgent && time.Since(backend.LastAgentContact) < 2*time.Minute

		hc.mu.Lock()
		status := hc.results[backendID]
		if status == nil {
			status = &HealthStatus{}
			hc.results[backendID] = status
		}
		status.LastCheck = time.Now().UTC()
		hc.mu.Unlock()

		if agentAlive {
			hc.proxy.UpdateBackendStatus(backendID, types.StatusHealthy)
		} else {
			hc.proxy.UpdateBackendStatus(backendID, types.StatusUnhealthy)
			logger.Get().Warnw("health: backend skipped HTTP probe (host is shared with another node) and its agent is silent",
				"backend", backendID, "host", backend.Host, "lastAgentContact", backend.LastAgentContact)
		}
		return
	}

	// Выполнение health check
	result := hc.performCheck(backend)

	// Обновление статуса
	hc.mu.Lock()
	status := hc.results[backendID]
	if status == nil {
		status = &HealthStatus{}
		hc.results[backendID] = status
	}

	status.LastCheck = time.Now().UTC()
	status.LastLatency = result.Latency

	if result.Healthy {
		status.ConsecutiveFails = 0
		status.LastSuccess = time.Now().UTC()
		status.Healthy = true
		status.LastError = ""

		// Обновление среднего latency
		if status.AvgLatency == 0 {
			status.AvgLatency = result.Latency
		} else {
			status.AvgLatency = (status.AvgLatency*9 + result.Latency) / 10
		}

		// Обновление статуса бэкенда
		hc.proxy.UpdateBackendStatus(backendID, types.StatusHealthy)
	} else {
		status.ConsecutiveFails++
		status.LastFailure = time.Now().UTC()
		status.LastError = result.Error

		// Проверка порога неудач
		if status.ConsecutiveFails >= hc.threshold {
			status.Healthy = false
			// Разделение статусов: агент жив, но ollama не отвечает?
			// Проверяем HasAgent — если агент недавно контактировал, значит ollama_unavailable
			agentAlive := false
			if b := hc.proxy.GetBackend(backendID); b != nil {
				agentAlive = b.HasAgent && time.Since(b.LastAgentContact) < 2*time.Minute
			}
			if agentAlive {
				hc.proxy.UpdateBackendStatus(backendID, types.StatusOllamaUnavailable)
			} else {
				hc.proxy.UpdateBackendStatus(backendID, types.StatusUnhealthy)
			}
		}
	}
	hc.mu.Unlock()
}

// performCheck - выполнение проверки здоровья
func (hc *HealthChecker) performCheck(backend *types.Backend) *HealthCheckResult {
	result := &HealthCheckResult{
		BackendID: backend.ID,
		Timestamp: time.Now().UTC(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Определяем движок и endpoint'ы для health-check.
	//
	// R-Image (2026-09-27): для image-бэкенда кандидатов ДВА, и проверяются они
	// по очереди, потому что на порту 18093 может стоять либо наш воркер
	// `sdworker` (у него есть `/health`), либо «голый» `sd-server`
	// (у него `/health` нет, но есть `/sdcpp/v1/capabilities`, который заодно
	// подтверждает, что модель загружена). Проверять только второй вариант
	// нельзя: воркер его не отдаёт, и бэкенд навсегда оставался бы unhealthy.
	engine := types.ResolveEngine(backend.Engine, backend.Type)
	var urls []string
	switch engine {
	case types.EngineLlamaCPP:
		port := backend.CppWorkerPort
		if port <= 0 {
			// Modern llama.cpp CppWorker default port (18091 is legacy).
			port = 18092
		}
		urls = []string{fmt.Sprintf("http://%s:%d/health", backend.Host, port)}
	case types.EngineImageCPP:
		port := backend.EffectiveImagePort()
		urls = []string{
			fmt.Sprintf("http://%s:%d/health", backend.Host, port),                // sdworker
			fmt.Sprintf("http://%s:%d/sdcpp/v1/capabilities", backend.Host, port), // голый sd-server
		}
	case types.EngineMedia:
		// R-Media: mediaworker отдаёт /health и /api/media/capabilities.
		// Второй адрес — на случай «голого» движка без нашего воркера (фаза B2),
		// но проверка того же порта: у media_gen один процесс-владелец.
		port := backend.EffectiveMediaPort()
		urls = []string{
			fmt.Sprintf("http://%s:%d/health", backend.Host, port),
			fmt.Sprintf("http://%s:%d/api/media/capabilities", backend.Host, port),
		}
	case types.EngineTrainer:
		// R853: у тренажёра /health без токена (генapi пропускает его до
		// проверки X-API-Token) — этого достаточно, чтобы запись была healthy.
		// /api/train/capabilities требует токен, поэтому как второй кандидат не
		// годится: балансер получил бы 401 и пометил живой узел нездоровым.
		port := backend.EffectiveTrainerPort()
		urls = []string{
			fmt.Sprintf("http://%s:%d/health", backend.Host, port),
		}
	case types.EngineUnimate:
		// R903: unimateworker отдаёт /health без токена; /api/unimate/
		// capabilities требует X-API-Token воркера, поэтому он проверяется
		// только как диагностическая проба с токеном (unimate Admin), а не
		// health-check'ом балансера. Плановая проба capabilities на healthy не
		// влияет: health важнее и не должен зависеть от секрета.
		port := backend.EffectiveUnimatePort()
		urls = []string{
			fmt.Sprintf("http://%s:%d/health", backend.Host, port),
			fmt.Sprintf("http://%s:%d/api/unimate/capabilities", backend.Host, port),
		}
	default:
		urls = []string{fmt.Sprintf("http://%s:%d/api/tags", backend.Host, backend.OllamaPort)}
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
	}

	var lastErr string
	for _, url := range urls {
		start := time.Now()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			lastErr = fmt.Sprintf("request error: %v", err)
			continue
		}

		resp, err := client.Do(req)
		if err != nil {
			lastErr = fmt.Sprintf("connection error: %v", err)
			continue
		}
		latency := time.Since(start)
		status := resp.StatusCode
		resp.Body.Close()

		if status != http.StatusOK {
			lastErr = fmt.Sprintf("status code: %d (url %s)", status, url)
			continue
		}

		result.Latency = latency
		result.Healthy = true
		return result
	}

	result.Healthy = false
	result.Error = lastErr
	return result
}

// GetStatus - получение статуса бэкенда
// GetStatus возвращает КОПИЮ статуса бэкенда.
//
// R66d (2026-09-22): раньше возвращался живой указатель из hc.results, а
// checkBackend() пишет те же поля (LastCheck/LastLatency/Healthy) под hc.mu уже
// после того, как вызывающий отпустил мьютекс, — то есть чтение статуса из
// другого потока было гонкой данных (-race: Write at health.go:135/140 by
// checkLoop, Previous read at tests/noagent_test.go:601). Копия сохраняет
// прежний API (указатель) и убирает окно.
func (hc *HealthChecker) GetStatus(backendID string) *HealthStatus {
	hc.mu.Lock()
	defer hc.mu.Unlock()

	status, ok := hc.results[backendID]
	if !ok || status == nil {
		return nil
	}
	cp := *status
	return &cp
}

// MarkUnhealthy — пометить backend как unhealthy (вызывается из proxy при persistent
// connection-level failures). Healthcheck (checkLoop) снимет метку через threshold
// успешных проверок. Используется чтобы не routing'ить запросы к мёртвому backend
// пока он не восстановится.
//
// Round 8 (2026-07-10): после 3 retry с backoff на connection_refused balancer
// вызывает MarkUnhealthy(reason), чтобы selectBackend исключил этот backend.
func (hc *HealthChecker) MarkUnhealthy(backendID string, reason string) {
	if hc == nil {
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	status, ok := hc.results[backendID]
	if !ok {
		status = &HealthStatus{Healthy: true}
		hc.results[backendID] = status
	}
	if status.Healthy {
		status.Healthy = false
		status.LastFailure = time.Now()
		if status.LastError == "" {
			status.LastError = reason
		}
		// ConsecutiveFails увеличим — при следующем checkLoop backend будет проверен
		// с более высоким приоритетом для восстановления статуса.
		status.ConsecutiveFails++
	}
}

// GetAllStatuses - получение всех статусов.
//
// R66d (2026-09-22): как и GetStatus, отдаём КОПИИ — иначе вызывающий
// (WebUI/health-handler) читает поля параллельно с записью из checkBackend.
func (hc *HealthChecker) GetAllStatuses() map[string]*HealthStatus {
	hc.mu.Lock()
	defer hc.mu.Unlock()

	result := make(map[string]*HealthStatus, len(hc.results))
	for id, status := range hc.results {
		if status == nil {
			continue
		}
		cp := *status
		result[id] = &cp
	}
	return result
}

// GetHealthyBackends - получение списка здоровых бэкендов
func (hc *HealthChecker) GetHealthyBackends() []string {
	hc.mu.Lock()
	defer hc.mu.Unlock()

	var healthy []string
	for id, status := range hc.results {
		if status.Healthy {
			healthy = append(healthy, id)
		}
	}
	return healthy
}

// SetStatusForTest — устанавливает произвольный HealthStatus для backend'а.
// Используется ТОЛЬКО в unit-тестах (F.γ handlers_health_test.go) для имитации
// healthcheck failures без выполнения реальных HTTP-запросов.
//
// Не thread-safe с горячей заменой состояния; для тестов достаточно
// (вызывается ДО чтения GetAllStatuses).
func (hc *HealthChecker) SetStatusForTest(backendID string, status *HealthStatus) {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.results == nil {
		hc.results = make(map[string]*HealthStatus)
	}
	if status == nil {
		delete(hc.results, backendID)
		return
	}
	hc.results[backendID] = status
}
