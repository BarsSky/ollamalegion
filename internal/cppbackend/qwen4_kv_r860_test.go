// qwen4_kv_r860_test.go — R860: Qwen4 (qwen4exp) — гибридная память
// Gated DeltaNet + QSA. Из 40 слоёв KV хранят только 10 QSA-слоёв; явный
// массив attention.recurrent_layers обязан давать точное число, а не верхнюю
// оценку «все 40».
package cppbackend

import (
	"testing"
)

func TestR860_Qwen4ExplicitKVLayerCount(t *testing.T) {
	dir := t.TempDir()

	// ровно 10 false (QSA) и 30 true (GDN), как в Qwen4-35B-A3B.
	recurrent := make([]bool, 40)
	for i := range recurrent {
		recurrent[i] = (i+1)%4 != 0
	}
	path := writeFakeGGUF(t, dir, "Qwen4-35B-A3B-Q4_K_M.gguf", map[string]interface{}{
		"general.architecture":                  "qwen4exp",
		"qwen4exp.block_count":                  uint32(40),
		"qwen4exp.context_length":               uint32(1048576),
		"qwen4exp.embedding_length":             uint32(2048),
		"qwen4exp.attention.head_count":         uint32(16),
		"qwen4exp.attention.head_count_kv":      uint32(2),
		"qwen4exp.attention.key_length":         uint32(256),
		"qwen4exp.attention.value_length":       uint32(256),
		"qwen4exp.attention.indexer.key_length": uint32(128),
		"qwen4exp.full_attention_interval":      uint32(4),
		"qwen4exp.attention.recurrent_layers":   recurrent,
	})

	info, err := ReadGGUFHeader(path)
	if err != nil {
		t.Fatalf("ReadGGUFHeader: %v", err)
	}
	if info.Architecture != "qwen4exp" {
		t.Fatalf("architecture = %q, want qwen4exp", info.Architecture)
	}
	if info.NLayers != 40 || info.NKvHeads != 2 || info.ContextLength != 1048576 {
		t.Fatalf("geometry = layers=%d kv_heads=%d ctx=%d", info.NLayers, info.NKvHeads, info.ContextLength)
	}
	if !info.HasRecurrentLayersKey || info.ExplicitKVLayers != 10 {
		t.Fatalf("recurrent list: has=%v kvLayers=%d, want has=true kvLayers=10",
			info.HasRecurrentLayersKey, info.ExplicitKVLayers)
	}
	layers, exact := info.KVLayers()
	if layers != 10 || !exact {
		t.Fatalf("KVLayers = (%d, exact=%v), want (10, true)", layers, exact)
	}
	plan := info.KVPlan()
	if plan.KVLayers() != 10 || !plan.Exact {
		t.Fatalf("KVPlan layers=%d exact=%v, want 10/true", plan.KVLayers(), plan.Exact)
	}
	if plan.GlobalHeadDim != 256 || plan.GlobalKVHeads != 2 {
		t.Fatalf("KVPlan geometry = head_dim=%d heads=%d, want 256/2", plan.GlobalHeadDim, plan.GlobalKVHeads)
	}
	if plan.IndexerLayers != 10 || plan.IndexerHeadDim != 128 || plan.IndexerRowSlots != 3 {
		t.Fatalf("indexer plan = layers=%d head_dim=%d row=%d, want 10/128/3",
			plan.IndexerLayers, plan.IndexerHeadDim, plan.IndexerRowSlots)
	}
	// Attention KV (10 x 2 heads x (256+256) x 2 B) + QSA indexer
	// (10 layers x 1 head x 128 x 3 slots x 2 B) = 28 160 B/token.
	if got := plan.KVPerTokenBytes("f16"); got != 28160 {
		t.Errorf("KVPerTokenBytes = %d, want 28160 (attention + indexer)", got)
	}

	// Без массива правило full_attention_interval даёт те же 10 (QSA каждый 4-й),
	// поэтому архитектура должна быть в проверенном списке.
	layers, exact = KVLayersFor("qwen4exp", 40, 0, 4, false)
	if layers != 10 || !exact {
		t.Fatalf("KVLayersFor(qwen4exp) = (%d, exact=%v), want (10, true)", layers, exact)
	}
	_ = path
}
