package cppbackend

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestR909UnknownPlanDropsRPCServers(t *testing.T) {
	servers := []string{"192.168.13.34:50052"}
	kept, dropped := filterRPCServersForUnknownPlanR909(servers, true, "auto")
	if len(kept) != 0 || len(dropped) != 1 || dropped[0] != servers[0] {
		t.Fatalf("unknown plan: kept=%v dropped=%v, want no servers", kept, dropped)
	}
	// Явный legacy сохраняет историческое поведение.
	kept, dropped = filterRPCServersForUnknownPlanR909(servers, true, "legacy")
	if len(kept) != 1 || len(dropped) != 0 {
		t.Fatalf("legacy: kept=%v dropped=%v, want server kept", kept, dropped)
	}
	// Известный план не трогаем.
	kept, dropped = filterRPCServersForUnknownPlanR909(servers, false, "auto")
	if len(kept) != 1 || len(dropped) != 0 {
		t.Fatalf("known plan: kept=%v dropped=%v, want server kept", kept, dropped)
	}
}

func TestR909UnknownGeometryMarksPlanUnknown(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unknown.gguf")
	if err := os.WriteFile(path, []byte("not a gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := NewBackend(Config{
		ModelsDir:          dir,
		DefaultCtxSize:     8192,
		DefaultBatchSize:   512,
		DefaultKVCacheType: "q8_0",
	})
	opts, err := b.checkVRAMForModel("unknown", path, LoadModelOpts{
		GPULayers:   -2,
		ContextSize: 8192,
		Parallel:    1,
		KVCacheType: "q8_0",
	})
	if err == nil {
		t.Fatalf("unknown geometry must fail closed, got opts=%+v", opts)
	}
	var planErr *LoadPlanErrorR1095
	if !errors.As(err, &planErr) || planErr.Code != LoadPlanCodeUnknownGeometry {
		t.Fatalf("error = %v, want %s", err, LoadPlanCodeUnknownGeometry)
	}
	if !opts.PlanUnknown || opts.GeometryKnownR1095 {
		t.Fatalf("unknown geometry flags lost: %+v", opts)
	}
	if opts.PlanSourceR1095 != "fail" {
		t.Fatalf("plan source = %q, want fail", opts.PlanSourceR1095)
	}
}
