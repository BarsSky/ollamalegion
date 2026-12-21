//go:build llama_stub

// tool_loop_breaker_r883_test.go — R883 (2026-12-12): предохранитель цикла
// инструментов не ломает текстовый канал ответа.
//
// ЖИВОЙ ДЕФЕКТ. Третий одинаковый вызов (R776) останавливался уже ПОСЛЕ того,
// как видимая проза ушла клиенту content-дельтами. Пояснение при этом клали в
// content ФИНАЛЬНОГО кадра — клиент получал два разных текста одного хода и
// падал на «text part <id> not found» (Cline).
//
// ТРЕБОВАНИЯ, КОТОРЫЕ ФИКСИРУЮТСЯ:
//  1. при срабатывании в стриме НЕТ tool_calls (ни в одном кадре);
//  2. пояснение уходит content-дельтой — единственным текстовым каналом;
//  3. финальный кадр пуст и имеет done_reason=stop;
//  4. сводка хода содержит tool_loop_breaker=true, signature, repeat_count,
//     streamed_content_bytes, final_content_len=0 и request_id.
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/logger"
)

const loopBreakerTestModelR883 = "gemma-4-E4B-it-Q4_K_M"

// loopBreakerTestTokensR883 — тот же вызов, который распознаётся парсером
// (форма Hermes), повторяемый в каждом запросе изолированно.
func loopBreakerTestTokensR883() []string {
	return []string{
		"Сейчас прочитаю файл. ",
		"<tool_",
		"call>",
		`{"name":"read_file","arguments":{"path":"/tmp/x"}}`,
		"</tool_call>",
	}
}

// postChatWithToolsR883 — /api/chat с tools и явным X-Request-ID.
// Копия postChatWithTools (tools_stream_r83_test.go) + заголовок: request_id в
// сводке обязан быть тем же, что балансер положил в запрос (R873).
func postChatWithToolsR883(t *testing.T, url, requestID string) []map[string]interface{} {
	t.Helper()
	body := map[string]interface{}{
		"model":  loopBreakerTestModelR883,
		"stream": true,
		"messages": []map[string]string{
			{"role": "user", "content": "hi"},
		},
		"tools": []map[string]interface{}{
			{
				"type": "function",
				"function": map[string]interface{}{
					"name":        "read_file",
					"description": "read a file",
					"parameters":  map[string]interface{}{"type": "object"},
				},
			},
		},
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, url+"/api/chat", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", requestID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/chat: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	return parseNDJSONStream(t, resp.Body)
}

// TestR883_LoopBreakerIsPlainTextTurn — третьему повтору соответствует ОДИН
// текстовый ход: пояснение дельтой, пустой финал, stop, без tool_calls.
func TestR883_LoopBreakerIsPlainTextTurn(t *testing.T) {
	t.Setenv("CPPWORKER_TOOLS_STREAM_CONTENT", "true")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "") // пусто = умолчание 3
	resetToolLoopR776(loopBreakerTestModelR883)
	defer resetToolLoopR776(loopBreakerTestModelR883)
	defer withStubEmitTokens(t, loopBreakerTestTokensR883())()

	srv, cleanup := setupCppWorkerTestServer(t)
	defer cleanup()

	// Первые три одинаковых вызова предохранитель пропускает — это разрешённые
	// доставки. Четвёртый — блок.
	for i := 0; i < 3; i++ {
		chunks := postChatWithToolsR883(t, srv.URL, "rid-r883-ok")
		_, final := joinContentDeltas(t, chunks)
		if got, _ := final["done_reason"].(string); got != "tool_calls" {
			t.Fatalf("вызов %d: done_reason = %q, want tool_calls (предохранитель сработал раньше предела)", i+1, got)
		}
		msg, _ := final["message"].(map[string]interface{})
		if calls, _ := msg["tool_calls"].([]interface{}); len(calls) != 1 {
			t.Fatalf("вызов %d: tool_calls = %v, want ровно один", i+1, msg["tool_calls"])
		}
	}

	// Четвёртый — блок: ход обязан стать обычным текстом целиком.
	chunks := postChatWithToolsR883(t, srv.URL, "rid-r883-trip")
	streamed, final := joinContentDeltas(t, chunks)

	if got := getContentFromMessage(final); got != "" {
		t.Errorf("финальный кадр не пуст (%q): пояснение уже ушло дельтой, дубль даёт Cline два текста одного хода", got)
	}
	if got, _ := final["done_reason"].(string); got != "stop" {
		t.Errorf("done_reason = %q, want stop", got)
	}
	msg, _ := final["message"].(map[string]interface{})
	if msg == nil {
		t.Fatalf("нет message в финальном кадре: %+v", final)
	}
	if calls, ok := msg["tool_calls"]; ok {
		t.Errorf("финальный кадр отдал остановленный tool_calls (%v): каналы смешаны", calls)
	}
	if !strings.Contains(streamed, "теми же аргументами") {
		t.Errorf("пояснение предохранителя не пришло content-дельтой: %q", streamed)
	}
	if n := strings.Count(streamed, "теми же аргументами"); n != 1 {
		t.Errorf("пояснение в стриме %d раз, want ровно 1: клиент не должен видеть дубль (%q)", n, streamed)
	}
	if !strings.Contains(streamed, "Сейчас прочитаю файл.") {
		t.Errorf("проза, уже ушедшая до решения о цикле, потеряна: %q", streamed)
	}
	// Ни один кадр стрима не должен нести tool_calls — остановленный вызов не
	// отдаётся клиенту ни в каком виде (R883).
	for i, c := range chunks {
		if m, ok := c["message"].(map[string]interface{}); ok {
			if _, has := m["tool_calls"]; has {
				t.Errorf("кадр %d содержит tool_calls: %+v", i, c)
			}
		}
	}
}

