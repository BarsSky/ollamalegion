//go:build llama_stub

// reload_single_flight_r869_test.go — R869 (2026-12-10).
//
// ЖИВОЙ ДЕФЕКТ (A10, 2026-12-10). Async-ветка handleReloadModel отвечала 202 и
// запускала reload БЕЗ TryLockReload; параллельная auto-загрузка того же имени
// держала VRAM, reload планировал слои/окно по занятой памяти и грузил 43/64
// слоя вместо полной раскладки (930 МБ свободных, 300-секундные ходы).
//
// Тест фиксирует инвариант: пока заявка на загрузку/перезагрузку занята, второй
// reload не стартует параллельно, а получает 409 — без фоновой работы.
package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR869_ReloadAsyncRefusesWhenClaimBusy(t *testing.T) {
	oldBackend := backend
	defer func() { backend = oldBackend }()

	be, filename := backendWithTruncatedModel(t, "r869-busy-reload", 32, 8, 8, 1024, 1024*1024)
	backend = be

	// Чужая заявка: так выглядит параллельная auto-загрузка в момент reload.
	ok, err := be.TryLockReloadR303(filename, "concurrent-load")
	if err != nil || !ok {
		t.Fatalf("TryLockReloadR303: ok=%v err=%v", ok, err)
	}
	defer be.UnlockLoad(filename)

	body := `{"name":"` + filename + `","contextSize":8192}`
	req := httptest.NewRequest(http.MethodPost, "/api/models/reload?wait=false", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handleReloadModel(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (заявка занята, второй reload не стартует); body=%s",
			rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "another request") {
		t.Errorf("в отказе нет причины: %s", rec.Body.String())
	}

	// Заявка должна остаться за владельцем до его завершения.
	if locked, _ := be.TryLockLoadR303(filename, "third"); locked {
		be.UnlockLoad(filename)
		t.Fatal("второй reload освободил чужую заявку — возможна параллельная загрузка")
	}
}
