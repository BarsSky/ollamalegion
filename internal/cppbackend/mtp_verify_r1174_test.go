package cppbackend

import "testing"

func TestR1174_MTPVerifyPlan(t *testing.T) {
	cases := []struct {
		name    string
		samples []int32
		draft   []int32
		wantAcc int
		wantNxt int32
		wantOut []int32
	}{
		{
			name:    "no draft uses first sample",
			samples: []int32{7},
			draft:   nil,
			wantAcc: 0,
			wantNxt: 7,
			wantOut: []int32{7},
		},
		{
			name:    "first draft rejected",
			samples: []int32{9, 10, 11, 12},
			draft:   []int32{8, 10, 11},
			wantAcc: 0,
			wantNxt: 9,
			wantOut: []int32{9},
		},
		{
			name:    "partial prefix accepted",
			samples: []int32{8, 10, 9, 12},
			draft:   []int32{8, 10, 11},
			wantAcc: 2,
			wantNxt: 9,
			wantOut: []int32{8, 10, 9},
		},
		{
			name:    "all accepted plus bonus",
			samples: []int32{8, 10, 11, 12},
			draft:   []int32{8, 10, 11},
			wantAcc: 3,
			wantNxt: 12,
			wantOut: []int32{8, 10, 11, 12},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PlanMTPVerifyR1174(tc.samples, tc.draft)
			if got.Accepted != tc.wantAcc || got.NextToken != tc.wantNxt {
				t.Fatalf("accepted/next = %d/%d, want %d/%d", got.Accepted, got.NextToken, tc.wantAcc, tc.wantNxt)
			}
			if len(got.Emitted) != len(tc.wantOut) {
				t.Fatalf("emitted = %v, want %v", got.Emitted, tc.wantOut)
			}
			for i := range tc.wantOut {
				if got.Emitted[i] != tc.wantOut[i] {
					t.Fatalf("emitted = %v, want %v", got.Emitted, tc.wantOut)
				}
			}
		})
	}
}
