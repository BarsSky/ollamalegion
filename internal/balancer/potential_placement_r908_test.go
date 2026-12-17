//go:build llama_stub

package balancer

import (
	"testing"

	"ollama-loadbalancer/internal/backendplacement"
	"ollama-loadbalancer/pkg/types"
)

func TestR9081_ThroughputDetailedByModelAndContext(t *testing.T) {
	p := &Proxy{}
	tr := p.throughputTrackerR598()
	tr.observeDetailedR908("b1", "m1", 8192, 1000, 20)
	tr.observeDetailedR908("b1", "m1", 32768, 800, 15)
	tr.observeDetailedR908("b2", "m2", 8192, 2000, 25)

	// Агрегат по узлу сохраняет прежнюю семантику R598.
	agg := p.throughputSnapshotR598()["b1"]
	if agg.PrefillCount != 2 || agg.DecodeCount != 2 {
		t.Fatalf("aggregate counts = %d/%d, want 2/2", agg.PrefillCount, agg.DecodeCount)
	}
	if agg.PrefillTPS != 940 || agg.DecodeTPS != 18.5 {
		t.Fatalf("aggregate = %.2f/%.2f, want 940/18.5 (EMA alpha 0.3)", agg.PrefillTPS, agg.DecodeTPS)
	}

	samples := p.ThroughputSamplesR908()
	if len(samples) != 3 {
		t.Fatalf("detailed samples = %d, want 3: %+v", len(samples), samples)
	}
	// Сортировка: backend, model, context.
	if samples[0].BackendID != "b1" || samples[0].Context != 8192 ||
		samples[1].Context != 32768 || samples[2].BackendID != "b2" {
		t.Fatalf("unexpected order: %+v", samples)
	}
	if samples[0].PrefillTPS != 1000 || samples[0].DecodeTPS != 20 {
		t.Fatalf("first detailed sample = %+v", samples[0])
	}
	if samples[1].PrefillTPS != 800 || samples[1].DecodeTPS != 15 {
		t.Fatalf("second detailed sample = %+v", samples[1])
	}
}

func TestR9081_ThroughputDetailedCap(t *testing.T) {
	tr := newThroughputEMAR598()
	for i := 0; i < maxThroughputModelKeysR908+1; i++ {
		tr.observeDetailedR908("b1", "m", i+1, 100, 10)
	}
	if got := len(tr.snapshotDetailedR908()); got != maxThroughputModelKeysR908 {
		t.Fatalf("detailed slices = %d, want cap %d", got, maxThroughputModelKeysR908)
	}
	if got := tr.snapshot()["b1"].DecodeCount; got != maxThroughputModelKeysR908+1 {
		t.Fatalf("aggregate decode count = %d, want %d", got, maxThroughputModelKeysR908+1)
	}
}

func TestR9081_ThroughputNilAndEmpty(t *testing.T) {
	var nilTracker *throughputEMAR598
	nilTracker.observeDetailedR908("b1", "m", 8192, 100, 10) // не должно паниковать
	if snap := nilTracker.snapshotDetailedR908(); snap != nil {
		t.Fatalf("nil tracker returned %+v", snap)
	}
	if got := (&Proxy{}).ThroughputSamplesR908(); got == nil || len(got) != 0 {
		t.Fatalf("empty proxy samples = %#v, want empty non-nil", got)
	}
}

func TestR9082_ModeParser(t *testing.T) {
	resetPotentialPlacementWarningsR908()
	t.Setenv(potentialPlacementEnvR908, "")
	if got := potentialPlacementModeR908(); got != potentialPlacementOffR908 {
		t.Fatalf("empty mode = %q, want off", got)
	}
	t.Setenv(potentialPlacementEnvR908, "shadow")
	if got := potentialPlacementModeR908(); got != potentialPlacementShadowR908 {
		t.Fatalf("shadow mode = %q, want shadow", got)
	}
	t.Setenv(potentialPlacementEnvR908, "soft")
	if got := potentialPlacementModeR908(); got != potentialPlacementSoftR908 {
		t.Fatalf("soft mode = %q, want soft", got)
	}
	t.Setenv(potentialPlacementEnvR908, "on")
	if got := potentialPlacementModeR908(); got != potentialPlacementOnR908 {
		t.Fatalf("on mode = %q, want on", got)
	}
}

