package cppbackend

// MTPVerifyPlanR1174 is the pure acceptance-rule core of a batched MTP step.
// targetSamples has len(draft)+1 entries: one sample at the position of the
// current token and one for every draft position. The target samples are
// compared with the draft prefix; the first mismatch becomes NextToken, and
// the emitted tokens are the accepted draft prefix plus NextToken.
//
// This function deliberately does not touch llama.cpp: the scheduler will
// feed samples produced from BatchedDecodeAll, and unit tests can pin the
// acceptance semantics independently of a loaded model.
type MTPVerifyPlanR1174 struct {
	Accepted  int
	NextToken int32
	Emitted   []int32
}

func PlanMTPVerifyR1174(targetSamples []int32, draft []int32) MTPVerifyPlanR1174 {
	var out MTPVerifyPlanR1174
	if len(targetSamples) == 0 {
		return out
	}
	if len(draft) == 0 {
		out.NextToken = targetSamples[0]
		out.Emitted = []int32{out.NextToken}
		return out
	}
	for i := 0; i < len(draft); i++ {
		if i >= len(targetSamples) || targetSamples[i] != draft[i] {
			break
		}
		out.Accepted++
	}
	if out.Accepted < len(draft) && out.Accepted < len(targetSamples) {
		out.NextToken = targetSamples[out.Accepted]
	} else if len(targetSamples) > len(draft) {
		// All drafts were accepted; the bonus sample follows the last draft.
		out.NextToken = targetSamples[len(draft)]
	} else {
		// Truncated input: no bonus sample, keep the last sample as next token.
		out.NextToken = targetSamples[len(targetSamples)-1]
	}
	out.Emitted = make([]int32, 0, out.Accepted+1)
	out.Emitted = append(out.Emitted, draft[:out.Accepted]...)
	out.Emitted = append(out.Emitted, out.NextToken)
	return out
}
