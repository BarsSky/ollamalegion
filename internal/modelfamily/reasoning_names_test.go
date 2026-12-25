package modelfamily

import "testing"

// R1126: the former worker-side reasoning list is now model-family data.
// These tests pin the pre-existing name-matching behavior and keep the data
// reachable from the registry diagnostics.
func TestIsReasoningNameR1126(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"Qwen3.6-35B-A3B-UD-Q4_K_M", true},
		{"qwen3.8-27b", true},
		{"qwen3-32b-thinking", true},
		{"deepseek-r1-distill-qwen-7b", true},
		{"gemma-4-E4B-it", true},
		{"my-thinking-model", true},
		{"qwen3-instruct-7b", false},
		{"qwen3-32b", false},
		{"llama-3.1-8b-instruct", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsReasoningName(tc.name); got != tc.want {
			t.Errorf("IsReasoningName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestReasoningNameFragmentsAreReturnedAsCopy(t *testing.T) {
	got := ReasoningNameFragments()
	if len(got) == 0 {
		t.Fatal("ReasoningNameFragments пуст")
	}
	got[0] = "mutated-by-caller"
	again := ReasoningNameFragments()
	if again[0] == "mutated-by-caller" {
		t.Fatal("ReasoningNameFragments вернул внутренний slice без копии")
	}
}
