package cppbackend

import (
	"testing"

	"ollama-loadbalancer/c/bridge"
)

// R1256: один prefill-тик не должен забирать весь n_batch, иначе отмена
// (force-unload) ждёт длинный llama_process десятки секунд.
func TestR1256PlanPrefillCapLimitsTick(t *testing.T) {
	views := []batchedWorkView{{Prefill: true, Remaining: 25057}}
	tickets := planBatchedWorkCappedR1256(views, 1024, 128)
	if len(tickets) != 1 {
		t.Fatalf("tickets=%d, want 1", len(tickets))
	}
	if tickets[0].Generate {
		t.Fatal("prefill must not be generation")
	}
	if tickets[0].Tokens != 128 {
		t.Fatalf("tokens=%d, want 128 (R1256 prefill cap)", tickets[0].Tokens)
	}
	if tickets[0].FinalPrefill {
		t.Fatal("25k prompt must not be final at 128 tokens")
	}
}

func TestR1256PlanPrefillCapGenerationFirst(t *testing.T) {
	views := []batchedWorkView{
		{Prefill: true, Remaining: 5000},
		{Prefill: false},
	}
	tickets := planBatchedWorkCappedR1256(views, 1024, 128)
	if len(tickets) != 2 {
		t.Fatalf("tickets=%d, want 2", len(tickets))
	}
	var gen, prefill batchedWorkTicket
	for _, tk := range tickets {
		if tk.Index == 1 {
			gen = tk
		} else {
			prefill = tk
		}
	}
	if !gen.Generate || gen.Tokens != 1 {
		t.Fatalf("generation=%+v, want 1", gen)
	}
	if prefill.Generate || prefill.Tokens != 128 {
		t.Fatalf("prefill=%+v, want 128", prefill)
	}
}

func TestR1256SchedulerPrefillChunkDefaultsAndOverride(t *testing.T) {
	var dummy bridge.ModelHandle
	newBS := func(cfg BatchedSchedulerConfig) *BatchedScheduler {
		cfg.Model = &dummy
		cfg.NParallel = 2
		bs, err := NewBatchedScheduler(cfg)
		if err != nil {
			t.Fatalf("NewBatchedScheduler: %v", err)
		}
		return bs
	}

	bs := newBS(BatchedSchedulerConfig{NBatch: 1024})
	defer bs.Stop()
	if bs.prefillChunk != defaultBatchedPrefillChunkR1256 {
		t.Fatalf("prefillChunk=%d, want default %d", bs.prefillChunk, defaultBatchedPrefillChunkR1256)
	}

	disabled := newBS(BatchedSchedulerConfig{NBatch: 1024, PrefillChunk: -1})
	defer disabled.Stop()
	if disabled.prefillChunk != 0 {
		t.Fatalf("disabled prefillChunk=%d, want 0", disabled.prefillChunk)
	}

	capped := newBS(BatchedSchedulerConfig{NBatch: 512, PrefillChunk: 2048})
	defer capped.Stop()
	if capped.prefillChunk != 512 {
		t.Fatalf("prefillChunk=%d, want nBatch 512", capped.prefillChunk)
	}
}

func TestR1256PrefillChunkEnv(t *testing.T) {
	t.Setenv("CPPWORKER_BATCHED_PREFILL_CHUNK", "")
	if got := batchedPrefillChunkR1256(); got != 0 {
		t.Fatalf("unset env=%d, want 0 (default)", got)
	}
	t.Setenv("CPPWORKER_BATCHED_PREFILL_CHUNK", "64")
	if got := batchedPrefillChunkR1256(); got != 64 {
		t.Fatalf("env=64 → %d", got)
	}
	t.Setenv("CPPWORKER_BATCHED_PREFILL_CHUNK", "0")
	if got := batchedPrefillChunkR1256(); got != -1 {
		t.Fatalf("env=0 → %d, want -1 (disabled)", got)
	}
	t.Setenv("CPPWORKER_BATCHED_PREFILL_CHUNK", "off")
	if got := batchedPrefillChunkR1256(); got != -1 {
		t.Fatalf("env=off → %d, want -1", got)
	}
	t.Setenv("CPPWORKER_BATCHED_PREFILL_CHUNK", "garbage")
	if got := batchedPrefillChunkR1256(); got != 0 {
		t.Fatalf("env=garbage → %d, want default 0", got)
	}
}
