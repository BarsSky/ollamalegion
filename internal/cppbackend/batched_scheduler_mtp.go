package cppbackend

// R1177: MTP path for BatchedScheduler.
//
// This is deliberately separated from the existing one-token tick. The
// scheduler uses this path only when the model was loaded with MTP, the helper
// has n_seq == n_parallel, every active session finished prefill and has been
// initialized with MTPSeqBegin, and sampling is greedy (temperature <= 0).
// Anything else falls back to the existing batched path.
//
// The target context is decoded with BatchedDecodeAll, which returns logits for
// every verify position. A fully accepted draft keeps the verified KV state; a
// partial draft restores the per-seq checkpoint and replays the accepted
// prefix. MTPSeq* itself stays single-sequence per call; the scheduler batches
// those calls across seq_ids.

import (
	"context"
	"fmt"
	"sort"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/logger"
)

// mtpProcessSequences feeds target tokens to the speculative state. The caller
// must already have decoded the same tokens into the target context.
func (bs *BatchedScheduler) mtpProcessSequences(sequences []bridge.BatchedSequence) error {
	if !bs.mtp || bs.mtpBlocked.Load() {
		return nil
	}
	tokens := make([]int32, 0, 8)
	seqIDs := make([]int, 0, 8)
	positions := make([]int32, 0, 8)
	for _, seq := range sequences {
		for j, tok := range seq.Tokens {
			tokens = append(tokens, tok)
			seqIDs = append(seqIDs, int(seq.SeqID))
			positions = append(positions, seq.StartPos+int32(j))
		}
	}
	if len(tokens) == 0 {
		return nil
	}
	return bs.model.MTPSeqProcessBatch(seqIDs, tokens, positions)
}

// mtpBeginSeq initializes per-seq speculative state after the full prompt is
// already in the target context and MTPSeqProcessBatch saw the prompt batch.
func (bs *BatchedScheduler) mtpBeginSeq(seqID int32, prompt []int32) error {
	if bs.modelLock != nil {
		bs.modelLock.Lock()
	}
	err := bs.model.MTPSeqBegin(int(seqID), prompt)
	if bs.modelLock != nil {
		bs.modelLock.Unlock()
	}
	if err != nil {
		return fmt.Errorf("seq=%d: %w", seqID, err)
	}
	return nil
}

// mtpAllReady reports whether the next tick can use the speculative path.
func (bs *BatchedScheduler) mtpAllReady(active []*BatchedSessionState) bool {
	if !bs.mtp || bs.mtpBlocked.Load() || len(active) == 0 {
		return false
	}
	for _, s := range active {
		s.mu.Lock()
		ok := !s.Finished && s.PrefillDone && s.MTPReady
		s.mu.Unlock()
		if !ok {
			return false
		}
	}
	return true
}

// tickMTP holds the model lock for the whole batch. BatchedDecodeAll and all
// MTPSeq* calls operate on the same target/draft contexts, so another direct
// inference must not interleave with them.
func (bs *BatchedScheduler) tickMTP(ctx context.Context, active []*BatchedSessionState) {
	if bs.modelLock != nil {
		bs.modelLock.Lock()
	}
	err := bs.tickMTPLocked(ctx, active)
	if bs.modelLock != nil {
		bs.modelLock.Unlock()
	}
	if err != nil {
		logger.Get().Errorw("BatchedScheduler: MTP tick failed", "error", err)
		bs.markAllSessionsFinished(fmt.Errorf("batched MTP failed: %w", err))
	}
}

type mtpWorkR1177 struct {
	sess          *BatchedSessionState
	seqID         int32
	startPos      int32
	idLast        int32
	drafts        []int32
	logitsOffset  int
	targetSamples []int32
	plan          MTPVerifyPlanR1174
	nMax          int
	temperature   float32
	seed          uint32
}

