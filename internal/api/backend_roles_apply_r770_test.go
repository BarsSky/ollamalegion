//go:build llama_stub

// backend_roles_apply_r770_test.go — R770 (2026-11-26): «роль на бэкенд +
// Применить», и смена роли занятого узла ждёт конца генерации.
//
// Требование владельца: «балансер запомнит статус … если пользователь захочет
// снять, то будет учёт, участвует ли донор в генерации: если да, то либо отменить
// её, либо дождаться, пока она будет завершена, и только потом менять роль …
// чтобы балансер не ломал текущую генерацию».
package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestR770_RoleChangeWaitParsing — бюджет ожидания конца генерации.
func TestR770_RoleChangeWaitParsing(t *testing.T) {
	cases := []struct {
		env  string
		want time.Duration
	}{
		{"", 300 * time.Second},
		{"0", 0},
		{"45", 45 * time.Second},
		{"мусор", 300 * time.Second},
		{"-1", 300 * time.Second},
	}
	for _, tc := range cases {
		t.Setenv("LB_ROLE_CHANGE_WAIT_SEC", tc.env)
		if got := roleChangeWaitR770(); got != tc.want {
			t.Fatalf("LB_ROLE_CHANGE_WAIT_SEC=%q → %v, ожидалось %v", tc.env, got, tc.want)
		}
	}
}

// r770Apply — отправить пакет ролей в обработчик и разобрать ответ.
func r770Apply(t *testing.T, s *Server, roles map[string]string) map[string]interface{} {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{"roles": roles})
	rec := httptest.NewRecorder()
	s.handleBackendRolesApplyR770(rec, httptest.NewRequest(http.MethodPost, "/api/v1/backends/roles", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	return out
}

// r770Status — прочитать статус ожидающих изменений.
func r770Status(t *testing.T, s *Server) map[string]interface{} {
	t.Helper()
	rec := httptest.NewRecorder()
	s.handleBackendRolesStatusR770(rec, httptest.NewRequest(http.MethodGet, "/api/v1/backends/roles/status", nil))
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("статус не JSON: %v", err)
	}
	return out
}

// TestR770_FreeBackendAppliedImmediately — свободный узел получает роль сразу.
func TestR770_FreeBackendAppliedImmediately(t *testing.T) {
	s, id := newKeptRecordServer(t, "")
	s.roleApply = &roleApplyStateR770{pending: map[string]*pendingRoleChangeR770{}, busy: func(string) int { return 0 }}
	out := r770Apply(t, s, map[string]string{id: "donor"})
	applied, _ := out["applied"].([]interface{})
	if len(applied) != 1 || applied[0] != id {
		t.Fatalf("applied = %v, ожидалось [%s]", out["applied"], id)
	}
	b := s.proxy.GetBackend(id)
	if b == nil || b.Role != "donor" {
		t.Fatalf("роль на бэкенде не изменилась: %+v", b)
	}
	if pending, _ := r770Status(t, s)["pending"].([]interface{}); len(pending) != 0 {
		t.Fatalf("ожидающих быть не должно: %v", pending)
	}
}

// TestR770_BusyBackendDeferredThenApplied — занятый узел: изменение ждёт конца
// генерации и потом применяется само.
func TestR770_BusyBackendDeferredThenApplied(t *testing.T) {
	t.Setenv("LB_ROLE_CHANGE_WAIT_SEC", "30")
	s, id := newKeptRecordServer(t, "")
	busy := 1
	var mu = make(chan struct{}, 1)
	mu <- struct{}{} // «мьютекс» на одну ячейку: берём/отдаём через канал
	s.roleApply = &roleApplyStateR770{
		pending: map[string]*pendingRoleChangeR770{},
		busy:    func(string) int { return busy },
	}
	out := r770Apply(t, s, map[string]string{id: "donor"})
	deferred, _ := out["deferred"].([]interface{})
	if len(deferred) != 1 {
		t.Fatalf("изменение занятого узла обязано откладываться: %v", out)
	}
	row := deferred[0].(map[string]interface{})
	if row["reason"] != "busy" || row["activeStreams"].(float64) < 1 {
		t.Fatalf("в ответе нет причины/числа стримов: %v", row)
	}
	if b, _ := s.proxy.GetBackendSnapshot(id); b != nil && b.Role == "donor" {
		t.Fatal("роль занятого узла не должна меняться сразу")
	}
	if pending, _ := r770Status(t, s)["pending"].([]interface{}); len(pending) != 1 {
		t.Fatalf("ожидающее изменение не видно в статусе: %v", pending)
	}
	// Генерация закончилась — петля обязана применить изменение.
	<-mu
	busy = 0
	s.startRoleApplyLoopR770()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := s.proxy.GetBackendSnapshot(id); b != nil && b.Role == "donor" {
			if pending, _ := r770Status(t, s)["pending"].([]interface{}); len(pending) != 0 {
				t.Fatalf("после применения ожидающих быть не должно: %v", pending)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	snap, _ := s.proxy.GetBackendSnapshot(id)
	t.Fatalf("отложенная роль не применилась после конца генерации; бэкенд: %+v", snap)
}

// TestR770_InvalidInputReportedPerBackend — ошибка одного узла не отменяет другие.
func TestR770_InvalidInputReportedPerBackend(t *testing.T) {
	s, id := newKeptRecordServer(t, "")
	s.roleApply = &roleApplyStateR770{pending: map[string]*pendingRoleChangeR770{}, busy: func(string) int { return 0 }}
	out := r770Apply(t, s, map[string]string{
		id:           "donor",
		"нет-такого": "main",
		"":           "ghost",
	})
	rejected, _ := out["rejected"].([]interface{})
	if len(rejected) < 2 {
		t.Fatalf("ошибки должны быть перечислены по узлам: %v", out["rejected"])
	}
	if applied, _ := out["applied"].([]interface{}); len(applied) != 1 {
		t.Fatalf("валидное изменение обязано примениться несмотря на ошибки: %v", out["applied"])
	}
}
