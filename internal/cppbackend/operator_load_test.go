package cppbackend

import (
	"os"
	"strings"
	"testing"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/types"
)

func opPtrBool(v bool) *bool        { return &v }
func opPtrFloat(v float64) *float64 { return &v }

func TestR1218_OperatorLoadGatePreflight(t *testing.T) {
	n := 2
	op := &types.OperatorLoadOptions{NCPUMoe: &n}
	err := ValidateOperatorLoadGatesR1218(op, Config{}, false)
	if err == nil {
		t.Fatal("nCpuMoe must be rejected when the gate is off")
	}
	gate, ok := err.(*OperatorGateErrorR1218)
	if !ok || gate.Code() != "operator_gate_disabled" || gate.Env != "CPPWORKER_ENABLE_N_CPU_MOE" {
		t.Fatalf("unexpected gate error: %#v", err)
	}
	if err := ValidateOperatorLoadGatesR1218(op, Config{EnableNCPUMoe: true}, false); err != nil {
		t.Fatalf("enabled gate: %v", err)
	}
	// Shadow validates the MoE plan without applying it; only MTP remains a hard gate.
	if err := ValidateOperatorLoadGatesR1218(op, Config{OperatorLoadShadow: true}, true); err != nil {
		t.Fatalf("shadow nCpuMoe: %v", err)
	}
	mtp := &types.OperatorLoadOptions{MTP: opPtrBool(true)}
	if err := ValidateOperatorLoadGatesR1218(mtp, Config{}, false); err == nil {
		t.Fatal("MTP must be rejected when the gate is off")
	}
	if err := ValidateOperatorLoadGatesR1218(mtp, Config{EnableMTP: true}, false); err != nil {
		t.Fatalf("enabled MTP: %v", err)
	}
}

func TestR1115_OperatorLoadBridgeGates(t *testing.T) {
	mib := 256
	share := 0.25
	n := 2
	op := &types.OperatorLoadOptions{MoECacheMib: &mib, MoECacheCPUShare: &share, NCPUMoe: &n}

	cfg := bridge.ModelConfig{}
	if err := ApplyOperatorLoadToBridge(op, &cfg, false, false, false, false); err == nil {
		t.Fatal("disabled moe cache must be rejected")
	}
	if err := ApplyOperatorLoadToBridge(op, &cfg, true, true, false, false); err != nil {
		t.Fatalf("enabled moe fields: %v", err)
	}
	if cfg.MoECacheSize != 256*1024*1024 || cfg.MoECacheCPUShare != float32(0.25) {
		t.Fatalf("cache mapping: size=%d share=%v", cfg.MoECacheSize, cfg.MoECacheCPUShare)
	}
	if len(cfg.OverrideTensors) != 2 || len(cfg.OverrideTensorBufts) != 2 || cfg.OverrideTensorBufts[0] != "CPU" {
		t.Fatalf("nCpuMoe overrides: %+v / %+v", cfg.OverrideTensors, cfg.OverrideTensorBufts)
	}
	if !strings.Contains(cfg.OverrideTensors[0], "blk") {
		t.Fatalf("pattern = %q", cfg.OverrideTensors[0])
	}
	if err := ApplyOperatorLoadToBridge(&types.OperatorLoadOptions{NCPUMoe: &n}, &bridge.ModelConfig{OverrideTensors: []string{"x"}, OverrideTensorBufts: []string{"CPU"}}, false, true, false, false); err == nil {
		t.Fatal("nCpuMoe + explicit overrides must conflict")
	}
	if err := ApplyOperatorLoadToBridge(&types.OperatorLoadOptions{MTP: opPtrBool(true)}, &bridge.ModelConfig{}, false, false, false, false); err == nil {
		t.Fatal("MTP must be rejected when the MTP feature gate is off")
	}
	mtpCfg := bridge.ModelConfig{}
	if err := ApplyOperatorLoadToBridge(&types.OperatorLoadOptions{MTP: opPtrBool(true)}, &mtpCfg, false, false, true, false); err != nil {
		t.Fatalf("enabled MTP gate: %v", err)
	}
	if !mtpCfg.LoadMTP || mtpCfg.MTPMaxDraft <= 0 {
		t.Fatalf("MTP bridge mapping: %+v", mtpCfg)
	}
	draft := 5
	draftCfg := bridge.ModelConfig{}
	if err := ApplyOperatorLoadToBridge(&types.OperatorLoadOptions{MTP: opPtrBool(true), MTPMaxDraft: &draft}, &draftCfg, false, false, true, false); err != nil {
		t.Fatalf("enabled MTP draft: %v", err)
	}
	if draftCfg.MTPMaxDraft != 5 {
		t.Fatalf("MTPMaxDraft = %d, want 5", draftCfg.MTPMaxDraft)
	}
	if appliedDraft := AppliedOperatorLoadR1115(&types.OperatorLoadOptions{MTP: opPtrBool(true), MTPMaxDraft: &draft}, true, true, true, false); appliedDraft == nil || appliedDraft.MTPMaxDraft == nil || *appliedDraft.MTPMaxDraft != 5 {
		t.Fatalf("applied mtp draft = %+v", appliedDraft)
	}
	if err := ApplyOperatorLoadToBridge(&types.OperatorLoadOptions{MTP: opPtrBool(false)}, &bridge.ModelConfig{}, false, false, false, false); err != nil {
		t.Fatalf("explicit MTP off should be accepted: %v", err)
	}
	if err := ApplyOperatorLoadToBridge(&types.OperatorLoadOptions{MoECacheCPUShare: opPtrFloat(0.5)}, &bridge.ModelConfig{}, true, false, false, false); err == nil {
		t.Fatal("share without cache must be rejected")
	}
}

