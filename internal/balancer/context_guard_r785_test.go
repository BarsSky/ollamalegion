// context_guard_r785_test.go — R785 (2026-11-27): ложный 409 на ход с результатом
// инструмента — и есть та «петля», которую видно снаружи.
//
// ЖИВОЙ АРХИВ (диагностика 2026-11-27, 3.5 часа): 73 отказа
// `reason=tool_result_mismatch`, причём в detail отпечатки СОВПАДАЛИ
// (`expected_assistant=… got_assistant=…`), а сразу за отказами R758 писал
// «клиент ПОВТОРЯЕТ тот же запрос» repeated=36/37. Механика:
//   1) ход модели на /api/chat стримится и содержит ТОЛЬКО tool_calls (content пуст);
//   2) балансер не накапливал tool_calls нативного стрима → запись хода получала
//      HadTools=false (или не делалась вовсе, т.к. content пуст);
//   3) следующий запрос клиента несёт результат инструмента → страж видел
//      «результат без вызова» и отвечал 409;
//   4) клиент повторял ход, модель снова генерировала — снаружи «зацикливание».
//
// Здесь закреплено и исправление стража (история клиента сама связывает вызов и
// результат), и исправление записи (tool_calls нативного стрима попадают в журнал).
package balancer

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// ctxBodyRawR785 — тело запроса с произвольными сообщениями (ассистент с tool_calls).
func ctxBodyRawR785(model string, msgs ...map[string]interface{}) []byte {
	body, _ := json.Marshal(map[string]interface{}{"model": model, "messages": msgs})
	return body
}

// TestR785_ToolResultWithSelfConsistentHistoryIsNotRefused — главный кейс живого
// дефекта: вызов есть в истории клиента, но не в нашем журнале (мы не записали
// стриминговый ход). Отказ 409 здесь ложный.
func TestR785_ToolResultWithSelfConsistentHistoryIsNotRefused(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	// Предыдущий ход отдан без инструментов — так журнал выглядел на стенде.
	first := ctxBodyR765("m", ctxMsgR765("user", "прочитай файл"))
	recordContextTurnR765("s", "m", "/api/chat", first, "см.", "", true)

	// Клиент продолжает ход: ассистент с tool_calls + результат инструмента.
	second := ctxBodyRawR785("m",
		map[string]interface{}{"role": "user", "content": "прочитай файл"},
		map[string]interface{}{
			"role":    "assistant",
			"content": "",
			"tool_calls": []map[string]interface{}{{
				"id":       "call_x",
				"type":     "function",
				"function": map[string]interface{}{"name": "read_files", "arguments": "{}"},
			}},
		},
		map[string]interface{}{"role": "tool", "content": "содержимое", "tool_call_id": "call_x"},
	)

	v := checkContextGuardR765("s", "m", "/api/chat", second, "")
	if v.Refuse {
		t.Fatalf("R785: ложный отказ — история клиента сама связывает вызов и результат (%s)", v.Detail)
	}
	if v.Reason != ctxReasonToolCallsUnrecorded {
		t.Fatalf("reason = %q, ожидался %q (факт для диагностики, не отказ)", v.Reason, ctxReasonToolCallsUnrecorded)
	}
}

// TestR785_ToolResultWithoutCallsStillRefused — обратная сторона: если вызова нет
// ДАЖЕ В ИСТОРИИ клиента, это настоящее расхождение (осиротевший результат).
func TestR785_ToolResultWithoutCallsStillRefused(t *testing.T) {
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
		t.Fatalf("осиротевший результат обязан отклоняться: %+v", v)
	}
}

// TestR785_NativeStreamToolCallsRecordedInJournal — tool_calls нативного стрима
// попадают в журнал хода (HadTools=true), даже если видимого текста не было.
func TestR785_NativeStreamToolCallsRecordedInJournal(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	model := "m"
	st := &llamaCppStreamState{
		modelFromCtx: &model,
		originalPath: "/api/chat",
		r:            httptest.NewRequest("POST", "/api/chat", nil),
		bodyBuf:      ctxBodyR765(model, ctxMsgR765("user", "прочитай файл")),
	}

	// done-кадр cppworker с tool_calls и пустым content — ровно живой случай.
	frame := map[string]interface{}{
		"model": model,
		"done":  true,
		"message": map[string]interface{}{
			"role":    "assistant",
			"content": "",
			"tool_calls": []map[string]interface{}{{
				"id":       "call_read",
				"type":     "function",
				"function": map[string]interface{}{"name": "read_files", "arguments": "{}"},
			}},
		},
	}
	if stop := st.accumulateNativeChunk(frame); stop {
		t.Fatal("кадр не должен останавливать стрим")
	}
	if st.nativeToolCallsJSON == "" {
		t.Fatal("tool_calls нативного кадра не накоплены")
	}
	if st.accumulatedPlainContent != "" {
		t.Fatalf("видимого текста быть не должно: %q", st.accumulatedPlainContent)
	}

	st.noteContextResponseFromStreamR765()

	entry, ok := contextGuardBook[contextGuardKey(RequestSessionKey(st.r, st.bodyBuf), model)]
	if !ok {
		t.Fatal("R785: ход с инструментами не записан в журнал — следующий результат инструмента получит ложный 409")
	}
	if !entry.HadTools || entry.ToolCallHash == "" {
		t.Fatalf("запись без инструментов: HadTools=%v hash=%q", entry.HadTools, entry.ToolCallHash)
	}
}
