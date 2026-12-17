package balancer

import (
	"os"
	"strings"
	"testing"
)

// TestR909LayoutGuardPrecedesCapacityPlan — план R900/R902 должен строиться после
// применения актуальной RPC-раскладки. Иначе падение донора между планом и
// загрузкой дает 409 "capacity plan is no longer active".
func TestR909LayoutGuardPrecedesCapacityPlan(t *testing.T) {
	raw, err := os.ReadFile("llamacpp_backend_helpers.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	guard := strings.Index(src, "EnsureRPCLayout(backendID)")
	plan := strings.Index(src, "capacitySnapshotR900(backendID, modelName)")
	if guard < 0 || plan < 0 {
		t.Fatalf("не найдены вызовы: guard=%d plan=%d", guard, plan)
	}
	if guard > plan {
		t.Fatal("EnsureRPCLayout вызывается позже capacitySnapshotR900: plan_id может устареть")
	}
}

// TestR909StalePlanIDDroppedOnLayoutDegradation — страховка для гонки: если
// раскладка всё же изменилась после планирования, просроченный plan_id не
// отправляется воркеру.
func TestR909StalePlanIDDroppedOnLayoutDegradation(t *testing.T) {
	raw, err := os.ReadFile("rpc_layout_failure.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !strings.Contains(src, "dropping stale capacity plan_id") ||
		!strings.Contains(src, "req.PlanID = \"\"") {
		t.Fatal("в executeLlamaCppLoad нет сброса устаревшего plan_id при деградации раскладки")
	}
}
