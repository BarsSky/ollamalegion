//go:build llama_stub

package balancer

import (
	"testing"
	"time"
)

// TestR910ManualOwnershipAssignRelease — ручное назначение/освобождение
// владельца из Monitor не требует загрузки и сохраняет историю владельца,
// если оператор повторно назначил тот же чат. Смена на другой чат, наоборот,
// начинает запись владельца заново (без reasoning/shape предыдущего).
func TestR910ManualOwnershipAssignRelease(t *testing.T) {
	p := &Proxy{}
	first := ChatIdentityR910{ID: "chat-1", Key: "chat:key-1", Source: "test"}
	if !p.AssignModelOwnershipR910("b1", "m", first) {
		t.Fatalf("AssignModelOwnershipR910(%q) = false, want true", first.Key)
	}
	owner, ok := p.ModelOwnershipR910("b1", "m")
	if !ok {
		t.Fatal("manual assignment did not create an ownership record")
	}
	if owner.ChatKey != first.Key || owner.ChatID != first.ID {
		t.Fatalf("owner = %+v, want chat %q/%q", owner, first.ID, first.Key)
	}
	if owner.LeaseUntil.Before(time.Now().Add(modelOwnershipLeaseR910 - time.Minute)) {
		t.Fatalf("leaseUntil = %v, want about %v", owner.LeaseUntil, time.Now().Add(modelOwnershipLeaseR910))
	}

	// Повторное назначение того же чата: lease обновляется, а reasoning/shape
	// предыдущего владения не сбрасываются.
	yes := true
	shapeAt := time.Now().Add(-time.Minute)
	p.modelOwnersMu.Lock()
	rec := p.modelOwners[modelOwnershipKeyR910("b1", "m")]
	rec.ReasoningOverride = &yes
	rec.ShapeParams = []string{"batchSize"}
	rec.ShapeChangedAt = shapeAt
	rec.LastSeenAt = time.Now().Add(-10 * time.Minute)
	rec.LeaseUntil = time.Now().Add(-time.Minute)
	p.modelOwners[modelOwnershipKeyR910("b1", "m")] = rec
	p.modelOwnersMu.Unlock()

	if !p.AssignModelOwnershipR910("b1", "m", first) {
		t.Fatal("same-owner reassignment = false, want true")
	}
	owner, ok = p.ModelOwnershipR910("b1", "m")
	if !ok {
		t.Fatal("same-owner reassignment removed ownership")
	}
	if owner.ReasoningOverride == nil || !*owner.ReasoningOverride {
		t.Fatal("same-owner reassignment reset reasoning override")
	}
	if len(owner.ShapeParams) != 1 || owner.ShapeParams[0] != "batchSize" {
		t.Fatalf("same-owner reassignment reset shape history: %+v", owner.ShapeParams)
	}
	if !owner.ShapeChangedAt.Equal(shapeAt) {
		t.Fatalf("same-owner reassignment changed shapeChangedAt: got %v, want %v", owner.ShapeChangedAt, shapeAt)
	}
	if !owner.LeaseUntil.After(time.Now()) {
		t.Fatalf("same-owner reassignment did not renew lease: %v", owner.LeaseUntil)
	}

	// Смена владельца начинает запись заново и не наследует reasoning/shape.
	second := ChatIdentityR910{ID: "chat-2", Key: "chat:key-2", Source: "test"}
	if !p.AssignModelOwnershipR910("b1", "m", second) {
		t.Fatal("reassignment to another chat = false, want true")
	}
	owner, ok = p.ModelOwnershipR910("b1", "m")
	if !ok || owner.ChatKey != second.Key {
		t.Fatalf("owner after reassignment = %+v, want %q", owner, second.Key)
	}
	if owner.ReasoningOverride != nil || len(owner.ShapeParams) != 0 {
		t.Fatalf("reassignment inherited previous owner state: %+v", owner)
	}

	if p.AssignModelOwnershipR910("b1", "m", ChatIdentityR910{}) {
		t.Fatal("AssignModelOwnershipR910 accepted an empty ChatKey")
	}
	if !p.ReleaseModelOwnershipR910("b1", "m") {
		t.Fatal("ReleaseModelOwnershipR910 = false, want true")
	}
	if _, ok := p.ModelOwnershipR910("b1", "m"); ok {
		t.Fatal("ownership still present after release")
	}
	if p.ReleaseModelOwnershipR910("b1", "m") {
		t.Fatal("second release returned true, want false")
	}
}
