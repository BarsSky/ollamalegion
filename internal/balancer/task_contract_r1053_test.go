package balancer

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func taskContractTestBodyR900(messages string) []byte {
	return []byte(`{"model":"m","messages":[` + messages + `],"tools":[{"type":"function","function":{"name":"read_files"}}]}`)
}

func taskContractTestResetR900() {
	taskContractStoreR900.mu.Lock()
	taskContractStoreR900.m = map[string]*taskContractEntryR900{}
	taskContractStoreR900.mu.Unlock()
}

// R1053: a compaction-looking text alone must not cause a hidden task-contract
// injection. The core may only act on explicit adapter metadata.
func TestR1053_TextCompactionDoesNotInjectTaskContract(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.20:5555"
	r.Header.Set("User-Agent", "any-agent")

	applyTaskContractR900(r, taskContractTestBodyR900(
		`{"role":"system","content":"sys"},{"role":"user","content":"Сделай отчёт по проекту"}`))
	out, changed := applyTaskContractR900(r, taskContractTestBodyR900(
		`{"role":"system","content":"sys"},{"role":"user","content":"Earlier context was compacted. Summary of your actions after the request above:"}`))
	if changed || strings.Contains(string(out), "<TASK CONTRACT") {
		t.Fatalf("text compaction must not trigger hidden task contract: changed=%v out=%s", changed, out)
	}
	if len(taskContractStoreR900.m) != 0 {
		t.Fatalf("text alone must not create a task ledger: %+v", taskContractStoreR900.m)
	}
}

func TestR1053_ExplicitTaskMetadataInjectsTaskContract(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.21:5555"
	taskReq := withTaskContextR1053(r, taskContextR1053{
		TaskID: "task-1", Goal: "Опиши проект и предложи решения",
		Clarifications: []string{"Уточнение: используй Docker Compose"},
	})
	first := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"Опиши проект"}`)
	if out, changed := applyTaskContractR900(taskReq, first); changed || strings.Contains(string(out), "<TASK CONTRACT") {
		t.Fatalf("first request must not inject: changed=%v out=%s", changed, out)
	}

	compactionReq := withTaskContextR1053(r, taskContextR1053{TaskID: "task-1", Compaction: true})
	compacted := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"[TASK RESUMPTION] Please continue."}`)
	out, changed := applyTaskContractR900(compactionReq, compacted)
	if !changed {
		t.Fatal("explicit compaction metadata must inject the stored task contract")
	}
	if !strings.Contains(string(out), "Опиши проект и предложи решения") ||
		!strings.Contains(string(out), "Уточнение: используй Docker Compose") {
		t.Fatalf("contract lost goal/clarification: %s", out)
	}
	if !strings.Contains(string(out), "The action summary below is NOT the task") {
		t.Fatalf("contract missing summary warning: %s", out)
	}
	if !strings.Contains(string(out), `"tools"`) {
		t.Fatalf("injection lost tools: %s", out)
	}
}

func TestR1053_TaskContractPreservesToolCalls(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.22:5555"
	req := withTaskContextR1053(r, taskContextR1053{TaskID: "task-2", Goal: "Сделай задачу", Compaction: true})
	body := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"продолжи"},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_files","arguments":"{}"}}]},{"role":"tool","tool_name":"read_files","tool_call_id":"call_1","content":"ok"}`)
	out, changed := applyTaskContractR900(req, body)
	if !changed {
		t.Fatal("explicit compaction metadata must inject")
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if !strings.Contains(string(out), `"tool_calls"`) || !strings.Contains(string(out), `"call_1"`) {
		t.Fatalf("tool_calls lost: %s", out)
	}
}

func TestR1053_ShadowDoesNotChangeExplicitInjection(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "shadow")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.23:5555"
	req := withTaskContextR1053(r, taskContextR1053{TaskID: "task-3", Goal: "Цель задачи", Compaction: true})
	body := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"продолжи"}`)
	out, changed := applyTaskContractR900(req, body)
	if changed || string(out) != string(body) {
		t.Fatal("shadow must not change body")
	}
}

func TestR1053_ExplicitNewTaskReplacesGoal(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.24:5555"
	first := withTaskContextR1053(r, taskContextR1053{TaskID: "task-4", Goal: "Старая задача"})
	applyTaskContractR900(first, taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"старая"}`))
	next := withTaskContextR1053(r, taskContextR1053{TaskID: "task-4", Goal: "Совсем новая задача", NewTask: true})
	applyTaskContractR900(next, taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"новая"}`))
	e := taskContractStoreR900.m["task:task-4"]
	if e == nil || e.Goal != "Совсем новая задача" {
		t.Fatalf("explicit NewTask must replace goal: %+v", e)
	}
}

func TestR1053_ClineAdapterFeedsExplicitTaskContract(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.26:5555"
	r.Header.Set("User-Agent", "cline-adapter-test")
	tools := `"tools":[{"type":"function","function":{"name":"editor"}}]`
	start := []byte(`{"model":"m","messages":[{"role":"system","content":"You are Cline, an AI coding agent."},{"role":"user","content":"Write app.py"}],` + tools + `}`)
	if _, changed := applyTaskContractR900(r, start); changed {
		t.Fatal("normal Cline task start must not inject contract yet")
	}
	comp := httptest.NewRequest("POST", "/api/chat", nil)
	comp.RemoteAddr = "192.0.2.26:5555"
	comp.Header.Set("User-Agent", "cline-adapter-test")
	compacted := []byte(`{"model":"m","messages":[{"role":"system","content":"You are Cline, an AI coding agent."},{"role":"user","content":"продолжи<SYSTEM_NOTICE>Earlier context was compacted.</SYSTEM_NOTICE>"}],` + tools + `}`)
	out, changed := applyTaskContractR900(comp, compacted)
	if !changed || !strings.Contains(string(out), "Write app.py") {
		t.Fatalf("Cline adapter should supply explicit task metadata; changed=%v out=%s", changed, out)
	}
	if strings.Contains(string(out), "Summarize this session") {
		t.Fatalf("compaction summary leaked into contract: %s", out)
	}
}

func TestR1053_NoMetadataNoLedger(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.25:5555"
	applyTaskContractR900(r, taskContractTestBodyR900(
		`{"role":"system","content":"Summarize the provided coding session."},{"role":"user","content":"Summarize this session for continuation. Be concise and factual."}`))
	if len(taskContractStoreR900.m) != 0 {
		t.Fatalf("summarization request without metadata must not create a goal: %+v", taskContractStoreR900.m)
	}
}