func (bs *BatchedScheduler) tickMTPLocked(ctx context.Context, active []*BatchedSessionState) error {
	sort.Slice(active, func(i, j int) bool { return active[i].SeqID < active[j].SeqID })

	works := make([]*mtpWorkR1177, 0, len(active))
	for _, s := range active {
		s.mu.Lock()
		if s.Finished || !s.PrefillDone || !s.MTPReady {
			s.mu.Unlock()
			continue
		}
		work := &mtpWorkR1177{
			sess:        s,
			seqID:       s.SeqID,
			startPos:    s.NextPos,
			idLast:      s.NextToken,
			temperature: s.Temperature,
			seed:        s.Seed,
		}
		remaining := s.MaxTokens - len(s.Generated)
		if remaining > 1 {
			work.nMax = bs.mtpMaxDraft
			if work.nMax > remaining-1 {
				work.nMax = remaining - 1
			}
		}
		s.mu.Unlock()

		if err := bs.model.MTPSeqCheckpointSave(int(work.seqID), int64(work.startPos)); err != nil {
			return fmt.Errorf("checkpoint save seq=%d: %w", work.seqID, err)
		}
		if work.nMax > 0 {
			drafts, err := bs.model.MTPSeqDraft(int(work.seqID), int(work.startPos), work.idLast, work.nMax, work.nMax)
			if err != nil {
				return fmt.Errorf("draft seq=%d: %w", work.seqID, err)
			}
			work.drafts = drafts
			// The single-sequence helper restores the draft checkpoint after
			// drafting, before the target verification batch is processed. Without
			// this the draft context already contains the draft tokens, and
			// common_speculative_process tries to decode the same positions again
			// (M-RoPE: X must be < Y). Target remains at the pre-verify checkpoint.
			if err := bs.model.MTPSeqCheckpointRestoreDraft(int(work.seqID)); err != nil {
				return fmt.Errorf("draft restore seq=%d: %w", work.seqID, err)
			}
		}
		works = append(works, work)
	}
	if len(works) == 0 {
		return nil
	}

	sequences := make([]bridge.BatchedSequence, len(works))
	tokensAll := make([]int32, 0, len(works)*4)
	seqAll := make([]int, 0, len(works)*4)
	posAll := make([]int32, 0, len(works)*4)
	for i, w := range works {
		tokens := make([]int32, 0, 1+len(w.drafts))
		tokens = append(tokens, w.idLast)
		tokens = append(tokens, w.drafts...)
		sequences[i] = bridge.BatchedSequence{Tokens: tokens, SeqID: w.seqID, StartPos: w.startPos}
		w.logitsOffset = len(tokensAll)
		for j, tok := range tokens {
			tokensAll = append(tokensAll, tok)
			seqAll = append(seqAll, int(w.seqID))
			posAll = append(posAll, w.startPos+int32(j))
		}
	}

	logits, err := bs.model.BatchedDecodeAll(sequences)
	if err != nil {
		return fmt.Errorf("BatchedDecodeAll: %w", err)
	}
	if len(logits) != len(tokensAll) {
		return fmt.Errorf("BatchedDecodeAll returned %d logits rows, want %d", len(logits), len(tokensAll))
	}
	if err := bs.model.MTPSeqProcessBatch(seqAll, tokensAll, posAll); err != nil {
		return fmt.Errorf("verify process: %w", err)
	}

	for _, w := range works {
		samples := make([]int32, 1+len(w.drafts))
		for j := range samples {
			row := w.logitsOffset + j
			// Each verify position gets a fresh seed; reusing one seed for
			// every position makes a temperature-sampled target draw identical
			// random numbers at different distributions.
			posSeed := w.seed + uint32(w.startPos) + uint32(j)
			samples[j] = sampleFromLogits(bs.model, logits[row], w.temperature, posSeed)
		}
		w.targetSamples = samples
		w.plan = PlanMTPVerifyR1174(samples, w.drafts)
	}

	// Sessions that accepted the full draft keep the verified state. Partial
	// sessions are restored and replayed below.
	replay := make([]bridge.BatchedSequence, 0, len(works))
	replayWorks := make([]*mtpWorkR1177, 0, len(works))
	replayTokens := make([]int32, 0, 8)
	replaySeq := make([]int, 0, 8)
	replayPos := make([]int32, 0, 8)
	for _, w := range works {
		if w.plan.Accepted == len(w.drafts) {
			if err := bs.model.MTPSeqAccept(int(w.seqID), w.plan.Accepted); err != nil {
				return fmt.Errorf("accept seq=%d: %w", w.seqID, err)
			}
			bs.mtpDispatchSession(ctx, w, w.startPos+int32(w.plan.Accepted)+1)
			continue
		}
		if err := bs.model.MTPSeqCheckpointRestoreTarget(int(w.seqID)); err != nil {
			return fmt.Errorf("restore target seq=%d: %w", w.seqID, err)
		}
		if err := bs.model.MTPSeqCheckpointRestoreDraft(int(w.seqID)); err != nil {
			return fmt.Errorf("restore draft seq=%d: %w", w.seqID, err)
		}
		rp := PlanMTPReplayR1175(w.idLast, w.drafts, w.plan.Accepted)
		seq := bridge.BatchedSequence{Tokens: rp.Tokens, SeqID: w.seqID, StartPos: w.startPos}
		replay = append(replay, seq)
		replayWorks = append(replayWorks, w)
		for j, tok := range rp.Tokens {
			replayTokens = append(replayTokens, tok)
			replaySeq = append(replaySeq, int(w.seqID))
			replayPos = append(replayPos, w.startPos+int32(j))
		}
	}
	if len(replay) > 0 {
		if _, err := bs.model.BatchedDecode(replay); err != nil {
			return fmt.Errorf("replay decode: %w", err)
		}
		if err := bs.model.MTPSeqProcessBatch(replaySeq, replayTokens, replayPos); err != nil {
			return fmt.Errorf("replay process: %w", err)
		}
		for _, w := range replayWorks {
			bs.mtpDispatchSession(ctx, w, w.startPos+int32(w.plan.Accepted)+1)
		}
	}
	return nil
}

