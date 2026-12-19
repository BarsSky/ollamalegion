// orphan_bundle_cleanup_r930_test.go — R930: bundle-сироты видны в общем
// orphan-списке и чистятся по относительному пути bundle/file.download.
package cppbackend

import (
	"os"
	"path/filepath"
	"testing"
)

func TestR930_ListOrphanBundleFilesAndCleanup(t *testing.T) {
	root := t.TempDir()
	downloadsDir := filepath.Join(root, "downloads")
	modelsDir := filepath.Join(root, "models")
	if err := os.MkdirAll(downloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bundleDir := filepath.Join(modelsDir, "z-image-turbo")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(bundleDir, "ae.safetensors.download")
	if err := os.WriteFile(orphan, make([]byte, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	d := NewHuggingFaceDownloader("", "", downloadsDir, modelsDir)

	list := d.ListOrphanBundleFiles()
	if len(list) != 1 {
		t.Fatalf("ListOrphanBundleFiles = %d, want 1 (%+v)", len(list), list)
	}
	if list[0].Filename != "z-image-turbo/ae.safetensors.download" {
		t.Fatalf("Filename = %q", list[0].Filename)
	}
	if list[0].Size != 32 {
		t.Fatalf("Size = %d, want 32", list[0].Size)
	}

	res, err := d.DeleteDownload("", list[0].Filename)
	if err != nil {
		t.Fatalf("DeleteDownload bundle orphan: %v", err)
	}
	if res == nil || !res.TempDeleted || res.BytesFreed != 32 {
		t.Fatalf("DeleteDownload result = %+v", res)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("bundle orphan still exists: %v", err)
	}
}

func TestR930_BundleCleanupRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	downloadsDir := filepath.Join(root, "downloads")
	modelsDir := filepath.Join(root, "models")
	if err := os.MkdirAll(downloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.download")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := NewHuggingFaceDownloader("", "", downloadsDir, modelsDir)
	for _, name := range []string{"../outside.download", "a/../outside.download", "/etc/x.download", "a/b.download"} {
		if _, err := d.DeleteDownload("", name); err == nil {
			t.Errorf("DeleteDownload(%q) should fail", name)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file was deleted: %v", err)
	}
}
