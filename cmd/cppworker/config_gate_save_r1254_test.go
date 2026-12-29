package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

// loadDefaultsPayloadR1254 — ровно те load-affecting поля, которые WebUI
// saveBackendOptions отправляет на каждом сохранении формы. Значения берём
// из текущего конфига: так воспроизводится «сохранил только галочки MoE/MTP,
// а ушли все дефолты».
func loadDefaultsPayloadR1254(cfg *cppbackend.Config) map[string]interface{} {
	raw, err := json.Marshal(cfg)
	if err != nil {
		panic(err)
	}
	var all map[string]interface{}
	if err := json.Unmarshal(raw, &all); err != nil {
		panic(err)
	}
	keys := []string{
		"defaultCtxSize", "defaultBatchSize", "defaultGpuLayers",
		"defaultFlashAttnType", "defaultNuma", "defaultUseMmap",
		"defaultUseMlock", "defaultNThreads", "defaultNParallel",
		"defaultRmsNormEps", "autoGpuDistribution", "tensorSplitStrategy",
		"defaultMainGpu", "defaultNoMemoryMap", "defaultTensorSplit",
		"defaultSplitMode", "defaultKvCacheType", "defaultNoKvOffload",
		"defaultRopeFreqBase", "defaultRopeFreqScale",
		"defaultRopeScalingType", "defaultRopeScalingFactor",
		"defaultYarnExtFactor", "defaultYarnAttnFactor",
		"defaultYarnBetaFast", "defaultYarnBetaSlow",
	}
	out := make(map[string]interface{}, len(keys)+4)
	for _, k := range keys {
		out[k] = all[k]
	}
	return out
}

func prepareConfigSaveR1254(t *testing.T) *cppbackend.Config {
	t.Helper()
	prevCfg := currentConfig
	prevBackend := backend
	cfg := cppbackend.DefaultConfig()
	cfg.ModelsDir = filepath.Join(t.TempDir(), "models")
	cfg.Host = "127.0.0.1"
	cfg.Port = 18091
	currentConfig = &cfg
	backend = &cppbackend.Backend{}
	t.Cleanup(func() {
		currentConfig = prevCfg
		backend = prevBackend
	})
	t.Setenv("CPPWORKER_CONFIG_DIR", t.TempDir())
	return currentConfig
}

func putConfigUpdateR1254(t *testing.T, payload map[string]interface{}) map[string]interface{} {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/cppworker/config/update",
		strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	handleCppWorkerUpdateConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad response JSON: %v body=%s", err, rec.Body.String())
	}
	return resp
}

// TestR1254_FeatureGateSaveDoesNotReloadUnchangedDefaults — живой дефект:
// переключение MoE/MTP гейтов приводило к reload загруженной модели с
// DefaultCtxSize/BatchSize/FlashAttnType вместо её фактических параметров.
// Если все default* в PUT равны текущему конфигу, reload не нужен.
func TestR1254_FeatureGateSaveDoesNotReloadUnchangedDefaults(t *testing.T) {
	cfg := prepareConfigSaveR1254(t)
	payload := loadDefaultsPayloadR1254(cfg)
	payload["enableMoECache"] = !cfg.EnableMoECache
	payload["enableNCPUMoe"] = !cfg.EnableNCPUMoe
	payload["enableMTP"] = !cfg.EnableMTP
	payload["operatorLoadShadow"] = !cfg.OperatorLoadShadow

	resp := putConfigUpdateR1254(t, payload)

	needed, ok := resp["reload_needed"].(bool)
	if !ok {
		t.Fatalf("response has no reload_needed: %v", resp)
	}
	if needed {
		t.Fatalf("feature-gate-only save требует reload: reload_needed=true, started=%v", resp["reload_started"])
	}
	if started, _ := resp["reload_started"].([]interface{}); len(started) != 0 {
		t.Fatalf("feature-gate-only save запустил reload: %v", resp["reload_started"])
	}
	if cfg.EnableMTP != payload["enableMTP"].(bool) {
		t.Fatal("feature gate не применился к currentConfig")
	}
}

// TestR1254_ChangedDefaultStillRequiresReload — реальное изменение default*
// по-прежнему должно требовать reload (без него новые defaults не попадут в
// уже загруженную модель).
func TestR1254_ChangedDefaultStillRequiresReload(t *testing.T) {
	cfg := prepareConfigSaveR1254(t)
	payload := loadDefaultsPayloadR1254(cfg)
	wantCtx := cfg.DefaultCtxSize + 1024
	payload["defaultCtxSize"] = wantCtx

	resp := putConfigUpdateR1254(t, payload)

	needed, ok := resp["reload_needed"].(bool)
	if !ok {
		t.Fatalf("response has no reload_needed: %v", resp)
	}
	if !needed {
		t.Fatalf("изменение defaultCtxSize не требует reload: %v", resp)
	}
	if cfg.DefaultCtxSize != wantCtx {
		t.Fatalf("defaultCtxSize=%d, want %d", cfg.DefaultCtxSize, wantCtx)
	}
}
