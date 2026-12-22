//go:build llama_stub

package cppbackend

import "testing"

func TestR1100_PartialOffloadConfiguredVsClamped(t *testing.T) {
	cases := []struct {
		name      string
		requested int
		applied   int
		nLayers   int
		want      bool
	}{
		{"explicit 30 of 32", 30, 30, 32, true},
		{"bridge clamped 30 to 25", 30, 25, 32, false},
		{"auto/all clamped", -1, 25, 32, false},
		{"auto sentinel clamped", -2, 25, 32, false},
		{"explicit full on shorter worker metadata", 33, 32, 32, false},
		{"zero layers requested", 0, 25, 32, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := partialOffloadConfiguredR1100(c.requested, c.applied, c.nLayers); got != c.want {
				t.Fatalf("partialOffloadConfiguredR1100(%d,%d,%d) = %v, want %v",
					c.requested, c.applied, c.nLayers, got, c.want)
			}
		})
	}
}
