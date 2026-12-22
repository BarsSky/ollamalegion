package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR909R659ColdLoadCarriesRequestFields — R659/R876b запускают загрузку по
// запросу в обход ensureModelLoadedOnBackend. Явные load-поля клиента обязаны
// доехать и сюда, а pinned-профиль не должен их перебить.
func TestR909R659ColdLoadCarriesRequestFields(t *testing.T) {
	p, worker := r659MasterAndFree(t, 8*r659GiB)
	p.ReplaceModelProfiles(map[string]types.LlamaCppModelProfile{
		r659Model: {
			Pinned:        true,
			BatchSize:     2048,
			Parallel:      2,
			KVCacheType:   "q8_0",
			NumGPULayers:  10,
			FlashAttn:     boolPtrR909(false),
			UseMmap:       boolPtrR909(false),
			ContextLength: 131072,
		},
	})
	plan, ok := p.planColdLoadR659(r659Model, types.BackendTypeLlamaCpp, 131072)
	if !ok {
		t.Fatal("R659 plan not built")
	}
	parsed := &parsedRequest{
		NumCtx: 131072,
		RawBody: []byte(`{
			"model":"qwen3.8-27b-test",
			"options":{
				"num_batch":512,
				"num_gpu":20,
				"parallel":3,
				"kv_cache_type":"f16",
				"flash_attn":1,
				"use_mmap":true,
				"advanced":{"n_ubatch":256}
			}
		}`),
	}
	spec := p.requestLoadSpecForColdLoadR909(r659Model, parsed)
	if spec == nil || spec.Origin != LoadOriginRequest {
		t.Fatalf("cold-load spec = %+v, want request origin", spec)
	}
	if !p.startColdLoadR659(plan, r659Model, spec) {
		t.Fatal("R659 load did not start")
	}
	loads := worker.waitLoads(t, 1)
	if len(loads) != 1 {
		t.Fatalf("POST /load: got %d, want 1", len(loads))
	}
	body := loads[0]
	if got, _ := body["contextPerSeq"].(float64); int(got) != 131072 {
		t.Fatalf("contextPerSeq = %v, want plan window 131072", body["contextPerSeq"])
	}
	if got, _ := body["contextSize"].(float64); int(got) != 131072 {
		t.Fatalf("contextSize = %v, want plan window 131072", body["contextSize"])
	}
	for key, want := range map[string]int{
		"batchSize": 512,
		"gpuLayers": 20,
		// R1100: профиль задаёт слоты; клиентский parallel=3 игнорируется.
		"parallel":  2,
		"flashAttn": 1,
	} {
		f, ok := body[key].(float64)
		if !ok || int(f) != want {
			t.Fatalf("%s = %v, want request %d", key, body[key], want)
		}
	}
	if got, _ := body["kvCacheType"].(string); got != "f16" {
		t.Fatalf("kvCacheType = %v, want request f16", body["kvCacheType"])
	}
	if got, ok := body["useMmap"].(bool); !ok || !got {
		t.Fatalf("useMmap = %v, want request true", body["useMmap"])
	}
	adv, ok := body["advanced"].(map[string]interface{})
	if !ok || adv["n_ubatch"] != float64(256) {
		t.Fatalf("advanced.n_ubatch = %v, want 256", body["advanced"])
	}
}
