// history_compact_r838_test.go — R838 (2026-12-03): сжатие старых тел вызовов
// и результатов инструментов в истории.
//
// Фикстуры — из живого дампа Cline (worker-request-last2.json): тела editor до
// 71827 символов и результаты run_commands по 1.6-3.6 КБ.
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func bigCallR838(name, path, body string) ollamaToolCall {
	args, _ := json.Marshal(map[string]string{"path": path, "new_text": body})
	return ollamaToolCall{
		ID:       "call_" + name,
		Type:     "function",
		Function: ollamaToolCallFunction{Name: name, Arguments: args},
	}
}

// История «как у агента»: 4 вызова editor, у каждого тело на 2000 символов.
func historyWithBodiesR838(n int) []chatMessage {
	msgs := []chatMessage{{Role: "user", Content: "сделай проект"}}
	for i := 0; i < n; i++ {
		body := strings.Repeat("line of file body; ", 120) // ~2280 символов
		msgs = append(msgs,
			chatMessage{Role: "assistant", Content: "создаю файл", ToolCalls: []ollamaToolCall{
				bigCallR838("editor", "d:/hub/file"+string(rune('a'+i))+".py", body),
			}},
			chatMessage{Role: "tool", ToolName: "editor", ToolCallID: "call_editor",
				Content: `{"result":"File created successfully","success":true}`},
		)
	}
	return msgs
}

// Старые тела вырезаются, свежие (последние 2 вызова) остаются.
func TestR838_OldBodiesTrimmedRecentKept(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	msgs := historyWithBodiesR838(4)
	out := historyCompactR838(msgs, "m")

	// Первые два вызова сжаты: тело стало маркером, путь сохранён.
	for _, i := range []int{1, 3} {
		var args map[string]interface{}
		if err := json.Unmarshal(out[i].ToolCalls[0].Function.Arguments, &args); err != nil {
			t.Fatalf("аргументы %d испорчены: %v", i, err)
		}
		body, _ := args["new_text"].(string)
		if !strings.Contains(body, "вырезано при сжатии истории") {
			t.Fatalf("вызов %d: тело не сжато: %q", i, body[:60])
		}
		if args["path"] == "" {
			t.Fatalf("вызов %d: потерян путь файла", i)
		}
	}
	// Последние два вызова целы.
	for _, i := range []int{5, 7} {
		var args map[string]interface{}
		if err := json.Unmarshal(out[i].ToolCalls[0].Function.Arguments, &args); err != nil {
			t.Fatalf("аргументы %d испорчены: %v", i, err)
		}
		body, _ := args["new_text"].(string)
		if len(body) < 1200 {
			t.Fatalf("свежий вызов %d урезан: %d символов", i, len(body))
		}
	}
	// Входной срез не мутирован (по нему строится второй промпт).
	if len(msgs[1].ToolCalls[0].Function.Arguments) < 1200 {
		t.Fatal("входной срез мутирован сжатием")
	}
}

// Старые результаты инструментов сокращаются, свежие — нет.
func TestR838_OldToolResultsTrimmed(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	big := strings.Repeat("command output line\n", 120) // ~2400
	msgs := []chatMessage{
		{Role: "assistant", Content: "", ToolCalls: []ollamaToolCall{bigCallR838("run_commands", "dir", "")}},
		{Role: "tool", ToolName: "run_commands", Content: big},
		{Role: "assistant", Content: "", ToolCalls: []ollamaToolCall{bigCallR838("run_commands", "dir", "")}},
		{Role: "tool", ToolName: "run_commands", Content: big},
		{Role: "assistant", Content: "", ToolCalls: []ollamaToolCall{bigCallR838("run_commands", "dir", "")}},
		{Role: "tool", ToolName: "run_commands", Content: big},
	}
	out := historyCompactR838(msgs, "m")
	if !strings.Contains(out[1].Content, "вывод инструмента сокращён") {
		t.Fatalf("старый результат не сокращён: %q", out[1].Content[:80])
	}
	if len(out[5].Content) != len(big) {
		t.Fatalf("свежий результат изменён: %d vs %d", len(out[5].Content), len(big))
	}
}

// Проза ассистента, system и user не трогаются.
func TestR838_ProseUntouched(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	prose := strings.Repeat("это прозаический ответ модели. ", 200) // ~6000
	msgs := []chatMessage{
		{Role: "system", Content: prose},
		{Role: "user", Content: prose},
		{Role: "assistant", Content: prose},
		{Role: "assistant", Content: "", ToolCalls: []ollamaToolCall{bigCallR838("editor", "a", strings.Repeat("x", 2000))}},
		{Role: "tool", ToolName: "editor", Content: "ok"},
		{Role: "assistant", Content: "", ToolCalls: []ollamaToolCall{bigCallR838("editor", "b", strings.Repeat("y", 2000))}},
		{Role: "tool", ToolName: "editor", Content: "ok"},
	}
	out := historyCompactR838(msgs, "m")
	for _, i := range []int{0, 1, 2} {
		if out[i].Content != msgs[i].Content {
			t.Fatalf("сообщение %d изменено", i)
		}
	}
}

// Мало вызовов (меньше порога) — ничего не сжимаем.
func TestR838_FewCallsNoop(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	msgs := historyWithBodiesR838(2)
	out := historyCompactR838(msgs, "m")
	if out[1].ToolCalls[0].Function.Arguments == nil ||
		len(out[1].ToolCalls[0].Function.Arguments) < 1200 {
		t.Fatal("при двух вызовах сжатие не должно применяться")
	}
}

