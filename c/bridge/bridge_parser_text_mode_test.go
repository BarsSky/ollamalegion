//go:build llama_stub

// bridge_parser_text_mode_test.go — R867-fix (2026-12-18): сторож контракта
// «мост кормит PEG-парсер только текстом».
//
// ЖИВОЙ ДЕФЕКТ. ChatParseSession.Feed передаёт common_chat_input без token_id
// (все tokens = LLAMA_TOKEN_NULL). Шаблонный парсер с vocab строит маркеры
// размышлений/вызовов как Token(<think>), Token(</think>), Token(<tool_call>);
// на тексте они не находятся. Qwen3.8 отдавал ответ в reasoning, Qwen4/Cline
// получал пустой структурный разбор и R909-восстановление с повторами вызова.
//
// Батчевый путь терял те же маркеры ещё раньше: bridge_token_to_piece
// декодировал их с special=false. Теперь special=true, а EOG не отдаётся.
//
// Запуск: go test -tags llama_stub ./c/bridge -run TestR867
package bridge

import (
	"bytes"
	"os"
	"testing"
)

func TestR867BridgeMarkersTextMode(t *testing.T) {
	parseSrc, err := os.ReadFile("csrc/chat_parse.cpp")
	if err != nil {
		t.Fatalf("чтение csrc/chat_parse.cpp: %v", err)
	}
	if !bytes.Contains(parseSrc, []byte("common_chat_templates_set_specials(tmpls.get(), common_peg_tokens{})")) {
		t.Fatal("chat_parse.cpp не очищает special-реестр parse-only шаблона: " +
			"Token-маркеры не совпадут с текстовыми чанками без token_id")
	}

	bridgeSrc, err := os.ReadFile("bridge.c")
	if err != nil {
		t.Fatalf("чтение bridge.c: %v", err)
	}
	for _, want := range []string{
		"llama_vocab_is_eog(im->vocab, (llama_token)token)",
		"llama_token_to_piece(im->vocab, (llama_token)token, out_buf, (int)buf_size - 1, 0, true)",
	} {
		if !bytes.Contains(bridgeSrc, []byte(want)) {
			t.Fatalf("bridge_token_to_piece потерял контракт батчевого потока: нет %q", want)
		}
	}
}