func TestR1115_OperatorMemoryBudget(t *testing.T) {
	mib := 512
	b := memfit.Budget{VRAMFree: memfit.MiBOf(4096), VRAMReserve: memfit.MiBOf(2048)}
	ApplyOperatorMemoryBudgetR1115(&types.OperatorLoadOptions{MoECacheMib: &mib}, &b)
	if b.VRAMReserve != memfit.MiBOf(2560) {
		t.Fatalf("VRAMReserve = %s, want +512 MiB", b.VRAMReserve)
	}
}

func TestR1164_MTPParallelRejectedBeforeLoad(t *testing.T) {
	mtp := true
	op := &types.OperatorLoadOptions{MTP: &mtp}
	// R1189 made parallel MTP the default. The old pre-R1189 expectation was
	// stale; the contract is now: explicit opt-out rejects, default allows.
	t.Setenv("CPPWORKER_ENABLE_MTP_PARALLEL", "0")
	if err := ValidateMTPParallelR1164(op, 2, 0); err == nil {
		t.Fatal("explicit n_parallel=2 with MTP must be rejected when the parallel gate is explicitly off")
	}
	t.Setenv("CPPWORKER_ENABLE_MTP_PARALLEL", "1")
	if err := ValidateMTPParallelR1164(op, 2, 0); err != nil {
		t.Fatalf("parallel MTP must be allowed by default after R1189: %v", err)
	}
	if err := ValidateMTPParallelR1164(op, 1, 2); err != nil {
		t.Fatalf("explicit n_parallel=1 must override config default: %v", err)
	}
	off := false
	if err := ValidateMTPParallelR1164(&types.OperatorLoadOptions{MTP: &off}, 4, 0); err != nil {
		t.Fatalf("MTP=false must remain allowed with parallel: %v", err)
	}
}

func TestR1155_MTPDraftMemoryReserve(t *testing.T) {
	b := memfit.Budget{
		VRAMFree: memfit.MiBOf(4096), VRAMReserve: memfit.MiBOf(2048),
		RAMReserve: memfit.MiBOf(4096),
	}
	mtp := true
	ApplyOperatorMemoryBudgetR1115(&types.OperatorLoadOptions{MTP: &mtp}, &b)
	if want := memfit.MiBOf(2048 + mtpDraftVRAMReserveMib); b.VRAMReserve != want {
		t.Fatalf("VRAMReserve = %s, want %s", b.VRAMReserve, want)
	}
	if want := memfit.MiBOf(4096 + mtpDraftRAMReserveMib); b.RAMReserve != want {
		t.Fatalf("RAMReserve = %s, want %s", b.RAMReserve, want)
	}
	off := false
	ApplyOperatorMemoryBudgetR1115(&types.OperatorLoadOptions{MTP: &off}, &b)
	if b.RAMReserve != memfit.MiBOf(4096+mtpDraftRAMReserveMib) {
		t.Fatalf("MTP=false must not add draft reserve: %s", b.RAMReserve)
	}
}

