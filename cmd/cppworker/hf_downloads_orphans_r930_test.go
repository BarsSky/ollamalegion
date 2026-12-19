// hf_downloads_orphans_r930_test.go — R930: /api/hf/downloads отдаёт и
// bundle-сироты, чтобы WebUI мог посчитать и почистить их.
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestR930_HandleHFDownloadsIncludesBundleOrphans(t *testing.T) {
	oldBackend := backend
	defer func() { backend = oldBackend }()
	backend = newTestBackendR303(t)

	modelsDir := backend.ModelManager().GetModelsDir()
	bundleDir := filepath.Join(modelsDir, "z-image-turbo")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(bundleDir, "ae.safetensors.download")
	if err := os.WriteFile(orphan, make([]byte, 64), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	handleHFDownloads(rec, httptest.NewRequest(http.MethodGet, "/api/hf/downloads", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out struct {
		Orphans []struct {
			Filename string `json:"filename"`
			Size     int64  `json:"size"`
		} `json:"orphans"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	for _, o := range out.Orphans {
		if o.Filename == "z-image-turbo/ae.safetensors.download" && o.Size == 64 {
			return
		}
	}
	t.Fatalf("bundle-сирота не попала в /api/hf/downloads: %+v", out.Orphans)
}
