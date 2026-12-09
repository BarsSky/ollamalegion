// split_gguf_r860_test.go — R860: split GGUF в инвентаре и резолвере.
package cppbackend

import (
	"os"
	"path/filepath"
	"testing"
)

func TestR860_SplitGGUFGroupingAndFirstPart(t *testing.T) {
	dir := t.TempDir()
	base := "Qwen4-35B-A3B-Q8_0"
	p1 := writeFakeGGUF(t, dir, base+"-00001-of-00002.gguf", map[string]interface{}{})
	p2 := writeFakeGGUF(t, dir, base+"-00002-of-00002.gguf", map[string]interface{}{})

	mm := NewModelManager(dir, Config{ModelsDir: dir})
	files, err := mm.ScanModels()
	if err != nil {
		t.Fatalf("ScanModels: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1 grouped model: %+v", len(files), files)
	}
	got := files[0]
	if got.Filename != base+".gguf" {
		t.Errorf("filename = %q, want %q", got.Filename, base+".gguf")
	}
	if got.Path != p1 {
		t.Errorf("path = %q, want first part %q", got.Path, p1)
	}
	if got.SplitParts != 2 || got.SplitPartsPresent != 2 || !got.SplitComplete {
		t.Errorf("split meta = parts=%d present=%d complete=%v", got.SplitParts, got.SplitPartsPresent, got.SplitComplete)
	}
	sum, _ := os.Stat(p1)
	sum2, _ := os.Stat(p2)
	if got.SizeBytes != sum.Size()+sum2.Size() {
		t.Errorf("size = %d, want %d", got.SizeBytes, sum.Size()+sum2.Size())
	}

	for _, name := range []string{
		base,
		base + ".gguf",
		base + "-00002-of-00002.gguf",
		base + "-00002-of-00002",
	} {
		p, err := mm.FindModelByPath(name)
		if err != nil || p != p1 {
			t.Errorf("FindModelByPath(%q) = (%q, %v), want first part %q", name, p, err, p1)
		}
	}
	if gotPath := mm.ResolveModelPath(base + "-00001-of-00002.gguf"); gotPath != p1 {
		t.Errorf("ResolveModelPath(shard) = %q, want %q", gotPath, p1)
	}
	meta, err := mm.GetModelMeta(base + ".gguf")
	if err != nil || meta.Path != p1 {
		t.Errorf("GetModelMeta = (%+v, %v), want path %q", meta, err, p1)
	}
	if meta, err := mm.GetModelMeta(base + "-00002-of-00002.gguf"); err != nil || meta.Path != p1 {
		t.Errorf("GetModelMeta(shard) = (%+v, %v), want path %q", meta, err, p1)
	}

	// Неполный набор: одна часть. Модель остаётся видимой, но помечена
	// неполной — llama.cpp получит первую часть и сам откажет с понятной
	// причиной, а не «файла нет».
	if err := os.Remove(p2); err != nil {
		t.Fatal(err)
	}
	files, err = mm.ScanModels()
	if err != nil || len(files) != 1 {
		t.Fatalf("rescan incomplete: files=%+v err=%v", files, err)
	}
	if files[0].SplitComplete || files[0].SplitPartsPresent != 1 {
		t.Errorf("incomplete meta = complete=%v present=%d", files[0].SplitComplete, files[0].SplitPartsPresent)
	}
}

func TestR860_AbsolutePathOutsideModelsDirNotHijacked(t *testing.T) {
	modelsDir := t.TempDir()
	writeFakeGGUF(t, modelsDir, "model.gguf", map[string]interface{}{})
	outsideDir := t.TempDir()
	outside := writeFakeGGUF(t, outsideDir, "model.gguf", map[string]interface{}{})

	mm := NewModelManager(modelsDir, Config{ModelsDir: modelsDir})
	if _, err := mm.ScanModels(); err != nil {
		t.Fatalf("ScanModels: %v", err)
	}
	if got := mm.ResolveModelPath(outside); got != outside {
		t.Errorf("ResolveModelPath(%q) = %q, want the absolute file unchanged", outside, got)
	}
	if got, err := mm.FindModelByPath(outside); err != nil || got != "model.gguf" {
		t.Errorf("FindModelByPath(%q) = (%q, %v), want basename", outside, got, err)
	}
}

func TestR860_CanonicalSplitName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Qwen4-35B-A3B-Q4_K_M.gguf", "Qwen4-35B-A3B-Q4_K_M.gguf"},
		{"Qwen4-35B-A3B-Q8_0-00001-of-00002.gguf", "Qwen4-35B-A3B-Q8_0.gguf"},
		{"split-test.gguf-00001-of-00003.gguf", "split-test.gguf"},
		{filepath.Join("sub", "m-00002-of-00003.gguf"), "m.gguf"},
	}
	for _, c := range cases {
		if got := CanonicalGGUFFilename(c.in); got != c.want {
			t.Errorf("CanonicalGGUFFilename(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if !IsSplitGGUF("m-00001-of-00002.gguf") || IsSplitGGUF("m.gguf") {
		t.Errorf("IsSplitGGUF classification is wrong")
	}
	if _, part, total, ok := SplitGGUFPart("m-00002-of-00003.gguf"); !ok || part != 2 || total != 3 {
		t.Errorf("SplitGGUFPart = part=%d total=%d ok=%v, want 2/3/true", part, total, ok)
	}
	if _, _, _, ok := SplitGGUFPart("m-00002-of-00001.gguf"); ok {
		t.Errorf("invalid split (part > total) accepted")
	}
}
