package balancer

// cold_load_reserve_r870_test.go — R870: в оценке «влезает/не влезает» обязан
// учитываться compute-резерв, растущий с окном.
//
// ЖИВОЙ АРХИВ diag-a1af3c1e (стенд 2). Модель Ternary-Bonsai-2.5-27B-Q2_0:
// 7 673 МБ весов, KV при 131072 ≈ 4 352 МБ (16 KV-слоёв), узел ASTRA-I9: 13 533 МБ
// свободно. Старая формула: 7 673 + 4 352 + 798 (5% от 15 971) = 12 823 < 13 533
// → «влезает». Факт после загрузки: vramUsedMB = 14 335 (на ~2.3 ГБ больше) →
// модель грузилась частично в RAM, а на 16-ГБ узле контекст не создавался вовсе:
// «failed to create context» (08:25:02, 09:03:36, 09:04:30).

import "testing"

func ternaryBonsaiProfileR870() *ModelProfileInfo {
	return &ModelProfileInfo{
		Name:           "Ternary-Bonsai-2.5-27B-Q2_0",
		Architecture:   "qwen35",
		NLayers:        64,
		NEmbd:          5120,
		NKvHeads:       4,
		HeadDimK:       256,
		HeadDimV:       256,
		SizeBytes:      7673194848,
		GgufMaxContext: 262144,
		// Раскладка KV: кэш держат 16 слоёв, остальные — линейные/оконные.
		KVPlanSource:   "plan",
		KVGlobalLayers: 16,
	}
}

func TestR870_ComputeReserveGrowsWithWindow(t *testing.T) {
	cases := []struct {
		window int
		want   int
	}{
		{0, 0},
		{8192, 640},
		{32768, 1024},
		{131072, 2560},
		{262144, 3072}, // окно/64 упирается в предел 2560 МБ + база 512
		{1048576, 3072},
	}
	for _, c := range cases {
		if got := coldLoadComputeReserveMBR870(c.window); got != c.want {
			t.Errorf("coldLoadComputeReserveMBR870(%d) = %d, want %d", c.window, got, c.want)
		}
	}
}

// TestR870_AstraCaseNoLongerClaimsFits — контрольный случай из архива: по старой
// формуле «влезает», по новой — «не влезает» (и уходит в RAM-fallback, а не в
// падение создания контекста).
func TestR870_AstraCaseNoLongerClaimsFits(t *testing.T) {
	geo := ternaryBonsaiProfileR870()
	const (
		window    = 131072
		weightsMB = 7673
		freeMB    = 13533 // ASTRA-I9: vram_total 15971, free 13533
		slots     = 1
	)
	oldReserve := 798 // 5% от 15971 — прежняя политика coldLoadReserveMBR659
	oldFit := coldLoadWindowFitPartsR659(geo, "q8_0", window, weightsMB, freeMB, oldReserve, slots)
	if !oldFit.Fits {
		t.Fatalf("контроль: по СТАРОЙ формуле модель обязана была считаться влезающей (need=%d free=%d), иначе тест не про тот дефект",
			oldFit.NeedMB, oldFit.FreeMB)
	}
	// KV в этой раскладке — те самые ≈4352 МБ из лога балансера.
	if oldFit.KVMB < 4200 || oldFit.KVMB > 4500 {
		t.Fatalf("KV=%d МБ не совпал с живым замером (≈4352); проверьте раскладку KV в тесте", oldFit.KVMB)
	}

	newReserve := coldLoadComputeReserveMBR870(window)
	newFit := coldLoadWindowFitPartsR659(geo, "q8_0", window, weightsMB, freeMB, newReserve, slots)
	if newFit.Fits {
		t.Fatalf("по НОВОЙ формуле модель обязана не влезать: need=%d (weights=%d kv=%d reserve=%d) free=%d",
			newFit.NeedMB, newFit.WeightsMB, newFit.KVMB, newFit.ReserveMB, newFit.FreeMB)
	}
	if newFit.NeedMB <= oldFit.NeedMB {
		t.Fatalf("новый резерв не увеличил потребность: old=%d new=%d", oldFit.NeedMB, newFit.NeedMB)
	}
}

// TestR870_ModelThatReallyFitsStillFits — новая формула не должна отвергать то,
// что действительно помещается: A10-126 (22 502 МБ, свободно 20 441) с той же
// моделью и окном — грузилась и работала (факт: vramUsedMB=14 335).
func TestR870_ModelThatReallyFitsStillFits(t *testing.T) {
	geo := ternaryBonsaiProfileR870()
	const (
		window    = 131072
		weightsMB = 7673
		freeMB    = 20441
		slots     = 1
	)
	fit := coldLoadWindowFitPartsR659(geo, "q8_0", window, weightsMB, freeMB,
		coldLoadComputeReserveMBR870(window), slots)
	if !fit.Fits {
		t.Fatalf("A10-126 обязан вмещать модель: need=%d free=%d", fit.NeedMB, fit.FreeMB)
	}
}

// TestR870_SmallWindowKeepsSmallReserve — на малых окнах резерв не раздувается:
// иначе новая формула начнёт отвергать обычные модели на 8-ГБ картах.
func TestR870_SmallWindowKeepsSmallReserve(t *testing.T) {
	geo := &ModelProfileInfo{
		Name: "Qwen3-4B", Architecture: "qwen3",
		NLayers: 36, NEmbd: 2560, NKvHeads: 8, HeadDimK: 128, HeadDimV: 128,
		SizeBytes: 2500000000, GgufMaxContext: 32768,
	}
	fit := coldLoadWindowFitPartsR659(geo, "q8_0", 8192, 2384, 7000,
		coldLoadComputeReserveMBR870(8192), 1)
	if !fit.Fits {
		t.Fatalf("4B при окне 8192 обязан влезать в 7 ГБ: need=%d free=%d", fit.NeedMB, fit.FreeMB)
	}
}
