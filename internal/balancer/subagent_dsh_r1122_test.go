package balancer

// subagent_dsh_r1122_test.go — R1122 (2026-12-25): проверка балансера в режиме
// разработки с подагентами (DeepSeek Harness, DSH).
//
// Сценарий: lead-модель вызывает инструмент `subagent` (DSH передаёт набор схем
// инструментов, включая subagent/subagent_fork/workflow/send_message), затем
// дочерние сессии подагентов идут в тот же балансер. Проверяем три инварианта:
//   1. клиентские tools[] и tool_call `subagent` доходят до worker'а и обратно
//      без потерь/подмены/дублей (P-2 канонического контракта);
//   2. результат инструмента (role=tool) доезжает до модели во втором ходе;
//   3. параллельные дочерние сессии подагентов действительно идут одновременно
//      в пределах слотов модели, а не сериализуются в один.
//
// ВАЖНО ПРО ИДЕНТИЧНОСТЬ. Установленный DSH (pi-ai-провайдер openai-completions)
// НЕ шлёт X-Session-ID для локального провайдера: session-affinity заголовки
// включаются pi-ai только для OpenRouter, а DSH их настройку скрывает. Поэтому
// в тестах нет X-Session-ID — как в живом DSH. Балансер различает разговоры по
// первому system/user сообщению (conversationFingerprint). Для spawn-подагентов
// первые сообщения разные → разные сессии. Fork-подагент наследует префикс
// родителя → получает ту же сессию; тест проверяет, что это не сериализует его
// относительно родителя и не мешает параллельному допуску.
//
// Проверка конкретной LLM-модели здесь не делается: worker — детерминированный
// эмулятор. Живой прогон с реальной Qwen4 и DSH остаётся ручным (второй стенд).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

const r1122Model = "r1122-subagent-model"

// r1122SystemPrompt — типичная длинная системная инструкция агента DSH (>2048
// символов; живой лог сессии 2026-12-25 — 6367 символов). Без неё тест не
// воспроизводил бы главный риск: старый conversationFingerprint обрезал бы
// первую user-задачу и слил бы подагентов в одну сессию.
var r1122SystemPrompt = strings.Repeat(
	"You are a DSH coding subagent. Follow the workspace protocol and tool contract. ", 80)

// r1122ToolsFile — живой каталог инструментов DSH (35 схем, снятый с клиента;
// его же использует scripts/webui-e2e/tools-all-clients-r246.js).
func r1122ToolsFile(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../scripts/webui-e2e/dsh-tools-r246.json")
	if err != nil {
		t.Fatalf("read DSH tools fixture: %v", err)
	}
	return data
}

// r1122Barrier — все N параллельных запросов должны одновременно дойти до
// worker'а. Иначе тест падает: балансер сериализовал подагентов.
type r1122Barrier struct {
	want    int32
	arrived chan struct{}
	release chan struct{}
	count   atomic.Int32
}

func newR1122Barrier(n int) *r1122Barrier {
	return &r1122Barrier{want: int32(n), arrived: make(chan struct{}, n), release: make(chan struct{})}
}

func (b *r1122Barrier) enter() {
	if b == nil {
		return
	}
	if b.count.Add(1) <= b.want {
		b.arrived <- struct{}{}
	}
	<-b.release
}

// r1122Worker — эмулятор cppworker для OpenAI-поверхности.
type r1122Worker struct {
	srv     *httptest.Server
	mu      sync.Mutex
	bodies  [][]byte
	barrier *r1122Barrier
	loaded  atomic.Bool
}