// mtpDispatchSession applies a verify plan to one session and sends all emitted
// tokens to TokenCh. NextToken is the target sample at the mismatch/bonus
// position; it is intentionally not decoded into KV until the next tick.
func (bs *BatchedScheduler) mtpDispatchSession(ctx context.Context, w *mtpWorkR1177, nextPos int32) {
	s := w.sess
	s.mu.Lock()
	if s.Finished {
		s.mu.Unlock()
		return
	}
	sent := make([]int32, 0, len(w.plan.Emitted))
	for _, tok := range w.plan.Emitted {
		if len(s.Generated) >= s.MaxTokens {
			s.Finished = true
			break
		}
		s.Generated = append(s.Generated, tok)
		sent = append(sent, tok)
		if isEOGTokenModel(bs.model, tok) || len(s.Generated) >= s.MaxTokens {
			s.Finished = true
			break
		}
	}
	s.NextToken = w.plan.NextToken
	s.NextPos = nextPos
	s.MTPReady = true
	finished := s.Finished
	s.mu.Unlock()

	bs.model.MTPSeqGenerated(len(sent))
	for _, tok := range sent {
		select {
		case s.TokenCh <- tok:
		case <-ctx.Done():
			return
		default:
			dropCnt := tickDropCounter.Add(1)
			if dropCnt == 1 || dropCnt%1000 == 0 {
				logger.Get().Warnw("BatchedScheduler: TokenCh full, dropping token (consumer too slow)",
					"session_id", s.ID, "seq_id", s.SeqID, "drop_count_total", dropCnt)
			}
		}
	}
	if finished {
		close(s.TokenCh)
		close(s.DoneCh)
		logger.Get().Infow("BatchedScheduler: session finished (MTP)",
			"id", s.ID, "seq_id", s.SeqID, "generated_tokens", len(s.Generated))
	}
}
