// context_guard_r794_test.go — R794 (2026-11-27): завершённый агентский ход не должен
// давать 409 на следующем вопросе клиента.
//
// ЖИВОЙ ПРОГОН длинной сессии разработки (2026-11-27, стенд r810). Клиент —
// агент с инструментами: ход 1 = user → assistant(tool_calls) → tool(результат) →
// assistant(пустой ответ, продолжение сорвалось) → ход 2 = новый user. Балансер
// ответил 409 `tool_result_mismatch / tool_result_without_call`, и клиент повторял
// ход — та самая «петля», только теперь на НОРМАЛЬНОЙ истории.
//
// ПРИЧИНА. Проверка «результат инструмента без вызова» срабатывала на ЛЮБОМ
// tool-сообщении в истории (`hist.LastTool != nil`), а не на последнем сообщении.
// У завершённого хода tool-сообщение есть всегда, поэтому отказ получал каждый
// следующий вопрос клиента, если журнал не записал вызовы (а он их не записывает,
// когда стриминговый ход отдал пустой ответ).
//
// ПРАВИЛО: отказ по «результату без вызова» возможен только когда запрос
// ЗАКАНЧИВАЕТСЯ результатом инструмента — только тогда клиент просит модель
// продолжить ход с результатом, которому нет вызова.
package balancer

import (
	"testing"
)

// TestR794_CompletedToolLoopThenNewQuestionIsNotRefused — главный живой кейс.
func TestR794_CompletedToolLoopThenNewQuestionIsNotRefused(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	// Журнал после хода с инструментом: видимого текста не было (пустой ответ),
	// вызовы в журнал не попали — ровно как на стенде.
	first := ctxBodyR765("m", ctxMsgR765("user", "запиши файл"))
	recordContextTurnR765("s", "m", "/api/chat", first, "", "", true)

	// История клиента: ход с инструментом уже ЗАВЕРШЁН ответом ассистента,
	// затем задан новый вопрос.
	second := ctxBodyRawR785("m",
		map[string]interface{}{"role": "user", "content": "запиши файл"},
		map[string]interface{}{
			"role":    "assistant",
			"content": "",
			"tool_calls": []map[string]interface{}{{
				"id":       "call_w",
				"type":     "function",
				"function": map[string]interface{}{"name": "write_file", "arguments": "{}"},
			}},
		},
		map[string]interface{}{"role": "tool", "content": "записано 10 байт", "tool_call_id": "call_w"},
		map[string]interface{}{"role": "assistant", "content": "готово"},
		map[string]interface{}{"role": "user", "content": "теперь добавь тест"},
	)

	v := checkContextGuardR765("s", "m", "/api/chat", second, "")
	if v.Refuse {
		t.Fatalf("R794: ложный отказ на завершённый агентский ход (%s) — клиент повторит ход", v.Detail)
	}
}

// TestR794_EmptyContinuationThenNewQuestionIsNotRefused — продолжение хода
// сорвалось (пустой кадр), клиент задал новый вопрос: отказ не нужен.
func TestR794_EmptyContinuationThenNewQuestionIsNotRefused(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	first := ctxBodyR765("m", ctxMsgR765("user", "прочитай файл"))
	recordContextTurnR765("s", "m", "/api/chat", first, "", "", true)

	second := ctxBodyRawR785("m",
		map[string]interface{}{"role": "user", "content": "прочитай файл"},
		map[string]interface{}{
			"role":    "assistant",
			"content": "",
			"tool_calls": []map[string]interface{}{{
				"id":       "call_r",
				"type":     "function",
				"function": map[string]interface{}{"name": "read_file", "arguments": "{}"},
			}},
		},
		map[string]interface{}{"role": "tool", "content": "содержимое", "tool_call_id": "call_r"},
		map[string]interface{}{"role": "assistant", "content": ""},
		map[string]interface{}{"role": "user", "content": "а теперь кратко перескажи"},
	)
	v := checkContextGuardR765("s", "m", "/api/chat", second, "")
	if v.Refuse {
		t.Fatalf("R794: отказ на ход с пустым продолжением (%s)", v.Detail)
	}
}

// TestR794_LastToolResultStillChecked — обратная сторона: если запрос
// ЗАКАНЧИВАЕТСЯ результатом инструмента без вызова в истории, отказ остаётся
// (это и есть настоящий осиротевший результат).
func TestR794_LastToolResultStillChecked(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	first := ctxBodyR765("m", ctxMsgR765("user", "прочитай файл"))
	recordContextTurnR765("s", "m", "/api/chat", first, "см.", "", true)

	second := ctxBodyRawR785("m",
		map[string]interface{}{"role": "user", "content": "прочитай файл"},
		map[string]interface{}{"role": "assistant", "content": "см."},
		map[string]interface{}{"role": "tool", "content": "содержимое", "tool_call_id": "call_x"},
	)
	v := checkContextGuardR765("s", "m", "/api/chat", second, "")
	if !v.Refuse || v.Reason != ctxReasonToolResultMismatch {
		t.Fatalf("R794: осиротевший ПОСЛЕДНИЙ результат обязан отклоняться: %+v", v)
	}
}

// TestR794_EmptyToolResultAsLastMessageIsTool — пустой результат инструмента
// (нет stdout) считается результатом: роль важнее текста.
func TestR794_EmptyToolResultAsLastMessageIsTool(t *testing.T) {
	hist, ok := parseContextHistoryR765(ctxBodyRawR785("m",
		map[string]interface{}{"role": "user", "content": "выполни"},
		map[string]interface{}{"role": "assistant", "content": "ок"},
		map[string]interface{}{"role": "tool", "content": ""},
	))
	if !ok {
		t.Fatal("история не разобралась")
	}
	if !hist.LastMessageIsTool {
		t.Fatal("R794: пустое tool-сообщение не распознано как результат инструмента")
	}
}
