//go:build llama_stub

// r909_bridge_batch_api_test.go — C-мост использует официальный batch-API llama.cpp.
//
// Зачем этот тест. R909 проверил встроенные средства llama.cpp:
//   - llama_context::decode() всё ещё требует n_tokens <= n_batch (GGML_ASSERT);
//   - C++ common_batch::get_sub_batch умеет резать один caller-owned batch, но
//     не планирует независимые сессии и generation-first;
//   - llama_batch_ext + llama_process — официальный C-API для батча.
//
// Поэтому Go-планировщик остаётся, а самодельный deprecated llama_batch-билдер
// не должен вернуться в штатный путь bridge_batched_decode.
package tests

import (
	"os"
	"strings"
	"testing"
)

func TestR909BridgeBatchedDecodeUsesOfficialBatchAPI(t *testing.T) {
	body, err := os.ReadFile("../c/bridge/bridge.c")
	if err != nil {
		t.Fatalf("не читается c/bridge/bridge.c: %v", err)
	}
	src := string(body)

	for _, want := range []string{
		"llama_batch_ext_init(im->context)",
		"llama_process(im->context, LLAMA_PROCESS_TYPE_DECODE, batch)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("bridge_batched_decode не использует официальный API: не найдено %q", want)
		}
	}

	// Старый самодельный билдер всё ещё объявлен (legacy C API/тесты), но
	// штатный decode не должен вызывать его на массиве sequences.
	if strings.Contains(src, "struct llama_batch batch = build_batched_batch(sequences, n_sequences)") {
		t.Error("bridge_batched_decode снова собирает deprecated llama_batch через build_batched_batch")
	}
}