// TestR883_ExplanationReachesClientWhenContentStreamingDisabled — аварийный
// рубильник CPPWORKER_TOOLS_STREAM_CONTENT=false не должен «съесть» пояснение.
//
// Балансер по умолчанию вычищает content из done-кадра (LB_OLLAMA_DONE_CONTENT=
// strip), поэтому текст, положенный только в финал, до клиента не доедет. Для
// синтетического пояснения предохранителя дельта — единственный надёжный канал,
// даже когда потоковая отдача прозы выключена.
func TestR883_ExplanationReachesClientWhenContentStreamingDisabled(t *testing.T) {
	t.Setenv("CPPWORKER_TOOLS_STREAM_CONTENT", "false")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "")
	resetToolLoopR776(loopBreakerTestModelR883)
	defer resetToolLoopR776(loopBreakerTestModelR883)
	defer withStubEmitTokens(t, loopBreakerTestTokensR883())()

	srv, cleanup := setupCppWorkerTestServer(t)
	defer cleanup()

	var chunks []map[string]interface{}
	for i := 0; i < 4; i++ {
		chunks = postChatWithToolsR883(t, srv.URL, "rid-r883-nostream")
	}
	streamed, final := joinContentDeltas(t, chunks)
	if !strings.Contains(streamed, "теми же аргументами") {
		t.Errorf("пояснение не пришло дельтой при выключенной потоковой отдаче: %q", streamed)
	}
	if n := strings.Count(streamed, "теми же аргументами"); n != 1 {
		t.Errorf("пояснение при выключенной потоковой отдаче %d раз, want ровно 1: %q", n, streamed)
	}
	if got := getContentFromMessage(final); got != "" {
		t.Errorf("финальный кадр дублирует пояснение (%q): канал должен быть один", got)
	}
	if got, _ := final["done_reason"].(string); got != "stop" {
		t.Errorf("done_reason = %q, want stop", got)
	}
	if msg, _ := final["message"].(map[string]interface{}); msg != nil {
		if calls, ok := msg["tool_calls"]; ok {
			t.Errorf("финальный кадр отдал tool_calls при сработавшем предохранителе: %v", calls)
		}
	}
}

// TestR883_LoopBreakerSummary — срабатывание видно одной строкой сводки.
func TestR883_LoopBreakerSummary(t *testing.T) {
	t.Setenv("CPPWORKER_TOOLS_STREAM_CONTENT", "true")
	t.Setenv("CPPWORKER_TOOL_LOOP_LIMIT", "")
	resetToolLoopR776(loopBreakerTestModelR883)
	defer resetToolLoopR776(loopBreakerTestModelR883)
	defer withStubEmitTokens(t, loopBreakerTestTokensR883())()

	srv, cleanup := setupCppWorkerTestServer(t)
	defer cleanup()

	buf := logger.NewCaptureBuffer()
	restore := logger.CaptureToBuffer(buf)
	defer restore()

	for i := 0; i < 4; i++ {
		rid := "rid-r883-diag"
		if i < 3 {
			rid = "rid-r883-warm"
		}
		_ = postChatWithToolsR883(t, srv.URL, rid)
	}

	var summary string
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "/api/chat stream response summary") &&
			strings.Contains(line, `"tool_loop_breaker":true`) {
			summary = line
			break
		}
	}
	if summary == "" {
		t.Fatalf("в логе нет сводки с tool_loop_breaker=true; хвост лога:\n%s", tailLines(buf.String(), 20))
	}
	for _, want := range []string{
		`"request_id":"rid-r883-diag"`,
		`"tool_loop_breaker":true`,
		`"tool_loop_signature":"read_file:`,
		`"tool_loop_repeat_count":3`,
		`"tool_loop_explanation_len":`,
		`"streamed_content_bytes":`,
		`"final_content_len":0`,
		`"done_reason":"stop"`,
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("в сводке нет %s:\n%s", want, summary)
		}
	}
	// R883: остановленный цикл — не «пустой ход» для сторожа R496.
	if strings.Contains(summary, `"tool_guard_unresolved":true`) {
		t.Errorf("остановленный цикл ложно помечен как пустой ход:\n%s", summary)
	}
}

// tailLines — последние n непустых строк для сообщения о падении.
func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
