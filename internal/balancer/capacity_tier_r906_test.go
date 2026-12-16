package balancer

import "testing"

// TestR906_WorkerCapacityRAMContract — новый воркер отдаёт локальную и
// донорскую RAM раздельно; старый (без ram_local_avail_mb) складывал их в
// available_ram_mb. R900 обязан считать общую RAM без двойного счёта.
func TestR906_WorkerCapacityRAMContract(t *testing.T) {
	newWorker := workerCapacity{
		AvailableRAMMB:   100,
		RAMLocalFreeMB:   100,
		RAMRemoteFreeMB:  200,
		RAMRemoteKnown:   true,
		AvailableVRAMMB:  50,
		VRAMLayoutFreeMB: 60,
	}
	if got := newWorker.localRAMForPlanR906(); got != 100 {
		t.Fatalf("new local RAM = %d, want 100", got)
	}
	if got := newWorker.totalRAMForPlanR906(); got != 300 {
		t.Fatalf("new total RAM = %d, want 300 (100 local + 200 donor)", got)
	}
	// Донорская RAM не должна становиться локальной.
	if got := newWorker.localRAMForPlanR906(); got > 100 {
		t.Fatalf("remote RAM leaked into local: %d", got)
	}

	oldWorker := workerCapacity{AvailableRAMMB: 300}
	if got := oldWorker.totalRAMForPlanR906(); got != 300 {
		t.Fatalf("old total RAM = %d, want 300 (already combined)", got)
	}
	if got := oldWorker.localRAMForPlanR906(); got != 300 {
		t.Fatalf("old local fallback = %d, want 300", got)
	}

	if got := newWorker.freeCapacityMB(); got != 360 { // 300 RAM + 60 layout VRAM
		t.Fatalf("new free capacity = %d, want 360 (300 RAM + 60 layout VRAM)", got)
	}
}
