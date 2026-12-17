//go:build llama_stub

package cppbackend

import (
	"testing"
)

// TestR9061_GGUFHeaderSupportsAllScalarTypes guards a real geometry-loss path:
// a new GGUF may store head_count/head_count_kv/embedding_length as uint16,
// int8 or int16. Before R906.1 the header parser returned "unsupported GGUF
// metadata type" for those scalars, so the whole geometry became unknown and
// the worker silently fell back to the legacy RPC tensor split.
func TestR9061_GGUFHeaderSupportsAllScalarTypes(t *testing.T) {
	dir := t.TempDir()
	path := writeFakeGGUF(t, dir, "qwen4-scalars.gguf", map[string]interface{}{
		"general.architecture":                "qwen4exp",
		"qwen4exp.block_count":                uint32(40),
		"qwen4exp.attention.head_count":       uint16(16),
		"qwen4exp.attention.head_count_kv":    int8(2),
		"qwen4exp.embedding_length":           int16(2048),
		"qwen4exp.context_length":             uint32(1048576),
		"qwen4exp.attention.key_length":       uint32(256),
		"qwen4exp.attention.recurrent_layers": []bool{false, true, true, false},
		"qwen4exp.some_float64_metadata":      float64(1.5),
	})
	hdr, err := ReadGGUFHeader(path)
	if err != nil {
		t.Fatalf("ReadGGUFHeader: %v", err)
	}
	if hdr.Architecture != "qwen4exp" || hdr.NLayers != 40 || hdr.NHeads != 16 ||
		hdr.NKvHeads != 2 || hdr.NEmbd != 2048 || hdr.KeyLength != 256 {
		t.Fatalf("geometry lost: %+v", hdr)
	}
	if !hdr.HasRecurrentLayersKey || hdr.ExplicitKVLayers != 2 {
		t.Fatalf("recurrent_layers not read: has=%v explicit=%d", hdr.HasRecurrentLayersKey, hdr.ExplicitKVLayers)
	}
}

// TestR9061_SplitModelGetsGeometryBeforeLoad covers the split Qwen4 archive:
// inventory only knows filename/size, GetModelMeta must lazily read the first
// shard and fill NLayers/NKvHeads/head geometry before checkVRAMForModel.
func TestR9061_SplitModelGetsGeometryBeforeLoad(t *testing.T) {
	dir := t.TempDir()
	base := "Qwen4-35B-A3B-UD-Q4_K_M"
	writeFakeGGUF(t, dir, base+"-00001-of-00002.gguf", map[string]interface{}{
		"general.architecture":             "qwen4exp",
		"qwen4exp.block_count":             uint32(40),
		"qwen4exp.attention.head_count":    uint16(16),
		"qwen4exp.attention.head_count_kv": int8(2),
		"qwen4exp.embedding_length":        int16(2048),
		"qwen4exp.context_length":          uint32(1048576),
		"qwen4exp.attention.key_length":    uint32(256),
	})
	writeFakeGGUF(t, dir, base+"-00002-of-00002.gguf", map[string]interface{}{})

	mm := NewModelManager(dir, Config{ModelsDir: dir})
	if _, err := mm.ScanModels(); err != nil {
		t.Fatalf("ScanModels: %v", err)
	}
	meta, err := mm.GetModelMeta(base + ".gguf")
	if err != nil {
		t.Fatalf("GetModelMeta: %v", err)
	}
	if meta.NLayers != 40 || meta.NHeads != 16 || meta.NKvHeads != 2 || meta.NEmbd != 2048 || meta.KeyLength != 256 {
		t.Fatalf("split geometry incomplete after lazy header read: %+v", meta)
	}
}
