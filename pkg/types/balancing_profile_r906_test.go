package types

import "testing"

// TestR906_ProfileHasFixedGPULayers — фиксация GPU-слоёв в профиле: 0
// («не задано») и -2 (AUTO) не считаются жёсткой установкой; положительное
// число и -1 («все слои») считаются.
func TestR906_ProfileHasFixedGPULayers(t *testing.T) {
	cases := []struct {
		layers int
		want   bool
	}{
		{0, false},
		{-2, false},
		{1, true},
		{35, true},
		{-1, true},
	}
	for _, tc := range cases {
		prof := LlamaCppModelProfile{NumGPULayers: tc.layers}
		if got := prof.HasFixedGPULayers(); got != tc.want {
			t.Errorf("HasFixedGPULayers(NumGPULayers=%d) = %v, want %v", tc.layers, got, tc.want)
		}
	}
}
