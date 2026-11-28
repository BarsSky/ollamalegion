package balancer

// media_gate.go — R-Media (2026-11-25): VRAM-гейт медиа-генерации.
//
// ГДЕ РЕШЕНИЕ: types.DecideMediaVRAM (чистая функция, покрыта тестами). Здесь
// только сбор данных и отказ в форме клиента.
//
// ОТКУДА ЧИСЛА:
//   - оценка объёма — из capabilities воркера (limits.vramEstimateMb), кэш 30 с:
//     ходить за ней на каждый запрос дороже, чем сгенерировать короткий клип;
//   - свободная VRAM — из того же источника, что у image-гейта
//     (imageResources.freeVRAMFor): метрики воркера, иначе available_vram_mb
//     текстового соседа того же хоста. Если неизвестна — гейт мягкий.
//
// ЧЕГО НЕТ: удержания лока на всё время асинхронного задания. Решение о
// параллелизме уже принимает сам воркер (MEDIA_MAX_JOBS), а серверный лок на
// 202-ответ потребовал бы сторожа, который снимает его по завершению job'а —
// это отдельная фаза вместе с метриками. Здесь лок не даёт двум запросам
// одновременно пройти проверку и стартовать на одной карте: он держится на
// время запроса и снимается в defer.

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

const mediaEstimateTTL = 30 * time.Second

type mediaEstimateEntry struct {
	mb     int
	source string
	at     time.Time
}

var mediaEstimates = struct {
	mu   sync.Mutex
	byID map[string]mediaEstimateEntry
}{byID: map[string]mediaEstimateEntry{}}

// ---- эксклюзивный лок карты -------------------------------------------------
//
// Ключ — host#gpuN при известном gpuIndex, иначе весь хост (консервативно: не
// знаем, какую карту занял воркер). Замок живёт ОКНО ttl, а не до завершения
// задания: сторож асинхронной джобы появится вместе с метриками. Окно по
// умолчанию — не меньше 60 с, чтобы две генерации не стартовали одновременно
// на одной карте (воркер всё равно сериализует, но отказ должен быть дешёвым).
var mediaLocks = struct {
	mu      sync.Mutex
	expires map[string]time.Time
}{expires: map[string]time.Time{}}

func mediaGPUKey(b *types.Backend) string {
	if b == nil {
		return ""
	}
	if b.GPUIndex != nil {
		return b.Host + "#gpu" + strconv.Itoa(*b.GPUIndex)
	}
	return b.Host
}

func tryAcquireMediaGPU(key string, ttl time.Duration) bool {
	if key == "" {
		return true
	}
	if ttl < 60*time.Second {
		ttl = 60 * time.Second
	}
	now := time.Now()
	mediaLocks.mu.Lock()
	defer mediaLocks.mu.Unlock()
	if exp, ok := mediaLocks.expires[key]; ok && now.Before(exp) {
		return false
	}
	mediaLocks.expires[key] = now.Add(ttl)
	return true
}

// mediaGenerationSubmit — запросы, которые РЕАЛЬНО запускают генерацию.
// GET/DELETE и capabilities гейтить нельзя: иначе оператор не смог бы снять
// статус или отменить задание при занятой карте.
func mediaGenerationSubmit(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	return r.URL.Path == "/v1/media/jobs" || r.URL.Path == "/api/media/jobs"
}