// preparePotentialPlacementTestR908 — два узла с разным железом, оба проходят
// fit для 4-ГиБ модели. Возвращает прокси и restore тестового размера модели.
func preparePotentialPlacementTestR908(t *testing.T) (*Proxy, func()) {
	t.Helper()
	restore := setModelSizeBytesForTest(func(name string) int64 {
		if name == "m4b" {
			return int64(4) << 30
		}
		return 0
	})
	p := availProxyR493(t, map[string]int{"low": 1, "high": 1})
	setMetricsR493(p, "low", nil, 6000)
	setMetricsR493(p, "high", nil, 20000)
	setGpuR493(p, "low", 0, 8192, 6000, 0)
	setGpuR493(p, "high", 0, 24576, 20000, 0)
	p.metricsMgr.mu.Lock()
	for id, vram := range map[string]uint64{"low": 8192, "high": 24576} {
		m := p.metricsMgr.metrics[id]
		m.GPU.MemoryTotal = vram
		m.GPU.MemoryFree = map[string]uint64{"low": 6000, "high": 20000}[id]
		m.GPU.MemoryUsed = vram - m.GPU.MemoryFree
		m.GPU.GPUClock = map[string]int{"low": 1500, "high": 1800}[id]
		m.GPU.MemClock = map[string]int{"low": 6000, "high": 6250}[id]
		m.GPU.MemoryBusWidthBits = map[string]int{"low": 256, "high": 384}[id]
		m.GPU.Model = id
		m.GPU.Count = 1
		m.System.MemoryTotal = map[string]uint64{"low": 32 * 1024, "high": 64 * 1024}[id]
		m.System.CPU.ThreadCount = map[string]int{"low": 16, "high": 32}[id]
		m.Ollama.MaxConcurrentRequests = 1
	}
	p.metricsMgr.mu.Unlock()
	return p, restore
}

// TestR9082_ShadowDoesNotChangeColdLoadChoice — главное правило этапа:
// рекомендация по потенциалу пишется, но фактический выбор остаётся прежним.
func TestR9082_ShadowDoesNotChangeColdLoadChoice(t *testing.T) {
	p, restore := preparePotentialPlacementTestR908(t)
	defer restore()

	t.Setenv(potentialPlacementEnvR908, "off")
	offChoice := p.pickLoadableFromCandidatesR493([]string{"low", "high"}, "m4b")
	if offChoice != "high" {
		t.Fatalf("off choice = %q, want high (existing score preference)", offChoice)
	}

	t.Setenv(potentialPlacementEnvR908, "shadow")
	shadowChoice := p.pickLoadableFromCandidatesR493([]string{"low", "high"}, "m4b")
	if shadowChoice != offChoice {
		t.Fatalf("shadow changed choice: %q -> %q", offChoice, shadowChoice)
	}

	// Убеждаемся, что рекомендация действительно другая (иначе тест выше
	// проверял бы совпадение двух одинаковых путей). Лёгкая модель должна
	// рекомендовать менее мощный узел.
	burden := p.modelBurdenR908("m4b")
	if got := burden.Class(0, 0); got != "light" {
		t.Fatalf("burden class = %q, want light (weights only, KV unknown)", got)
	}
	cands := p.placementCandidatesByIDR908([]string{"low", "high"})
	rec, ok := backendplacement.Recommend(burden, cands, backendplacement.Options{})
	if !ok {
		t.Fatal("expected shadow recommendation")
	}
	if rec.BackendID != "low" {
		t.Fatalf("recommended = %q, want low for light model", rec.BackendID)
	}
}

// makePotentialSoftTieFixtureR908 — оба узла одинаковы для основного
// calculateScore (VRAM/RAM/CPU/слот), но потенциал разный. Тогда только soft
// может выбрать более слабый для лёгкой модели узел, не меняя первичные
// фильтры.
func makePotentialSoftTieFixtureR908(t *testing.T) (*Proxy, func()) {
	t.Helper()
	p, restore := preparePotentialPlacementTestR908(t)
	p.metricsMgr.mu.Lock()
	for _, id := range []string{"low", "high"} {
		m := p.metricsMgr.metrics[id]
		m.GPU.MemoryTotal = 8192
		m.GPU.MemoryUsed = 0
		m.GPU.MemoryFree = 8192
		m.System.MemoryTotal = 32 * 1024
		m.System.CPU.ThreadCount = 16
		m.GPU.GPUClock = 1500
		m.GPU.MemClock = 6000
		m.GPU.MemoryBusWidthBits = 256
		m.GPU.Count = 1
		m.GPU.Model = id
		m.Ollama.MaxConcurrentRequests = 1
	}
	low := p.metricsMgr.metrics["low"]
	low.GPU.GPUClockMax = 1500
	low.GPU.Cores = 2048
	high := p.metricsMgr.metrics["high"]
	high.GPU.GPUClockMax = 3000
	high.GPU.Cores = 8192
	p.metricsMgr.mu.Unlock()
	return p, restore
}

