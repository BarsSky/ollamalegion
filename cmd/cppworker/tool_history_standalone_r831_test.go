// tool_history_standalone_r831_test.go — R831 (2026-12-03): результаты
// инструментов уходят модели в ЕЁ формате (<tool_response>), а не плоским
// user-текстом «tool result (name): …».
//
// Фикстуры — из живого дампа Cline-сессии 2026-12-03: assistant(tool_calls
// editor) + role:"tool" с JSON-результатом Cline.
package main

import (
	"os"
	"strings"
	"testing"
)

// mustReadSourceR831 — исходник файла пакета для статической проверки проводки.
func mustReadSourceR831(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("чтение %s: %v", name, err)
	}
	return string(raw)
}

func capsQwen38R831() templateToolCaps {
	// Возможности реального шаблона qwen35 (проверено на tokenizer.chat_template
	// из GGUF: role == "tool" рисуется, tool_calls читаются, <function= есть).
	return templateToolCaps{
		StructuredCalls:     true,
		StandaloneTool:      true,
		ConsumesToolResults: true,
		FunctionTagCalls:    true,
		Known:               true,
	}
}

func liveToolTurnR831() []chatMessage {
	return []chatMessage{
		{Role: "user", Content: "Помоги сделать веб проект"},
		{
			Role:    "assistant",
			Content: "Теперь создаю Dockerfile для веб-панели:",
			ToolCalls: []ollamaToolCall{{
				ID:   "call_editor",
				Type: "function",
				Function: ollamaToolCallFunction{
					Name:      "editor",
					Arguments: []byte(`{"path":"d:/hub/web-panel/Dockerfile","new_text":"FROM python:3.11-slim\nWORKDIR /app"}`),
				},
			}},
		},
		{
			Role:       "tool",
			ToolName:   "editor",
			ToolCallID: "call_editor",
			Content:    `{"query":"edit:d:/hub/web-panel/Dockerfile","result":"File created successfully","success":true}`,
		},
	}
}

// Главная проверка: для шаблона, который сам рисует role="tool", результат
// идёт ролью tool и БЕЗ нашего префикса — шаблон обернёт его в <tool_response>.
func TestR831_StandaloneTemplateGetsNativeToolResults(t *testing.T) {
	t.Setenv("CPPWORKER_TOOL_RESULTS", "")
	hist := buildTemplateToolHistoryR831(liveToolTurnR831(), capsQwen38R831())

	if len(hist) != 3 {
		t.Fatalf("сообщений %d, ожидалось 3", len(hist))
	}
	last := hist[2]
	if last.Role != "tool" {
		t.Fatalf("роль результата = %q, ожидалась tool (иначе шаблон не нарисует <tool_response>)", last.Role)
	}
	if strings.HasPrefix(last.Content, "tool result (") {
		t.Fatalf("наш префикс остался: %q", last.Content)
	}
	if !strings.Contains(last.Content, "File created successfully") {
		t.Fatalf("результат потерян: %q", last.Content)
	}
	if last.ToolCallID != "call_editor" {
		t.Fatalf("tool_call_id = %q, ожидался call_editor", last.ToolCallID)
	}
	// Вызов остаётся текстом в форме модели (<function=...>) — так его рисует
	// шаблон и так модель его воспроизводит.
	if !strings.Contains(hist[1].Content, "<function=editor>") {
		t.Fatalf("вызов потерян из истории: %q", hist[1].Content)
	}
}

// Шаблон без собственной роли tool — прежний плоский вид (R246: иначе результат
// теряется целиком).
func TestR831_TemplateWithoutToolRoleKeepsLegacy(t *testing.T) {
	t.Setenv("CPPWORKER_TOOL_RESULTS", "")
	caps := templateToolCaps{StructuredCalls: false, StandaloneTool: false, ConsumesToolResults: false, Known: true}
	hist := buildTemplateToolHistoryR831(liveToolTurnR831(), caps)
	last := hist[len(hist)-1]
	if last.Role != "user" {
		t.Fatalf("роль = %q, ожидался user (легаси-флэт)", last.Role)
	}
	if !strings.HasPrefix(last.Content, "tool result (editor): ") {
		t.Fatalf("легаси-префикс потерян: %q", last.Content)
	}
}

