// context_guard_r765_test.go — сторож строгой сверки контекста (R765).
//
// Решение владельца проекта: «включаем самый строгий подход с фиксированием
// причины … оставив только форс мажорные ситуации». Тест проверяет ровно это:
//
//  1. доказанные расхождения распознаются по КОДУ (не по тексту сообщения);
//  2. отказ случается ТОЛЬКО в strict и ТОЛЬКО при доказанной причине;
//  3. «сверять не с чем» (первый ход, перезапуск) НЕ отказ — иначе после рестарта
//     балансер отклонял бы весь трафик;
//  4. форс-мажор требует ЯВНОГО turn_id и фиксируется как accepted;
//  5. идемпотентный повтор того же хода не отказ (R758);
//  6. текста клиента в отказе и в диагностике нет (R761).
package balancer

import (
	"encoding/json"
	"strings"
	"testing"
)

// ctxBodyR765 — тело запроса: история сообщений в форме OpenAI.
func ctxBodyR765(model string, msgs ...map[string]string) []byte {
	list := make([]map[string]interface{}, 0, len(msgs))
	for _, m := range msgs {
		item := map[string]interface{}{"role": m["role"], "content": m["content"]}
		if id := m["tool_call_id"]; id != "" {
			item["tool_call_id"] = id
		}
		list = append(list, item)
	}
	body, _ := json.Marshal(map[string]interface{}{"model": model, "messages": list})
	return body
}

func ctxMsgR765(role, content string) map[string]string {
	return map[string]string{"role": role, "content": content}
}

// TestR765_ModifiedAssistantIsRefusedInStrict — клиент правил ответ ассистента.
func TestR765_ModifiedAssistantIsRefusedInStrict(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	first := ctxBodyR765("m", ctxMsgR765("user", "исправь файл"))
	recordContextTurnR765("sess-1", "m", "/v1/chat/completions", first, "полный ответ модели", "", true)

	// Клиент повторяет ход, но в истории — ДРУГОЙ ответ ассистента.
	second := ctxBodyR765("m",
		ctxMsgR765("user", "исправь файл"),
		ctxMsgR765("assistant", "короткий обрезанный ответ"))
	v := checkContextGuardR765("sess-1", "m", "/v1/chat/completions", second, "")
	if v.Reason != ctxReasonAssistantModified {
		t.Fatalf("reason = %q, want %q (%s)", v.Reason, ctxReasonAssistantModified, v.Detail)
	}
	if !v.Refuse {
		t.Error("в strict доказанное расхождение обязано отклоняться")
	}
	if !strings.Contains(v.Detail, "assistant_hash_mismatch") || !strings.Contains(v.Detail, "expected_assistant=") {
		t.Errorf("в причине нет чисел «ожидали/получили»: %q", v.Detail)
	}
}

// TestR765_PolicyWarnNeverRefuses — warn пишет причину, но обслуживает запрос.
func TestR765_PolicyWarnNeverRefuses(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardWarn)

	first := ctxBodyR765("m", ctxMsgR765("user", "вопрос"))
	recordContextTurnR765("s", "m", "/api/chat", first, "ответ", "", true)
	second := ctxBodyR765("m", ctxMsgR765("user", "вопрос"), ctxMsgR765("assistant", "другое"))

	v := checkContextGuardR765("s", "m", "/api/chat", second, "")
	if v.Reason != ctxReasonAssistantModified {
		t.Fatalf("reason = %q, want %q", v.Reason, ctxReasonAssistantModified)
	}
	if v.Refuse {
		t.Error("в политике warn отказ невозможен")
	}
}

// TestR765_NoLedgerIsNotRefusal — «сверять не с чем» не отклоняет запрос.
//
// Живой риск: после перезапуска балансера журнал пуст. Если считать это
// расхождением, весь трафик получит 409 — то есть «строгость» выключит кластер.
func TestR765_NoLedgerIsNotRefusal(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	body := ctxBodyR765("m",
		ctxMsgR765("user", "вопрос"),
		ctxMsgR765("assistant", "какой-то ответ из истории"))
	v := checkContextGuardR765("новая-сессия", "m", "/v1/chat/completions", body, "")
	if v.Refuse {
		t.Fatalf("без журнала отказ недопустим: %+v", v)
	}
	if v.Reason != ctxReasonStateUnknown {
		t.Errorf("reason = %q, want %q (есть история, но журнала нет)", v.Reason, ctxReasonStateUnknown)
	}

	// Первый ход сессии вообще без истории ассистента — «нет предыдущего хода».
	fresh := ctxBodyR765("m", ctxMsgR765("user", "привет"))
	if v2 := checkContextGuardR765("новая-сессия", "m", "/v1/chat/completions", fresh, ""); v2.Reason != ctxReasonNoPriorTurn {
		t.Errorf("reason = %q, want %q", v2.Reason, ctxReasonNoPriorTurn)
	}
}

