package unimate

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
)

type testWorker struct {
	reg    *Registry
	assets *AssetStore
	jobs   *genjob.Store
	mux    http.Handler
}

// newTestWorker собирает ту же поверхность заданий, что cmd/unimateworker:
// genapi + Factory/JobView/JobFilter.
func newTestWorker(t *testing.T, opts Options) *testWorker {
	t.Helper()
	return newTestWorkerWithLimit(t, opts, 4)
}

func newTestWorkerWithLimit(t *testing.T, opts Options, limit int) *testWorker {
	t.Helper()
	if opts.ArtifactsDir == "" {
		opts.ArtifactsDir = t.TempDir()
	}
	if opts.MockSteps <= 0 {
		opts.MockSteps = 1
	}
	if opts.MockDelay <= 0 {
		opts.MockDelay = time.Millisecond
	}
	reg, err := LoadRegistry("", opts)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	assets, err := NewAssetStore(t.TempDir(), AssetOptions{MaxBytes: 1 << 20, MaxAssets: 8})
	if err != nil {
		t.Fatalf("NewAssetStore: %v", err)
	}
	jobs := genjob.NewStore(limit)
	core := genapi.NewHandler(genapi.Config{
		Prefix: "/api/unimate", Kind: "unimate", Store: jobs,
		Capabilities: func() map[string]any {
			c := reg.Capabilities()
			c["limits"] = map[string]any{"vramEstimateMb": reg.MaxVRAMEstimateMB(), "maxPromptChars": 300}
			return c
		},
		Factory:         reg.Factory(assets, 300),
		JobView:         JobView,
		JobFilter:       JobFilter,
		JobListLimit:    100,
		QueueFullStatus: http.StatusConflict,
	})
	return &testWorker{reg: reg, assets: assets, jobs: jobs, mux: core}
}