// По умолчанию ВЫКЛЮЧЕНО: на модели с обычной attention сжатие рвёт
// переиспользование префикса (меняется старая часть промпта), поэтому это
// осознанный выбор оператора, а не поведение по умолчанию.
func TestR838_DefaultOff(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "")
	msgs := historyWithBodiesR838(4)
	out := historyCompactR838(msgs, "m")
	if len(out[1].ToolCalls[0].Function.Arguments) < 1200 {
		t.Fatal("по умолчанию сжатие не должно применяться")
	}
}

// Рубильник.
func TestR838_SwitchOff(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "off")
	msgs := historyWithBodiesR838(4)
	out := historyCompactR838(msgs, "m")
	if len(out[1].ToolCalls[0].Function.Arguments) < 1200 {
		t.Fatal("при CPPWORKER_HISTORY_COMPACT=off история не должна меняться")
	}
}

// OpenAI-форма аргументов (строка с JSON внутри) тоже сжимается.
func TestR838_OpenAIStringArguments(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	inner, _ := json.Marshal(map[string]string{"path": "d:/x/a.py", "new_text": strings.Repeat("z", 2000)})
	calls := func() []ollamaToolCall {
		return []ollamaToolCall{{
			ID:       "call_x",
			Function: ollamaToolCallFunction{Name: "editor", Arguments: json.RawMessage(mustJSON(t, string(inner)))},
		}}
	}
	msgs := []chatMessage{
		{Role: "assistant", ToolCalls: calls()},
		{Role: "tool", ToolName: "editor", Content: "ok"},
		{Role: "assistant", ToolCalls: calls()},
		{Role: "tool", ToolName: "editor", Content: "ok"},
		{Role: "assistant", ToolCalls: calls()},
		{Role: "tool", ToolName: "editor", Content: "ok"},
	}
	out := historyCompactR838(msgs, "m")
	// OpenAI-форма: arguments — строка с JSON внутри, поэтому разворачиваем дважды.
	var innerStr string
	if err := json.Unmarshal(out[0].ToolCalls[0].Function.Arguments, &innerStr); err != nil {
		t.Fatalf("аргументы OpenAI-формы испорчены (не строка): %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(innerStr), &parsed); err != nil {
		t.Fatalf("внутренний JSON испорчен: %v", err)
	}
	s, _ := parsed["new_text"].(string)
	if !strings.Contains(s, "вырезано") {
		t.Fatalf("тело OpenAI-формы не сжато: %q", s[:40])
	}
	if parsed["path"] == "" {
		t.Fatal("потерян path в OpenAI-форме")
	}
}

// Проводка: сжатие применяется в обоих сборщиках промпта, ПОСЛЕ гигиены R830.
func TestR838_Wiring(t *testing.T) {
	for _, file := range []string{"handlers_chat_prompt.go", "tools_stream_reasoning.go"} {
		src := mustReadSourceR831(t, file)
		if !strings.Contains(src, "historyCompactR838(msgs, modelName)") {
			t.Fatalf("%s: нет вызова historyCompactR838", file)
		}
		hyg := strings.Index(src, "historyHygieneR830(msgs, modelName)")
		comp := strings.Index(src, "historyCompactR838(msgs, modelName)")
		if hyg >= 0 && comp >= 0 && comp < hyg {
			t.Fatalf("%s: сжатие стоит ДО гигиены — сначала надо убрать утёкшие хвосты", file)
		}
	}
}

func mustJSON(t *testing.T, s string) []byte {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// R839: режим auto — сжатие включается ТОЛЬКО когда мост уже наблюдал
// неудачный откат префикса (гибридная память), и выключается, когда
// переиспользование работает (обычная attention).
func TestR839_AutoModeByObservedReuse(t *testing.T) {
	msgs := historyWithBodiesR838(4)
	cases := []struct {
		name      string
		supported bool
		known     bool
		wantTrim  bool
	}{
		{"наблюдений нет (только загрузились)", false, false, false},
		{"переиспользование работает", true, true, false},
		{"откат уже не удавался (гибрид)", false, true, true},
	}
	old := prefixReuseStatusFnR839
	defer func() { prefixReuseStatusFnR839 = old }()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CPPWORKER_HISTORY_COMPACT", "")
			prefixReuseStatusFnR839 = func(string) (bool, bool) { return tc.supported, tc.known }
			out := historyCompactR838(msgs, "m")
			trimmed := strings.Contains(string(out[1].ToolCalls[0].Function.Arguments), "вырезано")
			if trimmed != tc.wantTrim {
				t.Fatalf("auto: trimmed=%v, ожидалось %v", trimmed, tc.wantTrim)
			}
		})
	}
	// Явный on/off главнее наблюдений.
	prefixReuseStatusFnR839 = func(string) (bool, bool) { return true, true }
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	if !strings.Contains(string(historyCompactR838(msgs, "m")[1].ToolCalls[0].Function.Arguments), "вырезано") {
		t.Fatal("on должен включать сжатие даже при работающем переиспользовании")
	}
	prefixReuseStatusFnR839 = func(string) (bool, bool) { return false, true }
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "off")
	if strings.Contains(string(historyCompactR838(msgs, "m")[1].ToolCalls[0].Function.Arguments), "вырезано") {
		t.Fatal("off должен выключать сжатие даже на гибридной памяти")
	}
}