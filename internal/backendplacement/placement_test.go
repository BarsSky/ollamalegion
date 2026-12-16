package backendplacement

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func cand(id string, score float64, confidence float64, fit bool) Candidate {
	return Candidate{
		BackendID: id,
		Fit:       fit,
		Potential: types.BackendPotential{
			Known:      true,
			Level:      "B",
			Score:      score,
			Confidence: confidence,
		},
	}
}

func TestR908_HeavyPicksHighestPotential(t *testing.T) {
	burden := ModelBurden{WeightsMB: 20 * 1024, KVKnown: true, KVMB: 1024}
	rec, ok := Recommend(burden, []Candidate{
		cand("weak", 30, 1, true),
		cand("strong", 85, 1, true),
		cand("middle", 60, 1, true),
	}, Options{})
	if !ok {
		t.Fatal("heavy model: expected recommendation")
	}
	if rec.BackendID != "strong" || rec.BurdenClass != BurdenHeavy || rec.TargetRank != RankHighest {
		t.Fatalf("got %+v, want heavy -> strong/highest", rec)
	}
}

func TestR908_LightPicksLowestPotential(t *testing.T) {
	burden := ModelBurden{WeightsMB: 4 * 1024, KVKnown: true, KVMB: 512}
	rec, ok := Recommend(burden, []Candidate{
		cand("weak", 30, 1, true),
		cand("strong", 85, 1, true),
		cand("middle", 60, 1, true),
	}, Options{})
	if !ok {
		t.Fatal("light model: expected recommendation")
	}
	if rec.BackendID != "weak" || rec.BurdenClass != BurdenLight || rec.TargetRank != RankLowest {
		t.Fatalf("got %+v, want light -> weak/lowest", rec)
	}
}

func TestR908_MediumPicksMedianNotExtreme(t *testing.T) {
	burden := ModelBurden{WeightsMB: 10 * 1024, KVKnown: true, KVMB: 1024}
	rec, ok := Recommend(burden, []Candidate{
		cand("weak", 30, 1, true),
		cand("strong", 85, 1, true),
		cand("middle", 60, 1, true),
	}, Options{})
	if !ok {
		t.Fatal("medium model: expected recommendation")
	}
	if rec.BackendID != "middle" || rec.BurdenClass != BurdenMedium || rec.TargetRank != RankMedian {
		t.Fatalf("got %+v, want medium -> middle/median", rec)
	}
}

func TestR908_FiltersFitConfidenceAndUnknown(t *testing.T) {
	burden := ModelBurden{WeightsMB: 20 * 1024}
	rec, ok := Recommend(burden, []Candidate{
		cand("unfit", 99, 1, false),
		cand("low-confidence", 99, 0.5, true),
		{BackendID: "no-data", Fit: true},
		cand("ok", 50, 0.9, true),
	}, Options{MinConfidence: 0.8})
	if !ok {
		t.Fatal("expected only the known/fit candidate")
	}
	if rec.BackendID != "ok" {
		t.Fatalf("selected %q, want ok (unfit/unknown/low confidence must be ignored)", rec.BackendID)
	}
}

func TestR908_NoRecommendationWithoutTrustedCandidate(t *testing.T) {
	burden := ModelBurden{WeightsMB: 4 * 1024}
	if _, ok := Recommend(burden, []Candidate{
		cand("low-confidence", 30, 0.5, true),
		cand("unfit", 30, 1, false),
	}, Options{MinConfidence: 0.8}); ok {
		t.Fatal("no trusted candidate must mean no recommendation")
	}
	if _, ok := Recommend(ModelBurden{}, []Candidate{cand("b", 50, 1, true)}, Options{}); ok {
		t.Fatal("unknown model burden must mean no recommendation")
	}
}

func TestR908_BurdenClassesUseWeightsAndKV(t *testing.T) {
	cases := []struct {
		name string
		b    ModelBurden
		want string
	}{
		{"light", ModelBurden{WeightsMB: 7 * 1024, KVMB: 1024}, BurdenLight},
		{"light+1", ModelBurden{WeightsMB: 8 * 1024}, BurdenLight},
		{"medium", ModelBurden{WeightsMB: 8*1024 + 1}, BurdenMedium},
		{"medium-kv-pushes", ModelBurden{WeightsMB: 10 * 1024, KVMB: 5 * 1024}, BurdenMedium},
		{"heavy", ModelBurden{WeightsMB: 12 * 1024, KVMB: 4 * 1024}, BurdenHeavy},
		{"unknown", ModelBurden{}, BurdenUnknown},
	}
	for _, tc := range cases {
		if got := tc.b.Class(DefaultLightMaxMB, DefaultHeavyMinMB); got != tc.want {
			t.Errorf("%s: class = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestR908_TieIsStableByBackendID(t *testing.T) {
	burden := ModelBurden{WeightsMB: 20 * 1024}
	rec, ok := Recommend(burden, []Candidate{
		cand("b", 50, 1, true),
		cand("a", 50, 1, true),
	}, Options{})
	if !ok {
		t.Fatal("expected recommendation")
	}
	if rec.BackendID != "b" {
		t.Fatalf("heavy tie should pick last by deterministic ID order, got %q", rec.BackendID)
	}
}
