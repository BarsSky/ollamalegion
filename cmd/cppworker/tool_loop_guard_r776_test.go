//go:build llama_stub

// tool_loop_guard_r776_test.go — R776 (2026-11-26): предохранитель цикла
// инструментов не даёт модели бесконечно повторять один и тот же вызов.
package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func loopCall(t *testing.T, name, args string) ollamaToolCall {
	t.Helper()
	return ollamaToolCall{Function: ollamaToolCallFunction{
		Name:      name,
		Arguments: json.RawMessage(args),
	}}
}

func TestR776_LoopGuardTripsOnIdenticalCalls(t *testing.T) {
	resetToolLoopR776("m1")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "3")
	call := loopCall(t, "read_files", `{"path":"/a.txt"}`)

	// Лимит — сколько одинаковых вызовов РАЗРЕШЕНО доставить клиенту.
	// Первые три проходят; четвёртый — блок.
	for i := 0; i < 3; i++ {
		if kept, sig, _ := applyToolLoopGuardR776("m1", []ollamaToolCall{call}); len(kept) != 1 || sig != "" {
			t.Fatalf("вызов %d обязан пройти: kept=%d sig=%q", i+1, len(kept), sig)
		}
	}
	kept, sig, count := applyToolLoopGuardR776("m1", []ollamaToolCall{call})
	if len(kept) != 0 || sig == "" || count != 3 {
		t.Fatalf("четвёртый одинаковый вызов обязан быть остановлен: kept=%d sig=%q count=%d", len(kept), sig, count)
	}
	msg := toolLoopTripMessageR776(sig, count)
	if msg == "" || !strings.Contains(msg, "read_files") || !strings.Contains(msg, "3") ||
		!strings.Contains(msg, "следующая попытка остановлена") {
		t.Fatalf("текст остановки обязан называть инструмент, число доставленных вызовов и остановленную попытку: %q", msg)
	}
}

func TestR776_LoopGuardDistinguishesArgsAndName(t *testing.T) {
	resetToolLoopR776("m2")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "2")
	a := loopCall(t, "read_files", `{"path":"/a.txt"}`)
	b := loopCall(t, "read_files", `{"path":"/b.txt"}`)
	c := loopCall(t, "run_commands", `{"cmd":"ls"}`)
	// Разные аргументы — разные вызовы: не должны склеиваться в цикл.
	for _, call := range []ollamaToolCall{a, b, c} {
		if kept, sig, _ := applyToolLoopGuardR776("m2", []ollamaToolCall{call}); len(kept) != 1 || sig != "" {
			t.Fatalf("разные вызовы не должны срабатывать: kept=%d sig=%q", len(kept), sig)
		}
	}
}

func TestR776_LoopGuardSerializesJSONKeyOrder(t *testing.T) {
	resetToolLoopR776("m3")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "2")
	first := loopCall(t, "run_commands", `{"cmd":"ls","dir":"/tmp"}`)
	second := loopCall(t, "run_commands", `{"dir":"/tmp","cmd":"ls"}`) // тот же смысл
	// При лимите 2 оба первых вызова доставляются, третий — блокируется.
	if kept, sig, _ := applyToolLoopGuardR776("m3", []ollamaToolCall{first}); len(kept) != 1 || sig != "" {
		t.Fatalf("первый вызов обязан пройти: kept=%d sig=%q", len(kept), sig)
	}
	if kept, sig, _ := applyToolLoopGuardR776("m3", []ollamaToolCall{second}); len(kept) != 1 || sig != "" {
		t.Fatalf("второй вызов (другой порядок ключей) обязан пройти: kept=%d sig=%q", len(kept), sig)
	}
	if kept, sig, _ := applyToolLoopGuardR776("m3", []ollamaToolCall{first}); len(kept) != 0 || sig == "" {
		t.Fatalf("порядок ключей не должен обходить предохранитель: kept=%d sig=%q", len(kept), sig)
	}
}

func TestR776_LoopGuardLimitOffAndGarbage(t *testing.T) {
	resetToolLoopR776("m4")
	call := loopCall(t, "read_files", `{"path":"/a"}`)
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "0")
	for i := 0; i < 5; i++ {
		if kept, sig, _ := applyToolLoopGuardR776("m4", []ollamaToolCall{call}); len(kept) != 1 || sig != "" {
			t.Fatalf("при 0 предохранитель выключен (итерация %d): kept=%d sig=%q", i, len(kept), sig)
		}
	}
	if got := toolLoopLimitR776(); got != 0 {
		t.Fatalf("limit=0 должен читаться как 0, получено %d", got)
	}
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "мусор")
	if got := toolLoopLimitR776(); got != toolLoopLimitDefaultR776 {
		t.Fatalf("мусорный предел обязан давать умолчание, получено %d", got)
	}
}

func TestR776_LoopGuardTTLExpires(t *testing.T) {
	resetToolLoopR776("m5")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "2")
	call := loopCall(t, "read_files", `{"path":"/a"}`)
	now := time.Now()
	oldNow := toolLoopR776.now
	toolLoopR776.now = func() time.Time { return now }
	defer func() { toolLoopR776.now = oldNow }()

	if _, sig, _ := applyToolLoopGuardR776("m5", []ollamaToolCall{call}); sig != "" {
		t.Fatalf("первый вызов: %q", sig)
	}
	// Прошло больше TTL — история забыта, вызов снова проходит.
	now = now.Add(toolLoopTTLR776 + time.Minute)
	if kept, sig, _ := applyToolLoopGuardR776("m5", []ollamaToolCall{call}); len(kept) != 1 || sig != "" {
		t.Fatalf("протухший цикл не должен блокировать: kept=%d sig=%q", len(kept), sig)
	}
}

func TestR776_LoopGuardMultipleCallsInOneTurn(t *testing.T) {
	resetToolLoopR776("m6")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "2")
	a := loopCall(t, "read_files", `{"path":"/a"}`)
	b := loopCall(t, "read_files", `{"path":"/b"}`)
	// В одном ходе два РАЗНЫХ вызова: оба уходят, счётчик сбрасывается на каждом.
	if kept, sig, _ := applyToolLoopGuardR776("m6", []ollamaToolCall{a, b}); len(kept) != 2 || sig != "" {
		t.Fatalf("разные вызовы одного хода должны уйти: kept=%d sig=%q", len(kept), sig)
	}
	// b уже встречался один раз в этом ходе; при лимите 2 он ещё проходит,
	// третий b — блокируется.
	if kept, sig, _ := applyToolLoopGuardR776("m6", []ollamaToolCall{b}); len(kept) != 1 || sig != "" {
		t.Fatalf("второй b обязан пройти: kept=%d sig=%q", len(kept), sig)
	}
	if kept, sig, _ := applyToolLoopGuardR776("m6", []ollamaToolCall{b}); len(kept) != 0 || sig == "" {
		t.Fatalf("третий b должен срабатывать по счётчику: kept=%d sig=%q", len(kept), sig)
	}
}