// TestR765_SameTurnReplayIsNotDivergence — идемпотентный повтор (R758).
func TestR765_SameTurnReplayIsNotDivergence(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	body := ctxBodyR765("m", ctxMsgR765("user", "исправь файл"))
	recordContextTurnR765("s", "m", "/v1/chat/completions", body, "ответ", "", true)

	v := checkContextGuardR765("s", "m", "/v1/chat/completions", body, "")
	if v.Refuse {
		t.Error("повтор того же тела — не расхождение")
	}
	if v.Reason != ctxReasonSameTurnReplay {
		t.Errorf("reason = %q, want %q", v.Reason, ctxReasonSameTurnReplay)
	}
}

// TestR765_ToolResultWithoutCall — результат инструмента, которого мы не выдавали.
func TestR765_ToolResultWithoutCall(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	first := ctxBodyR765("m", ctxMsgR765("user", "прочитай файл"))
	recordContextTurnR765("s", "m", "/api/chat", first, "см."+"", "", true) // без инструментов

	second := ctxBodyR765("m",
		ctxMsgR765("user", "прочитай файл"),
		ctxMsgR765("assistant", "см."),
		map[string]string{"role": "tool", "content": "содержимое файла", "tool_call_id": "call_x"})
	v := checkContextGuardR765("s", "m", "/api/chat", second, "")
	if v.Reason != ctxReasonToolResultMismatch {
		t.Fatalf("reason = %q, want %q (%s)", v.Reason, ctxReasonToolResultMismatch, v.Detail)
	}
	if !v.Refuse {
		t.Error("в strict результат без вызова обязан отклоняться")
	}
}

// TestR765_MissingToolResult — история обрезана: вызов был, результата нет.
func TestR765_MissingToolResult(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	first := ctxBodyR765("m", ctxMsgR765("user", "прочитай файл"))
	recordContextTurnR765("s", "m", "/api/chat", first, "ответ",
		`[{"function":{"name":"read_files","arguments":"{}"}}]`, true)

	second := ctxBodyR765("m",
		ctxMsgR765("user", "прочитай файл"),
		ctxMsgR765("assistant", "ответ"))
	v := checkContextGuardR765("s", "m", "/api/chat", second, "")
	if v.Reason != ctxReasonAssistantMissing {
		t.Fatalf("reason = %q, want %q (%s)", v.Reason, ctxReasonAssistantMissing, v.Detail)
	}
}

// TestR765_ForceMajeureNeedsExplicitTurnID — обход только по turn_id этого хода.
func TestR765_ForceMajeureNeedsExplicitTurnID(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	first := ctxBodyR765("m", ctxMsgR765("user", "вопрос"))
	recordContextTurnR765("s", "m", "/api/chat", first, "ответ", "", true)
	second := ctxBodyR765("m", ctxMsgR765("user", "вопрос"), ctxMsgR765("assistant", "другое"))

	// Чужой turn_id принятия не даёт.
	if v := checkContextGuardR765("s", "m", "/api/chat", second, "deadbeefdeadbeef"); v.Refuse != true {
		t.Errorf("обход по чужому turn_id недопустим: %+v", v)
	}

	// Верный turn_id — принятие, зафиксированное как форс-мажор.
	ref := checkContextGuardR765("s", "m", "/api/chat", second, "")
	v := checkContextGuardR765("s", "m", "/api/chat", second, ref.TurnID)
	if v.Refuse {
		t.Error("принятие по верному turn_id обязано пропускать запрос")
	}
	if v.AcceptedBy != ref.TurnID {
		t.Errorf("принятие не зафиксировано: %+v", v)
	}
}

