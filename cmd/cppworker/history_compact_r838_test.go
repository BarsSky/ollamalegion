// history_compact_r838_test.go — R838/R864 (2026-12-08): сжатие истории.
//
// R864 меняет контракт сжатия по живому архиву A10: внутри активной
// агентской цепочки R838 срабатывал каждый ход и заменял результаты
// инструментов на «получи заново» — модель повторяла чтения и команды
// («логические повторы»), а каждый ход переписывал середину промпта, из-за чего
// переиспользование префикса было невозможно. Новые правила:
//   - граница сжатия — последнее ПОЛЬЗОВАТЕЛЬСКОЕ сообщение; всё, что после него,
//     не трогаем;
//   - результаты инструментов не усекаем никогда;
//   - тела аргументов закрытых вызовов заменяются СТАБИЛЬНЫМ дайджестом без
//     приглашения «перечитай» (тот же вход — та же строка).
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

const digestMarkerR864 = "тело аргумента было передано"

// historyWithTurnsR864 — закрытые ходы: каждый заканчивается новым
// пользовательским сообщением, поэтому всё до последнего user подлежит сжатию,
// а результаты инструментов обязаны остаться дословно.
func historyWithTurnsR864(turns int) []chatMessage {
	msgs := []chatMessage{{Role: "user", Content: "сделай проект"}}
	for i := 0; i < turns; i++ {
		body := strings.Repeat("line of file body; ", 120) // ~2280 символов
		msgs = append(msgs,
			chatMessage{Role: "assistant", Content: "создаю файл", ToolCalls: []ollamaToolCall{
				bigCallR838("editor", "d:/hub/file.py", body),
			}},
			chatMessage{Role: "tool", ToolName: "editor", ToolCallID: "call_editor",
				Content: strings.Repeat("command output line\n", 120)}, // ~3000
			chatMessage{Role: "user", Content: "продолжай"},
		)
	}
	return msgs
}

// TestR864_ClosedTurnsCompactedResultsKept — старые тела аргументов сжаты,
// результаты инструментов — дословно.
func TestR864_ClosedTurnsCompactedResultsKept(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	msgs := historyWithTurnsR864(2)
	out := historyCompactR838(msgs, "m")

	compacted := 0
	for i := range out {
		if out[i].Role != "assistant" || len(out[i].ToolCalls) == 0 {
			continue
		}
		var args map[string]interface{}
		if err := json.Unmarshal(out[i].ToolCalls[0].Function.Arguments, &args); err != nil {
			t.Fatalf("аргументы %d испорчены: %v", i, err)
		}
		body, _ := args["new_text"].(string)
		if strings.Contains(body, digestMarkerR864) {
			compacted++
			if args["path"] == "" || args["path"] == nil {
				t.Fatalf("вызов %d: потерян путь файла", i)
			}
			if strings.Contains(body, "заново") || strings.Contains(body, "получи") {
				t.Fatalf("вызов %d: дайджест приглашает перечитать тело: %q", i, body)
			}
		}
	}
	if compacted == 0 {
		t.Fatal("тела закрытых вызовов не сжаты")
	}
	// Результаты инструментов не вырезаются ни при каких условиях.
	for i := range out {
		if out[i].Role == "tool" && len(out[i].Content) != len(msgs[i].Content) {
			t.Fatalf("результат инструмента %d усечён: %d vs %d", i, len(out[i].Content), len(msgs[i].Content))
		}
	}
	// Входной срез не мутирован (по нему строится второй промпт).
	if strings.Contains(string(msgs[1].ToolCalls[0].Function.Arguments), digestMarkerR864) {
		t.Fatal("входной срез мутирован сжатием")
	}
}

// TestR864_NoCompactionInsideActiveChain — пока не начался новый
// пользовательский ход, ничего не меняется: именно это ломало агентскую петлю.
func TestR864_NoCompactionInsideActiveChain(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	msgs := []chatMessage{{Role: "user", Content: "сделай проект"}}
	for i := 0; i < 3; i++ {
		msgs = append(msgs,
			chatMessage{Role: "assistant", Content: "", ToolCalls: []ollamaToolCall{
				bigCallR838("editor", "a.py", strings.Repeat("x", 3000)),
			}},
			chatMessage{Role: "tool", ToolName: "editor", Content: strings.Repeat("ok ", 1000)},
		)
	}
	out := historyCompactR838(msgs, "m")
	for i := range msgs {
		if out[i].Content != msgs[i].Content {
			t.Fatalf("сообщение %d изменено внутри активной цепочки", i)
		}
		if len(msgs[i].ToolCalls) > 0 &&
			!strings.EqualFold(string(out[i].ToolCalls[0].Function.Arguments), string(msgs[i].ToolCalls[0].Function.Arguments)) {
			t.Fatalf("вызов %d изменён внутри активной цепочки", i)
		}
	}
}

// TestR864_DigestIsStable — один и тот же вход даёт ту же строку: иначе промпт
// меняется между ходами и префикс не переиспользуется.
func TestR864_DigestIsStable(t *testing.T) {
	body := strings.Repeat("z", 2500)
	a := stableBodyDigestR866(body)
	b := stableBodyDigestR866(body)
	if a != b || !strings.Contains(a, digestMarkerR864) {
		t.Fatalf("дайджест не стабилен: %q vs %q", a, b)
	}
	if stableBodyDigestR866(body) == stableBodyDigestR866(body+"x") {
		t.Fatal("дайджест не отличает разные тела")
	}
}