func TestR1177_MTPParallelGate(t *testing.T) {
	mtp := true
	op := &types.OperatorLoadOptions{MTP: &mtp}
	t.Setenv("CPPWORKER_ENABLE_MTP_PARALLEL", "0")
	if err := ValidateMTPParallelR1164(op, 2, 0); err == nil {
		t.Fatal("parallel MTP must be rejected when explicitly disabled")
	}
	t.Setenv("CPPWORKER_ENABLE_MTP_PARALLEL", "1")
	if err := ValidateMTPParallelR1164(op, 2, 0); err != nil {
		t.Fatalf("parallel MTP gate must allow n_parallel=2: %v", err)
	}
	if err := os.Unsetenv("CPPWORKER_ENABLE_MTP_PARALLEL"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateMTPParallelR1164(op, 2, 0); err != nil {
		t.Fatalf("parallel MTP must default on after R1189: %v", err)
	}
}

func TestR1166_MTPDraftReserveScalesWithSlots(t *testing.T) {
	mtp := true
	op := &types.OperatorLoadOptions{MTP: &mtp}
	for _, slots := range []int{1, 2, 4} {
		b := memfit.Budget{
			VRAMFree: memfit.MiBOf(16384), VRAMReserve: memfit.MiBOf(1024),
			RAMReserve: memfit.MiBOf(2048),
		}
		ApplyOperatorMemoryBudgetForSlotsR1166(op, &b, slots)
		if want := memfit.MiBOf(int64(1024 + mtpDraftVRAMReserveMib*slots)); b.VRAMReserve != want {
			t.Fatalf("slots=%d VRAMReserve = %s, want %s", slots, b.VRAMReserve, want)
		}
		if want := memfit.MiBOf(int64(2048 + mtpDraftRAMReserveMib*slots)); b.RAMReserve != want {
			t.Fatalf("slots=%d RAMReserve = %s, want %s", slots, b.RAMReserve, want)
		}
	}
}

func TestR1115_OperatorLoadShadowDoesNotApply(t *testing.T) {
	mib := 256
	n := 2
	op := &types.OperatorLoadOptions{MoECacheMib: &mib, NCPUMoe: &n}
	cfg := bridge.ModelConfig{}
	if err := ApplyOperatorLoadToBridge(op, &cfg, true, true, false, true); err != nil {
		t.Fatalf("shadow validation: %v", err)
	}
	if cfg.MoECacheSize != 0 || len(cfg.OverrideTensors) != 0 {
		t.Fatalf("shadow must not mutate load config: %+v", cfg)
	}
	caps := LoadCapabilitiesForR1115(Config{OperatorLoadShadow: true}, 128, 0)
	if caps.Mode != "shadow" {
		t.Fatalf("mode = %q, want shadow", caps.Mode)
	}
}

func TestR1115_AppliedOperatorLoad(t *testing.T) {
	mib := 256
	n := 2
	op := &types.OperatorLoadOptions{MoECacheMib: &mib, NCPUMoe: &n}
	applied := AppliedOperatorLoadR1115(op, true, true, false, false)
	if applied == nil || applied.MoECacheMib == nil || *applied.MoECacheMib != 256 || applied.NCPUMoe == nil {
		t.Fatalf("applied = %+v", applied)
	}
	appliedMTP := AppliedOperatorLoadR1115(&types.OperatorLoadOptions{MTP: opPtrBool(true)}, false, false, true, false)
	if appliedMTP == nil || appliedMTP.MTP == nil || !*appliedMTP.MTP {
		t.Fatalf("MTP must be reported applied when enabled: %+v", appliedMTP)
	}
	if noMTP := AppliedOperatorLoadR1115(&types.OperatorLoadOptions{MTP: opPtrBool(true)}, false, false, false, false); noMTP != nil {
		t.Fatalf("MTP must not be applied without gate: %+v", noMTP)
	}
	if shadow := AppliedOperatorLoadR1115(op, true, true, false, true); shadow != nil {
		t.Fatalf("shadow must not report applied: %+v", shadow)
	}
	if partial := AppliedOperatorLoadR1115(op, true, false, false, false); partial == nil || partial.NCPUMoe != nil {
		t.Fatalf("partial applied = %+v", partial)
	}
}