func (w *testWorker) uploadAndPreprocess(t *testing.T, name string, data []byte) Asset {
	t.Helper()
	card, err := w.assets.Upload(name, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	card, err = w.assets.Preprocess(context.Background(), card.ID, w.reg.Engines()[0], PreprocessOptions{NoReview: true})
	if err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if card.Status != AssetPreprocessed {
		t.Fatalf("preprocess status=%q err=%+v", card.Status, card.Error)
	}
	return card
}

func (w *testWorker) doJSON(t *testing.T, method, path string, body any) (int, map[string]any, string) {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Body.String()
}

func (w *testWorker) waitJob(t *testing.T, id, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		code, out, body := w.doJSON(t, http.MethodGet, "/api/unimate/jobs/"+id, nil)
		if code != 200 {
			t.Fatalf("GET job %s: %d %s", id, code, body)
		}
		if out["status"] == want {
			return out
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("задание %s не дошло до статуса %s", id, want)
	return nil
}

func TestFactoryJob_FullMockCycleAndContract(t *testing.T) {
	w := newTestWorker(t, Options{})
	asset := w.uploadAndPreprocess(t, "humanoid.glb", humanoidBytes(t))

	code, out, body := w.doJSON(t, http.MethodPost, "/api/unimate/jobs", map[string]any{
		"assetId": asset.ID, "prompt": "An object walks forward.", "format": "glb+fbx",
		"seed": 42, "cfgScale": 3.0, "numRepetitions": 2,
	})
	if code != http.StatusAccepted {
		t.Fatalf("POST jobs = %d, want 202: %s", code, body)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("в ответе нет id: %s", body)
	}
	if out["status"] != "queued" || out["assetName"] != "humanoid" || out["model"] != "mock-walk" || out["engine"] != "mock-unimate" {
		t.Fatalf("карточка 202: %s", body)
	}
	params, _ := out["params"].(map[string]any)
	if params["seed"] != float64(42) || params["cfgScale"] != float64(3) || params["numRepetitions"] != float64(2) {
		t.Fatalf("params не нормализованы: %v", params)
	}

	done := w.waitJob(t, id, "done")
	if done["prompt"] != "An object walks forward." {
		t.Errorf("prompt в карточке: %v", done["prompt"])
	}
	if done["stage"] != "animating" || done["progress"] != float64(100) {
		t.Errorf("stage/progress: %v / %v", done["stage"], done["progress"])
	}
	arts, _ := done["artifacts"].([]any)
	if len(arts) != 6 { // 2 репликации × (glb + fbx + png)
		t.Fatalf("артефактов %d, want 6: %v", len(arts), arts)
	}
	counts := map[string]int{}
	for _, a := range arts {
		m := a.(map[string]any)
		f, _ := m["format"].(string)
		counts[f]++
		if m["bytes"].(float64) <= 0 {
			t.Errorf("артефакт с нулевым размером: %v", m)
		}
		if m["bytes"] == nil || m["name"] == "" {
			t.Errorf("неполный артефакт: %v", m)
		}
	}
	if counts["glb"] != 2 || counts["fbx"] != 2 || counts["png"] != 2 {
		t.Errorf("форматы артефактов: %v", counts)
	}
	// Файлы реально лежат на диске, GLB проходит контракт.
	raw, _ := w.jobs.Get(id)
	for _, a := range raw.Artifacts {
		if _, err := os.Stat(a.Path); err != nil {
			t.Errorf("артефакт %s исчез: %v", a.Name, err)
		}
		if a.Format == "glb" {
			if err := ValidateGLB(a.Path); err != nil {
				t.Errorf("GLB не проходит validate_glb: %v", err)
			}
		}
	}
	if done["error"] != nil || done["finishedAt"] == nil || done["durationMs"] == nil {
		t.Errorf("терминальные поля: error=%v finished=%v duration=%v", done["error"], done["finishedAt"], done["durationMs"])
	}

	// ?status= фильтрует по отображаемому статусу, а не по state genjob.
	_, filtered, _ := w.doJSON(t, http.MethodGet, "/api/unimate/jobs?status=done", nil)
	if filtered["count"] != float64(1) {
		t.Errorf("?status=done count=%v, want 1", filtered["count"])
	}
	_, empty, _ := w.doJSON(t, http.MethodGet, "/api/unimate/jobs?status=running", nil)
	if empty["count"] != float64(0) {
		t.Errorf("?status=running count=%v, want 0", empty["count"])
	}
	// Артефакт отдаётся с Range через genapi.
	glbName := ""
	for _, a := range raw.Artifacts {
		if a.Format == "glb" {
			glbName = a.Name
			break
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/unimate/artifacts/"+id+"/"+glbName, nil)
	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("артефакт: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/unimate/artifacts/"+id+"/"+glbName, nil)
	req.Header.Set("Range", "bytes=0-3")
	rec = httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || !strings.HasPrefix(rec.Body.String(), "glTF") {
		t.Fatalf("Range на артефакте: %d %q", rec.Code, rec.Body.String())
	}
}

func TestFactoryJob_ValidationErrors(t *testing.T) {
	w := newTestWorker(t, Options{})
	asset := w.uploadAndPreprocess(t, "humanoid.glb", humanoidBytes(t))

	cases := []struct {
		name       string
		body       map[string]any
		wantStatus int
		wantCode   string
	}{
		{"empty prompt", map[string]any{"assetId": asset.ID, "prompt": "   "}, 400, "prompt_required"},
		{"long prompt", map[string]any{"assetId": asset.ID, "prompt": strings.Repeat("x", 301)}, 400, "prompt_too_long"},
		{"bad format", map[string]any{"assetId": asset.ID, "prompt": "An object walks.", "format": "obj"}, 400, "bad_format"},
		{"bad repetitions", map[string]any{"assetId": asset.ID, "prompt": "An object walks.", "numRepetitions": 9}, 400, "bad_num_repetitions"},
		{"bad cfgScale", map[string]any{"assetId": asset.ID, "prompt": "An object walks.", "cfgScale": 0}, 400, "bad_cfg_scale"},
		{"unknown model", map[string]any{"assetId": asset.ID, "prompt": "An object walks.", "model": "nope"}, 400, "model_unknown"},
		{"asset required", map[string]any{"prompt": "An object walks."}, 400, "asset_required"},
		{"unknown asset", map[string]any{"assetId": "nope-0000", "prompt": "An object walks."}, 400, "asset_not_found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, body := w.doJSON(t, http.MethodPost, "/api/unimate/jobs", tc.body)
			if code != tc.wantStatus {
				t.Fatalf("status=%d, want %d: %s", code, tc.wantStatus, body)
			}
			errObj, _ := out["error"].(map[string]any)
			if errObj["code"] != tc.wantCode {
				t.Fatalf("code=%v, want %s: %s", errObj["code"], tc.wantCode, body)
			}
		})
	}
}

func TestFactoryJob_AssetNotPreprocessedAndAutoPreprocess(t *testing.T) {
	w := newTestWorker(t, Options{})
	uploaded, err := w.assets.Upload("humanoid.glb", bytes.NewReader(humanoidBytes(t)))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	body := map[string]any{"assetId": uploaded.ID, "prompt": "An object walks forward."}
	code, out, raw := w.doJSON(t, http.MethodPost, "/api/unimate/jobs", body)
	if code != http.StatusConflict {
		t.Fatalf("POST на неразмеченный актив: %d, want 409: %s", code, raw)
	}
	errObj, _ := out["error"].(map[string]any)
	if errObj["code"] != "asset_not_preprocessed" {
		t.Fatalf("code=%v, want asset_not_preprocessed", errObj["code"])
	}

	body["autoPreprocess"] = true
	code, out, raw = w.doJSON(t, http.MethodPost, "/api/unimate/jobs", body)
	if code != http.StatusAccepted {
		t.Fatalf("autoPreprocess POST: %d, want 202: %s", code, raw)
	}
	id, _ := out["id"].(string)
	done := w.waitJob(t, id, "done")
	if done["artifacts"] == nil {
		t.Fatalf("autoPreprocess не создал артефакты: %v", done)
	}
	cur, _ := w.assets.Get(uploaded.ID)
	if cur.Status != AssetPreprocessed {
		t.Fatalf("актив после autoPreprocess status=%q", cur.Status)
	}
}

func TestFactoryJob_QueueFullIs409(t *testing.T) {
	w := newTestWorkerWithLimit(t, Options{MockDelay: 80 * time.Millisecond, MockSteps: 4}, 1)
	asset := w.uploadAndPreprocess(t, "humanoid.glb", humanoidBytes(t))
	body := map[string]any{"assetId": asset.ID, "prompt": "An object walks forward."}
	code, first, raw := w.doJSON(t, http.MethodPost, "/api/unimate/jobs", body)
	if code != http.StatusAccepted {
		t.Fatalf("first job: %d %s", code, raw)
	}
	firstID, _ := first["id"].(string)
	code, out, raw := w.doJSON(t, http.MethodPost, "/api/unimate/jobs", body)
	if code != http.StatusConflict {
		t.Fatalf("second job при limit=1: %d, want 409: %s", code, raw)
	}
	errObj, _ := out["error"].(map[string]any)
	if errObj["code"] != "queue_full" {
		t.Fatalf("code=%v, want queue_full: %s", errObj["code"], raw)
	}
	if id, _ := out["id"].(string); id != "" {
		t.Fatalf("отказ очереди вернул id задания: %v", out["id"])
	}
	// Дожидаемся первого, чтобы горутина не жила после теста.
	w.waitJob(t, firstID, "done")
}

func TestFactoryJob_CardCarriesAssetID(t *testing.T) {
	// JobView кладёт assetId, по которому удаление
	// в AssetsHandler находит активное задание.
	w := newTestWorker(t, Options{MockDelay: 5 * time.Millisecond, MockSteps: 2})
	asset := w.uploadAndPreprocess(t, "humanoid.glb", humanoidBytes(t))
	code, out, raw := w.doJSON(t, http.MethodPost, "/api/unimate/jobs", map[string]any{
		"assetId": asset.ID, "prompt": "An object runs forward.",
	})
	if code != http.StatusAccepted {
		t.Fatalf("POST: %d %s", code, raw)
	}
	id, _ := out["id"].(string)
	_, card, _ := w.doJSON(t, http.MethodGet, "/api/unimate/jobs/"+id, nil)
	if card["assetId"] != asset.ID {
		t.Fatalf("assetId в карточке: %v", card["assetId"])
	}
	w.waitJob(t, id, "done")
}