func newR1122Worker(t *testing.T, barrier *r1122Barrier) *r1122Worker {
	t.Helper()
	w := &r1122Worker{barrier: barrier}
	w.loaded.Store(true)
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/version", "/health", "/api/info", "/api/gpu":
			_, _ = rw.Write([]byte(`{"version":"test","status":"ok"}`))
		case "/api/models", "/api/tags":
			if w.loaded.Load() {
				_, _ = rw.Write([]byte(`{"count":1,"models":[{"name":"` + r1122Model + `","state":"loaded","context_size":32768,"context_per_seq":32768,"max_slots":3,"parallel":3}]}`))
			} else {
				_, _ = rw.Write([]byte(`{"count":0,"models":[]}`))
			}
		case "/api/models/files":
			_, _ = rw.Write([]byte(`{"files":[{"name":"` + r1122Model + `.gguf","size":1024}]}`))
		case "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			w.mu.Lock()
			w.bodies = append(w.bodies, body)
			w.mu.Unlock()
			w.barrier.enter()
			// Ответ OpenAI с ровно тем tool-call, который должна увидеть DSH.
			_, _ = rw.Write([]byte(`{"id":"chatcmpl-r1122","object":"chat.completion","created":1,"model":"` + r1122Model + `","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_subagent_1","type":"function","function":{"name":"subagent","arguments":"{\"description\":\"probe\",\"prompt\":\"say ok\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		default:
			rw.WriteHeader(http.StatusNotFound)
			_, _ = rw.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(w.srv.Close)
	return w
}

func (w *r1122Worker) captured() [][]byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([][]byte, len(w.bodies))
	for i, b := range w.bodies {
		out[i] = append([]byte(nil), b...)
	}
	return out
}

// r1122Proxy — один llama.cpp-бэкенд с ёмкостью 3 слота (как у Qwen4 после
// slotPlan) и включёнными DSH-инструментами без серверных инъекций.
func r1122Proxy(t *testing.T, worker *r1122Worker) *Proxy {
	t.Helper()
	t.Setenv("LB_IMAGE_TOOL_INJECT", "off")
	t.Setenv("LB_UNIMATE_TOOL_INJECT", "off")
	t.Setenv("LB_OPENAI_AUTO_STREAM", "false")
	t.Setenv("LB_NCTX_PREFLIGHT_ENABLED", "false")
	t.Setenv("LB_PREFLIGHT_EXACT_TOKENS", "0")
	t.Setenv("LB_MODEL_CATALOG_REFRESH_SEC", "0")

	host, port := hostPort(worker.srv.URL)
	cfg := &types.LoadBalancerConfig{
		LoadBalancer:          types.LoadBalancerSettings{Host: "0.0.0.0", Port: 18080, APIPort: 18081},
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{},
		Backends: []types.Backend{{
			ID: "bk", Host: host, CppWorkerPort: port,
			Status: types.StatusHealthy, Type: types.BackendTypeLlamaCpp,
			MaxConcurrentReqs: 3, RuntimeModelSlots: 3,
			RuntimeModelSlotsByModel: map[string]int{r1122Model: 3},
		}},
		Balancing: types.BalancingSettings{
			ModelAffinity: true, SessionStickiness: true, OperatingMode: "standard",
			RequestTimeout: 20, FirstByteTimeout: 20, StreamingIdleTimeout: 20,
			QueueMaxSize: 100, SessionTTL: 900,
		},
		Resources: types.ResourceLimits{
			GPU:    types.GPULimits{MaxUsagePercent: 95, MaxVRAMUsagePercent: 95},
			CPU:    types.CPULimits{MaxUsagePercent: 95},
			Disk:   types.DiskLimits{MinFreeMB: 0},
			Memory: types.MemoryLimits{MaxUsagePercent: 95},
		},
	}
	return newProxyWithCleanup(t, cfg)
}

func r1122RequestBody(t *testing.T, tools []byte, secondTurn bool, firstUser string) []byte {
	t.Helper()
	if firstUser == "" {
		firstUser = "Implement the module via a development subagent."
	}
	messages := []map[string]interface{}{
		{"role": "system", "content": r1122SystemPrompt},
		{"role": "user", "content": firstUser},
	}
	if secondTurn {
		messages = append(messages,
			map[string]interface{}{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []map[string]interface{}{{
					"id":   "call_subagent_1",
					"type": "function",
					"function": map[string]interface{}{
						"name":      "subagent",
						"arguments": `{"description":"probe","prompt":"say ok"}`,
					},
				}},
			},
			map[string]interface{}{
				"role":         "tool",
				"tool_call_id": "call_subagent_1",
				"name":         "subagent",
				"content":      "subagent child finished: ok",
			},
			map[string]interface{}{"role": "user", "content": "Continue lead work."},
		)
	}
	body := map[string]interface{}{
		"model": r1122Model, "stream": false,
		"messages": messages, "tools": json.RawMessage(tools),
	}
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return out
}

// TestR1122_SubagentToolCallPassthrough — DSH tools[] + вызов `subagent` +
// результат инструмента во втором ходе доезжают без подмены. Заголовка сессии
// нет — как у живого DSH; сессия определяется по началу разговора.
func TestR1122_SubagentToolCallPassthrough(t *testing.T) {
	tools := r1122ToolsFile(t)
	var toolList []map[string]interface{}
	if err := json.Unmarshal(tools, &toolList); err != nil {
		t.Fatalf("parse DSH tools: %v", err)
	}
	foundSubagent := false
	for _, tl := range toolList {
		if fn, _ := tl["function"].(map[string]interface{}); fn != nil && fn["name"] == "subagent" {
			foundSubagent = true
		}
	}
	if !foundSubagent || len(toolList) < 20 {
		t.Fatalf("фикстура DSH неполна: tools=%d subagent=%v", len(toolList), foundSubagent)
	}

	worker := newR1122Worker(t, nil)
	p := r1122Proxy(t, worker)

	for _, second := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(string(r1122RequestBody(t, tools, second, ""))))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("turn %v: HTTP %d, body=%s", second, rec.Code, rec.Body.String())
		}
		var resp struct {
			Choices []struct {
				Message struct {
					ToolCalls []struct {
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("turn %v response JSON: %v body=%s", second, err, rec.Body.String())
		}
		if len(resp.Choices) == 0 || len(resp.Choices[0].Message.ToolCalls) != 1 ||
			resp.Choices[0].Message.ToolCalls[0].Function.Name != "subagent" {
			t.Fatalf("turn %v: tool call subagent не дошёл до клиента: %s", second, rec.Body.String())
		}
	}

	bodies := worker.captured()
	if len(bodies) != 2 {
		t.Fatalf("worker получил %d запросов, ожидалось 2 (ход вызова + ход результата)", len(bodies))
	}
	var wantTools interface{}
	_ = json.Unmarshal(tools, &wantTools)
	for i, raw := range bodies {
		var doc map[string]interface{}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("upstream body %d: %v", i, err)
		}
		if !reflect.DeepEqual(doc["tools"], wantTools) {
			t.Fatalf("upstream tools изменились (P-2 нарушен) на ходе %d", i)
		}
	}
	var secondDoc map[string]interface{}
	_ = json.Unmarshal(bodies[1], &secondDoc)
	msgs, _ := secondDoc["messages"].([]interface{})
	if len(msgs) < 4 {
		t.Fatalf("во втором ходе потеряна история: messages=%d", len(msgs))
	}
	// role=tool и tool_call_id/name/content обязаны доехать до worker'а.
	foundToolResult := false
	foundAssistantCall := false
	for _, m := range msgs {
		mm, _ := m.(map[string]interface{})
		if mm["role"] == "tool" && mm["tool_call_id"] == "call_subagent_1" &&
			mm["name"] == "subagent" && mm["content"] == "subagent child finished: ok" {
			foundToolResult = true
		}
		if mm["role"] == "assistant" {
			tcs, _ := mm["tool_calls"].([]interface{})
			for _, rawTC := range tcs {
				tc, _ := rawTC.(map[string]interface{})
				fn, _ := tc["function"].(map[string]interface{})
				if tc["id"] == "call_subagent_1" && fn["name"] == "subagent" &&
					fn["arguments"] == `{"description":"probe","prompt":"say ok"}` {
					foundAssistantCall = true
				}
			}
		}
	}
	if !foundToolResult {
		t.Fatalf("результат subagent (role=tool/tool_call_id/content) не доехал до worker'а")
	}
	if !foundAssistantCall {
		t.Fatalf("assistant tool_calls[subagent] не доехали до worker'а во втором ходе")
	}
}

// TestR1122_SubagentParallelSessions — три spawn-подагента (разные задачи, без
// X-Session-ID, как у живого DSH) должны получить разные conversation-сессии и
// быть приняты одновременно (ёмкость 3 слота), а не встать в очередь.
func TestR1122_SubagentParallelSessions(t *testing.T) {
	const n = 3
	barrier := newR1122Barrier(n)
	worker := newR1122Worker(t, barrier)
	p := r1122Proxy(t, worker)
	tools := r1122ToolsFile(t)
	firstUsers := make([]string, n)
	for i := range firstUsers {
		firstUsers[i] = fmt.Sprintf("Subagent %d: implement development module part %d via tools.", i, i)
	}

	type result struct {
		status int
		body   string
	}
	results := make(chan result, n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
				strings.NewReader(string(r1122RequestBody(t, tools, false, firstUsers[i]))))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			results <- result{status: rec.Code, body: rec.Body.String()}
		}()
	}

	deadline := time.After(8 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case <-barrier.arrived:
		case <-deadline:
			close(barrier.release)
			t.Fatalf("параллельные подагенты не дошли до worker'а одновременно: "+
				"пришло %d из %d (балансер сериализовал запросы?)", i, n)
		}
	}
	close(barrier.release)

	for i := 0; i < n; i++ {
		select {
		case r := <-results:
			if r.status != http.StatusOK {
				t.Fatalf("подагент %d: HTTP %d body=%s", i, r.status, r.body)
			}
		case <-time.After(8 * time.Second):
			t.Fatal("подагент не завершился после снятия барьера")
		}
	}

	// Без X-Session-ID и user/chat_id сессия — хеш начала разговора. Разные
	// первые сообщения → три разные сессии, каждая привязана к бэкенду.
	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(string(r1122RequestBody(t, tools, false, firstUsers[i]))))
		req.Header.Set("Content-Type", "application/json")
		sid := p.getSessionIDWithModel(req, p.getClientName(req), r1122Model)
		if !strings.HasPrefix(sid, "conv:") {
			t.Fatalf("DSH-запрос без заголовка должен получить conv-сессию, got %q", sid)
		}
		if seen[sid] {
			t.Fatalf("spawn-подагенты с разными задачами слились в одну сессию %q", sid)
		}
		seen[sid] = true
		if bound, ok := p.sessionMgr.GetBackendID(sid); !ok || bound == "" {
			t.Fatalf("дочерняя сессия %d не привязана к бэкенду (%q)", i, bound)
		}
	}
}

// TestR1122_SubagentForkPrefixStillParallel — fork-подагент DSH наследует
// завершённый префикс родителя. Без явного sessionId его первое system/user
// сообщение совпадает с родительским, поэтому conversation-хеш даёт ТУ ЖЕ
// сессию. Это не ошибка (seeded fork — продолжение того же разговора), но
// проверяем, что общая сессия не сериализует параллельные запросы: три forked-
// запроса при ёмкости 3 обязаны одновременно дойти до worker'а.
func TestR1122_SubagentForkPrefixStillParallel(t *testing.T) {
	const n = 3
	barrier := newR1122Barrier(n)
	worker := newR1122Worker(t, barrier)
	p := r1122Proxy(t, worker)
	tools := r1122ToolsFile(t)
	body := string(r1122RequestBody(t, tools, false,
		"Lead task prefix visible to every forked child; implement module via subagent."))

	// Все три запроса несут один и тот же префикс разговора без session-id.
	probe := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	probe.Header.Set("Content-Type", "application/json")
	sid := p.getSessionIDWithModel(probe, p.getClientName(probe), r1122Model)
	if !strings.HasPrefix(sid, "conv:") {
		t.Fatalf("fork-префикс должен дать conv-сессию, got %q", sid)
	}

	results := make(chan int, n)
	for i := 0; i < n; i++ {
		go func() {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			results <- rec.Code
		}()
	}
	deadline := time.After(8 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case <-barrier.arrived:
		case <-deadline:
			close(barrier.release)
			t.Fatalf("fork-подагенты не дошли до worker'а одновременно: пришло %d из %d", i, n)
		}
	}
	close(barrier.release)
	for i := 0; i < n; i++ {
		select {
		case code := <-results:
			if code != http.StatusOK {
				t.Fatalf("fork-подагент: HTTP %d", code)
			}
		case <-time.After(8 * time.Second):
			t.Fatal("fork-подагент не завершился")
		}
	}

	// Один и тот же префикс без явного sessionId даёт одну сессию. Это
	// документированный компромисс: для более точного разделения DSH должен
	// присылать явный session-id (адаптер/заголовок на стороне DSH).
	probe2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	probe2.Header.Set("Content-Type", "application/json")
	if got := p.getSessionIDWithModel(probe2, p.getClientName(probe2), r1122Model); got != sid {
		t.Fatalf("один и тот же fork-префикс дал другую сессию: %q != %q", got, sid)
	}
}