// Gemma-подобный шаблон (структурные вызовы + сам рисует роль) — структурный
// путь, как и до R831 (не регрессируем R246).
func TestR831_StructuredPathUnchanged(t *testing.T) {
	t.Setenv("CPPWORKER_TOOL_RESULTS", "")
	caps := templateToolCaps{StructuredCalls: true, StandaloneTool: false, ConsumesToolResults: true, Known: true}
	hist := buildTemplateToolHistoryR831(liveToolTurnR831(), caps)
	if hist[1].Content != "Теперь создаю Dockerfile для веб-панели:" {
		t.Fatalf("структурный путь испортил content ассистента: %q", hist[1].Content)
	}
	if len(hist[1].ToolCalls) != 1 || hist[1].ToolCalls[0].Name != "editor" {
		t.Fatalf("структурный вызов потерян: %+v", hist[1].ToolCalls)
	}
}

// Рубильник возвращает прежний вид даже для шаблона с role="tool".
func TestR831_SwitchReturnsLegacy(t *testing.T) {
	t.Setenv("CPPWORKER_TOOL_RESULTS", "legacy")
	hist := buildTemplateToolHistoryR831(liveToolTurnR831(), capsQwen38R831())
	last := hist[len(hist)-1]
	if last.Role != "user" || !strings.HasPrefix(last.Content, "tool result (editor): ") {
		t.Fatalf("CPPWORKER_TOOL_RESULTS=legacy не вернул прежний вид: role=%q content=%q", last.Role, last.Content)
	}
}

// Сообщение tool без tool_call_id от клиента всё равно отдаётся ролью tool:
// шаблон Qwen рисует результат и без связки.
func TestR831_ToolWithoutIDStillNative(t *testing.T) {
	t.Setenv("CPPWORKER_TOOL_RESULTS", "")
	msgs := []chatMessage{
		{Role: "assistant", Content: "Смотрю файл.", ToolCalls: []ollamaToolCall{{
			Function: ollamaToolCallFunction{Name: "read_files", Arguments: []byte(`{"files":[{"path":"go.mod"}]}`)},
		}}},
		{Role: "tool", Content: "module ollama-loadbalancer"},
	}
	hist := buildTemplateToolHistoryR831(msgs, capsQwen38R831())
	last := hist[len(hist)-1]
	if last.Role != "tool" || last.Content != "module ollama-loadbalancer" {
		t.Fatalf("результат без id потерян: role=%q content=%q", last.Role, last.Content)
	}
	if last.ToolCallID == "" {
		t.Fatal("детерминированный id не подставлен")
	}
}

// Проводка: нативные точки рендера спрашивают форму у сборщика R831, а
// низкоуровневый fallback продолжает брать легаси-вид.
func TestR831_WiringNativePaths(t *testing.T) {
	files := map[string][]string{
		"template_tools.go":         {"buildTemplateToolHistoryR831(msgs, caps)", "buildTemplateToolHistoryR831(msgs2, caps)"},
		"handlers_chat_prompt.go":   {"buildTemplateToolHistoryR831(msgs, caps)"},
		"tools_stream_reasoning.go": {"buildTemplateToolHistoryR831(msgs, caps)"},
	}
	for file, needles := range files {
		src := mustReadSourceR831(t, file)
		for _, n := range needles {
			if !strings.Contains(src, n) {
				t.Errorf("%s: нет вызова %q — нативный путь остался на старой форме", file, n)
			}
		}
	}
	// Низкоуровневый llama_chat_apply_template не умеет role="tool" — там обязан
	// остаться легаси-вид (см. handlers_chat_prompt.go, fallback шаблона).
	promptSrc := mustReadSourceR831(t, "handlers_chat_prompt.go")
	if !strings.Contains(promptSrc, "buildLegacyToolHistory(msgs, caps)") {
		t.Error("handlers_chat_prompt.go: легаси-fallback для llama_chat_apply_template пропал")
	}
}
