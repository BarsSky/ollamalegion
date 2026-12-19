//go:build llama_stub

// backend_bindings_r862_test.go — R862 (2026-12-07): API явной связки
// «мастер → доноры» с проверкой статуса узлов и подтверждением.
//
// Требование владельца: «с явной отбивкой с подтверждением и проверкой статуса
// узла». Поэтому проверяются три вещи, которые раньше нельзя было проверить
// иначе как на живом стенде:
//   - dryRun НИЧЕГО не меняет (ни роли, ни карту, ни диск) и показывает план;
//   - структурные отказы (узел не найден, не llama_cpp, донор=мастер, разные
//     сборки llama.cpp) не применяют связку целиком;
//   - реальное применение сохраняет связку, меняет роли и переживает рестарт.
package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ollama-loadbalancer/internal/runtimeoverrides"
	"ollama-loadbalancer/pkg/types"
)

// r862Server — сервер с мастером (запись агента) и донором (добавлен вручную).
//
// Мастер в статусе offline намеренно: применение связки иначе полезло бы PUT'ом
// в его cppworker, а тест проверяет нашу логику, а не сеть.
func r862Server(t *testing.T) (*Server, string, string) {
	t.Helper()
	s, masterID := newKeptRecordServer(t, types.BackendRoleMain)
	s.roleApply = &roleApplyStateR770{pending: map[string]*pendingRoleChangeR770{}, busy: func(string) int { return 0 }}
	if b := s.proxy.GetBackend(masterID); b != nil {
		s.proxy.UpdateBackendStatus(masterID, types.StatusOffline)
	}
	donorID := "r862-donor"
	if err := s.proxy.AddBackend(types.Backend{
		ID: donorID, Host: "10.10.0.9", Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy,
	}); err != nil {
		t.Fatalf("не удалось добавить донора: %v", err)
	}
	if !s.proxy.SetBackendRole(donorID, types.BackendRoleDonor) {
		t.Fatal("не удалось выставить роль донора")
	}
	return s, masterID, donorID
}

