package memfit

import "testing"

// tierTestModelR906 — синтетическая модель, где каждый слой весит ровно
// 10 GiB (100 GiB / 10 блоков) и KV мал по сравнению с весами. Это позволяет
// проверять tier-порядок VRAM → локальная RAM → RAM доноров без привязки к
// конкретному GGUF.
func tierTestModelR906() ModelSpec {
	return ModelSpec{
		Name:      "tier-r906",
		SizeBytes: GiBOf(100),
		NLayers:   10,
		KVLayers:  10,
		NHeads:    16,
		NKvHeads:  2,
		NEmbd:     2048,
		KVHeadDim: 128,
		TrainCtx:  131072,
	}
}

func tierBudgetR906(vramFree, localRAM, remoteRAM int64) Budget {
	return Budget{
		VRAMFree:       GiBOf(vramFree),
		VRAMTotal:      GiBOf(vramFree),
		VRAMKnown:      true,
		RAMAvail:       GiBOf(localRAM),
		RAMTotal:       GiBOf(localRAM),
		RAMKnown:       true,
		RemoteRAMAvail: GiBOf(remoteRAM),
		RemoteRAMTotal: GiBOf(remoteRAM),
		RemoteRAMKnown: remoteRAM > 0,
		VRAMReserve:    GiBOf(2),
		RAMReserve:     GiBOf(4),
	}
}

// TestR9061_RequireFullVRAMRejectsPartialAndRAM — политика профиля
// require_full_vram превращает любой не-exact_fit вердикт в отказ, даже когда
// RAM (локальная или донорская) могла бы принять остаток.
func TestR9061_RequireFullVRAMRejectsPartialAndRAM(t *testing.T) {
	m := tierTestModelR906()
	b := tierBudgetR906(26, 100, 200)
	auto := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if auto.Stage != StagePartial {
		t.Fatalf("auto stage = %s, want partial_offload: %s", auto.Stage, auto.String())
	}
	full := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8, RequireFullVRAM: true}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if full.Stage != StageDoesNotFit || full.Fits() {
		t.Fatalf("require_full_vram stage=%s fits=%v, want does_not_fit: %s", full.Stage, full.Fits(), full.String())
	}
	if !full.HasReason(ReasonRequiresFullVRAM) {
		t.Fatalf("require_full_vram verdict missing reason: %s", full.String())
	}

	exactBudget := tierBudgetR906(140, 40, 0)
	exact := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8, RequireFullVRAM: true}, exactBudget, Policy{VRAMUtil: 1, RAMUtil: 1})
	if exact.Stage != StageExactFit {
		t.Fatalf("require_full_vram exact stage=%s, want exact_fit: %s", exact.Stage, exact.String())
	}

	// Явный gpuLayers=0 даже на карте, куда модель влезает целиком, не
	// обходит require_full_vram: CPU-only запрещён политикой.
	cpuOnly := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8, GPULayers: 0, GPULayersLocked: true, RequireFullVRAM: true},
		exactBudget, Policy{VRAMUtil: 1, RAMUtil: 1})
	if cpuOnly.Stage != StageDoesNotFit || cpuOnly.Fits() || !cpuOnly.HasReason(ReasonRequiresFullVRAM) {
		t.Fatalf("locked gpuLayers=0 with require_full_vram = %s fits=%v reasons=%v", cpuOnly.Stage, cpuOnly.Fits(), cpuOnly.Reasons)
	}
}

// TestR906_VRAMPriorityBeforeLocalRAM — при достаточной VRAM план не трогает
// ни локальную RAM, ни RAM доноров.
func TestR906_VRAMPriorityBeforeLocalRAM(t *testing.T) {
	m := tierTestModelR906()
	b := tierBudgetR906(200, 40, 200)
	v := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if !v.Fits() || v.Stage != StageExactFit {
		t.Fatalf("stage=%s fits=%v, want exact_fit: %s", v.Stage, v.Fits(), v.String())
	}
	if v.VRAMGPULayers != v.TotalLayers || v.RemoteCPULayers != 0 || v.LocalCPULayers != 0 {
		t.Fatalf("VRAM-приоритет нарушен: vram=%d remote=%d local=%d total=%d",
			v.VRAMGPULayers, v.RemoteCPULayers, v.LocalCPULayers, v.TotalLayers)
	}
}

