// backend_rejections_r818_test.go — R818 (2026-11-30): «не влезает в VRAM» ≠
// «не хватает памяти».
//
// ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «на втором стенде запас RAM 50 ГБ, а зачастую глупые
// ошибки, что не хватает памяти, хотя её много».
//
// В архивe 12:47 так и было: узел A10-126 при 82 777 МБ свободной RAM попадал в
// отказ с текстом «не влезает в свободную VRAM (нужно 5788, свободно 813) —
// уменьшите n_ctx/квант», хотя mmap-загрузка там была возможна (R787). Решение о
// загрузке RAM уже учитывало (canLoadModelNowR493), а ОБЪЯСНЕНИЕ очереди — нет:
// оператор видел «нехватку памяти» там, где памяти было вдоволь.
package balancer

import (
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// findRejectionR818 — найти отказ по бэкенду.
func findRejectionR818(list []backendRejectionR460, backendID string) (backendRejectionR460, bool) {
	for _, r := range list {
		if r.BackendID == backendID {
			return r, true
		}
	}
	return backendRejectionR460{}, false
}

// setMmapR818 — сообщить, что копия модели загружена с mmap (живой воркер отдаёт
// useMmap=true). Без этого предикат R787 честно ответит «mmap выключен» и отказ
// останется нехваткой — то есть тест проверял бы не то.
func setMmapR818(p *Proxy, backendID, model string) {
	p.metricsMgr.mu.Lock()
	defer p.metricsMgr.mu.Unlock()
	if lm := p.metricsMgr.llamaMetrics[backendID]; lm != nil {
		for i := range lm.LoadedModels {
			if lm.LoadedModels[i].Name == model {
				lm.LoadedModels[i].UseMmap = true
			}
		}
	}
}

// setRAMR818 — сообщить узлу свободную RAM (та же величина, что отдаёт /api/models).
func setRAMR818(p *Proxy, backendID string, freeMB uint64) {
	p.metricsMgr.mu.Lock()
	defer p.metricsMgr.mu.Unlock()
	if m := p.metricsMgr.metrics[backendID]; m != nil {
		m.System.MemoryFree = freeMB
	}
}

// TestR818_VRAMShortButRAMAllowsIsNotInsufficient — веса не влезают в VRAM, но
// RAM хватает: отказ НЕ должен называться vram_insufficient.
func TestR818_VRAMShortButRAMAllowsIsNotInsufficient(t *testing.T) {
	p := availProxyR493(t, map[string]int{"busy": 1, "free": 1})
	setMetricsR493(p, "busy", []string{"m27b"}, 20490) // копия существует и занята
	setMmapR818(p, "busy", "m27b")                     // и загружена с mmap (живой воркер)
	setMetricsR493(p, "free", nil, 813)                // свободной VRAM почти нет
	p.backends["busy"].ActiveReqs = 1
	setRAMR818(p, "free", 40000) // но RAM — 40 ГБ
	modelSizeSeamR817(t, "m27b", 15701*1024*1024)

	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)
	rej, ok := findRejectionR818(p.backendRejectionsR460("m27b", types1[0]), "free")
	if !ok {
		t.Fatal("узел без модели не попал в список отказов — условие теста не выполнено")
	}
	if rej.Reason == rejectVRAMInsufficientR460 {
		t.Fatalf("при 40 ГБ свободной RAM причина = %q («не хватает памяти»), detail=%q — "+
			"это и есть глупая ошибка из жалобы", rej.Reason, rej.Detail)
	}
	if rej.Reason != rejectModelAbsentR460 {
		t.Fatalf("причина = %q, ожидалась %q (модель не загружена, но загрузить можно)", rej.Reason, rejectModelAbsentR460)
	}
	if !strings.Contains(rej.Detail, "RAM") || !strings.Contains(rej.Detail, "mmap") {
		t.Fatalf("detail не объясняет, что память есть: %q", rej.Detail)
	}
	if rej.Numbers != nil && rej.Numbers.NeedMB > 0 && rej.Numbers.FreeMB > 0 {
		// Числа «нужно/свободно VRAM» тут уместны только как подробность, но
		// публиковать их как причину отказа (гейт-уведомление «уменьшите
		// n_ctx/квант») нельзя.
		t.Logf("detail с числами: %s", rej.Detail)
	}
}

// TestR818_VRAMShortAndRAMShortIsInsufficient — обратная сторона: если RAM тоже
// не хватает, отказ остаётся честной нехваткой VRAM с числами.
func TestR818_VRAMShortAndRAMShortIsInsufficient(t *testing.T) {
	p := availProxyR493(t, map[string]int{"busy": 1, "free": 1})
	setMetricsR493(p, "busy", []string{"m27b"}, 20490)
	setMmapR818(p, "busy", "m27b")
	setMetricsR493(p, "free", nil, 813)
	p.backends["busy"].ActiveReqs = 1
	setRAMR818(p, "free", 2048) // RAM мало: недостаёт 15 ГБ
	modelSizeSeamR817(t, "m27b", 15701*1024*1024)

	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)
	rej, ok := findRejectionR818(p.backendRejectionsR460("m27b", types1[0]), "free")
	if !ok {
		t.Fatal("узел без модели не попал в список отказов")
	}
	if rej.Reason != rejectVRAMInsufficientR460 {
		t.Fatalf("при нехватке и VRAM, и RAM причина = %q, ожидалась %q", rej.Reason, rejectVRAMInsufficientR460)
	}
	if rej.Numbers == nil || rej.Numbers.NeedMB == 0 {
		t.Fatal("у честного отказа нет чисел «нужно/свободно» — оператор не поймёт, чего не хватает")
	}
}

// TestR818_RAMUnknownStaysInsufficient — «RAM неизвестна» нельзя трактовать как
// «хватит» (правило R787): иначе отказ исчез бы на стенде без метрик.
func TestR818_RAMUnknownStaysInsufficient(t *testing.T) {
	p := availProxyR493(t, map[string]int{"busy": 1, "free": 1})
	setMetricsR493(p, "busy", []string{"m27b"}, 20490)
	setMetricsR493(p, "free", nil, 813)
	p.backends["busy"].ActiveReqs = 1
	modelSizeSeamR817(t, "m27b", 15701*1024*1024)

	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)
	rej, ok := findRejectionR818(p.backendRejectionsR460("m27b", types1[0]), "free")
	if !ok {
		t.Fatal("узел без модели не попал в список отказов")
	}
	if rej.Reason != rejectVRAMInsufficientR460 {
		t.Fatalf("при неизвестной RAM причина = %q, ожидалась %q", rej.Reason, rejectVRAMInsufficientR460)
	}
}
