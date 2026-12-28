package cppbackend

// MTPReplayPlanR1175 — pure token list for the rollback/re-decode stage of a
// batched MTP step. BatchedScheduler must restore the per-seq checkpoint before
// replaying: the checkpoint is the state before the verify batch, and these
// tokens rebuild the accepted prefix (current token + accepted drafts). The
// target token sampled after that prefix (NextToken) is intentionally not in
// the replay list; it is decoded on the next tick.
type MTPReplayPlanR1175 struct {
	Tokens   []int32
	PosDelta int
}

func PlanMTPReplayR1175(currentToken int32, draft []int32, accepted int) MTPReplayPlanR1175 {
	if accepted < 0 {
		accepted = 0
	}
	if accepted > len(draft) {
		accepted = len(draft)
	}
	out := MTPReplayPlanR1175{
		Tokens:   make([]int32, 0, accepted+1),
		PosDelta: accepted + 1,
	}
	out.Tokens = append(out.Tokens, currentToken)
	out.Tokens = append(out.Tokens, draft[:accepted]...)
	return out
}