// TestR906_LocalRAMBeforeRemoteRAM — если VRAM мало, но локальной RAM хватает,
// донорская RAM не используется.
func TestR906_LocalRAMBeforeRemoteRAM(t *testing.T) {
	m := tierTestModelR906()
	// VRAM держит только несколько слоёв; локальной RAM (100 GiB) достаточно,
	// чтобы принять весь остаток; донорская RAM не должна понадобиться.
	b := tierBudgetR906(20, 100, 200)
	v := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if !v.Fits() {
		t.Fatalf("план не помещается: %s", v.String())
	}
	if v.RemoteCPULayers != 0 {
		t.Fatalf("донорская RAM использована раньше локальной: remote=%d, local=%d",
			v.RemoteCPULayers, v.LocalCPULayers)
	}
	if v.VRAMGPULayers == 0 {
		t.Fatal("VRAM не использована вовсе")
	}
}

// TestR906_RemoteRAMFallbackOnlyAfterLocalRAM — модель не влезает в VRAM и
// локальную RAM; минимально необходимая часть CPU-слоёв уходит в RAM доноров,
// а не весь остаток.
func TestR906_RemoteRAMFallbackOnlyAfterLocalRAM(t *testing.T) {
	m := tierTestModelR906()
	// VRAM: 26-2 = 24 GiB usable → 2 единицы по ~9.1 GiB.
	// Локальная RAM: 34-4 = 30 GiB. Остаток после VRAM — почти 82 GiB,
	// поэтому часть слоёв обязана уйти донорам; донорской RAM 100 GiB хватает.
	b := tierBudgetR906(26, 34, 100)
	v := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if !v.Fits() {
		t.Fatalf("план с донорской RAM не помещается: %s", v.String())
	}
	if v.RemoteCPULayers <= 0 {
		t.Fatalf("донорская RAM не подключена при нехватке локальной: %s", v.String())
	}
	if v.LocalCPULayers < 0 {
		t.Fatalf("local layers = %d", v.LocalCPULayers)
	}
	if v.GPULayers != v.VRAMGPULayers+v.RemoteCPULayers {
		t.Fatalf("GPULayers=%d != VRAM(%d)+remote(%d)",
			v.GPULayers, v.VRAMGPULayers, v.RemoteCPULayers)
	}
	if v.RemoteCPUWeights+v.RemoteCPUKV > v.UsableRemoteRAM {
		t.Fatalf("донорская RAM переполнена: need=%s avail=%s",
			v.RemoteCPUWeights+v.RemoteCPUKV, v.UsableRemoteRAM)
	}
	if v.LocalCPUWeights+v.LocalCPUKV > v.UsableRAM {
		t.Fatalf("локальная RAM переполнена: need=%s avail=%s",
			v.LocalCPUWeights+v.LocalCPUKV, v.UsableRAM)
	}
	// Донорская RAM — только остаток: локальный CPU-пул должен быть использован
	// до предела, а не оставлен пустым.
	if v.LocalCPULayers == 0 {
		t.Fatalf("локальная RAM не использована перед донорской: %s", v.String())
	}
}

// TestR906_RemoteRAMNotEnough — при нехватке всей суммы VRAM + локальной RAM +
// RAM доноров вердикт обязан быть does_not_fit, а не тихо уменьшать VRAM-слои.
func TestR906_RemoteRAMNotEnough(t *testing.T) {
	m := tierTestModelR906()
	b := tierBudgetR906(26, 34, 10) // донорской RAM мало
	v := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if v.Fits() {
		t.Fatalf("план ложно объявлен поместившимся: %s", v.String())
	}
	if v.Stage != StageDoesNotFit {
		t.Fatalf("stage=%s, want does_not_fit", v.Stage)
	}
}

