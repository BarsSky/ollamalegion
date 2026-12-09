//go:build llama_stub

// handlers_chat_reasoning_r864_test.go — R864: reasoning из истории не теряется.
//
// Живой архив A10: 47/47 ходов reasoning_sent=false. Модель генерировала план,
// клиент его не получал (или получал только по явному think:true), и на
// следующем ходу не видела собственных размышлений — повторяла их заново.
// Теперь, если клиент вернул их полями thinking/reasoning/reasoning_content,
// они восстанавливаются think-блоком перед content при сборке промпта.
package main

import (
	"strings"
	"testing"
)

// TestR864_ReasoningRestoredInPrompt — assistant с thinking-полем получает
// think-блок в model-видимой форме.
func TestR864_ReasoningRestoredInPrompt(t *testing.T) {
	cases := []struct {
		name string
		msg  chatMessage
	}{
		{"thinking", chatMessage{Role: "assistant", Content: "ответ", Thinking: "план"}},
		{"reasoning", chatMessage{Role: "assistant", Content: "ответ", Reasoning: "план"}},
		{"reasoning_content", chatMessage{Role: "assistant", Content: "ответ", ReasoningContent: "план"}},
	}
	for _, tc := range cases {
		out := msgsToBridge([]chatMessage{tc.msg})
		if len(out) != 1 {
			t.Fatalf("%s: ожидалось одно сообщение", tc.name)
		}
		got := out[0].Content
		if !strings.Contains(got, " thinking") || !strings.Contains(got, "план") {
			t.Fatalf("%s: reasoning не восстановлен: %q", tc.name, got)
		}
		if !strings.HasSuffix(got, "ответ") && !strings.Contains(got, "ответ") {
			t.Fatalf("%s: content потерян: %q", tc.name, got)
		}
	}
}

// TestR864_ReasoningOnlyAssistantWithEmptyContent — tool-call ход без видимого
// content: think-блок остаётся, вызов не теряется.
func TestR864_ReasoningOnlyAssistantWithEmptyContent(t *testing.T) {
	msg := chatMessage{Role: "assistant", Thinking: "план", ToolCalls: []ollamaToolCall{{
		ID: "call_1", Type: "function",
		Function: ollamaToolCallFunction{Name: "editor", Arguments: []byte(`{"path":"a"}`)},
	}}}
	out := msgsToBridge([]chatMessage{msg})
	got := out[0].Content
	if !strings.Contains(got, "план") {
		t.Fatalf("reasoning потерян: %q", got)
	}
	if !strings.Contains(got, "call_1") {
		t.Fatalf("tool_calls потеряны: %q", got)
	}
}

// TestR864_NoDoubleThinking — клиент уже положил  thinking в content: второй блок
// сломал бы шаблон.
func TestR864_NoDoubleThinking(t *testing.T) {
	msg := chatMessage{Role: "assistant", Content: " thinking\nуже есть\n<｜end▁of▁thinking｜>\nответ", Thinking: "план"}
	out := msgsToBridge([]chatMessage{msg})
	if strings.Count(out[0].Content, " thinking") != 1 {
		t.Fatalf("think-блок задублирован: %q", out[0].Content)
	}
}

// TestR864_NonAssistantUntouched — system/user/tool не трогаем.
func TestR864_NonAssistantUntouched(t *testing.T) {
	msgs := []chatMessage{
		{Role: "system", Content: "sys", Thinking: "не должно попасть"},
		{Role: "user", Content: "вопрос", Reasoning: "не должно попасть"},
		{Role: "tool", Content: "результат", Thinking: "не должно попасть"},
	}
	out := msgsToBridge(msgs)
	for i := range out {
		if strings.Contains(out[i].Content, " thinking") {
			t.Fatalf("сообщение %d (%s) изменено", i, out[i].Role)
		}
	}
}
