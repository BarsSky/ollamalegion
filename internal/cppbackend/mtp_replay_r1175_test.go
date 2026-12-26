package cppbackend

import "testing"

func TestR1175_MTPReplayPlan(t *testing.T) {
	cases := []struct {
		name     string
		cur      int32
		draft    []int32
		accepted int
		want     []int32
		delta    int
	}{
		{name: "none accepted", cur: 7, draft: []int32{8, 9}, accepted: 0, want: []int32{7}, delta: 1},
		{name: "partial", cur: 7, draft: []int32{8, 9}, accepted: 1, want: []int32{7, 8}, delta: 2},
		{name: "all", cur: 7, draft: []int32{8, 9}, accepted: 2, want: []int32{7, 8, 9}, delta: 3},
		{name: "clamp high", cur: 7, draft: []int32{8}, accepted: 5, want: []int32{7, 8}, delta: 2},
		{name: "clamp low", cur: 7, draft: nil, accepted: -1, want: []int32{7}, delta: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PlanMTPReplayR1175(tc.cur, tc.draft, tc.accepted)
			if got.PosDelta != tc.delta || len(got.Tokens) != len(tc.want) {
				t.Fatalf("delta/tokens = %d/%v, want %d/%v", got.PosDelta, got.Tokens, tc.delta, tc.want)
			}
			for i := range tc.want {
				if got.Tokens[i] != tc.want[i] {
					t.Fatalf("tokens = %v, want %v", got.Tokens, tc.want)
				}
			}
		})
	}
}
