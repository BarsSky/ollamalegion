//go:build llama_stub

package balancer

import (
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func waitOwnershipR1109Test(p *Proxy, backendID, model string, timeout time.Duration) (modelOwnershipR910, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if owner, ok := p.ModelOwnershipR910(backendID, model); ok {
			return owner, true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return modelOwnershipR910{}, false
}

// R1109: R659 cold-load не пишет initiator до подтверждения загрузки.
// Раньше claim был до POST /load и при провале/долгой загрузке монитор
// показывал ghost-владельца. Здесь /load удерживается до проверки, затем
// подтверждается 200 и только тогда появляется владелец.
func TestR1109_ColdLoadClaimsOwnerOnlyAfterLoadConfirmed(t *testing.T) {
	p, worker := r659MasterAndFree(t, 8*r659GiB)
	plan, ok := p.planColdLoadR659(r659Model, types.BackendTypeLlamaCpp, 131072)
	if !ok {
		t.Fatal("cold-load plan not built")
	}
	gate := make(chan struct{})
	gateClosed := false
	defer func() {
		if !gateClosed {
			close(gate)
		}
	}()
	worker.mu.Lock()
	worker.loadGate = gate
	worker.mu.Unlock()

	chat := ChatIdentityR910{ID: "chat-cold", Key: "chat:cold", Source: "test"}
	spec := &ResolvedLoadSpec{Owner: &chat}
	if !p.startColdLoadR659(plan, r659Model, spec) {
		t.Fatal("cold-load did not start")
	}
	if got := worker.waitLoads(t, 1); len(got) != 1 {
		t.Fatalf("load requests = %d, want 1", len(got))
	}
	if owner, ok := p.ModelOwnershipR910(plan.BackendID, r659Model); ok {
		t.Fatalf("cold-load claimed owner before load confirmed: %+v", owner)
	}

	close(gate)
	gateClosed = true
	owner, ok := waitOwnershipR1109Test(p, plan.BackendID, r659Model, 3*time.Second)
	if !ok {
		t.Fatal("cold-load did not claim owner after 200")
	}
	if owner.ChatKey != chat.Key || owner.ChatID != chat.ID {
		t.Fatalf("owner = %+v, want chat %q/%q", owner, chat.ID, chat.Key)
	}
}

// R1109: 202 — только принятие асинхронной загрузки. Initiator должен
// появиться после фактического state=loaded, а не в момент 202.
func TestR1109_ColdLoad202ClaimsOwnerOnlyAfterLoadedState(t *testing.T) {
	p, worker := r659Proxy(t, r659Node{
		id: "a10", port: -1, slots: 1, active: 0,
		totalMB: 23028, freeMB: 20490,
	})
	worker.mu.Lock()
	worker.loadStatus = 202
	worker.allowModelsWithoutProbe = true
	worker.modelState = "loading"
	worker.mu.Unlock()

	chat := ChatIdentityR910{ID: "chat-202", Key: "chat:202", Source: "test"}
	spec := &ResolvedLoadSpec{
		Origin: LoadOriginRequest,
		Owner:  &chat,
	}
	p.warmupLlamaCppModel("a10", "127.0.0.1", 0, r659Model, warmupOptions{
		NumCtx: 131072, ContextPerSeq: 131072, Spec: spec,
	})
	if got := worker.waitLoads(t, 1); len(got) != 1 {
		t.Fatalf("load requests = %d, want 1", len(got))
	}
	time.Sleep(150 * time.Millisecond)
	if owner, ok := p.ModelOwnershipR910("a10", r659Model); ok {
		t.Fatalf("202 accepted load claimed owner before loaded: %+v", owner)
	}

	worker.setModelsResponse("loaded", nil, 0)
	owner, ok := waitOwnershipR1109Test(p, "a10", r659Model, 4*time.Second)
	if !ok {
		t.Fatal("202 load did not claim owner after state=loaded")
	}
	if owner.ChatKey != chat.Key {
		t.Fatalf("owner chatKey = %q, want %q", owner.ChatKey, chat.Key)
	}
}