// workerToken — токен для запроса capabilities у воркера. Порядок тот же, что
// у api-поверхности: MEDIA_API_TOKEN → CPPWORKER_API_TOKEN → LB_API_TOKEN.
func (mr *MediaRouter) workerToken(backendID string) string {
	if mr.proxy != nil {
		if b := mr.proxy.GetBackend(backendID); b != nil && b.CppWorkerApiToken != "" {
			return b.CppWorkerApiToken
		}
	}
	for _, name := range []string{"MEDIA_API_TOKEN", "CPPWORKER_API_TOKEN", "LB_API_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

// mediaVramEstimate — оценка VRAM из capabilities воркера (кэш 30 с).
// Возвращает 0, если воркер её не сообщает: для гейта это «неизвестно».
func (mr *MediaRouter) mediaVramEstimate(backendID string) (int, string) {
	mediaEstimates.mu.Lock()
	if e, ok := mediaEstimates.byID[backendID]; ok && time.Since(e.at) < mediaEstimateTTL {
		mediaEstimates.mu.Unlock()
		return e.mb, e.source
	}
	mediaEstimates.mu.Unlock()

	if mr.proxy == nil {
		return 0, "unknown"
	}
	b := mr.proxy.GetBackend(backendID)
	if b == nil {
		return 0, "unknown"
	}
	url := "http://" + b.Host + ":" + strconv.Itoa(b.EffectiveMediaPort()) + "/api/media/capabilities"
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, "unknown"
	}
	if tok := mr.workerToken(backendID); tok != "" {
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
	mediaEstimates.mu.Lock()
	mediaEstimates.byID[backendID] = mediaEstimateEntry{mb: mb, source: source, at: time.Now()}
	mediaEstimates.mu.Unlock()
	return mb, source
}

// mediaGate — true, если запрос можно обслуживать. Отказ уже записан в w.
func (mr *MediaRouter) mediaGate(w http.ResponseWriter, r *http.Request, backendID string) bool {
	// Запрос без токена всё равно получит 401 от воркера: гейт не должен
	// маскировать ошибку авторизации ответом 429 (её ищут негативные тесты).
	if r.Header.Get("X-API-Token") == "" && r.Header.Get("Authorization") == "" {
		return true
	}
	if mr.proxy == nil || mr.proxy.config == nil {
		return true
	}
	settings := mr.proxy.config.Balancing.Media
	required, src := mr.mediaVramEstimate(backendID)

	free := 0
	freeSrc := "unknown"
	if res := mr.proxy.imageResources(); res != nil {
		if b := mr.proxy.GetBackend(backendID); b != nil {
			free, freeSrc = res.freeVRAMFor(b.Host, nil)
		}
		if free <= 0 {
			// FALLBACK ОДНОГО УСТРОЙСТВА (живая проверка 2026-11-28). В
			// контейнерном стенде медиа-воркер живёт под своим host (mediaworker)
			// и по host не сопоставляется ни с текстовым (cppworker-gpu), ни с
			// image-воркером — при этом карта одна. Без этого fallback гейт
			// видел «неизвестно» и не отказывал никогда: проверено живьём —
			// оценка 8000 МБ при 7 ГБ свободных дала 202 вместо 503.
			free, freeSrc = res.poolFreeVRAM()
		}
	}

	verdict := types.DecideMediaVRAM(settings, required, free > 0, free, src)
	if verdict.Allowed {
		// Лок карты: гейт VRAM отвечает «влезает ли», лок — «не занята ли
		// другой генерацией прямо сейчас».
		ttl := time.Duration(settings.QueueWaitTimeoutSec) * time.Second
		var backend *types.Backend
		if mr.proxy != nil {
			backend = mr.proxy.GetBackend(backendID)
		}
		if tryAcquireMediaGPU(mediaGPUKey(backend), ttl) {
			return true
		}
		mediaCountRejected()
		w.Header().Set("Retry-After", "30")
		writeJSON(w, http.StatusTooManyRequests, map[string]interface{}{
			"error": map[string]interface{}{
				"code":    "media_gpu_busy",
				"message": "карта занята другой медиа-генерацией",
				"hint":    "повторите позже (Retry-After) или дождитесь завершения текущего задания",
			},
		})
		return false
	}
	logger.Get().Warnw("media request rejected by VRAM gate",
		"backend", backendID, "code", verdict.ReasonCode,
		"required_mb", verdict.RequiredMB, "free_mb", verdict.FreeMB,
		"headroom_mb", verdict.HeadroomMB, "free_source", freeSrc)
	// Счётчик отказа: тот же довод, что у лока карты выше. Без инкремента в этой
	// ветке «rejected» показывал бы только занятую карту, а отказ по нехватке
	// VRAM (самый частый на 8 ГБ) в метриках не появлялся бы вообще.
	mediaCountRejected()
	w.Header().Set("Retry-After", "30")
	writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
		"error": map[string]interface{}{
			"code":        string(verdict.ReasonCode),
			"message":     verdict.Message,
			"hint":        verdict.Hint,
			"required_mb": verdict.RequiredMB,
			"free_mb":     verdict.FreeMB,
			"headroom_mb": verdict.HeadroomMB,
			"free_source": freeSrc,
		},
	})
	return false
}
