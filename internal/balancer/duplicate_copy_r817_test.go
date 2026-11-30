// duplicate_copy_r817_test.go — R817 (2026-11-30): вариант C — вторая копия
// модели поднимается только если встанет на свободном узле БЕЗ деградации.
//
// ЖИВОЙ ОСНОВАТЕЛЬ (ASTRA-I9): вторая копия 9B поднялась с 13/32 слоёв на GPU
// (часть весов в RAM) и выдавала 248 с на ответ — клиент обрывался. Такая копия
// параллелизма не даёт, но занимает память. При этом на 27B две копии занимают
// обе карты по ~93 % (архив A10-126: 20831 из 22502 МБ).
//
// ЧТО ПРОВЕРЯЕТСЯ:
//   - дубль запрещён, когда веса не влезают в свободную VRAM узла;
//   - дубль разрешён, когда влезают;
//   - ХОЛОДНЫЙ СТАРТ не затронут: если копий нет вовсе, загрузка идёт (R552 —
//     «балансер не грузит, а ждёт» не должен вернуться);
//   - политику можно вернуть к прежней (always) или ужесточить (never).
package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// modelSizeSeamR817 — задать размер модели на время теста.
func modelSizeSeamR817(t *testing.T, model string, sizeBytes int64) {
	t.Helper()
	restore := setModelSizeBytesForTest(func(name string) int64 {
		if name == model {
			return sizeBytes
		}
		return 0
	})
	t.Cleanup(restore)
}

// TestR817_DuplicateDeniedWhenWouldDegrade — главный случай варианта C.
func TestR817_DuplicateDeniedWhenWouldDegrade(t *testing.T) {
	t.Setenv("LB_DUPLICATE_COPY_POLICY", "")
	p := scenarioR493(t) // master занят прогретой копией, free свободен
	catalogStoreR552(p, "free", []string{"m27b.gguf"}, "")
	// Веса 15.7 ГБ — на свободном узле всего 4 ГБ: копия встала бы частично в RAM.
	modelSizeSeamR817(t, "m27b", 15701*1024*1024)
	setMetricsR493(p, "free", nil, 4096)

	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)
	if allowed, reason := p.duplicateCopyAllowedR817("free", "m27b", types1); allowed {
		t.Fatalf("дубль разрешён при нехватке VRAM (reason=%q) — это и есть копия, которая едет медленно", reason)
	} else if reason != "duplicate_would_degrade" {
		t.Fatalf("причина = %q, ожидалась duplicate_would_degrade", reason)
	}
	if got := p.pickLoadableFreeBackendR493("m27b", types1); got != "" {
		t.Fatalf("выбран узел %q под деградированный дубль: заявка должна ждать слот существующей копии", got)
	}
}

// TestR817_DuplicateAllowedWhenFits — дубль разрешён, когда копия встанет целиком.
func TestR817_DuplicateAllowedWhenFits(t *testing.T) {
	t.Setenv("LB_DUPLICATE_COPY_POLICY", "")
	p := scenarioR493(t)
	catalogStoreR552(p, "free", []string{"m27b.gguf"}, "")
	modelSizeSeamR817(t, "m27b", 4*1024*1024*1024) // 4 ГБ при свободных 20 ГБ
	setMetricsR493(p, "free", nil, 20490)

	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)
	if allowed, reason := p.duplicateCopyAllowedR817("free", "m27b", types1); !allowed {
		t.Fatalf("дубль запрещён, хотя веса влезают (reason=%q)", reason)
	}
	if got := p.pickLoadableFreeBackendR493("m27b", types1); got != "free" {
		t.Fatalf("при влезающих весах должен выбираться свободный узел, got %q", got)
	}
}

