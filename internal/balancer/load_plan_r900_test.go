package balancer

import "testing"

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

func TestR900_ExactKVCanFitWherePercentFallbackCannot(t *testing.T) {
	// 35 GiB, 42 GB свободной VRAM: процентный fallback (5%+512) не влезает,
	// точный KV 1 GiB + 512 MB — влезает.
	plan, ok := planLoadR900WithKV(35*gib, 80, 42000, 77190, 8192, 1024)
	if !ok || plan.Mode != loadPlanFullGPU {
		t.Fatalf("exact KV: mode=%s ok=%v, want full_gpu", plan.Mode, ok)
	}
	fallback, ok := planLoadR900(35*gib, 80, 42000, 77190, 8192)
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

func TestR900_PlanMultiNodeRequiresReadyRPC(t *testing.T) {
	plan, ok := planLoadR900WithLayout(35*gib, 80, 20441, 45004, 77190, 8192, false)
	if !ok || plan.Mode != loadPlanPartialCPU {
		t.Fatalf("mode=%s ok=%v, want partial_cpu при неготовом RPC", plan.Mode, ok)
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