// TestR9082_SoftTieBreaksColdLoad — soft меняет выбор только среди равных по
// основному score кандидатов и только в сторону рекомендации потенциала.
func TestR9082_SoftTieBreaksColdLoad(t *testing.T) {
	p, restore := makePotentialSoftTieFixtureR908(t)
	defer restore()
	// Одинаковые первичные метрики; порядок high,low сохраняет orderCandidates.
	t.Setenv(potentialPlacementEnvR908, "off")
	offChoice := p.pickLoadableFromCandidatesR493([]string{"high", "low"}, "m4b")
	if offChoice != "high" {
		t.Fatalf("off choice = %q, want high (first tied candidate)", offChoice)
	}
	burden := p.modelBurdenR908("m4b")
	cands := p.placementCandidatesByIDR908([]string{"low", "high"})
	rec, ok := backendplacement.Recommend(burden, cands, backendplacement.Options{})
	if !ok || rec.BackendID != "low" {
		t.Fatalf("recommendation = %+v, want low for light model", rec)
	}

	t.Setenv(potentialPlacementEnvR908, "shadow")
	if got := p.pickLoadableFromCandidatesR493([]string{"high", "low"}, "m4b"); got != offChoice {
		t.Fatalf("shadow changed tied choice: %q -> %q", offChoice, got)
	}

	t.Setenv(potentialPlacementEnvR908, "soft")
	if got := p.pickLoadableFromCandidatesR493([]string{"high", "low"}, "m4b"); got != "low" {
		t.Fatalf("soft tie-break = %q, want low (potential recommendation)", got)
	}
}

// TestR9082_SoftTieBreaksColdStartOnDisk — тот же tie-breaker на 3c.
func TestR9082_SoftTieBreaksColdStartOnDisk(t *testing.T) {
	p, restore := makePotentialSoftTieFixtureR908(t)
	defer restore()
	catalogStoreR552(p, "low", []string{"m4b.gguf"}, "")
	catalogStoreR552(p, "high", []string{"m4b.gguf"}, "")
	t.Setenv(potentialPlacementEnvR908, "off")
	offChoice := p.findLeastLoadedOnDisk("m4b", p.getAllowedTypesList(types.BackendTypeLlamaCpp), nil, true)
	if offChoice != "high" {
		t.Fatalf("off cold-start on disk choice = %q, want high (id tie-break)", offChoice)
	}
	t.Setenv(potentialPlacementEnvR908, "soft")
	if got := p.findLeastLoadedOnDisk("m4b", p.getAllowedTypesList(types.BackendTypeLlamaCpp), nil, true); got != "low" {
		t.Fatalf("soft cold-start on disk choice = %q, want low (potential recommendation)", got)
	}
}

// TestR9093_OnModeUsesPotentialAcrossPrimaryScore — on, в отличие от soft, не
// требует равенства первичного score: рекомендация потенциала может заменить
// выбранный по score узел, но только среди уже прошедших жёсткие фильтры.
func TestR9093_OnModeUsesPotentialAcrossPrimaryScore(t *testing.T) {
	p, restore := preparePotentialPlacementTestR908(t)
	defer restore()
	t.Setenv(potentialPlacementEnvR908, "off")
	offChoice := p.pickLoadableFromCandidatesR493([]string{"low", "high"}, "m4b")
	if offChoice != "high" {
		t.Fatalf("off choice = %q, want high (primary score)", offChoice)
	}
	t.Setenv(potentialPlacementEnvR908, "on")
	if got := p.pickLoadableFromCandidatesR493([]string{"low", "high"}, "m4b"); got != "low" {
		t.Fatalf("on choice = %q, want low (potential recommendation for light model)", got)
	}
}

// TestR9093_OnModeColdStartOnDisk — та же полная политика на пути этапа 3c.
func TestR9093_OnModeColdStartOnDisk(t *testing.T) {
	p, restore := preparePotentialPlacementTestR908(t)
	defer restore()
	catalogStoreR552(p, "low", []string{"m4b.gguf"}, "")
	catalogStoreR552(p, "high", []string{"m4b.gguf"}, "")
	t.Setenv(potentialPlacementEnvR908, "off")
	if got := p.findLeastLoadedOnDisk("m4b", p.getAllowedTypesList(types.BackendTypeLlamaCpp), nil, true); got != "high" {
		t.Fatalf("off cold-start on disk choice = %q, want high (primary score)", got)
	}
	t.Setenv(potentialPlacementEnvR908, "on")
	if got := p.findLeastLoadedOnDisk("m4b", p.getAllowedTypesList(types.BackendTypeLlamaCpp), nil, true); got != "low" {
		t.Fatalf("on cold-start on disk choice = %q, want low (potential recommendation)", got)
	}
}

// TestR9082_ShadowColdStartOnDiskDoesNotDeadlockOrChangeChoice — второй путь
// холодного старта (этап 3c, findLeastLoadedOnDisk). Он держит p.mu, поэтому
// отдельно проверяем, что shadow-лог не берёт этот лок повторно и не меняет
// выбор.
func TestR9082_ShadowColdStartOnDiskDoesNotDeadlockOrChangeChoice(t *testing.T) {
	p, restore := preparePotentialPlacementTestR908(t)
	defer restore()
	catalogStoreR552(p, "low", []string{"m4b.gguf"}, "")
	catalogStoreR552(p, "high", []string{"m4b.gguf"}, "")
	t.Setenv(potentialPlacementEnvR908, "shadow")

	got := p.findLeastLoadedOnDisk("m4b", p.getAllowedTypesList(types.BackendTypeLlamaCpp), nil, true)
	if got != "high" {
		t.Fatalf("cold-start on disk choice = %q, want high (existing least-loaded/score rule)", got)
	}
}
