// backend_ram_fit_r787_test.go — R787 (2026-11-27): «не влезает в VRAM» ≠ «не
// загрузить», если включён mmap и хватает RAM.
//
// ЖИВЫЕ ЧИСЛА ИЗ ДИАГНОСТИКИ 2026-11-27:
//
//	gate notice: «Узел A10-126 пропущен: модель Qwen3.8-27B-UD-Q4_K_M не влезает
//	в свободную VRAM (нужно 21178 МБ, свободно 20441 МБ)»
//	R493: свободный узел пропущен — модель не влезает в свободную VRAM
//	     backend=A10-126 free_mb=1763 need_mb=16486
//
// При mmap (дефолт воркера — включён) и десятках гигабайт свободной RAM это
// ложный отказ: часть весов может жить в RAM, скорость ниже, но работа есть.
// Здесь закреплено: разрешаем ТОЛЬКО когда mmap подтверждён и RAM известна и
// достаточна; «неизвестно» не трактуем как «хватит».
package balancer

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// r787ProxyWithNode — прокси с одним узлом и заданными VRAM/RAM.
func r787ProxyWithNode(t *testing.T, freeVRAMMB int, freeRAMMB uint64) *Proxy {
	t.Helper()
	p, _ := r659Proxy(t, r659Node{
		id: "a10", port: -1, slots: 1, active: 0,
		totalMB: 23028, freeMB: uint64(freeVRAMMB),
		loaded: []types.LlamaCppModel{r659LoadedModel(r659GiB*16, 8, 2, 64, 131072)},
	})
	p.metricsMgr.mu.Lock()
	if m := p.metricsMgr.metrics["a10"]; m != nil {
		m.System.MemoryFree = freeRAMMB
	}
	// Живой воркер с mmap отдаёт useMmap=true в /api/models; харнесс обязан
	// повторить это, иначе MMAP-источник честно скажет «mmap выключен».
	if lm := p.metricsMgr.llamaMetrics["a10"]; lm != nil {
		for i := range lm.LoadedModels {
			lm.LoadedModels[i].UseMmap = true
		}
	}
	p.metricsMgr.mu.Unlock()
	// Проверка снимка: тест не должен зависеть от того, что поллер успел стереть.
	if freeRAMMB > 0 {
		if got, known := p.backendRamFreeMBR787("a10"); !known || uint64(got) != freeRAMMB {
			t.Fatalf("RAM узла не видна тесту: got=%d known=%v want=%d", got, known, freeRAMMB)
		}
	}
	p.metricsMgr.MarkLlamaCppPolled("a10", time.Now())
	return p
}

// TestR787_RamFallbackAllowsWhenMmapAndRam — живой случай: веса не влезают, RAM с
// запасом, mmap не отключён профилем → загрузку разрешаем.
func TestR787_RamFallbackAllowsWhenMmapAndRam(t *testing.T) {
	p := r787ProxyWithNode(t, 1763, 40000)
	allow, shortfallMB, ramFreeMB, ramKnown, mmap, source := p.ramFallbackAllowsLoadR787(
		"a10", r659Model, 16486, 1763)
	if !allow || !ramKnown || !mmap {
		t.Fatalf("ожидалось разрешение: allow=%v ramKnown=%v mmap=%v source=%q", allow, ramKnown, mmap, source)
	}
	wantShort := 16486 - 1763
	if shortfallMB != wantShort {
		t.Fatalf("shortfall_mb = %d, ожидалось %d", shortfallMB, wantShort)
	}
	if ramFreeMB != 40000 {
		t.Fatalf("ram_free_mb = %d", ramFreeMB)
	}
}

// TestR787_RamFallbackRefusedWithoutEnoughRam — RAM есть, но недостаёт запаса.
func TestR787_RamFallbackRefusedWithoutEnoughRam(t *testing.T) {
	// недостаёт ~14723 МБ + запас 2048 → 4000 МБ явно мало.
	p := r787ProxyWithNode(t, 1763, 4000)
	allow, _, ramFreeMB, ramKnown, mmap, _ := p.ramFallbackAllowsLoadR787(
		"a10", r659Model, 16486, 1763)
	if allow {
		t.Fatalf("нельзя разрешать загрузку при RAM %d МБ", ramFreeMB)
	}
	if !ramKnown || !mmap {
		t.Fatalf("факты должны остаться известными: ramKnown=%v mmap=%v", ramKnown, mmap)
	}
}

// TestR787_RamFallbackRefusedWhenRamUnknown — «неизвестно» ≠ «хватит».
func TestR787_RamFallbackRefusedWhenRamUnknown(t *testing.T) {
	p := r787ProxyWithNode(t, 1763, 0) // агент не сообщил RAM
	allow, _, _, ramKnown, mmap, _ := p.ramFallbackAllowsLoadR787("a10", r659Model, 16486, 1763)
	if allow || ramKnown {
		t.Fatalf("при неизвестной RAM запрещено: allow=%v ramKnown=%v mmap=%v", allow, ramKnown, mmap)
	}
}

// TestR787_RamFallbackRespectsExplicitMmapOff — профиль явно выключил mmap: RAM
// не поможет, потому что без mmap веса обязаны целиком лежать в VRAM.
func TestR787_RamFallbackRespectsExplicitMmapOff(t *testing.T) {
	p := r787ProxyWithNode(t, 1763, 60000)
	off := false
	p.ReplaceModelProfiles(map[string]types.LlamaCppModelProfile{
		r659Model: {UseMmap: &off},
	})
	allow, _, _, _, mmap, source := p.ramFallbackAllowsLoadR787("a10", r659Model, 16486, 1763)
	if allow || mmap {
		t.Fatalf("mmap=false из профиля обязан запрещать RAM-fallback (source=%q)", source)
	}
}

// TestR787_ColdLoadWindowFitUsesRamFallback — проверка окна (KV) тоже должна
// разрешать частичную загрузку: без этого узел оставался «не влезает».
func TestR787_ColdLoadWindowFitUsesRamFallback(t *testing.T) {
	p := r787ProxyWithNode(t, 1000, 60000) // VRAM мало, RAM много
	fit := p.coldLoadWindowFitR659("a10", r659Model, 131072)
	if !fit.Verified {
		t.Fatalf("fit не верифицирован: %s", fit.Reason)
	}
	if !fit.Fits || !fit.RAMFallback {
		t.Fatalf("ожидалось разрешение через RAM: fits=%v ramFallback=%v reason=%q need=%d free=%d",
			fit.Fits, fit.RAMFallback, fit.Reason, fit.NeedMB, fit.FreeMB)
	}
	if fit.RAMFreeMB != 60000 {
		t.Fatalf("ram_free_mb = %d, ожидалось 60000", fit.RAMFreeMB)
	}
}
