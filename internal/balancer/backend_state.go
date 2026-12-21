package balancer

import (
	"fmt"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// contextKey - типизированный ключ для context.Value
type contextKey string

const modelContextKey contextKey = "model"
const streamContextKey contextKey = "stream"

// LatencyRecord — запись о времени ответа бэкенда для адаптивного расчёта таймаута.
type LatencyRecord struct {
	Timestamp time.Time `json:"timestamp"`
	LatencyMs int64     `json:"latencyMs"`
	Model     string    `json:"model"`
	Success   bool      `json:"success"`
}

// BackendState - состояние бэкенда
type BackendState struct {
	Backend    *types.Backend
	ActiveReqs int
	// ActiveReqsByModel — R1071: активные слоты по модели. ActiveReqs остаётся
	// суммой для прежних селекторов/UI; per-model допуск проверяет эту карту.
	ActiveReqsByModel map[string]int
	TotalRequests     int64 // Atomic: всего запросов на этот бэкенд
	LastUsed          time.Time
	MetricsHistory    []types.MetricsSnapshot       // История метрик для прогнозирования
	Prediction        types.Prediction              // Последний прогноз
	RequestHistory    []time.Time                   // Таймстемпы запросов для расчёта RPS (окно 60с)
	CalculatedRPS     float64                       // Вычисленный RPS
	WarmingUpModels   map[string]*types.WarmupState // Модели в превентивной загрузке
	AgentID           string                        // ID агента v2, прикреплённого к этому бэкенду
	ErrorCount        int                           // Счётчик ошибок
	TotalAttempts     int                           // Всего попыток

	// Адаптивный таймаут
	LatencyHistory  []LatencyRecord `json:"latencyHistory"`  // История задержек (до 100 записей)
	AdaptiveTimeout int             `json:"adaptiveTimeout"` // Текущий адаптивный таймаут (сек), 0 = использовать глобальный

	mu sync.Mutex
}

// usageForModelR1071 — активные и максимальные слоты для выбора бэкенда.
// R1071: если модель известна воркеру, селектор оценивает её собственный слот,
// а не суммарную занятость соседних моделей. Вызывающий держит state.mu.
func (s *BackendState) usageForModelR1071(model string) (active, capacity int) {
	active = s.ActiveReqs
	capacity = s.Backend.EffectiveMaxConcurrentRequests()
	if model == "" {
		return active, capacity
	}
	if cap, ok := s.Backend.ModelSlotCapacity(model); ok {
		return s.ActiveReqsByModel[model], cap
	}
	return active, capacity
}

// resolveBackendEngine — определяет эффективный движок конкретного бэкенда (ollama_api / llama_cpp).
func (p *Proxy) resolveBackendEngine(backend *types.Backend) types.BackendEngine {
	return types.ResolveEngine(backend.Engine, backend.Type)
}

// getBackendPort — возвращает порт инференса в зависимости от движка бэкенда.
func (p *Proxy) getBackendPort(backend *types.Backend) int {
	engine := p.resolveBackendEngine(backend)
	switch engine {
	case types.EngineLlamaCPP:
		if backend.CppWorkerPort > 0 {
			return backend.CppWorkerPort
		}
		// Modern llama.cpp CppWorker installations listen on 18092.
		// 18091 is legacy; kept for backwards compatibility with old deployments.
		logger.Get().Warnw("llama.cpp backend has no CppWorkerPort, using default",
			"backend", backend.ID, "default_port", 18092)
		return 18092 // default cppworker port (modern)
	case types.EngineImageCPP:
		// R-Image (2026-09-27): image-бэкенд — отдельный процесс на своём порту.
		// EffectiveImagePort(): ImagePort → CppWorkerPort → 18093.
		return backend.EffectiveImagePort()
	case types.EngineMedia:
		// R-Media (2026-11-25): медиа-воркер — отдельный процесс на своём порту.
		// EffectiveMediaPort(): MediaPort → 18096 (fallback на CppWorkerPort
		// намеренно отсутствует: 18092 — порт llama.cpp).
		return backend.EffectiveMediaPort()
	case types.EngineTrainer:
		// R853 (2026-12-04): тренажёр — контроль-плоскость на своём порту.
		// EffectiveTrainerPort(): TrainerPort → 18097.
		return backend.EffectiveTrainerPort()
	case types.EngineUnimate:
		// R903: unimateworker — генератор анимаций на своём порту.
		// EffectiveUnimatePort(): UnimatePort → 18100.
		return backend.EffectiveUnimatePort()
	default:
		return backend.OllamaPort
	}
}

// getBackendBaseURL — возвращает базовый URL бэкенда для инференса.
func (p *Proxy) getBackendBaseURL(backend *types.Backend) string {
	return fmt.Sprintf("http://%s:%d", backend.Host, p.getBackendPort(backend))
}

// backendHTTPAddrByID — возвращает базовый URL бэкенда по его ID
// (например, "http://cppworker:18092"). Используется preflight-helper'ом
// (см. preflight_helper.go) для POST /api/models/reload.
//
// Безопасен при unknown backendID: возвращает пустую строку, и caller
// может пропустить preflight (graceful degradation).
func (p *Proxy) backendHTTPAddrByID(backendID string) string {
	if p == nil {
		return ""
	}
	p.mu.RLock()
	state, exists := p.backends[backendID]
	p.mu.RUnlock()
	if !exists || state == nil || state.Backend == nil {
		return ""
	}
	return p.getBackendBaseURL(state.Backend)
}

// isLlamaCppBackend — проверяет, общается ли бэкенд по OpenAI-compat API.
//
// R56 (2026-09-03): мигрировано с `backend.Type == BackendTypeLlamaCpp` на
// `backend.EffectiveAPIStyle() == APIStyleOpenAICompatible`. Причина:
// R51.2 добавил поле Backend.ApiStyle + метод EffectiveAPIStyle(), но routing
// продолжал смотреть только на Type. Это значило, что явное переопределение
// ApiStyle=ollama-native на llama_cpp бэкенде (легитимный кейс: cppworker
// говорит нативный Ollama API) шло в OpenAI-compat path с бессмысленной
// трансляцией.
//
// Семантика для существующих конфигов НЕ меняется: EffectiveAPIStyle()
// при пустом ApiStyle выводит из Type (см. backend_type.go:67-71), что
// для текущих деплоев = ollama→ollama-native, llama_cpp→openai-compatible.
// Bit-identical для всех существующих тестов (см. backend_state_test.go).
//
// Reference: docs/archive/superpowers/specs/2026-09-03-routing-apistyle-migration.md
func (p *Proxy) isLlamaCppBackend(backend *types.Backend) bool {
	return backend.EffectiveAPIStyle() == types.APIStyleOpenAICompatible
}

// BackendHTTPBaseURLR476 — базовый URL бэкенда для диагностических запросов
// (R476). Тот же порт, что и для инференса: у llama.cpp это cppWorkerPort
// (18092), а не OllamaPort (11434). Без этого архив диагностики ходил на 11434
// и получал "connection refused" — проверено живой выгрузкой.
func (p *Proxy) BackendHTTPBaseURLR476(b types.Backend) string {
	if p == nil {
		return ""
	}
	return p.getBackendBaseURL(&b)
}
