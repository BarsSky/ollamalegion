package cppbackend

import (
	"testing"
	"time"
)

func TestR1218_SessionStatusesExposeProgress(t *testing.T) {
	now := time.Now()
	bs := &BatchedScheduler{
		sessions: map[BatchedSessionID]*BatchedSessionState{
			7: {ID: 7, SeqID: 2, Prompt: make([]int32, 100), Generated: []int32{1, 2},
				MaxTokens: 50, PrefillDone: true, StartedAt: now.Add(-time.Minute), LastTokenAt: now},
			3: {ID: 3, SeqID: 0, Prompt: make([]int32, 200), MaxTokens: 16,
				StartedAt: now.Add(-2 * time.Minute), PrefillDone: false},
		},
	}
	got := bs.SessionStatusesR1218()
	if len(got) != 2 || got[0].ID != 3 || got[1].ID != 7 {
		t.Fatalf("statuses = %+v", got)
	}
	if got[0].Phase != "prefill" || got[0].PromptTokens != 200 {
		t.Fatalf("prefill status = %+v", got[0])
	}
	if got[1].Phase != "decode" || got[1].GeneratedTokens != 2 || got[1].LastTokenAt.IsZero() {
		t.Fatalf("decode status = %+v", got[1])
	}
}
