// context_guard_empty_r909_test.go - R909: пустой ответ модели + nudge Cline.
//
// Живой архив (Qwen4 + Cline): модель вернула пустой content с done_reason=length,
// а следующий запрос клиента содержал тот же user и добавленный assistant-текст.
// Строгий страж отвечал 409 assistant_modified, и nudge не доходил до воркера.
// Если записанный ответ модели пуст, защищать нечего: это повтор после пустого
// хода, а не подмена контекста.
package balancer

import (
	"testing"
)

func TestR909EmptyAssistantAllowsClientNudge(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	first := ctxBodyR765("m", ctxMsgR765("user", "исправь файл"))
	// guardContextBeforeForwardR765 пишет пустую запись до начала генерации;
	// noteContextResponseFromStreamR765 её не заменяет, если ответ пуст.
	recordContextTurnR765("sess-empty", "m", "/api/chat", first, "", "", true)

	second := ctxBodyR765("m",
		ctxMsgR765("user", "исправь файл"),
		ctxMsgR765("assistant", "I will be concise."))
	v := checkContextGuardR765("sess-empty", "m", "/api/chat", second, "")
	if v.Reason != ctxReasonAssistantModified {
		t.Fatalf("reason = %q, want %q", v.Reason, ctxReasonAssistantModified)
	}
	if v.Refuse {
		t.Fatal("пустой предыдущий ответ модели не должен блокировать nudge")
	}
	if v.AcceptedBy != "empty_assistant_r909" {
		t.Fatalf("accepted_by = %q, want empty_assistant_r909", v.AcceptedBy)
	}
}

func TestR909NonEmptyAssistantStillRefused(t *testing.T) {
	ResetContextGuardR765()
	t.Setenv("LB_CONTEXT_GUARD", ContextGuardStrict)

	first := ctxBodyR765("m", ctxMsgR765("user", "исправь файл"))
	recordContextTurnR765("sess-text", "m", "/api/chat", first, "нормальный ответ", "", true)
	second := ctxBodyR765("m",
		ctxMsgR765("user", "исправь файл"),
		ctxMsgR765("assistant", "подменённый ответ"))
	v := checkContextGuardR765("sess-text", "m", "/api/chat", second, "")
	if !v.Refuse {
		t.Fatal("подмена непустого ответа в strict обязана отклоняться")
	}
	if v.AcceptedBy != "" {
		t.Fatalf("accepted_by = %q, want empty", v.AcceptedBy)
	}
}
