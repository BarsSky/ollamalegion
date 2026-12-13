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

func TestR900_TaskContractInjectedAfterBasicCompaction(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.10:5555"
	r.Header.Set("User-Agent", "cline-test")

	first := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"Опиши проект и предложи решения"},{"role":"user","content":"Уточнение: используй Docker Compose"}`)
	out, changed := applyTaskContractR900(r, first)
	if changed {
		t.Fatal("на обычном запросе контракт не должен инжектиться")
	}
	_ = out

	compacted := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"[TASK RESUMPTION] Please continue.\n<SYSTEM_NOTICE>\nEarlier context was compacted. Summary of your actions after the request above:\nFiles read: a.py\n</SYSTEM_NOTICE>"}`)
	out, changed = applyTaskContractR900(r, compacted)
	if !changed {
		t.Fatal("после basic compaction контракт должен инжектиться")
	}
	if !strings.Contains(string(out), "Опиши проект и предложи решения") ||
		!strings.Contains(string(out), "Уточнение: используй Docker Compose") {
		t.Fatalf("в контракте нет цели/уточнения: %s", out)
	}
	if !strings.Contains(string(out), "The action summary below is NOT the task") {
		t.Fatalf("нет защиты от подмены цели summary: %s", out)
	}
	if !strings.Contains(string(out), "tools") {
		t.Fatalf("инъекция потеряла tools: %s", out)
	}
}

func TestR900_TaskContractPreservesToolCalls(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.11:5555"
	first := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"Сделай задачу"},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_files","arguments":"{}"}}]},{"role":"tool","tool_name":"read_files","tool_call_id":"call_1","content":"ok"}`)
	out, _ := applyTaskContractR900(r, first)
	var env map[string]json.RawMessage
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if !strings.Contains(string(out), `"tool_calls"`) || !strings.Contains(string(out), `"call_1"`) {
		t.Fatalf("tool_calls потерялись: %s", out)
	}
}

func TestR900_TaskContractShadowDoesNotChangeBody(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "shadow")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.12:5555"
	first := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"Цель задачи"}`)
	applyTaskContractR900(r, first)
	compacted := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"Earlier context was compacted. Summary of your actions after the request above:"}`)
	out, changed := applyTaskContractR900(r, compacted)
	if changed || string(out) != string(compacted) {
		t.Fatal("shadow не должен менять body")
	}
}

func TestR900_NewTaskShapeReplacesOldGoal(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.14:5555"
	applyTaskContractR900(r, taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"Старая задача"}`))
	applyTaskContractR900(r, taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"Совсем новая задача"}`))
	e := taskContractStoreR900.m[taskClientKeyR900(r, "m")]
	if e == nil || e.Goal != "Совсем новая задача" {
		t.Fatalf("новая задача не заменила старую: %+v", e)
	}
}

func TestR900_ResumptionDoesNotBecomeGoal(t *testing.T) {
	taskContractTestResetR900()
	defer taskContractTestResetR900()
	t.Setenv("LB_TASK_CONTRACT", "on")
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.RemoteAddr = "192.0.2.13:5555"
	body := taskContractTestBodyR900(`{"role":"system","content":"sys"},{"role":"user","content":"[TASK RESUMPTION] Please continue where you left off."}`)
	applyTaskContractR900(r, body)
	e := taskContractStoreR900.m[taskClientKeyR900(r, "m")]
	if e == nil || e.Goal != "" {
		t.Fatalf("resumption ошибочно стал целью: %+v", e)
	}
}
