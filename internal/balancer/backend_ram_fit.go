// backend_ram_fit.go — R787 (2026-11-27): загрузка «не влезает в VRAM»,
// но влезает в RAM при mmap.
//
// ЖИВОЙ ДЕФЕКТ (диагностика 2026-11-27, кластер A10-126 / ASTRA-I9 / WIN-I9).
// Балансер отказывался поднимать модель на свободном узле:
//
//	gate notice: «Узел A10-126 пропущен: модель Qwen3.8-27B-UD-Q4_K_M не влезает
//	в свободную VRAM (нужно 21178 МБ, свободно 20441 МБ)»
//	R493: свободный узел пропущен — модель не влезает в свободную VRAM
//	     backend=A10-126 free_mb=1763 need_mb=16486
//
// При этом у воркера ВКЛЮЧЁН mmap (`CPPWORKER_USE_MMAP`/профиль, дефолт кода —
// true) и на хосте десятки гигабайт свободной RAM. С mmap модель НЕ обязана
// целиком лежать в VRAM: веса читаются из файла по требованию, часть слоёв
// считается на CPU, производительность ниже, но загрузка возможна. Отказ
// блокировал работу там, где всё в порядке, и оператор справедливо называл
// предупреждение неверным.
//
// ЧТО ЗДЕСЬ. Короткая дефицитная проверка: если веса не влезают в свободную
// VRAM, но mmap возможен и свободной RAM хватает на недостающее — загрузку
// РАЗРЕШАЕМ, но пишем честный факт (сколько МБ уйдёт в RAM и что скорость будет
// ниже). Если RAM неизвестна — не выдумываем: остаётся прежний отказ.
package balancer

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// R900: если агентская метрика System.MemoryFree ещё не пришла (сразу после
// старта/регистрации узла), RAM нельзя считать неизвестной — воркер уже отдаёт
// available_ram_mb в /api/models. Сеть не должна зваться на каждый fit:
// короткий кэш 15 с.
type workerMemoryProbeR900 struct {
	at       time.Time
	ramFree  int
	ramTotal int
	vramFree int
	maxNCtx  int
	ok       bool
}

var workerMemoryProbeCacheR900 = struct {
	mu sync.Mutex
	m  map[string]workerMemoryProbeR900
}{m: make(map[string]workerMemoryProbeR900)}

// workerMemoryProbeStaleTTL — сколько ещё можно опираться на последний
// удачный ответ RAM, если свежий probe не удался. R900 P1: один источник RAM
// (agent → worker → последний known+Ttl), а не «неизвестно» при одном сбое.
const workerMemoryProbeStaleTTL = 60 * time.Second

func workerMemoryStaleR900(backendID string, now time.Time) (workerMemoryProbeR900, bool) {
	workerMemoryProbeCacheR900.mu.Lock()
	v, ok := workerMemoryProbeCacheR900.m[backendID]
	workerMemoryProbeCacheR900.mu.Unlock()
	if !ok || !v.ok || v.at.IsZero() {
		return workerMemoryProbeR900{}, false
	}
	if now.Sub(v.at) > workerMemoryProbeStaleTTL {
		return workerMemoryProbeR900{}, false
	}
	return v, true
}

