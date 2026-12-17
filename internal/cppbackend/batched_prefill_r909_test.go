// batched_prefill_r909_test.go — R909: длинный prompt режется по n_batch.
//
// Живой дефект (Cline): prompt 25 057 токенов при batchSize=1024 уходил
// ОДНИМ llama_decode в BatchedScheduler; llama.cpp падал на
// GGML_ASSERT(n_tokens_all <= cparams.n_batch), воркер перезапускался, а
// клиент получал stream ended by upstream before completion. Здесь
// проверяется чистая арифметика плана шага: ни один ticket не превышает
// n_batch, сумма по всем сессиям тоже, и следующий тик продолжает prompt с
// сохранённой позиции.
package cppbackend

import (
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func TestR909PlanBatchedWorkSplitsLongPrompt(t *testing.T) {
	views := []batchedWorkView{{Prefill: true, Remaining: 25057}}
	tickets := planBatchedWork(views, 1024)
	if len(tickets) != 1 {
		t.Fatalf("tickets = %d, want 1", len(tickets))
	}
	got := tickets[0]
	if got.Generate {
		t.Fatal("prefill must not be marked as generation")
	}
	if got.Tokens != 1024 {
		t.Fatalf("first chunk = %d, want 1024", got.Tokens)
	}
	if got.FinalPrefill {
		t.Fatal("25 057 > 1024: first chunk must not be final")
	}
}

func TestR909PlanBatchedWorkContinuesFromSavedPosition(t *testing.T) {
	views := []batchedWorkView{{Prefill: true, Remaining: 25057}}
	remaining := 25057
	chunks := 0
	for remaining > 0 {
		views[0].Remaining = remaining
		tickets := planBatchedWork(views, 1024)
		if len(tickets) != 1 {
			t.Fatalf("tickets = %d, want 1", len(tickets))
		}
		remaining -= tickets[0].Tokens
		chunks++
		if chunks > 100 {
			t.Fatal("planner did not drain the prompt")
		}
	}
	if chunks != 25 {
		t.Fatalf("chunks = %d, want 25 (ceil(25057/1024))", chunks)
	}
}

func TestR909PlanBatchedWorkCapsTotalAcrossSessions(t *testing.T) {
	views := []batchedWorkView{
		{Prefill: true, Remaining: 600},
		{Prefill: true, Remaining: 600},
	}
	tickets := planBatchedWork(views, 1024)
	if len(tickets) != 2 {
		t.Fatalf("tickets = %d, want 2", len(tickets))
	}
	total := 0
	for _, tk := range tickets {
		total += tk.Tokens
		if tk.Tokens > 600 {
			t.Fatalf("ticket tokens = %d > prompt", tk.Tokens)
		}
	}
	if total > 1024 {
		t.Fatalf("total tokens = %d > n_batch 1024", total)
	}
	if total != 1024 {
		t.Fatalf("total tokens = %d, want full budget 1024", total)
	}
}

func TestR909PlanBatchedWorkGenerationFirst(t *testing.T) {
	views := []batchedWorkView{
		{Prefill: true, Remaining: 5000},
		{Prefill: false},
	}
	tickets := planBatchedWork(views, 1024)
	if len(tickets) != 2 {
		t.Fatalf("tickets = %d, want 2", len(tickets))
	}
	var gen, prefill batchedWorkTicket
	for _, tk := range tickets {
		if tk.Index == 1 {
			gen = tk
		}
		if tk.Index == 0 {
			prefill = tk
		}
	}
	if !gen.Generate || gen.Tokens != 1 {
		t.Fatalf("generation ticket = %+v, want 1 token", gen)
	}
	if prefill.Generate || prefill.Tokens != 1023 {
		t.Fatalf("prefill ticket = %+v, want 1023 tokens", prefill)
	}
}

func TestR909PlanBatchedWorkUsesLeftoverBudget(t *testing.T) {
	views := []batchedWorkView{
		{Prefill: true, Remaining: 10},
		{Prefill: true, Remaining: 5000},
	}
	tickets := planBatchedWork(views, 1024)
	if len(tickets) != 2 {
		t.Fatalf("tickets = %d, want 2", len(tickets))
	}
	if !tickets[0].FinalPrefill || tickets[0].Tokens != 10 {
		t.Fatalf("small prompt ticket = %+v, want final 10", tickets[0])
	}
	if tickets[1].Tokens != 1014 {
		t.Fatalf("large prompt ticket = %d, want 1014 (leftover budget used)", tickets[1].Tokens)
	}
}

func TestR909SchedulerNBatchDefaultsAndFloor(t *testing.T) {
	var dummy bridge.ModelHandle
	bs, err := NewBatchedScheduler(BatchedSchedulerConfig{
		Model:     &dummy,
		NParallel: 2,
		WindowMs:  5,
	})
	if err != nil {
		t.Fatalf("NewBatchedScheduler: %v", err)
	}
	defer bs.Stop()
	if bs.nBatch != defaultBatchedNBatch {
		t.Fatalf("nBatch = %d, want default %d", bs.nBatch, defaultBatchedNBatch)
	}

	bs2, err := NewBatchedScheduler(BatchedSchedulerConfig{
		Model:     &dummy,
		NParallel: 4,
		NBatch:    1,
		WindowMs:  5,
	})
	if err != nil {
		t.Fatalf("NewBatchedScheduler floor: %v", err)
	}
	defer bs2.Stop()
	if bs2.nBatch != 4 {
		t.Fatalf("nBatch = %d, want NParallel floor 4", bs2.nBatch)
	}
}