// TestR864_NoUserNoCompaction — без пользовательских сообщений непонятно, что
// считать свежим: сжатие запрещено.
func TestR864_NoUserNoCompaction(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	msgs := []chatMessage{
		{Role: "assistant", Content: "", ToolCalls: []ollamaToolCall{bigCallR838("editor", "a", strings.Repeat("x", 3000))}},
		{Role: "tool", ToolName: "editor", Content: "ok"},
	}
	out := historyCompactR838(msgs, "m")
	if strings.Contains(string(out[0].ToolCalls[0].Function.Arguments), digestMarkerR864) {
		t.Fatal("без user-сообщений сжатие применяться не должно")
	}
}

// Проза ассистента, system и user не трогаются.
func TestR838_ProseUntouched(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	prose := strings.Repeat("это прозаический ответ модели. ", 200)
	msgs := []chatMessage{
		{Role: "system", Content: prose},
		{Role: "user", Content: prose},
		{Role: "assistant", Content: prose},
		{Role: "assistant", Content: "", ToolCalls: []ollamaToolCall{bigCallR838("editor", "a", strings.Repeat("x", 2000))}},
		{Role: "tool", ToolName: "editor", Content: "ok"},
		{Role: "user", Content: "дальше"},
	}
	out := historyCompactR838(msgs, "m")
	for _, i := range []int{0, 1, 2} {
		if out[i].Content != msgs[i].Content {
			t.Fatalf("сообщение %d изменено", i)
		}
	}
}

// Рубильник.
func TestR838_SwitchOff(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "off")
	msgs := historyWithTurnsR864(2)
	out := historyCompactR838(msgs, "m")
	if strings.Contains(string(out[1].ToolCalls[0].Function.Arguments), digestMarkerR864) {
		t.Fatal("при CPPWORKER_HISTORY_COMPACT=off история не должна меняться")
	}
}

// OpenAI-форма аргументов (строка с JSON внутри) тоже сжимается.
func TestR864_OpenAIStringArguments(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	inner, _ := json.Marshal(map[string]string{"path": "d:/x/a.py", "new_text": strings.Repeat("z", 2000)})
	calls := func() []ollamaToolCall {
		return []ollamaToolCall{{
			ID:       "call_x",
			Function: ollamaToolCallFunction{Name: "editor", Arguments: json.RawMessage(mustJSON(t, string(inner)))},
		}}
	}
	msgs := []chatMessage{
		{Role: "user", Content: "старт"},
		{Role: "assistant", ToolCalls: calls()},
		{Role: "tool", ToolName: "editor", Content: "ok"},
		{Role: "user", Content: "дальше"},
	}
	out := historyCompactR838(msgs, "m")
	var innerStr string
	if err := json.Unmarshal(out[1].ToolCalls[0].Function.Arguments, &innerStr); err != nil {
		t.Fatalf("аргументы OpenAI-формы испорчены (не строка): %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(innerStr), &parsed); err != nil {
		t.Fatalf("внутренний JSON испорчен: %v", err)
	}
	s, _ := parsed["new_text"].(string)
	if !strings.Contains(s, digestMarkerR864) {
		t.Fatalf("тело OpenAI-формы не сжато: %q", s)
	}
	if parsed["path"] == nil || parsed["path"] == "" {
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
	msgs := historyWithTurnsR864(2)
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
			trimmed := strings.Contains(string(out[1].ToolCalls[0].Function.Arguments), digestMarkerR864)
			if trimmed != tc.wantTrim {
				t.Fatalf("auto: trimmed=%v, ожидалось %v", trimmed, tc.wantTrim)
			}
		})
	}
	// Явный on/off главнее наблюдений.
	prefixReuseStatusFnR839 = func(string) (bool, bool) { return true, true }
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	if !strings.Contains(string(historyCompactR838(msgs, "m")[1].ToolCalls[0].Function.Arguments), digestMarkerR864) {
		t.Fatal("on должен включать сжатие даже при работающем переиспользовании")
	}
	prefixReuseStatusFnR839 = func(string) (bool, bool) { return false, true }
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "off")
	if strings.Contains(string(historyCompactR838(msgs, "m")[1].ToolCalls[0].Function.Arguments), digestMarkerR864) {
		t.Fatal("off должен выключать сжатие даже на гибридной памяти")
	}
}

// R861: force-снимок R860 и auto-сжатие несовместимы.
func TestR861_ForcedPrefixStateDisablesAutoCompaction(t *testing.T) {
	msgs := historyWithTurnsR864(2)
	old := prefixReuseStatusFnR839
	defer func() { prefixReuseStatusFnR839 = old }()
	prefixReuseStatusFnR839 = func(string) (bool, bool) { return false, true }
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "")
	t.Setenv("CPPWORKER_PREFIX_STATE", "1")
	if got := string(historyCompactR838(msgs, "m")[1].ToolCalls[0].Function.Arguments); strings.Contains(got, digestMarkerR864) {
		t.Fatal("force-prefix-state: auto-сжатие должно быть выключено, иначе точный снимок не совпадёт")
	}
	t.Setenv("CPPWORKER_HISTORY_COMPACT", "on")
	if got := string(historyCompactR838(msgs, "m")[1].ToolCalls[0].Function.Arguments); !strings.Contains(got, digestMarkerR864) {
		t.Fatal("явный on должен оставаться сильнее prefix-state")
	}
}
