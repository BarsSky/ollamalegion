package unimate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/hfpull"
)

func TestInstallStateOf_ManifestGate(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Linzhan", "UniMate", "main")
	fileRel := "unimate_uniml3d_f60_v3/checkpoints/checkpoint_step_150000.pt"
	full := filepath.Join(dir, filepath.FromSlash(fileRel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{
		"version": 1, "repo": "Linzhan/UniMate", "revision": "main",
		"totalBytes": 7, "installedAt": "2026-12-16T00:00:00Z",
		"files": []map[string]any{{"path": fileRel, "size": 7}},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, "hf-manifest.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	store := &hfpull.Store{Root: root}
	model := ModelSpec{
		ID: "unimate_uniml3d_f60_v3", VRAMEstimateMB: 6000, Formats: []string{"glb"},
		Source: &ModelSource{
			Repo: "Linzhan/UniMate", Revision: "main",
			Files: []string{fileRel},
		},
	}
	st := InstallStateOf(store, "unimate-uniml3d", model)
	if !st.Ready {
		t.Fatalf("веса с манифестом и файлом не готовы: %+v", st)
	}
	if st.InstalledBytes != 7 || st.TotalBytes != 7 {
		t.Fatalf("объёмы: %+v", st)
	}

	// Файл пропал — гейт обязан сказать «не готово» с причиной.
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	st = InstallStateOf(store, "unimate-uniml3d", model)
	if st.Ready || !strings.Contains(st.Reason, "не хватает файлов") {
		t.Fatalf("без файла весов гейт не сработал: %+v", st)
	}

	// Модель без source (веса в образе/синтетика) считается готовой.
	if got := InstallStateOf(nil, "mock", ModelSpec{ID: "m"}); !got.Ready {
		t.Fatalf("модель без source должна быть готова: %+v", got)
	}
}
