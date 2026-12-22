//go:build llama_stub

package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR1096_TwoModelsBusyCopyStartsSecondLoad — R1094's spillover must use the
// occupancy of the model being requested, not the whole backend. With two
// one-slot models on one backend, 4B busy and the other model idle leaves the
// backend load at 1/2; R1096 must still see 4B's covering copy as busy and
// start a second copy on the free node (R817 fit_only).
func TestR1096_TwoModelsBusyCopyStartsSecondLoad(t *testing.T) {
	const otherModel = "other-model"
	other := r659LoadedModel(8*r659GiB, 8, 2, 64, 131072)
	other.Name = otherModel

	p, worker := r659Proxy(t,
		r659Node{
			id: "master", port: 1, slots: 2, active: 1,
			totalMB: 23028, freeMB: 2471,
			loaded: []types.LlamaCppModel{
				r659LoadedModel(8*r659GiB, 8, 2, 64, 131072),
				other,
			},
		},
		r659Node{id: "a10", port: -1, slots: 1, active: 0, totalMB: 23028, freeMB: 20490},
	)

	// Simulate R1071 per-model slots: each model has one slot; only 4B is busy.
	p.mu.RLock()
	state := p.backends["master"]
	p.mu.RUnlock()
	if state == nil {
		t.Fatal("master backend not found")
	}
	state.mu.Lock()
	state.Backend.RuntimeModelSlots = 2
	state.Backend.RuntimeModelSlotsByModel = map[string]int{r659Model: 1, otherModel: 1}
	state.ActiveReqs = 1
	state.ActiveReqsByModel = map[string]int{r659Model: 1, otherModel: 0}
	state.mu.Unlock()

	plan, ok := p.planColdLoadR659(r659Model, types.BackendTypeLlamaCpp, 131072)
	if !ok {
		t.Fatal("план для свободного узла не построен")
	}
	if !p.startColdLoadR659(plan, r659Model) {
		t.Fatal("вторая копия 4B не запущена: занятость модели подменена общей занятостью бэкенда")
	}
	if got := worker.waitLoads(t, 1); len(got) != 1 {
		t.Fatalf("POST /load: %d, ожидался 1", len(got))
	}
}

// TestR1096_TwoModelsFreeRequestedCopyQueues — inverse guard: the other model
// being busy must not make the requested model's free covering slot look busy.
func TestR1096_TwoModelsFreeRequestedCopyQueues(t *testing.T) {
	const otherModel = "other-model"
	other := r659LoadedModel(8*r659GiB, 8, 2, 64, 131072)
	other.Name = otherModel

	p, worker := r659Proxy(t,
		r659Node{
			id: "master", port: 1, slots: 2, active: 1,
			totalMB: 23028, freeMB: 2471,
			loaded: []types.LlamaCppModel{
				r659LoadedModel(8*r659GiB, 8, 2, 64, 131072),
				other,
			},
		},
		r659Node{id: "a10", port: -1, slots: 1, active: 0, totalMB: 23028, freeMB: 20490},
	)

	p.mu.RLock()
	state := p.backends["master"]
	p.mu.RUnlock()
	if state == nil {
		t.Fatal("master backend not found")
	}
	state.mu.Lock()
	state.Backend.RuntimeModelSlots = 2
	state.Backend.RuntimeModelSlotsByModel = map[string]int{r659Model: 1, otherModel: 1}
	state.ActiveReqs = 1
	state.ActiveReqsByModel = map[string]int{r659Model: 0, otherModel: 1}
	state.mu.Unlock()

	plan, ok := p.planColdLoadR659(r659Model, types.BackendTypeLlamaCpp, 131072)
	if !ok {
		t.Fatal("план для свободного узла не построен")
	}
	if p.startColdLoadR659(plan, r659Model) {
		t.Fatal("вторая копия запущена, хотя свободный слот 4B есть")
	}
	if got := r659NoLoad(t, worker); len(got) != 0 {
		t.Fatalf("POST /load при свободной копии нужной модели: %v", got)
	}
}

// TestR1096_TwoModelsWindowSelectionUsesRequestedModelLoad — window-copy
// selection must compare how busy the REQUESTED model is on each copy, not the
// whole backend. Otherwise a busy main copy wins a tie over a free standalone
// copy because the neighbouring model is idle on main but busy on standalone.
func TestR1096_TwoModelsWindowSelectionUsesRequestedModelLoad(t *testing.T) {
	const otherModel = "other-model"
	other := r659LoadedModel(8*r659GiB, 8, 2, 64, 131072)
	other.Name = otherModel

	p, _ := r659Proxy(t,
		r659Node{
			id: "master", port: 1, slots: 2, active: 1,
			totalMB: 23028, freeMB: 2471,
			loaded: []types.LlamaCppModel{
				r659LoadedModel(8*r659GiB, 8, 2, 64, 131072),
				other,
			},
		},
		r659Node{
			id: "a10", port: -1, slots: 2, active: 1,
			totalMB: 23028, freeMB: 20490,
			loaded: []types.LlamaCppModel{
				r659LoadedModel(8*r659GiB, 8, 2, 64, 131072),
				other,
			},
		},
	)

	for id, busyModel := range map[string]string{"master": r659Model, "a10": otherModel} {
		p.mu.RLock()
		state := p.backends[id]
		p.mu.RUnlock()
		if state == nil {
			t.Fatalf("backend %s not found", id)
		}
		state.mu.Lock()
		state.Backend.RuntimeModelSlots = 2
		state.Backend.RuntimeModelSlotsByModel = map[string]int{r659Model: 1, otherModel: 1}
		state.ActiveReqs = 1
		state.ActiveReqsByModel = map[string]int{r659Model: 0, otherModel: 0}
		state.ActiveReqsByModel[busyModel] = 1
		if id == "master" {
			state.Backend.Role = types.BackendRoleMain
		} else {
			state.Backend.Role = types.BackendRoleStandalone
		}
		state.mu.Unlock()
	}

	id, why := p.selectModelCopyForWindow(r659Model, 131072, nil, allowedLlama())
	if id != "a10" {
		t.Fatalf("выбрана копия %q (%s), ожидалась свободная по 4B %q", id, why, "a10")
	}
}
