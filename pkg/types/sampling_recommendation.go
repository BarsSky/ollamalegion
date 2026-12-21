package types

import "fmt"

// ModelSamplingRecommendation — recommended request-time sampling defaults for
// a model (R1092). Pointers distinguish "not set" from an explicit 0. These
// values are applied by the balancer to requests that do not specify the
// corresponding parameter; they never require reloading the model.
type ModelSamplingRecommendation struct {
	Temperature *float64 `json:"temperature,omitempty"`
	TopP        *float64 `json:"topP,omitempty"`
	TopK        *int     `json:"topK,omitempty"`
}

// Empty reports whether no recommendation value is set.
func (r *ModelSamplingRecommendation) Empty() bool {
	if r == nil {
		return true
	}
	return r.Temperature == nil && r.TopP == nil && r.TopK == nil
}

// Validate enforces request-time sampling ranges. Explicit 0 is valid for all
// three fields (0 means greedy for temperature, no top_p filter for topP, and
// disabled top_k for topK).
func (r *ModelSamplingRecommendation) Validate() error {
	if r == nil {
		return nil
	}
	if r.Temperature != nil && (*r.Temperature < 0 || *r.Temperature > 2) {
		return fmt.Errorf("recommendedSampling.temperature must be in [0, 2], got %v", *r.Temperature)
	}
	if r.TopP != nil && (*r.TopP < 0 || *r.TopP > 1) {
		return fmt.Errorf("recommendedSampling.topP must be in [0, 1], got %v", *r.TopP)
	}
	if r.TopK != nil && (*r.TopK < 0 || *r.TopK > 200) {
		return fmt.Errorf("recommendedSampling.topK must be in [0, 200], got %d", *r.TopK)
	}
	return nil
}

// Clone returns a deep copy (nil stays nil). Used by profile snapshots so a
// caller cannot mutate shared recommendation pointers.
func (r *ModelSamplingRecommendation) Clone() *ModelSamplingRecommendation {
	if r == nil {
		return nil
	}
	out := &ModelSamplingRecommendation{}
	if r.Temperature != nil {
		v := *r.Temperature
		out.Temperature = &v
	}
	if r.TopP != nil {
		v := *r.TopP
		out.TopP = &v
	}
	if r.TopK != nil {
		v := *r.TopK
		out.TopK = &v
	}
	return out
}
