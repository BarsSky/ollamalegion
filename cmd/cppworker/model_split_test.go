package main

import (
	"os"
	"path/filepath"
	"testing"
)

// R861: inventory can be stale right after shards are copied. The load path must
// still find all parts and the first one on disk.
func TestR861_SplitPartsOnDiskBeforeScan(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		"late-4b.gguf-00001-of-00003.gguf",
		"late-4b.gguf-00002-of-00003.gguf",
		"late-4b.gguf-00003-of-00003.gguf",
	}
	for i, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, 10+i), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	parts := splitPartsOnDisk(filepath.Join(dir, names[1]))
	if len(parts) != 3 {
		t.Fatalf("parts = %d, want 3: %v", len(parts), parts)
	}
	if filepath.Base(parts[0]) != names[0] {
		t.Errorf("first part = %q, want %q", parts[0], names[0])
	}
	if got := splitPartsOnDisk(filepath.Join(dir, "plain.gguf")); got != nil {
		t.Errorf("plain file must not look like split: %v", got)
	}
}
