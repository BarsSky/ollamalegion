//go:build llama_stub

package balancer

import "testing"

func TestR909DeviceLayerMemoryTypePassesThrough(t *testing.T) {
	fake := &r45FakeCppWorker{
		modelsJSON: `{"count":1,"models":[{
			"name":"Qwen4-35B-A3B-UD-Q4_K_M",
			"state":"loaded",
			"n_layers":40,
			"context_size":262144,
			"device_layers_exact":[
				{"device":"CUDA0","from":0,"to":16,"count":17,"memory_type":"VRAM"},
				{"device":"RPC0","from":17,"to":22,"count":6,"node":"192.168.151.103:50052","memory_type":"VRAM"},
				{"device":"RPC1","from":23,"to":26,"count":4,"node":"192.168.151.151:50052","memory_type":"RAM"}
			]
		}],"state":"loaded","current_model":"Qwen4-35B-A3B-UD-Q4_K_M"}`,
		progressJSON: `{}`,
	}
	proxy, _ := r45BuildProxyWithFakeCppWorker(t, fake)
	proxy.llamaCppMetricsPoller.pollAll()

	lm, ok := r45LlamaMetrics(proxy, "fake-1")
	if !ok || len(lm.LoadedModels) == 0 {
		t.Fatal("поллер не собрал модели")
	}
	layers := lm.LoadedModels[0].DeviceLayersExact
	if len(layers) != 3 {
		t.Fatalf("DeviceLayersExact len=%d, want 3", len(layers))
	}
	want := []string{"VRAM", "VRAM", "RAM"}
	for i, w := range want {
		if layers[i].MemoryType != w {
			t.Fatalf("layer[%d] %s memory_type=%q, want %q", i, layers[i].Device, layers[i].MemoryType, w)
		}
	}
	if layers[1].Node != "192.168.151.103:50052" {
		t.Fatalf("RPC0 node=%q, want 192.168.151.103:50052", layers[1].Node)
	}
}
