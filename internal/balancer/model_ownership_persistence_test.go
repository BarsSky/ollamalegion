package balancer

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestR910ModelOwnershipPersistsAcrossRestart — снимок владения (вместе с
// reasoning/shape/lease) сохраняется рядом со state.json и загружается новым
// прокси; release обновляет файл. Пустой statePath персистенцию выключает.
func TestR910ModelOwnershipPersistsAcrossRestart(t *testing.T) {
	if got := modelOwnersFilePath(""); got != "" {
		t.Fatalf("modelOwnersFilePath(empty) = %q, want empty", got)
	}
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	p := &Proxy{statePath: statePath}
	chat := ChatIdentityR910{
		ID: "chat-1", Key: "chat:persisted-owner", Source: "test",
		ClientKey: "client:1", ClientSource: "test",
	}
	p.claimModelOwnershipR910("b1", "Model.Persist", chat)
	if !p.setModelOwnershipReasoningR910("b1", "Model.Persist", chat.Key, true, "test") {
		t.Fatal("setModelOwnershipReasoningR910 = false")
	}
	gpu := 12
	effective := 10
	p.noteOwnerShapeAppliedR910("b1", "Model.Persist", chat.Key,
		[]string{"batchSize", "gpuLayers"}, &gpu, &effective)

	path := modelOwnersFilePath(statePath)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("ownership file was not written: %v", err)
	}

	restarted := &Proxy{statePath: statePath}
	loaded, err := restarted.LoadModelOwnershipsFromFile()
	if err != nil {
		t.Fatalf("LoadModelOwnershipsFromFile: %v", err)
	}
	if loaded != 1 {
		t.Fatalf("loaded = %d, want 1", loaded)
	}
	owner, ok := restarted.ModelOwnershipR910("b1", "Model.Persist")
	if !ok {
		t.Fatal("owner was not restored after restart")
	}
	if owner.ChatID != chat.ID || owner.ChatKey != chat.Key ||
		owner.ChatSource != chat.Source || owner.ClientKey != chat.ClientKey {
		t.Fatalf("restored identity = %+v, want chat %+v", owner, chat)
	}
	if owner.ReasoningOverride == nil || !*owner.ReasoningOverride ||
		owner.ReasoningSource != "test" {
		t.Fatalf("reasoning override was not restored: %+v", owner)
	}
	if len(owner.ShapeParams) != 2 || owner.ShapeGpuLayers == nil ||
		*owner.ShapeGpuLayers != 12 || owner.ShapeGpuLayersEffective == nil ||
		*owner.ShapeGpuLayersEffective != 10 {
		t.Fatalf("shape history was not restored: %+v", owner)
	}
	if owner.Since.IsZero() || owner.LastSeenAt.IsZero() || owner.LeaseUntil.IsZero() {
		t.Fatalf("timestamps were not restored: %+v", owner)
	}

	if !restarted.ReleaseModelOwnershipR910("b1", "Model.Persist") {
		t.Fatal("ReleaseModelOwnershipR910 = false after restart")
	}
	third := &Proxy{statePath: statePath}
	loaded, err = third.LoadModelOwnershipsFromFile()
	if err != nil {
		t.Fatalf("LoadModelOwnershipsFromFile after release: %v", err)
	}
	if loaded != 0 {
		t.Fatalf("loaded after release = %d, want 0", loaded)
	}
	if _, ok := third.ModelOwnershipR910("b1", "Model.Persist"); ok {
		t.Fatal("released owner was restored from disk")
	}

	// Пустой statePath — персистенция выключена, ошибок/файлов нет.
	memoryOnly := &Proxy{}
	memoryOnly.claimModelOwnershipR910("b1", "m", chat)
	if err := memoryOnly.SaveModelOwnershipsToFile(); err != nil {
		t.Fatalf("save with empty statePath: %v", err)
	}
}

func TestR910ModelOwnershipPersistenceMissingFile(t *testing.T) {
	p := &Proxy{statePath: filepath.Join(t.TempDir(), "state.json")}
	loaded, err := p.LoadModelOwnershipsFromFile()
	if err != nil {
		t.Fatalf("missing ownership file must not be an error: %v", err)
	}
	if loaded != 0 {
		t.Fatalf("loaded = %d, want 0", loaded)
	}
}

// TestR910OwnerLeaseTouchPersists — обычное продление аренды (не структурное
// изменение) тоже доходит до model-owners.json, но идёт через throttle-путь.
func TestR910OwnerLeaseTouchPersists(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	p := &Proxy{statePath: statePath}
	chat := ChatIdentityR910{ID: "chat-lease", Key: "chat:lease", Source: "test"}
	p.claimModelOwnershipR910("b1", "m", chat)
	key := modelOwnershipKeyR910("b1", "m")
	p.modelOwnersMu.Lock()
	rec := p.modelOwners[key]
	rec.LeaseUntil = time.Now().Add(-time.Hour)
	rec.LastSeenAt = time.Now().Add(-time.Hour)
	p.modelOwners[key] = rec
	p.modelOwnersMu.Unlock()
	// Сбросить throttle после claim, чтобы touch обязан был записать файл.
	p.modelOwnersPersistMu.Lock()
	p.modelOwnersLastPersist = time.Time{}
	p.modelOwnersPersistMu.Unlock()

	p.touchOwnerForChatModelR910(chat.Key, "m")
	restarted := &Proxy{statePath: statePath}
	if _, err := restarted.LoadModelOwnershipsFromFile(); err != nil {
		t.Fatalf("LoadModelOwnershipsFromFile: %v", err)
	}
	owner, ok := restarted.ModelOwnershipR910("b1", "m")
	if !ok {
		t.Fatal("owner missing after lease touch persistence")
	}
	if !owner.LeaseUntil.After(time.Now()) {
		t.Fatalf("lease touch was not persisted: leaseUntil=%v", owner.LeaseUntil)
	}
}