// TestR765_RefusalBodyHasNumbersAndNoText — тело 409: причина, turn_id, хэши, но не
// текст клиента (R761).
func TestR765_RefusalBodyHasNumbersAndNoText(t *testing.T) {
	v := contextGuardVerdictR765{
		Refuse: true,
		Reason: ctxReasonAssistantModified,
		TurnID: "abc123abc123",
		Detail: "assistant_hash_mismatch expected_assistant=112233445566/42 got_assistant=665544332211/7",
	}
	body := contextGuardRefusalBodyR765("m", v)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(raw)
	for _, want := range []string{"context_divergence", ctxReasonAssistantModified, "abc123abc123",
		"X-Context-Divergence-Accept", "expected_assistant=112233445566"} {
		if !strings.Contains(text, want) {
			t.Errorf("в теле отказа нет %q: %s", want, text)
		}
	}
	for _, banned := range []string{`"content"`, `"prompt"`, `"messages"`} {
		if strings.Contains(text, banned) {
			t.Errorf("в теле отказа появился ключ с текстом (%s): %s", banned, text)
		}
	}
}

// TestR765_StatsByReasonAndDiagnostics — счётчики считаются по кодам, диагностика
// отдаёт политику и коды (по ним разбирают «почему 409»).
func TestR765_StatsByReasonAndDiagnostics(t *testing.T) {
	ResetContextGuardR765()
	contextGuardStatsMu.Lock()
	contextGuardCountersR765 = contextGuardStatsR765{ByReason: map[string]int{}}
	contextGuardStatsMu.Unlock()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	noteContextGuardR765(contextGuardVerdictR765{Checked: true, Reason: ctxReasonAssistantModified, Refuse: true})
	noteContextGuardR765(contextGuardVerdictR765{Checked: true, Reason: ctxReasonAssistantModified, Refuse: true})
	noteContextGuardR765(contextGuardVerdictR765{Checked: true, Reason: ctxReasonSameTurnReplay})

	fields := ContextGuardFieldsR765()
	if fields["policy"] != ContextGuardStrict {
		t.Errorf("policy = %v, want %q", fields["policy"], ContextGuardStrict)
	}
	if got := fields["refused"]; got != 2 {
		t.Errorf("refused = %v, want 2", got)
	}
	byReason, ok := fields["by_reason"].(map[string]int)
	if !ok {
		t.Fatalf("by_reason имеет неожиданный тип: %T", fields["by_reason"])
	}
	if byReason[ctxReasonAssistantModified] != 2 || byReason[ctxReasonSameTurnReplay] != 1 {
		t.Errorf("счётчики по кодам неверны: %v", byReason)
	}
	if fields["override_header"] != contextGuardAcceptHeader {
		t.Errorf("в диагностике не назван заголовок форс-мажора: %v", fields["override_header"])
	}
}

// TestR765_PolicyParsing — опечатка в переменной НЕ ослабляет проверку.
func TestR765_PolicyParsing(t *testing.T) {
	cases := map[string]string{
		"":        ContextGuardStrict,
		"strict":  ContextGuardStrict,
		"warn":    ContextGuardWarn,
		"off":     ContextGuardOff,
		" STRICT": ContextGuardStrict,
		"Warn":    ContextGuardWarn,
		"мусор":   ContextGuardStrict, // незнакомое значение = строгий режим
		"0":       ContextGuardStrict, // «0» не выключает: off пишется словом
	}
	for value, want := range cases {
		t.Setenv("LB_CONTEXT_GUARD", value)
		if got := contextGuardPolicy(); got != want {
			t.Errorf("LB_CONTEXT_GUARD=%q → %q, want %q", value, got, want)
		}
	}
}

// TestR765_ResponseParsingBothSurfaces — отпечаток ответа снимается и с OpenAI, и с
// нативной формы Ollama: иначе сверка работала бы только на одной поверхности.
func TestR765_ResponseParsingBothSurfaces(t *testing.T) {
	openai := []byte(`{"choices":[{"message":{"content":"ответ модели","tool_calls":[{"function":{"name":"read_files"}}]}}]}`)
	content, calls := parseAssistantFromResponseR765(openai)
	if content != "ответ модели" || !strings.Contains(calls, "read_files") {
		t.Errorf("OpenAI: content=%q calls=%q", content, calls)
	}

	native := []byte(`{"message":{"role":"assistant","content":"ответ модели"}}`)
	if content, _ := parseAssistantFromResponseR765(native); content != "ответ модели" {
		t.Errorf("Ollama: content=%q", content)
	}

	// Имена инструментов — без текста аргументов (R761).
	names := toolNamesFromJSONR765(`[{"function":{"name":"read_files","arguments":"{\"path\":\"/etc/hosts\"}"}}]`)
	if names != "read_files" {
		t.Errorf("имена инструментов = %q, want read_files (без аргументов)", names)
	}
}