// TestR817_ColdStartStillLoads — регресс-страж R552: если копий нет вовсе, это не
// дубль, и загрузка обязана начаться.
func TestR817_ColdStartStillLoads(t *testing.T) {
	t.Setenv("LB_DUPLICATE_COPY_POLICY", "")
	p := availProxyR493(t, map[string]int{"busy": 1, "free": 1})
	setMetricsR493(p, "busy", nil, 20490)
	setMetricsR493(p, "free", nil, 20490)
	p.backends["busy"].ActiveReqs = 1
	catalogStoreR552(p, "free", []string{"m27b.gguf"}, "")
	// Размер задан и влезает: холодный старт не подпадает под политику C.
	modelSizeSeamR817(t, "m27b", 4*1024*1024*1024)

	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)
	if allowed, reason := p.duplicateCopyAllowedR817("free", "m27b", types1); !allowed || reason != "cold_start_no_copy" {
		t.Fatalf("холодный старт отвергнут политикой дублей: allowed=%v reason=%q (R552 сломан)", allowed, reason)
	}
	if got := p.pickLoadableFreeBackendR493("m27b", types1); got != "free" {
		t.Fatalf("при пустой VRAM загрузка должна идти на свободный узел, got %q — вернулась жалоба «не грузит, а ждёт»", got)
	}
}

// TestR817_PolicyAlwaysRestoresPreviousBehaviour — оператор может вернуть прежнее
// поведение одной переменной.
func TestR817_PolicyAlwaysRestoresPreviousBehaviour(t *testing.T) {
	t.Setenv("LB_DUPLICATE_COPY_POLICY", "always")
	p := scenarioR493(t)
	catalogStoreR552(p, "free", []string{"m27b.gguf"}, "")
	modelSizeSeamR817(t, "m27b", 15701*1024*1024)
	setMetricsR493(p, "free", nil, 4096)

	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)
	// Проверяем само решение политики: предикат canLoadModelNowR493 здесь
	// отвергнет узел по VRAM (в фикстуре RAM узла неизвестна, R787 не подтверждён),
	// поэтому «always» проверяется на решении о дубле, а не на выборе узла.
	if allowed, reason := p.duplicateCopyAllowedR817("free", "m27b", types1); !allowed {
		t.Fatalf("при policy=always дубль запрещён (reason=%q)", reason)
	} else if reason != "" {
		t.Fatalf("при policy=always причина отказа должна быть пустой, got %q", reason)
	}
}

// TestR817_PolicyNeverWaitsForSlot — ужесточение: дубль запрещён всегда.
func TestR817_PolicyNeverWaitsForSlot(t *testing.T) {
	t.Setenv("LB_DUPLICATE_COPY_POLICY", "never")
	p := scenarioR493(t)
	catalogStoreR552(p, "free", []string{"m27b.gguf"}, "")
	modelSizeSeamR817(t, "m27b", 4*1024*1024*1024)
	setMetricsR493(p, "free", nil, 20490)

	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)
	if allowed, reason := p.duplicateCopyAllowedR817("free", "m27b", types1); allowed || reason != "duplicate_disabled" {
		t.Fatalf("policy=never: allowed=%v reason=%q", allowed, reason)
	}
	// Холодный старт остаётся разрешённым даже при never: иначе клиент ждал бы
	// копию, которую никто не создаст.
	if allowed, reason := p.duplicateCopyAllowedR817("free", "незагруженная", types1); !allowed {
		t.Fatalf("policy=never сломал холодный старт: reason=%q", reason)
	}
}

// TestR817_UnknownSizeKeepsLoadable — размер модели неизвестен: политика не
// выдумывает вердикт (иначе на стенде без каталога загрузка перестала бы идти).
func TestR817_UnknownSizeKeepsLoadable(t *testing.T) {
	t.Setenv("LB_DUPLICATE_COPY_POLICY", "")
	p := scenarioR493(t)
	catalogStoreR552(p, "free", []string{"m27b.gguf"}, "")
	types1 := p.getAllowedTypesList(types.BackendTypeLlamaCpp)

	if allowed, reason := p.duplicateCopyAllowedR817("free", "m27b", types1); !allowed {
		t.Fatalf("при неизвестном размере модели дубль запрещён (reason=%q) — это остановило бы загрузку", reason)
	} else if reason != "size_unknown" {
		t.Fatalf("причина = %q, ожидалась size_unknown", reason)
	}
}