// r862Post — отправить связку и разобрать ответ.
func r862Post(t *testing.T, s *Server, bindings map[string][]string, dryRun bool) map[string]interface{} {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{"bindings": bindings, "dryRun": dryRun})
	rec := httptest.NewRecorder()
	s.handleBackendBindingsR862(rec, httptest.NewRequest(http.MethodPost, "/api/v1/backends/bindings", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	return out
}

// TestR862_DryRunShowsPlanAndChangesNothing — подтверждение до применения.
func TestR862_DryRunShowsPlanAndChangesNothing(t *testing.T) {
	s, masterID, donorID := r862Server(t)
	store := runtimeoverrides.New(t.TempDir())
	s.SetOverridesStore(store, nil)

	out := r862Post(t, s, map[string][]string{masterID: {donorID}}, true)
	if out["status"] != "dry_run" {
		t.Fatalf("статус = %v, ожидалось dry_run (ответ: %v)", out["status"], out)
	}
	plans, _ := out["plans"].([]interface{})
	if len(plans) != 1 {
		t.Fatalf("ожидался один план, получено %v", out["plans"])
	}
	plan := plans[0].(map[string]interface{})
	servers, _ := plan["servers"].([]interface{})
	if len(servers) != 1 {
		t.Fatalf("план обязан показать адрес донора, получено %v", plan["servers"])
	}
	// Роли уже совпадают с планом — менять нечего, и пустой список это ЧЕСТНЫЙ
	// ответ «смен ролей нет», а не «мы не посчитали».
	if changes, _ := out["roleChanges"].([]interface{}); len(changes) != 0 {
		t.Fatalf("роли уже верны, смен быть не должно: %v", changes)
	}
	if ids, _ := plan["donorIds"].([]interface{}); len(ids) != 1 || ids[0] != donorID {
		t.Fatalf("в плане не тот донор: %v", plan["donorIds"])
	}
	if b, _ := s.proxy.GetBackendSnapshot(donorID); b == nil || b.Role != types.BackendRoleDonor {
		t.Fatalf("dryRun изменил роль: %+v", b)
	}
	if got := s.proxy.RPCBindings(); len(got) != 0 {
		t.Fatalf("dryRun изменил карту связок: %v", got)
	}
	if _, exists, err := store.LoadBackendBindings(); err != nil || exists {
		t.Fatalf("dryRun записал файл связок: exists=%v err=%v", exists, err)
	}
}

// TestR862_DryRunShowsRoleChanges — смены ролей видны ДО применения: иначе
// оператор подтверждает действие, о котором не знает.
func TestR862_DryRunShowsRoleChanges(t *testing.T) {
	s, masterID, donorID := r862Server(t)
	if !s.proxy.SetBackendRole(donorID, types.BackendRoleStandalone) {
		t.Fatal("не удалось подготовить роль standalone")
	}
	out := r862Post(t, s, map[string][]string{masterID: {donorID}}, true)
	changes, _ := out["roleChanges"].([]interface{})
	if len(changes) != 1 {
		t.Fatalf("ожидалась одна смена роли (standalone→donor), получено %v", out["roleChanges"])
	}
	row := changes[0].(map[string]interface{})
	if row["backendId"] != donorID || row["to"] != types.BackendRoleDonor {
		t.Fatalf("смена роли описана неверно: %v", row)
	}
	if b, _ := s.proxy.GetBackendSnapshot(donorID); b == nil || b.Role != types.BackendRoleStandalone {
		t.Fatalf("dryRun применил роль: %+v", b)
	}
}

// TestR862_ApplyPersistsAndRebinds — применение: карта, диск и роли.
func TestR862_ApplyPersistsAndRebinds(t *testing.T) {
	s, masterID, donorID := r862Server(t)
	store := runtimeoverrides.New(t.TempDir())
	s.SetOverridesStore(store, nil)

	out := r862Post(t, s, map[string][]string{masterID: {donorID}}, false)
	if out["status"] != "applied" {
		t.Fatalf("статус = %v, ожидалось applied (ответ: %v)", out["status"], out)
	}
	got := s.proxy.RPCBindings()
	if len(got[masterID]) != 1 || got[masterID][0] != donorID {
		t.Fatalf("карта связок не применилась: %v", got)
	}
	if b, _ := s.proxy.GetBackendSnapshot(donorID); b == nil || b.Role != types.BackendRoleDonor {
		t.Fatalf("роль донора не выставлена: %+v", b)
	}
	saved, exists, err := store.LoadBackendBindings()
	if err != nil || !exists {
		t.Fatalf("связка не сохранена: exists=%v err=%v", exists, err)
	}
	if len(saved[masterID]) != 1 || saved[masterID][0] != donorID {
		t.Fatalf("сохранённая связка неверна: %v", saved)
	}

	// Рестарт балансера: карта поднимается с диска.
	fresh, _, _ := r862Server(t)
	fresh.SetOverridesStore(store, nil)
	if got := fresh.proxy.RPCBindings(); len(got[masterID]) != 1 || got[masterID][0] != donorID {
		t.Fatalf("после рестарта связка не восстановлена: %v", got)
	}
}

// TestR862_StructuralRejectionsApplyNothing — отказ по одному узлу не применяет
// связку вовсе: иначе оператор получил бы полурабочую раскладку.
func TestR862_StructuralRejectionsApplyNothing(t *testing.T) {
	s, masterID, donorID := r862Server(t)
	store := runtimeoverrides.New(t.TempDir())
	s.SetOverridesStore(store, nil)

	cases := []struct {
		name     string
		bindings map[string][]string
	}{
		{"донор не найден", map[string][]string{masterID: {"нет-такого"}}},
		{"мастер не найден", map[string][]string{"нет-мастера": {donorID}}},
		{"донор — это мастер", map[string][]string{masterID: {masterID}}},
		{"донор уже мастер", map[string][]string{masterID: {donorID}, "m2": {donorID}}},
	}
	for _, tc := range cases {
		out := r862Post(t, s, tc.bindings, false)
		if out["status"] != "rejected" {
			t.Fatalf("%s: статус = %v, ожидалось rejected (%v)", tc.name, out["status"], out)
		}
		if rejected, _ := out["rejected"].([]interface{}); len(rejected) == 0 {
			t.Fatalf("%s: нет причины отказа: %v", tc.name, out)
		}
		if got := s.proxy.RPCBindings(); len(got) != 0 {
			t.Fatalf("%s: отказанная связка всё равно применилась: %v", tc.name, got)
		}
		if _, exists, _ := store.LoadBackendBindings(); exists {
			t.Fatalf("%s: отказанная связка записана на диск", tc.name)
		}
	}
}

// TestR862_BuildMismatchRejected — разные сборки llama.cpp это ОТКАЗ, а не
// предупреждение: раскладка на них не поедет (R114/R115), и лучше узнать это до
// подтверждения, чем на загрузке модели.
func TestR862_BuildMismatchRejected(t *testing.T) {
	s, masterID, donorID := r862Server(t)
	// R867-fix: запись под state.mu (SetBackendBuildInfo), а не через живой
	// указатель GetBackend: фоновый refreshStaleModelCatalogs читает это поле
	// под замком, и `-race` ловил гонку.
	if !s.proxy.SetBackendBuildInfo(masterID, "74e7f44650") {
		t.Fatalf("не удалось выставить BuildInfo мастеру %s", masterID)
	}
	if !s.proxy.SetBackendBuildInfo(donorID, "0eadefebd") {
		t.Fatalf("не удалось выставить BuildInfo донору %s", donorID)
	}
	out := r862Post(t, s, map[string][]string{masterID: {donorID}}, true)
	rejected, _ := out["rejected"].([]interface{})
	if len(rejected) != 1 {
		t.Fatalf("расхождение сборок обязано отклоняться: %v", out)
	}
	row := rejected[0].(map[string]interface{})
	if msg, _ := row["error"].(string); msg == "" {
		t.Fatalf("отказ без причины: %v", row)
	}
}

// TestR862_UnknownNodeStatusIsWarningNotRejection — узел ещё не отчитался о
// rpc-server: связку сохраняем, но оператор обязан увидеть предупреждение.
func TestR862_UnknownNodeStatusIsWarningNotRejection(t *testing.T) {
	s, masterID, donorID := r862Server(t)
	out := r862Post(t, s, map[string][]string{masterID: {donorID}}, true)
	if out["status"] != "dry_run" {
		t.Fatalf("статус = %v, ожидалось dry_run", out["status"])
	}
	plans, _ := out["plans"].([]interface{})
	plan := plans[0].(map[string]interface{})
	warns, _ := plan["warnings"].([]interface{})
	if len(warns) == 0 {
		t.Fatalf("неподтверждённый узел обязан давать предупреждение: %v", plan)
	}
}

// TestR862_GETReturnsNodesAndBindings — панель рисуется из одного ответа.
func TestR862_GETReturnsNodesAndBindings(t *testing.T) {
	s, masterID, donorID := r862Server(t)
	rec := httptest.NewRecorder()
	s.handleBackendBindingsR862(rec, httptest.NewRequest(http.MethodGet, "/api/v1/backends/bindings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	nodes, _ := out["nodes"].([]interface{})
	if len(nodes) < 2 {
		t.Fatalf("в ответе нет узлов: %v", out["nodes"])
	}
	seen := map[string]bool{}
	for _, n := range nodes {
		seen[n.(map[string]interface{})["id"].(string)] = true
	}
	if !seen[masterID] || !seen[donorID] {
		t.Fatalf("в ответе нет ожидаемых узлов: %v", seen)
	}
	if out["bindings"] == nil {
		t.Fatal("поле bindings отсутствует (панель не отличит «нет связок» от ошибки)")
	}
}

// TestR928_BindingsHistoryRecordsApplyOnly — R928: dryRun не пишет журнал,
// реальное применение добавляет одну запись с автором и результатом.
func TestR928_BindingsHistoryRecordsApplyOnly(t *testing.T) {
	s, masterID, donorID := r862Server(t)
	store := runtimeoverrides.New(t.TempDir())
	s.SetOverridesStore(store, nil)

	historyEntries := func() []interface{} {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleBackendBindingsHistoryR928(rec, httptest.NewRequest(http.MethodGet, "/api/v1/backends/bindings/history?limit=20", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("history GET: HTTP %d (%s)", rec.Code, rec.Body.String())
		}
		var out map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("history не JSON: %v", err)
		}
		entries, _ := out["entries"].([]interface{})
		return entries
	}
	post := func(dryRun bool) {
		t.Helper()
		body, _ := json.Marshal(map[string]interface{}{
			"bindings": map[string][]string{masterID: {donorID}},
			"dryRun":   dryRun,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/backends/bindings", bytes.NewReader(body))
		req.Header.Set("X-Authenticated-Token", "session:alice")
		rec := httptest.NewRecorder()
		s.handleBackendBindingsR862(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST dryRun=%v: HTTP %d (%s)", dryRun, rec.Code, rec.Body.String())
		}
	}

	if got := historyEntries(); len(got) != 0 {
		t.Fatalf("журнал должен быть пуст до применения: %v", got)
	}
	post(true)
	if got := historyEntries(); len(got) != 0 {
		t.Fatalf("dryRun не должен писать журнал: %v", got)
	}
	post(false)
	entries := historyEntries()
	if len(entries) != 1 {
		t.Fatalf("после применения ожидалась одна запись, got %d (%v)", len(entries), entries)
	}
	entry, _ := entries[0].(map[string]interface{})
	if entry["actor"] != "alice" {
		t.Errorf("actor = %v, want alice", entry["actor"])
	}
	if entry["at"] == "" || entry["at"] == nil {
		t.Errorf("в записи нет времени: %v", entry)
	}
	if entry["status"] != "applied" {
		t.Errorf("status = %v, want applied", entry["status"])
	}
	masters, _ := entry["masters"].([]interface{})
	if len(masters) != 1 {
		t.Fatalf("masters = %v, want one", entry["masters"])
	}
	m, _ := masters[0].(map[string]interface{})
	if m["masterId"] != masterID {
		t.Errorf("masterId = %v, want %s", m["masterId"], masterID)
	}
	donors, _ := m["donorIds"].([]interface{})
	if len(donors) != 1 || donors[0] != donorID {
		t.Errorf("donorIds = %v, want [%s]", m["donorIds"], donorID)
	}
}

// TestR862_GETNodeRPCStatusIsDated — статус RPC-узла не должен выглядеть
// «свежим» вечно: панель показывает, когда балансер последний раз опрашивал
// метрики этого бэкенда.
func TestR862_GETNodeRPCStatusIsDated(t *testing.T) {
	s, masterID, _ := r862Server(t)
	polledAt := time.Date(2026, 12, 7, 10, 11, 12, 0, time.UTC)
	mm := s.proxy.GetMetricsManager()
	if mm == nil {
		t.Fatal("у сервера нет MetricsManager")
	}
	mm.MarkLlamaCppPolled(masterID, polledAt)
	rec := httptest.NewRecorder()
	s.handleBackendBindingsR862(rec, httptest.NewRequest(http.MethodGet, "/api/v1/backends/bindings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	nodes, _ := out["nodes"].([]interface{})
	for _, raw := range nodes {
		n, _ := raw.(map[string]interface{})
		if n["id"] != masterID {
			continue
		}
		rpc, _ := n["rpcNode"].(map[string]interface{})
		if got, _ := rpc["checkedAt"].(string); got != polledAt.Format(time.RFC3339) {
			t.Fatalf("rpcNode.checkedAt = %q, ожидалось %q", got, polledAt.Format(time.RFC3339))
		}
		return
	}
	t.Fatalf("в ответе нет узла %q", masterID)
}
