package unimate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testHTTPEngine(t *testing.T, h http.HandlerFunc) (*httpEngine, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	spec := EngineSpec{
		ID: "fake", Kind: KindMotion, Protocol: ProtocolHTTPJSON,
		Endpoint: srv.URL, CancelGenerating: true, TimeoutSec: 30,
		Models: []ModelSpec{{ID: "m", VRAMEstimateMB: 100, Formats: []string{"glb", "fbx", "png"}, Default: true}},
	}
	return newHTTPEngine(spec, Options{HTTPClient: srv.Client(), MockSteps: 1, MockDelay: time.Millisecond}), srv
}

func baseEngineRequest(t *testing.T, outDir string) Request {
	t.Helper()
	return Request{
		JobID: "job-1", Model: "m", AssetID: "asset-1", AssetDir: t.TempDir(),
		AssetName: "humanoid", Prompt: "An object walks forward.", Format: "glb",
		NumRepetitions: 1, OutputDir: outDir, Params: map[string]any{"seed": 42},
	}
}

func TestHTTPEngine_NDJSONProgressDoneAndSizeFromDisk(t *testing.T) {
	outDir := t.TempDir()
	var sawPayload map[string]any
	eng, _ := testHTTPEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/generate" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&sawPayload)
		dir, _ := sawPayload["outputDir"].(string)
		_ = os.WriteFile(filepath.Join(dir, "humanoid-walks-forward.glb"), bytes.Repeat([]byte{7}, 123), 0o644)
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"event":"progress","stage":"sampling","percent":30}`)
		fmt.Fprintln(w, `{"event":"progress","stage":"animating","percent":85}`)
		fmt.Fprintln(w, `{"event":"done","artifacts":[{"name":"humanoid-walks-forward.glb","format":"glb","bytes":999999}]}`)
	})
	var progresses []int
	var stages []string
	arts, err := eng.Generate(context.Background(), baseEngineRequest(t, outDir), func(p int, stage string) {
		progresses = append(progresses, p)
		stages = append(stages, stage)
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(progresses) != 2 || progresses[1] != 85 || stages[1] != "animating" {
		t.Fatalf("прогресс не дошёл: %v %v", progresses, stages)
	}
	if len(arts) != 1 {
		t.Fatalf("артефактов %d, want 1", len(arts))
	}
	if arts[0].Size != 123 {
		t.Fatalf("размер %d, want 123 (с диска, а не 999999 из ответа)", arts[0].Size)
	}
	if arts[0].Name != "humanoid-walks-forward.glb" || arts[0].Format != "glb" {
		t.Fatalf("артефакт: %+v", arts[0])
	}
	// outputDir — каталог задания; params должен нести исходные поля.
	if sawPayload["outputDir"] != outDir {
		t.Errorf("outputDir на движке = %v, want %s", sawPayload["outputDir"], outDir)
	}
	if sawPayload["assetName"] != "humanoid" || sawPayload["model"] != "m" {
		t.Errorf("payload: %v", sawPayload)
	}
	params, _ := sawPayload["params"].(map[string]any)
	if params["numRepetitions"] != float64(1) || params["format"] != "glb" {
		t.Errorf("params: %v", params)
	}
}

func TestHTTPEngine_SingleObjectWithoutEventName(t *testing.T) {
	outDir := t.TempDir()
	eng, _ := testHTTPEngine(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		dir, _ := body["outputDir"].(string)
		_ = os.WriteFile(filepath.Join(dir, "one.fbx"), []byte("fbx"), 0o644)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"artifacts":[{"name":"one.fbx","format":"fbx"}]}`)
	})
	arts, err := eng.Generate(context.Background(), baseEngineRequest(t, outDir), func(int, string) {})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(arts) != 1 || arts[0].Name != "one.fbx" || arts[0].Format != "fbx" || arts[0].Size != 3 {
		t.Fatalf("артефакты: %+v", arts)
	}
}

