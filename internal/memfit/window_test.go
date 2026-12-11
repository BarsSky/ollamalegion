package memfit

// window_test.go — R872 (2026-12-11): единый предикат «какое окно можно обещать».
//
// Контрольные числа — из живого архива diag-a1af3c1e (стенд 2, ASTRA-I9):
// воркер публиковал max_vram_n_ctx=0 и feasible_max_context=262144, после чего
// в /load уходили окна 200944 и 237771. Причина — ноль в потолках игнорировался
// в минимумах, и подставлялся обучающий контекст модели.

import "testing"

func TestR872_FeasibleDoesNotFitWhenBothCeilingsZero(t *testing.T) {
	c := WindowCeilings{Exact: 0, Hard: 0, Train: 262144, ResourcesKnown: true}
	f := c.Feasible()
	if !f.Known {
		t.Fatal("Known=false: ресурсы измерены — ответ обязан быть определённым")
	}
	if !f.DoesNotFit {
		t.Fatal("DoesNotFit=false: оба потолка нулевые при измеренных ресурсах — это «не влезает»")
	}
	if f.Ctx != 0 {
		t.Fatalf("Ctx=%d, want 0: GGUF-потолок 262144 нельзя выдавать за потолок памяти", f.Ctx)
	}
	if f.PartialOnly {
		t.Fatal("PartialOnly=true: «не влезает» — это не частичная раскладка")
	}
}

func TestR872_FeasibleUnknownKeepsNoNumber(t *testing.T) {
	c := WindowCeilings{Exact: 0, Hard: 0, Train: 262144, ResourcesKnown: false}
	f := c.Feasible()
	if f.Known || f.DoesNotFit || f.Ctx != 0 {
		t.Fatalf("f=%+v, want «нет числа»: ресурсы не измерены, отказ невозможен", f)
	}
}

func TestR872_FeasiblePartialWhenHardOnly(t *testing.T) {
	c := WindowCeilings{Exact: 0, Hard: 131072, Train: 262144, ResourcesKnown: true}
	f := c.Feasible()
	if f.Ctx != 131072 || !f.PartialOnly || f.DoesNotFit {
		t.Fatalf("f=%+v, want Ctx=131072 PartialOnly=true (число из частичной раскладки)", f)
	}
}

func TestR872_FeasibleExactIsNotPartial(t *testing.T) {
	// Живой потолок q8_0 с донором из архива.
	c := WindowCeilings{Exact: 125508, Hard: 262144, Train: 262144, ResourcesKnown: true}
	f := c.Feasible()
	if f.Ctx != 125508 || f.PartialOnly || f.DoesNotFit {
		t.Fatalf("f=%+v, want Ctx=125508 PartialOnly=false", f)
	}
}

func TestR872_FeasibleCappedByTrainContext(t *testing.T) {
	c := WindowCeilings{Exact: 524288, Hard: 524288, Train: 262144, ResourcesKnown: true}
	if f := c.Feasible(); f.Ctx != 262144 {
		t.Fatalf("Ctx=%d, want 262144: обучающий контекст — жёсткий верх", f.Ctx)
	}
}

func TestR872_CeilingsForRequiresMetadata(t *testing.T) {
	// Вердикт без метаданных модели: KVPerToken=0 — потолки нулевые не потому,
	// что «не влезает», а потому что считать нечем.
	v := Verdict{KVPerToken: 0, TotalLayers: 0}
	c := v.CeilingsFor(262144, true)
	if c.ResourcesKnown {
		t.Fatal("ResourcesKnown=true без метаданных модели: «не влезает» было бы ложью")
	}
	if f := c.Feasible(); f.DoesNotFit || f.Known {
		t.Fatalf("f=%+v, want «нет числа»", f)
	}
}

func TestR872_CeilingsForCarriesVerdictNumbers(t *testing.T) {
	v := Verdict{MaxExactFitCtx: 12000, MaxHardCtx: 90000, KVPerToken: 100, TotalLayers: 32}
	c := v.CeilingsFor(262144, true)
	if c.Exact != 12000 || c.Hard != 90000 || c.Train != 262144 || !c.ResourcesKnown {
		t.Fatalf("ceilings=%+v, want exact=12000 hard=90000 train=262144 known", c)
	}
}
