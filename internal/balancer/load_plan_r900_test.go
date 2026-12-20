package balancer

import (
	"encoding/json"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

const gib = 1024 * 1024 * 1024

func TestR900_PlanQwen4OnOneA10IsPartialCPU(t *testing.T) {
	plan, ok := planLoadR900(35*gib, 80, 20441, 77190, 8192)
	if !ok {
		t.Fatal("план не построен")
	}
	if plan.Mode != loadPlanPartialCPU {
		t.Fatalf("mode=%s, want partial_cpu", plan.Mode)
	}
	if plan.GPULayers <= 0 || plan.GPULayers >= 80 {
		t.Fatalf("gpu_layers=%d, want 1..79", plan.GPULayers)
	}
	if plan.CPUWeightsMB <= 0 {
		t.Fatalf("CPUWeightsMB=%d, want >0", plan.CPUWeightsMB)
	}
}

func TestR981_LoadedGeometryProvidesKVPlan(t *testing.T) {
	prof := &ModelProfileInfo{
		NLayers: 32, NKvHeads: 4, HeadDimK: 128, HeadDimV: 128,
		KVPlanSource: "plan", KVGlobalLayers: 8, KVSWALayers: 24,
		KVSWAWindow: 512, HeadDimSWA: 128, HeadDimSWAV: 128, NKvHeadsSWA: 4,
	}
	kp, ok := kvPlanFromLoadedProfileR900(prof)
	if !ok {
		t.Fatal("KVPlan из загруженной геометрии не построен")
	}
	if kp.GlobalLayers != 8 || kp.SWALayers != 24 || kp.Slots != 32 || !kp.Exact {
		t.Fatalf("KVPlan=(global=%d,swa=%d,slots=%d,exact=%v), want (8,24,32,true)",
			kp.GlobalLayers, kp.SWALayers, kp.Slots, kp.Exact)
	}

	flat, ok := kvPlanFromLoadedProfileR900(&ModelProfileInfo{
		NLayers: 32, NKvHeads: 4, HeadDimK: 128,
	})
	if !ok || flat.GlobalLayers != 32 || flat.Exact {
		t.Fatalf("плоский fallback=(global=%d,exact=%v,ok=%v), want (32,false,true)",
			flat.GlobalLayers, flat.Exact, ok)
	}
	if _, ok := kvPlanFromLoadedProfileR900(nil); ok {
		t.Fatal("nil-профиль не должен давать KVPlan")
	}
}

func TestR900_KVPlanSlotsIsNotParallel(t *testing.T) {
	plan := cppbackend.KVPlan{
		GlobalLayers: 8, GlobalHeadDim: 256, GlobalKVHeads: 4,
		Slots: 33, Source: "plan",
	}
	one := kvMBForPlanR900(plan, "q8_0", 131072, 1)
	plan.Slots = 1
	oneNoSlots := kvMBForPlanR900(plan, "q8_0", 131072, 1)
	if one != oneNoSlots {
		t.Fatalf("Slots модели ошибочно умножен на KV: %d != %d", one, oneNoSlots)
	}
	if one <= 0 || one > 4096 {
		t.Fatalf("KV Qwen3.8-9B @131k = %d MB, ожидались единицы GB", one)
	}
	if two := kvMBForPlanR900(plan, "q8_0", 131072, 2); two <= one {
		t.Fatalf("parallel=2 должен удваивать KV: %d vs %d", two, one)
	}
}

func TestR900_Qwen38NineBFitsFullyWithExactKV(t *testing.T) {
	// Живой primary: free VRAM 7097 MB, Qwen3.8-9B 5512 MB, ctx 32768, KV 544.
	plan, ok := planLoadR900WithKV(5512*1024*1024, 32, 7097, 15360, 32768, 544)
	if !ok {
		t.Fatal("план не построен")
	}
	if plan.GPULayers != 32 || plan.Mode != loadPlanFullGPU {
		t.Fatalf("mode=%s gpu_layers=%d, ожидался full_gpu 32; иначе 1 CPU-слой на 72k prefill",
			plan.Mode, plan.GPULayers)
	}
}

func TestR900_ExactKVCanFitWherePercentFallbackCannot(t *testing.T) {
	// 35 GiB, 39.5 GB свободной VRAM: процентный fallback (5%+512) не влезает,
	// точный KV 1 GiB + 512 MB — влезает.
	plan, ok := planLoadR900WithKV(35*gib, 80, 39500, 77190, 8192, 1024)
	if !ok || plan.Mode != loadPlanFullGPU {
		t.Fatalf("exact KV: mode=%s ok=%v, want full_gpu", plan.Mode, ok)
	}
	fallback, ok := planLoadR900(35*gib, 80, 39500, 77190, 8192)
	if !ok || fallback.Mode == loadPlanFullGPU {
		t.Fatalf("процентный fallback неожиданно дал mode=%s", fallback.Mode)
	}
}

func TestR900_PlanMultiNodeWhenLayoutFits(t *testing.T) {
	plan, ok := planLoadR900WithLayout(35*gib, 80, 20441, 45004, 77190, 8192, true)
	if !ok || plan.Mode != loadPlanMultiNode {
		t.Fatalf("mode=%s ok=%v, want multi_node_rpc", plan.Mode, ok)
	}
	if plan.GPULayers != 80 {
		t.Fatalf("gpu_layers=%d, want 80", plan.GPULayers)
	}
}

// TestR906_PartialPlanUsesAllDonorVRAM — R906: если общая VRAM мастер+доноры
// не вмещает модель целиком, частичный план всё равно обязан считать GPU-слои
// по общей VRAM, а не только по локальной карте. Иначе R900 заранее ограничил
// бы число GPU-слоёв, и донорская VRAM простаивала бы.
func TestR906_PartialPlanUsesAllDonorVRAM(t *testing.T) {
	const size = 45 * gib
	local, ok := planLoadR900(size, 80, 20441, 77190, 8192)
	if !ok || local.Mode != loadPlanPartialCPU {
		t.Fatalf("контрольный локальный план: mode=%s ok=%v", local.Mode, ok)
	}
	withRPC, ok := planLoadR900WithLayout(size, 80, 20441, 45004, 77190, 8192, true)
	if !ok || withRPC.Mode != loadPlanPartialCPU {
		t.Fatalf("RPC-план: mode=%s ok=%v, want partial_cpu", withRPC.Mode, ok)
	}
	if withRPC.FreeVRAMMB != 45004 {
		t.Fatalf("RPC-план считал VRAM=%d, want layout 45004", withRPC.FreeVRAMMB)
	}
	if withRPC.GPULayers <= local.GPULayers {
		t.Fatalf("RPC-план дал GPU-слоёв %d <= локальных %d: донорская VRAM не использована",
			withRPC.GPULayers, local.GPULayers)
	}
}

func TestR900_PlanMultiNodeRequiresReadyRPC(t *testing.T) {
	plan, ok := planLoadR900WithLayout(35*gib, 80, 20441, 45004, 77190, 8192, false)
	if !ok || plan.Mode != loadPlanPartialCPU {
		t.Fatalf("mode=%s ok=%v, want partial_cpu при неготовом RPC", plan.Mode, ok)
	}
}

func TestR988_RamReserveRejectsBorderlinePartial(t *testing.T) {
	// R988: CPU-веса + KV + compute/process reserve. При 2 GB RAM (бюджет 1.6 GB)
	// старая формула 1.0 GB весов + 0.5 GB KV разрешала partial; с резервом 2 GB
	// загрузка в RAM уже не помещается.
	const size = 1000 * 1024 * 1024
	plan, ok := planLoadR900WithKV(size, 10, 0, 2000, 8192, 0)
	if !ok || plan.Mode != loadPlanReject {
		t.Fatalf("mode=%s ok=%v, want reject с RAM-резервом", plan.Mode, ok)
	}
	if plan.RAMReserveMB != loadPlanRamReserveMB {
		t.Fatalf("RAMReserveMB=%d, want %d", plan.RAMReserveMB, loadPlanRamReserveMB)
	}
	enough, ok := planLoadR900WithKV(size, 10, 0, 5000, 8192, 0)
	if !ok || enough.Mode != loadPlanPartialCPU {
		t.Fatalf("mode=%s ok=%v, want partial_cpu при 5 GB RAM", enough.Mode, ok)
	}
}

func TestR900_PlanFullGPUWhenFits(t *testing.T) {
	plan, ok := planLoadR900(10*gib, 40, 30000, 60000, 8192)
	if !ok || plan.Mode != loadPlanFullGPU {
		t.Fatalf("mode=%s ok=%v, want full_gpu", plan.Mode, ok)
	}
	if plan.GPULayers != 40 {
		t.Fatalf("gpu_layers=%d, want 40", plan.GPULayers)
	}
}

func TestR900_ReclaimSameModelVRAMOnReload(t *testing.T) {
	cap := workerCapacity{
		AvailableVRAMMB: 1687,
		TotalVRAMMB:     24576,
		Models: []workerModelCapacity{{
			Name: "Qwen3.8-27B-UD-Q4_K_M", State: "loaded",
			SizeVRAM: 17000 * 1024 * 1024,
		}},
	}
	reclaim := cap.reclaimableVRAMMBFor("Qwen3.8-27B-UD-Q4_K_M")
	if reclaim != 17000 {
		t.Fatalf("reclaim=%d MB, ожидалось 17000 (VRAM текущей копии)", reclaim)
	}
	if got := cap.reclaimableVRAMMBFor("other-model"); got != 0 {
		t.Fatalf("чужая модель ошибочно вернулась в бюджет: %d MB", got)
	}
	// Живой кейс 07:29:54: free=1687, RAM=96256; без reclaim план дал
	// gpu_layers=0 (вся модель в RAM), с reclaim должен оставить GPU-слои.
	without, ok := planLoadR900WithKV(15701*1024*1024, 65, 1687, 96256, 131072, 4352)
	if !ok || without.GPULayers != 0 {
		t.Fatalf("без reclaim ожидался partial 0, получено mode=%s layers=%d", without.Mode, without.GPULayers)
	}
	with, ok := planLoadR900WithKV(15701*1024*1024, 65, 1687+reclaim, 96256, 131072, 4352)
	if !ok || with.GPULayers <= 0 {
		t.Fatalf("с reclaim всё ещё 0 GPU-слоёв: mode=%s", with.Mode)
	}
}

func TestR900_CapacityJSONParsesCurrentModelVRAM(t *testing.T) {
	raw := `{"available_vram_mb":1687,"total_vram_mb":24576,
		"models":[{"name":"Qwen3.8-27B-UD-Q4_K_M","state":"loaded","size_vram":17825792000}]}`
	var cap workerCapacity
	if err := json.Unmarshal([]byte(raw), &cap); err != nil {
		t.Fatal(err)
	}
	if got := cap.reclaimableVRAMMBFor("Qwen3.8-27B-UD-Q4_K_M"); got != 17000 {
		t.Fatalf("reclaim из /api/models = %d MB, ожидалось 17000", got)
	}
}

func TestR900_FullGPUSendsInitialWindow(t *testing.T) {
	plan, ok := planLoadR900(10*gib, 40, 30000, 60000, 0)
	if !ok || plan.Mode != loadPlanFullGPU {
		t.Fatalf("mode=%s ok=%v, want full_gpu", plan.Mode, ok)
	}
	ctx := contextPerSeqForPlanR900(nil, plan)
	if ctx == nil || *ctx != 8192 {
		t.Fatalf("full_gpu должен передать стартовое окно 8192 воркеру, got %v", ctx)
	}
	explicit := 131072
	if got := contextPerSeqForPlanR900(&explicit, plan); got == nil || *got != 131072 {
		t.Fatalf("явное окно клиента перезаписано: %v", got)
	}
}

func TestR900_PlanRejectsWithoutRAM(t *testing.T) {
	plan, ok := planLoadR900(35*gib, 80, 20441, 1000, 8192)
	if !ok || plan.Mode != loadPlanReject {
		t.Fatalf("mode=%s ok=%v, want reject", plan.Mode, ok)
	}
}

func TestR900_PlanUnknownGeometryDoesNotInvent(t *testing.T) {
	if _, ok := planLoadR900(35*gib, 0, 20441, 77190, 8192); ok {
		t.Fatal("без nLayers план не должен строиться")
	}
	if _, ok := planLoadR900(35*gib, 80, 0, 0, 8192); ok {
		t.Fatal("без RAM план не должен строиться вслепую")
	}
}
