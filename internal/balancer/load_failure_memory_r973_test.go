package balancer

// load_failure_memory_r973_test.go — R973 (2026-12-20): UI-сообщение
// балансера для уточнённых причин нехватки памяти (VRAM/RAM).

import (
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR973_MemoryFailureMessagesNameResource(t *testing.T) {
	cases := []struct {
		reason string
		need   string
	}{
		{"insufficient_vram", "VRAM"},
		{"insufficient_ram", "RAM"},
	}
	for _, tc := range cases {
		msg := loadFailureEventMessage(&types.LoadFailureInfo{
			Model:  "Qwen4-35B",
			Reason: tc.reason,
		})
		if !strings.Contains(msg, tc.need) {
			t.Errorf("сообщение %q не называет ресурс %s: %q", tc.reason, tc.need, msg)
		}
		if !strings.Contains(msg, "Qwen4-35B") {
			t.Errorf("сообщение %q потеряло имя модели: %q", tc.reason, msg)
		}
		if !strings.Contains(msg, "n_ctx") {
			t.Errorf("сообщение %q не подсказывает действие: %q", tc.reason, msg)
		}
	}
}
