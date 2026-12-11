package balancer

// nctx_plan_r872_test.go — R872: единый предикат окна в балансере.
//
// Проверяется главное свойство: «обещать клиенту» и «грузить» можно только то
// окно, которое воркер посчитал по памяти, и только если он его посчитал.
// Ноль в потолке при FeasibleKnown=true — это «не влезает», а не «неизвестно»
// и не повод подставить GGUF (живой архив diag-a1af3c1e: 262144).

import "testing"

func TestR872_AdvertiseFailClosedWhenDoesNotFit(t *testing.T) {
	p := planNCtxWindow(nctxWindowInput{
		GGUFMaxContext: 262144,
		OperatorCap:    262144,
		MemoryCeiling:  0,
		MemoryKnown:    true,
		MemoryNotFits:  true,
		LoadedPerSeq:   32768,
		Slots:          1,
	})
	if p.AdvertisePerSeq != 32768 {
		t.Fatalf("AdvertisePerSeq=%d, want 32768 (ФАКТ загруженного окна): при «не влезает» GGUF объявлять нельзя",
			p.AdvertisePerSeq)
	}
	if p.CeilingTotal != 0 || p.CeilingPerSeq != 0 {
		t.Fatalf("ceiling=%d/%d, want 0: окна нет", p.CeilingTotal, p.CeilingPerSeq)
	}
	if p.Source != "memory_does_not_fit" {
		t.Fatalf("Source=%q, want memory_does_not_fit", p.Source)
	}
}

func TestR872_AdvertiseNotFitsWithoutLoadedFactIsZero(t *testing.T) {
	p := planNCtxWindow(nctxWindowInput{
		GGUFMaxContext: 262144,
		MemoryKnown:    true,
		MemoryNotFits:  true,
		Slots:          2,
	})
	if p.AdvertisePerSeq != 0 {
		t.Fatalf("AdvertisePerSeq=%d, want 0: числа нет, выдумывать нельзя", p.AdvertisePerSeq)
	}
}

func TestR872_AdvertisePartialCeilingPerSlot(t *testing.T) {
	p := planNCtxWindow(nctxWindowInput{
		GGUFMaxContext: 262144,
		OperatorCap:    262144,
		MemoryCeiling:  52000, // суммарное окно из частичной раскладки
		MemoryExact:    0,
		MemoryKnown:    true,
		Slots:          2,
	})
	if p.CeilingTotal != 52000 {
		t.Fatalf("CeilingTotal=%d, want 52000", p.CeilingTotal)
	}
	// 52000/2 = 26000 → вниз до кратного 256 = 25856.
	if p.AdvertisePerSeq != 25856 {
		t.Fatalf("AdvertisePerSeq=%d, want 25856 (окно слота, выравнивание вниз)", p.AdvertisePerSeq)
	}
	if !p.PartialOnly {
		t.Fatal("PartialOnly=false: MemoryExact=0 — окно не помещается в VRAM целиком")
	}
	if p.Source != "memory" {
		t.Fatalf("Source=%q, want memory", p.Source)
	}
}

func TestR872_AdvertiseUnknownMemoryKeepsCaps(t *testing.T) {
	p := planNCtxWindow(nctxWindowInput{
		GGUFMaxContext: 262144,
		PerModelMax:    131072,
		OperatorCap:    65536,
		MemoryKnown:    false,
		Slots:          1,
	})
	if p.CeilingTotal != 65536 || p.AdvertisePerSeq != 65536 {
		t.Fatalf("ceiling/advertise=%d/%d, want 65536/65536 (прежнее поведение caps)",
			p.CeilingTotal, p.AdvertisePerSeq)
	}
	if p.PartialOnly {
		t.Fatal("PartialOnly=true при неизвестной памяти: это догадка")
	}
}

func TestR872_MemoryLowerThanCapsWins(t *testing.T) {
	p := planNCtxWindow(nctxWindowInput{
		GGUFMaxContext: 262144,
		OperatorCap:    131072,
		WorkerMaxNCtx:  65536,
		MemoryCeiling:  50000,
		MemoryExact:    50000,
		MemoryKnown:    true,
		Slots:          1,
	})
	if p.CeilingTotal != 50000 || p.Source != "memory" {
		t.Fatalf("ceiling=%d source=%q, want 50000/memory", p.CeilingTotal, p.Source)
	}
	if p.PartialOnly {
		t.Fatalf("PartialOnly=true: exact=50000 — окно помещается целиком")
	}
}

func TestR872_RefusalHasNumbers(t *testing.T) {
	p := planNCtxWindow(nctxWindowInput{
		GGUFMaxContext: 262144,
		MemoryCeiling:  90000,
		MemoryExact:    90000,
		MemoryKnown:    true,
		RequestedTotal: 131072,
		Slots:          1,
	})
	if p.Refusal == "" {
		t.Fatal("Refusal пуст: запрошенное окно выше потолка — отказ обязан быть с числами")
	}
	for _, want := range []string{"131072", "90000", "memory"} {
		if !containsFold(p.Refusal, want) {
			t.Fatalf("Refusal=%q, want подстрока %q", p.Refusal, want)
		}
	}
}

func TestR872_GrowthCeilingFromState(t *testing.T) {
	// Живой архив: max_vram_n_ctx=0, feasible=262144, память размечена и «не
	// влезает» → потолок роста НОЛЬ, а не GGUF.
	s := &NCtxBackendState{
		GGUFMaxContext:          262144,
		ModelMaxContext:         262144,
		PhysicalMaxContext:      262144,
		FeasibleKnown:           true,
		FeasibleDoesNotFit:      true,
		FeasibleExactMaxContext: 0,
		MaxFeasibleContext:      0,
	}
	if got := s.windowCeilingForGrowth(); got != 0 {
		t.Fatalf("windowCeilingForGrowth=%d, want 0: «не влезает» нельзя заменять GGUF 262144", got)
	}
}

func TestR872_GrowthCeilingPartial(t *testing.T) {
	s := &NCtxBackendState{
		GGUFMaxContext:          262144,
		PhysicalMaxContext:      262144,
		FeasibleKnown:           true,
		FeasibleExactMaxContext: 0,
		MaxFeasibleContext:      125508,
	}
	if got := s.windowCeilingForGrowth(); got != 125508 {
		t.Fatalf("windowCeilingForGrowth=%d, want 125508 (частичный потолок из памяти)", got)
	}
}
