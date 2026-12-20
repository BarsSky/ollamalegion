package balancer

// unimate_gate.go — R903 (2026-12-16): VRAM-гейт генерации анимаций.
//
// Устроен по образцу media_gate.go и решает те же две задачи:
//   - влезает ли оценка модели (limits.vramEstimateMb из capabilities воркера)
//     в свободную VRAM карты (кэш оценки 30 с);
//   - не занята ли карта другим async-заданием (лок на окно queueWaitTimeoutSec).
//
// Оценка — максимум по включённым моделям воркера. Свободная VRAM берётся из
// того же источника, что у image/media (imageResources.freeVRAMFor с
// fallback на poolFreeVRAM). Если числа неизвестны, гейт мягкий (как media).

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

const unimateEstimateTTL = 30 * time.Second

type unimateEstimateEntry struct {
	mb     int
	source string
	at     time.Time
}

var unimateEstimates = struct {
	mu   sync.Mutex
	byID map[string]unimateEstimateEntry
}{byID: map[string]unimateEstimateEntry{}}

// unimateLocks — отдельный от mediaPools лок: unimateworker и mediaworker на
// одной карте не должны считать себя взаимно занятыми только из-за того, что
// оба используют общий ключ хоста. При этом решение о VRAM всё равно общее
// (свободная VRAM вычитается из реального снимка).
var unimateLocks = struct {
	mu      sync.Mutex
	expires map[string]time.Time
}{expires: map[string]time.Time{}}

func unimateGPUKey(b *types.Backend) string {
	if b == nil {
		return ""
	}
	if b.GPUIndex != nil {
		return b.Host + "#gpu" + strconv.Itoa(*b.GPUIndex)
	}
	return b.Host
}

func tryAcquireUnimateGPU(key string, ttl time.Duration) bool {
	if key == "" {
		return true
	}
	if ttl < 60*time.Second {
		ttl = 60 * time.Second
	}
	now := time.Now()
	unimateLocks.mu.Lock()
	defer unimateLocks.mu.Unlock()
	if exp, ok := unimateLocks.expires[key]; ok && now.Before(exp) {
		return false
	}
	unimateLocks.expires[key] = now.Add(ttl)
	return true
}

func unimateGenerationSubmit(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	return r.URL.Path == "/v1/unimate/jobs" || r.URL.Path == "/api/unimate/jobs"
}

