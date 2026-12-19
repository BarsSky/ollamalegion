// runtime_layout_facts_r933_test.go — R933: runtime-документ сохраняет
// split_mode/main_gpu/use_mlock, включая main_gpu=0 (а не путает с отсутствием).
package balancer

import (
	"encoding/json"
	"testing"
)

func TestR933_RuntimeModelDecodesLayoutFacts(t *testing.T) {
	var m runtimeModelR118
	if err := json.Unmarshal([]byte(`{"name":"qwen","split_mode":1,"main_gpu":0,"use_mlock":true}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.SplitMode == nil || *m.SplitMode != 1 {
		t.Fatalf("SplitMode = %v, want 1", m.SplitMode)
	}
	if m.MainGPU == nil || *m.MainGPU != 0 {
		t.Fatalf("MainGPU = %v, want 0", m.MainGPU)
	}
	if m.UseMlock == nil || !*m.UseMlock {
		t.Fatalf("UseMlock = %v, want true", m.UseMlock)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"split_mode", "main_gpu", "use_mlock"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("runtime JSON lost %q: %s", key, out)
		}
	}
}
