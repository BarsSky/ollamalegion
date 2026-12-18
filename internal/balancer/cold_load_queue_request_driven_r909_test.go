package balancer

import (
	"context"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR909QueueR659ColdLoadCarriesRequestFields — заявка, стоящая в очереди,
// тоже должна передать request spec в R659-загрузку. Проверяется именно
// путь waitForInferenceBackendWithMoveR480 → maybeStartColdLoadR659 → /load.
func TestR909QueueR659ColdLoadCarriesRequestFields(t *testing.T) {
	p, worker := r659Proxy(t,
		r659Node{
			id: "master", port: 1, slots: 1, active: 1,
			totalMB: 23028, freeMB: 2471,
			// R910: окно мастера меньше нужного, иначе подходящая занятая
			// копия означала бы очередь, а не запуск новой загрузки.
			loaded: []types.LlamaCppModel{r659LoadedModel(8*r659GiB, 8, 2, 64, 65536)},
		},
		r659Node{id: "a10", port: -1, slots: 1, active: 0, totalMB: 23028, freeMB: 20490},
	)
	p.setAdmissionWait(1500 * time.Millisecond)
	p.sessionMgr.SetWithProtocol("s-r909", "master", r659Model, "cli", "127.0.0.1", "ua", "")
	parsed := &parsedRequest{
		NumCtx: 131072,
		RawBody: []byte(`{
			"model":"qwen3.8-27b-test",
			"options":{"num_batch":512,"parallel":3,"kv_cache_type":"f16"}
		}`),
	}
	spec := p.requestLoadSpecForColdLoadR909(r659Model, parsed)

	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	_, release, _, _, err := p.waitForInferenceBackendWithMoveR480(
		ctx, r659Model, types.BackendTypeLlamaCpp, "s-r909", "master", 131072, 8192, spec)
	if release != nil {
		release()
	}
	if err != nil && !isR659SoftWaitErr(err) {
		t.Fatalf("unexpected wait error: %v", err)
	}
	loads := worker.waitLoads(t, 1)
	if len(loads) != 1 {
		t.Fatalf("POST /load during queue wait = %d, want 1", len(loads))
	}
	body := loads[0]
	if got, _ := body["batchSize"].(float64); int(got) != 512 {
		t.Fatalf("batchSize = %v, want request 512", body["batchSize"])
	}
	if got, _ := body["parallel"].(float64); int(got) != 1 {
		t.Fatalf("parallel = %v, want 1 (client auto-load policy)", body["parallel"])
	}
	if got, _ := body["kvCacheType"].(string); got != "f16" {
		t.Fatalf("kvCacheType = %v, want request f16", body["kvCacheType"])
	}
}