// unimateWorkerToken — токен для запроса capabilities у воркера. Порядок:
// токен записи бэкенда → UNIMATE_API_TOKEN → CPPWORKER_API_TOKEN → LB_API_TOKEN.
func (ur *UnimateRouter) unimateWorkerToken(backendID string) string {
	if ur.proxy != nil {
		if b := ur.proxy.GetBackend(backendID); b != nil && b.CppWorkerApiToken != "" {
			return b.CppWorkerApiToken
		}
	}
	for _, name := range []string{"UNIMATE_API_TOKEN", "CPPWORKER_API_TOKEN", "LB_API_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

func (ur *UnimateRouter) unimateVramEstimate(backendID string) (int, string) {
	unimateEstimates.mu.Lock()
	if e, ok := unimateEstimates.byID[backendID]; ok && time.Since(e.at) < unimateEstimateTTL {
		unimateEstimates.mu.Unlock()
		return e.mb, e.source
	}
	unimateEstimates.mu.Unlock()

	if ur.proxy == nil {
		return 0, "unknown"
	}
	b := ur.proxy.GetBackend(backendID)
	if b == nil {
		return 0, "unknown"
	}
	url := "http://" + b.Host + ":" + strconv.Itoa(b.EffectiveUnimatePort()) + "/api/unimate/capabilities"
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, "unknown"
	}
	if tok := ur.unimateWorkerToken(backendID); tok != "" {
		req.Header.Set("X-API-Token", tok)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "worker_unreachable"
	}
	defer resp.Body.Close()
	var caps struct {
		Limits struct {
			VramEstimateMb int `json:"vramEstimateMb"`
		} `json:"limits"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&caps); err != nil {
		return 0, "unknown"
	}
	mb := caps.Limits.VramEstimateMb
	source := "worker_capabilities"
	unimateEstimates.mu.Lock()
	unimateEstimates.byID[backendID] = unimateEstimateEntry{mb: mb, source: source, at: time.Now()}
	unimateEstimates.mu.Unlock()
	return mb, source
}

// unimateGateResult — решение гейта без побочной записи в HTTP-ответ.
//
// Нужен и обычному HTTP-маршруту (unimateGate), и model-facing инструменту
// generate_animation (вариант B): инструмент не имеет ResponseWriter клиента,
// но обязан пройти тот же VRAM-гейт и тот же лок карты.
type unimateGateResult struct {
	Allowed    bool
	Status     int
	RetryAfter string
	Body       map[string]interface{}
}

// unimateGateCheck — арифметика гейта и захват лока. Без проверки auth-заголовков:
// это решение о ресурсах, а не о доступе.
func (ur *UnimateRouter) unimateGateCheck(backendID string) unimateGateResult {
	if ur.proxy == nil || ur.proxy.config == nil {
		return unimateGateResult{Allowed: true}
	}
	settings := ur.proxy.config.Balancing.Unimate
	required, src := ur.unimateVramEstimate(backendID)

	free := 0
	freeSrc := "unknown"
	if res := ur.proxy.imageResources(); res != nil {
		if b := ur.proxy.GetBackend(backendID); b != nil {
			free, freeSrc = res.freeVRAMFor(b.Host, nil)
		}
		if free <= 0 {
			// Один контейнерный стенд: unimateworker и текстовый/image бэкенды
			// живут под разными host-именами, но карта одна.
			free, freeSrc = res.poolFreeVRAM()
		}
	}

	verdict := types.DecideMediaVRAM(settings, required, free > 0, free, src)
	if verdict.Allowed {
		ttl := time.Duration(settings.QueueWaitTimeoutSec) * time.Second
		var backend *types.Backend
		if ur.proxy != nil {
			backend = ur.proxy.GetBackend(backendID)
		}
		if tryAcquireUnimateGPU(unimateGPUKey(backend), ttl) {
			return unimateGateResult{Allowed: true}
		}
		return unimateGateResult{
			Allowed: false, Status: http.StatusConflict, RetryAfter: "30",
			Body: map[string]interface{}{
				"error": map[string]interface{}{
					"code":    "unimate_gpu_busy",
					"message": "карта занята другой генерацией анимации",
					"hint":    "повторите позже (Retry-After) или дождитесь завершения текущего задания",
				},
			},
		}
	}
	logger.Get().Warnw("unimate request rejected by VRAM gate",
		"backend", backendID, "code", verdict.ReasonCode,
		"required_mb", verdict.RequiredMB, "free_mb", verdict.FreeMB,
		"headroom_mb", verdict.HeadroomMB, "free_source", freeSrc)
	message := verdict.Message
	hint := verdict.Hint
	if verdict.ReasonCode == types.MediaGateInsufficientVRAM {
		message = "анимационной модели не хватит VRAM на этой карте"
		hint = "выгрузите текстовую/медиа-модель, освободите карту или выключите гейт: balancing.unimate.gateDisabled=true"
	}
	return unimateGateResult{
		Allowed: false, Status: http.StatusServiceUnavailable, RetryAfter: "30",
		Body: map[string]interface{}{
			"error": map[string]interface{}{
				"code":        string(verdict.ReasonCode),
				"message":     message,
				"hint":        hint,
				"required_mb": verdict.RequiredMB,
				"free_mb":     verdict.FreeMB,
				"headroom_mb": verdict.HeadroomMB,
				"free_source": freeSrc,
			},
		},
	}
}

// unimateGate — true, если запрос можно обслуживать. Отказ уже записан в w.
func (ur *UnimateRouter) unimateGate(w http.ResponseWriter, r *http.Request, backendID string) bool {
	// Без токена запрос всё равно получит 401 от воркера — гейт не должен
	// маскировать ошибку авторизации отказом по VRAM.
	if r.Header.Get("X-API-Token") == "" && r.Header.Get("Authorization") == "" {
		return true
	}
	res := ur.unimateGateCheck(backendID)
	if res.Allowed {
		return true
	}
	if res.RetryAfter != "" {
		w.Header().Set("Retry-After", res.RetryAfter)
	}
	writeJSON(w, res.Status, res.Body)
	return false
}