// TestR906_ExplicitGPULayersNotLowered — явное число GPU-слоёв не подменяется
// автоматикой. Если запрошенное количество не помещается в VRAM, вердикт
// сообщает отказ, а не молча отдаёт меньшшее число.
func TestR906_ExplicitGPULayersNotLowered(t *testing.T) {
	m := tierTestModelR906()
	b := tierBudgetR906(26, 34, 100)
	auto := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if !auto.Fits() {
		t.Fatalf("auto plan should fit: %s", auto.String())
	}
	// Явно запрошено меньше VRAM-максимума — должно сохраниться ровно это число.
	requested := auto.VRAMGPULayers - 1
	if requested < 1 {
		t.Fatalf("auto VRAM layers too small for test: %d", auto.VRAMGPULayers)
	}
	v := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8, GPULayers: requested}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if v.VRAMGPULayers != requested {
		t.Fatalf("явные GPU-слои изменены: got %d, want %d (%s)",
			v.VRAMGPULayers, requested, v.String())
	}
	// Запрос больше VRAM-максимума — отказ, а не подмена на auto.
	tooMany := auto.VRAMGPULayers + 2
	v2 := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8, GPULayers: tooMany}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if v2.Fits() {
		t.Fatalf("запрос %d GPU-слоёв объявлен поместившимся при VRAM-максимуме %d", tooMany, auto.VRAMGPULayers)
	}
	if v2.VRAMGPULayers == auto.VRAMGPULayers {
		t.Fatalf("запрос %d молча подменён auto-значением %d", tooMany, auto.VRAMGPULayers)
	}
}

// TestR906_ExplicitAllAndCPUOnlyLocked — зафиксированные крайние значения не
// превращаются в AUTO: -1 — все слои в VRAM (при нехватке VRAM это отказ, а не
// тихая частичная раскладка), 0 — только CPU.
func TestR906_ExplicitAllAndCPUOnlyLocked(t *testing.T) {
	m := tierTestModelR906()
	// VRAM не вмещает всё; local/remote RAM есть. Для locked=-1 это должно быть
	// does_not_fit, а не «немного GPU + RAM».
	b := tierBudgetR906(26, 100, 200)
	all := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8, GPULayers: -1, GPULayersLocked: true}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if all.Fits() {
		t.Fatalf("locked -1 (все слои в VRAM) ложно поместился: %s", all.String())
	}
	if all.VRAMGPULayers != all.TotalLayers {
		t.Fatalf("locked -1 изменён: vram=%d total=%d", all.VRAMGPULayers, all.TotalLayers)
	}

	// locked=0: ни одного VRAM-слоя; остальное CPU/RAM.
	cpu := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8, GPULayers: 0, GPULayersLocked: true}, b, Policy{VRAMUtil: 1, RAMUtil: 1})
	if cpu.VRAMGPULayers != 0 {
		t.Fatalf("locked 0 получил VRAM-слои: vram=%d", cpu.VRAMGPULayers)
	}
	if !cpu.Fits() {
		t.Fatalf("CPU-only план не помещается в RAM: %s", cpu.String())
	}
}

// TestR906_MmapKeepsLocalFirst — с mmap локальные веса не резидентны, но
// порядок пулов остаётся: VRAM, затем локальная RAM, затем доноры.
func TestR906_MmapKeepsLocalFirst(t *testing.T) {
	m := tierTestModelR906()
	b := tierBudgetR906(26, 34, 100)
	p := Policy{VRAMUtil: 1, RAMUtil: 1, WeightsMmap: true}
	v := Evaluate(m, Request{Ctx: 8192, KVType: KVQ8}, b, p)
	if !v.Fits() {
		t.Fatalf("mmap-план не помещается: %s", v.String())
	}
	if v.RemoteCPULayers != 0 {
		t.Fatalf("с mmap локальная RAM должна принять CPU-часть без доноров: %s", v.String())
	}
}
