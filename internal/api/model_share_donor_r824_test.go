// model_share_donor_r824_test.go — R824 (2026-12-02): донор — не приёмник переноса.
//
// ЖИВОЙ ФАКТ (скриншот «Поделиться моделью»). Перенос модели на
// cppworker-cyborg-bundled-agent завершился состоянием partial и ошибкой цели:
//
//	HTTP 409: {"error":"donor_cannot_host_models",
//	           "hint":"загрузкой на доноре владеет мастер раскладки (балансер)…",
//	           "reason":"rpc_server_enabled","role":"donor","status":"error"}
//
// Проверяется:
//  1. донор-приёмник отклоняется ДО первого байта: задание не открывает поток и
//     не делает ни одного запроса к воркерам источника/приёмника;
//  2. причина названа словами (донор держит только память мастера), а не «HTTP 409»;
//  3. обычный приёмник по-прежнему работает (регресс R89 не допускается).
package api

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR824_DonorTargetRefusedBeforeStream — донор не цель переноса.
func TestR824_DonorTargetRefusedBeforeStream(t *testing.T) {
	payload := bytes.Repeat([]byte("GGUF"), 1024)
	src := newShareMockWorker(t, payload, []string{"m.gguf"})
	dst := newShareMockWorker(t, nil, nil)
	server, ts := newShareTestServer(t, src, dst)
	// Роль донора у приёмника — ровно то состояние, в котором живой перенос падал.
	server.proxy.SetBackendRole("dst", types.BackendRoleDonor)

	code, job := startShare(t, ts, `{"source":"src","model":"m.gguf","targets":["dst"]}`)
	// 409 — существующий контракт хендлера: задание создано, но все цели отклонены,
	// то есть перенос невозможен. Нас интересует не код, а что он значит.
	if code != http.StatusConflict && code != http.StatusAccepted && code != http.StatusOK {
		t.Fatalf("POST share = %d, want 200/202/409", code)
	}
	final := job
	if state, _ := job["state"].(string); state == shareStateRunning {
		id, _ := job["id"].(string)
		if id == "" {
			t.Fatalf("в ответе нет id задания: %v", job)
		}
		final = waitShare(t, ts, id)
	}

	state, _ := final["state"].(string)
	if state != shareStateFailed {
		t.Errorf("state задания = %q, want %q (донор-приёмник отклоняет задание целиком)", state, shareStateFailed)
	}
	target := firstTarget(t, final)
	tstate, _ := target["state"].(string)
	if tstate != shareTargetFailed {
		t.Errorf("состояние цели = %q, want %q", tstate, shareTargetFailed)
	}
	errText, _ := target["error"].(string)
	if !strings.Contains(strings.ToLower(errText), "донор") &&
		!strings.Contains(strings.ToLower(errText), "donor") {
		t.Errorf("причина не называет донора: %q", errText)
	}
	// Главное: ни одного байта не поехало и ни одного запроса к воркерам не было.
	received, imports, exports := dst.snapshot()
	if len(received) != 0 || imports != 0 {
		t.Errorf("в донора-приёмник всё-таки ушло %d байт (%d импортов)", len(received), imports)
	}
	if exports != 0 {
		t.Errorf("источник открывали %d раз, хотя перенос отменён до потока", exports)
	}
}

// TestR824_PlainTargetStillWorks — обычный приёмник не сломан правкой.
func TestR824_PlainTargetStillWorks(t *testing.T) {
	payload := bytes.Repeat([]byte("GGUF"), 1024)
	src := newShareMockWorker(t, payload, []string{"m.gguf"})
	dst := newShareMockWorker(t, nil, nil)
	_, ts := newShareTestServer(t, src, dst)

	_, job := startShare(t, ts, `{"source":"src","model":"m.gguf","targets":["dst"]}`)
	id, _ := job["id"].(string)
	final := waitShare(t, ts, id)
	if state, _ := final["state"].(string); state != shareStateDone {
		t.Fatalf("state = %q, want %q: обычный приёмник обязан принимать модель", state, shareStateDone)
	}
	if received, imports, _ := dst.snapshot(); len(received) != len(payload) || imports != 1 {
		t.Errorf("приёмник получил %d байт за %d импортов, want %d за 1", len(received), imports, len(payload))
	}
}