func TestHTTPEngine_ErrorEventAndStreamFailures(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{"nested error cuda_oom", `{"event":"error","error":{"code":"cuda_oom","message":"CUDA out of memory"}}`, "cuda_oom"},
		{"flat error", `{"event":"error","code":"export_failed","message":"boom"}`, "export_failed"},
		{"closed without done", `{"event":"progress","percent":10,"stage":"sampling"}`, "no_done"},
		{"done without artifacts", `{"event":"done","artifacts":[]}`, "no_artifacts"},
		{"done with missing file", `{"event":"done","artifacts":[{"name":"missing.glb","format":"glb"}]}`, "no_artifact"},
		{"path traversal", `{"event":"done","artifacts":[{"name":"../evil.glb","format":"glb"}]}`, "bad_artifact"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, _ := testHTTPEngine(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				fmt.Fprintln(w, tc.body)
			})
			_, err := eng.Generate(context.Background(), baseEngineRequest(t, t.TempDir()), func(int, string) {})
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			var ee *EngineError
			if !errors.As(err, &ee) {
				t.Fatalf("ошибка %T (%v), ожидался *EngineError", err, err)
			}
			if ee.Code() != tc.wantCode {
				t.Fatalf("code=%q, want %q (%v)", ee.Code(), tc.wantCode, err)
			}
		})
	}
}

func TestHTTPEngine_HTTPErrorBodyCode(t *testing.T) {
	eng, _ := testHTTPEngine(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"cuda_oom","message":"CUDA out of memory"}}`))
	})
	_, err := eng.Generate(context.Background(), baseEngineRequest(t, t.TempDir()), func(int, string) {})
	var ee *EngineError
	if !errors.As(err, &ee) || ee.Code() != "cuda_oom" {
		t.Fatalf("ошибка %v, ожидался cuda_oom", err)
	}
}

func TestHTTPEngine_PreprocessAndLifecycle(t *testing.T) {
	var gotPath, gotToken string
	var gotPayload map[string]any
	eng, _ := testHTTPEngine(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotToken = r.URL.Path, r.Header.Get("X-API-Token")
		switch r.URL.Path {
		case "/preprocess":
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","summary":{"n_joints":20}}`))
		case "/load":
			http.Error(w, "lazy", http.StatusNotImplemented)
		default:
			http.NotFound(w, r)
		}
	})
	assetDir := t.TempDir()
	err := eng.Preprocess(context.Background(), PreprocessRequest{
		AssetDir: assetDir, AssetName: "humanoid", InputPath: "/tmp/upload.glb",
		Annotation: map[string]any{"format": "x"}, FaceR: "R", FaceL: "L", NoReview: false,
	})
	if err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if gotPath != "/preprocess" {
		t.Fatalf("path=%q", gotPath)
	}
	if gotPayload["assetDir"] != assetDir || gotPayload["assetName"] != "humanoid" ||
		gotPayload["noReview"] != false || gotPayload["faceR"] != "R" {
		t.Fatalf("preprocess payload: %v", gotPayload)
	}
	if _, ok := gotPayload["annotation"]; !ok {
		t.Error("annotation не ушёл на движок")
	}
	if err := eng.Load(context.Background(), "m"); !errors.Is(err, ErrLifecycleUnsupported) {
		t.Fatalf("Load err=%v, want ErrLifecycleUnsupported", err)
	}
	_ = gotToken
}

func TestHTTPEngine_PreprocessErrorBody(t *testing.T) {
	eng, _ := testHTTPEngine(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"preprocess_failed","message":"bad rig"}}`))
	})
	err := eng.Preprocess(context.Background(), PreprocessRequest{AssetDir: t.TempDir(), AssetName: "x"})
	var ee *EngineError
	if !errors.As(err, &ee) || ee.Code() != "preprocess_failed" || !strings.Contains(ee.Message, "bad rig") {
		t.Fatalf("ошибка %v, ожидался preprocess_failed/bad rig", err)
	}
}

func TestHTTPEngine_TokenSent(t *testing.T) {
	t.Setenv("UNIMATE_TEST_ENGINE_TOKEN", "secret-1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Token") != "secret-1" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()
	spec := EngineSpec{ID: "fake", Kind: KindMotion, Protocol: ProtocolHTTPJSON, Endpoint: srv.URL,
		TokenEnv: "UNIMATE_TEST_ENGINE_TOKEN",
		Models:   []ModelSpec{{ID: "m", VRAMEstimateMB: 100, Formats: []string{"glb"}}}}
	eng := newHTTPEngine(spec, Options{HTTPClient: srv.Client()})
	if err := eng.Health(context.Background()); err != nil {
		t.Fatalf("Health с токеном: %v", err)
	}
}
