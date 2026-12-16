package cppbackend

// donor_need_r871_test.go — R871: донор раскладки подключается только когда без
// него модель не помещается локально.
//
// ЖИВОЙ АРХИВ diag-a1af3c1e (стенд 2):
//   - A10-126: локально 22 502 МБ (свободно 20 441), модель 7 317 МБ весов с окном
//     131072 помещается локально — но раскладка была включена, в плане учитывались
//     +7 202 МБ донора (повтор грузился с окном 237 771), а фактическая загрузка
//     дала deviceLayers=[CUDA0 0..64] — на доноре 0 слоёв при зелёном маркере.
//   - ASTRA-I9: локально 7 780 МБ (свободно 6 398) — локальный exact_fit
//     невозможен, донор действительно нужен (сплит [0.52, 0.48]).

import (
	"testing"

	"ollama-loadbalancer/internal/memfit"
)

// ternaryBonsaiSpecR871 — метаданные модели из архива.
func ternaryBonsaiSpecR871() memfit.ModelSpec {
	return memfit.ModelSpec{
		Name:      "Ternary-Bonsai-2.5-27B-Q2_0",
		Arch:      "qwen35",
		SizeBytes: memfit.Bytes(7673194848),
		NLayers:   64,
		KVLayers:  16, // KV держат 16 слоёв (остальные линейные/оконные)
		NHeads:    24,
		NKvHeads:  4,
		NEmbd:     5120,
		KVHeadDim: 256,
		TrainCtx:  262144,
	}
}

func localBudgetR871(freeMB, totalMB int64) memfit.Budget {
	return memfit.Budget{
		VRAMFree:    memfit.MiBOf(freeMB),
		VRAMTotal:   memfit.MiBOf(totalMB),
		VRAMKnown:   true,
		VRAMReserve: memfit.MiBOf(2048),
	}
}

func TestR871_DonorNotNeededOnA10(t *testing.T) {
	needed, v := donorNeededR871(ternaryBonsaiSpecR871(),
		memfit.Request{Ctx: 131072, KVType: memfit.KVQ8}, MemfitPolicyForMmap(true), localBudgetR871(20441, 22502))
	if needed {
		t.Fatalf("A10-126 (20 441 МБ свободно) обязан обходиться без донора: stage=%s vram_used=%d usable=%d",
			v.Stage, (v.GPUWeights + v.GPUKV).MiB(), v.UsableVRAM.MiB())
	}
	if v.Stage != memfit.StageExactFit {
		t.Fatalf("локальный вердикт A10 = %s, want exact_fit", v.Stage)
	}
	// Факт из архива: после загрузки vramUsedMB=14 335. Локальный план не должен
	// обещать больше доступного.
	if used := int64((v.GPUWeights + v.GPUKV).MiB()); used > 20441 {
		t.Fatalf("локальный план занял %d МБ > 20 441 свободных", used)
	}
}

func TestR871_DonorNeededOnAstra(t *testing.T) {
	needed, v := donorNeededR871(ternaryBonsaiSpecR871(),
		memfit.Request{Ctx: 131072, KVType: memfit.KVQ8}, MemfitPolicyForMmap(true), localBudgetR871(6398, 7780))
	if !needed {
		t.Fatalf("ASTRA-I9 (6 398 МБ свободно, веса 7 317 МБ) не может обойтись без донора, но вердикт «не нужен»: stage=%s",
			v.Stage)
	}
}

func TestR871_UnknownWindowKeepsDonor(t *testing.T) {
	// Окно не названо — судить не о чем; отбирать донора у планировщика нельзя.
	needed, _ := donorNeededR871(ternaryBonsaiSpecR871(),
		memfit.Request{Ctx: 0, KVType: memfit.KVQ8}, MemfitPolicyForMmap(true), localBudgetR871(20441, 22502))
	if !needed {
		t.Fatal("при неизвестном окне донор обязан остаться доступным")
	}
}

// TestR9061_DonorNeedHonorsPolicyAndLockedLayers — R871 не должен подменять
// policy-aware вердикт локальным вердиктом без политики/запрошенных слоёв.
func TestR9061_DonorNeedHonorsPolicyAndLockedLayers(t *testing.T) {
	needed, v := donorNeededR871(ternaryBonsaiSpecR871(),
		memfit.Request{Ctx: 8192, KVType: memfit.KVQ8, GPULayers: 0, GPULayersLocked: true, RequireFullVRAM: true},
		MemfitPolicyForMmap(true), localBudgetR871(20441, 22502))
	if !needed {
		t.Fatal("locked CPU-only + require_full_vram must not be treated as locally exact_fit")
	}
	if v.Stage != memfit.StageDoesNotFit || !v.HasReason(memfit.ReasonRequiresFullVRAM) {
		t.Fatalf("local verdict = %s reasons=%v, want policy refusal", v.Stage, v.Reasons)
	}
}

// TestR871_CombinedBudgetInflatesWindow — механизм раздувания окна.
//
// С учётом VRAM донора вердикт memfit разрешает заметно большее окно, чем по
// локальной VRAM. Именно из этого числа рождался повтор ASTRA-I9 с
// `ctxSize=237771` (архив, 09:03:46) — грузилась она при этом локально/на донора,
// который в этот момент снимался.
func TestR871_CombinedBudgetInflatesWindow(t *testing.T) {
	spec := ternaryBonsaiSpecR871()
	policy := MemfitPolicyForMmap(true)
	localV := memfit.Evaluate(spec, memfit.Request{Ctx: 131072, KVType: memfit.KVQ8},
		localBudgetR871(6398, 7780), policy)
	combinedV := memfit.Evaluate(spec, memfit.Request{Ctx: 131072, KVType: memfit.KVQ8},
		localBudgetR871(13533, 15971), policy)
	t.Logf("local: exact=%d hard=%d gpu_layers=%d stage=%s",
		localV.MaxExactFitCtx, localV.MaxHardCtx, localV.GPULayers, localV.Stage)
	t.Logf("combined: exact=%d hard=%d gpu_layers=%d stage=%s",
		combinedV.MaxExactFitCtx, combinedV.MaxHardCtx, combinedV.GPULayers, combinedV.Stage)
	if combinedV.MaxHardCtx <= localV.MaxHardCtx {
		t.Fatalf("учёт VRAM донора обязан увеличивать потолок окна (local hard=%d, combined hard=%d)",
			localV.MaxHardCtx, combinedV.MaxHardCtx)
	}
}