func probeWorkerMemoryR900(p *Proxy, backendID string) (workerMemoryProbeR900, bool) {
	now := time.Now()
	workerMemoryProbeCacheR900.mu.Lock()
	if v, ok := workerMemoryProbeCacheR900.m[backendID]; ok && now.Sub(v.at) < 15*time.Second {
		workerMemoryProbeCacheR900.mu.Unlock()
		return v, v.ok
	}
	workerMemoryProbeCacheR900.mu.Unlock()
	stale, staleOK := workerMemoryStaleR900(backendID, now)

	// R902: RAM-fallback — часть решения о загрузке. Сначала свежий planning-
	// снимок; /api/models читаем только для старого воркера без capacity/plan.
	plan, planErr := p.capacityPlanForBackendR902(backendID, "", false)
	if planErr == nil {
		if !plan.Fresh {
			return stale, staleOK
		}
		v := workerMemoryProbeR900{
			at: now, ramFree: int(plan.AvailableRAMMB), ramTotal: int(plan.TotalRAMMB),
			vramFree: int(plan.AvailableVRAMMB),
			ok:       plan.AvailableRAMMB > 0,
		}
		workerMemoryProbeCacheR900.mu.Lock()
		workerMemoryProbeCacheR900.m[backendID] = v
		workerMemoryProbeCacheR900.mu.Unlock()
		return v, v.ok
	}
	if !isCapacityPlanUnsupportedR902(planErr) {
		return stale, staleOK
	}

	base, token, ok := p.backendEndpointSnapshot(backendID)
	if !ok {
		return stale, staleOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/models", nil)
	if err != nil {
		return stale, staleOK
	}
	if token != "" {
		req.Header.Set("X-API-Token", token)
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return stale, staleOK
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return stale, staleOK
	}
	var doc struct {
		AvailableRamMB      int `json:"available_ram_mb"`
		RAMEffectiveAvailMB int `json:"ram_effective_avail_mb"`
		RAMUsableMB         int `json:"ram_usable_mb"`
		TotalRamMB          int `json:"total_ram_mb"`
		AvailableVRAM       int `json:"available_vram_mb"`
		MaxNCtx             int `json:"max_n_ctx"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return stale, staleOK
	}
	ramFree := doc.AvailableRamMB
	if doc.RAMUsableMB > 0 {
		ramFree = doc.RAMUsableMB
	} else if doc.RAMEffectiveAvailMB > 0 {
		ramFree = doc.RAMEffectiveAvailMB
	}
	v := workerMemoryProbeR900{
		at: now, ramFree: ramFree, ramTotal: doc.TotalRamMB,
		vramFree: doc.AvailableVRAM, maxNCtx: doc.MaxNCtx,
		ok: ramFree > 0,
	}
	workerMemoryProbeCacheR900.mu.Lock()
	workerMemoryProbeCacheR900.m[backendID] = v
	workerMemoryProbeCacheR900.mu.Unlock()
	return v, v.ok
}

// ramFallbackMarginMBR787 — запас сверх недостающей VRAM: mmap-страницы, буферы
// префилла и сам процесс воркера тоже живут в RAM. Без запаса «ровно впритык»
// означало бы «загрузили и упали по OOM» вместо честного отказа.
const ramFallbackMarginMBR787 = 2048

// backendRamFreeMBR787 — свободная RAM узла по последним метрикам агента.
//
// Источник — System.MemoryFree (МБ). Ноль/нет метрики = «неизвестно»: 0 не
// означает «памяти нет», иначе все узлы без агента разом стали бы непригодными.
func (p *Proxy) backendRamFreeMBR787(backendID string) (int, bool) {
	if p == nil || backendID == "" {
		return 0, false
	}
	// R996: сначала свежая агентская RAM / cached probe R900, и только потом
	// сетевая проба /api/capacity|/api/models — один порядок источников.
	if free, ok := p.backendRamFreeCachedR995(backendID); ok {
		return free, true
	}
	// R900: агентская метрика могла ещё не прийти. Воркер /api/models отдаёт
	// available_ram_mb; это тот же узел, а не выдумка. Без fallback свободная
	// RAM 77 GB выглядела как «неизвестна» → отказ/попытка вслепую.
	if probe, ok := probeWorkerMemoryR900(p, backendID); ok {
		return probe.ramFree, true
	}
	return 0, false
}

// backendRamFreeCachedR995 — RAM для fit-решений без сетевой пробы:
// свежая агентская метрика, иначе cached probe R900 (до 60 с). Нужна, чтобы
// placementFit и холодный старт не ходили в сеть под p.mu и одинаково видели
// последний известный RAM.
func (p *Proxy) backendRamFreeCachedR995(backendID string) (int, bool) {
	if p == nil || backendID == "" {
		return 0, false
	}
	if p.metricsMgr != nil {
		if metrics, ok := p.metricsMgr.SnapshotBackendMetrics(backendID); ok && metrics != nil {
			if free := int(metrics.System.MemoryFree); free > 0 {
				return free, true
			}
		}
	}
	if probe, ok := workerMemoryStaleR900(backendID, time.Now()); ok && probe.ramFree > 0 {
		return probe.ramFree, true
	}
	return 0, false
}

// modelMmapPossibleR787 — будет ли модель читаться через mmap при загрузке.
//
// Приоритет источников (первый, который знает ответ):
//  1. профиль модели: UseMmap задан явно (nil = «не менять» — не ответ);
//  2. уже загруженная копия этой модели в кластере: её фактический useMmap —
//     самое честное свидетельство (так она и загружена);
//  3. дефолт воркера: UseMmap=true (internal/cppbackend/config.go), поэтому
//     «неизвестно» трактуем как «mmap возможен», но с пометкой в логе.
func (p *Proxy) modelMmapPossibleR787(backendID, model string) (possible bool, source string) {
	if p == nil {
		return false, ""
	}
	if prof, ok := p.GetModelProfile(model); ok && prof.UseMmap != nil {
		return *prof.UseMmap, "profile"
	}
	if p.metricsMgr != nil {
		p.metricsMgr.mu.RLock()
		for id, lm := range p.metricsMgr.llamaMetrics {
			if lm == nil {
				continue
			}
			for _, m := range lm.LoadedModels {
				if m.Name != model {
					continue
				}
				useMmap := m.UseMmap
				p.metricsMgr.mu.RUnlock()
				_ = id
				return useMmap, "loaded:" + id
			}
		}
		p.metricsMgr.mu.RUnlock()
	}
	// Дефолт воркера: mmap включён, если профиль не сказал обратное.
	return true, "worker_default"
}

// ramFallbackAllowsFromMetricsR994 — общая проверка RAM-fallback по уже
// известным need/free/ram и признаку mmap, без сетевых проб. Нужна, чтобы
// placementFit и холодный старт 3c считали RAM-запас одинаково (R900, P0).
func ramFallbackAllowsFromMetricsR994(needMB, freeMB float64, ramFreeMB uint64, mmap bool) (bool, int) {
	if !mmap {
		return false, 0
	}
	shortfall := needMB - freeMB
	if shortfall <= 0 || ramFreeMB == 0 {
		return false, int(shortfall)
	}
	if float64(ramFreeMB) < shortfall+ramFallbackMarginMBR787 {
		return false, int(shortfall)
	}
	return true, int(shortfall)
}

// ramFallbackAllowsLoadR787 — можно ли поднять модель, даже если веса не
// влезают в свободную VRAM.
//
// Возвращает (allow, shortfallMB, ramFreeMB, ramKnown, mmap, source). При
// allow=true в лог и в уведомление гейта попадает честная формулировка: сколько
// МБ уйдёт в RAM.
func (p *Proxy) ramFallbackAllowsLoadR787(backendID, model string, needMB, freeMB float64) (
	allow bool, shortfallMB int, ramFreeMB int, ramKnown bool, mmap bool, source string) {
	shortfall := needMB - freeMB
	if shortfall <= 0 {
		return false, 0, 0, false, false, ""
	}
	mmap, source = p.modelMmapPossibleR787(backendID, model)
	if !mmap {
		return false, int(shortfall), 0, false, false, source
	}
	ramFree, known := p.backendRamFreeMBR787(backendID)
	if !known {
		return false, int(shortfall), 0, false, true, source
	}
	allowed, _ := ramFallbackAllowsFromMetricsR994(needMB, freeMB, uint64(ramFree), true)
	if !allowed {
		return false, int(shortfall), ramFree, true, true, source
	}
	return true, int(shortfall), ramFree, true, true, source
}

// logRAMFallbackLoadR787 — один Info на решение «грузим частично в RAM».
//
// Без этой строки оператор видит «загрузили модель, которая не влезала в VRAM» и
// не понимает, почему; с ней — конкретные числа и источник решения.
func logRAMFallbackLoadR787(backendID, model string, shortfallMB, ramFreeMB int, source, where string) {
	if logger.Get() == nil {
		return
	}
	logger.Get().Infow("R787: модель не влезает в VRAM целиком, но влезает в RAM (mmap) — грузим частично",
		"backend", backendID,
		"model", model,
		"shortfall_mb", shortfallMB,
		"ram_free_mb", ramFreeMB,
		"mmap_source", source,
		"where", where,
		"meaning", "часть весов останется в RAM: загрузка возможна, скорость декода будет ниже")
}
