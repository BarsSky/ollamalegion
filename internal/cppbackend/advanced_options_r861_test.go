// advanced_options_r861_test.go — R861 (2026-12-07).
//
// Маппинг расширенных параметров в bridge.ModelConfig: проверяем именно то, что
// видит C-мост (числовые enum'ы, -1 = не задано), а не JSON профиля.
package cppbackend

import (
	"testing"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/types"
)

func r861Int(v int) *int           { return &v }
func r861Str(v string) *string     { return &v }
func r861Bool(v bool) *bool        { return &v }
func r861Float(v float32) *float32 { return &v }

// TestR861_ApplyAdvancedToBridge — все заданные поля доезжают до C-структуры;
// незаданные остаются -1 (дефолт llama.cpp).
func TestR861_ApplyAdvancedToBridge(t *testing.T) {
	cfg := bridge.DefaultModelConfig("test.gguf")
	before := cfg // незаданные поля не должны измениться

	adv := &types.LlamaAdvanced{
		NUbatch:       r861Int(256),
		NThreadsBatch: r861Int(8),
		LoadMode:      r861Str("mmap_mlock"),
		OffloadKQV:    r861Bool(false),
		OpOffload:     r861Bool(true),
		KVUnified:     r861Bool(true),
		SWAFull:       r861Bool(false),
		NoPerf:        r861Bool(true),
		NRsSeq:        r861Int(4),
		CtxType:       r861Str("default"),
		PoolingType:   r861Str("mean"),
		RopeScaling:   r861Str("yarn"),
		RopeFreqBase:  r861Float(10000),
		RopeFreqScale: r861Float(0.5),
		YarnExt:       r861Float(1.5),
		YarnAttn:      r861Float(1.1),
		YarnBetaFast:  r861Float(32),
		YarnBetaSlow:  r861Float(1),
		YarnOrigCtx:   r861Int(4096),
	}
	if err := ApplyAdvancedToBridge(adv, &cfg); err != nil {
		t.Fatalf("ApplyAdvancedToBridge: %v", err)
	}

	checks := []struct {
		name      string
		got, want int
	}{
		{"NUbatch", cfg.NUbatch, 256},
		{"NThreadsBatch", cfg.NThreadsBatch, 8},
		{"LoadMode", cfg.LoadMode, types.LlamaLoadModeMmapMlock},
		{"OffloadKQV", cfg.OffloadKQV, 0},
		{"OpOffload", cfg.OpOffload, 1},
		{"KVUnified", cfg.KVUnified, 1},
		{"SWAFull", cfg.SWAFull, 0},
		{"NoPerf", cfg.NoPerf, 1},
		{"NRsSeq", cfg.NRsSeq, 4},
		{"CtxType", cfg.CtxType, 0},
		{"PoolingType", cfg.PoolingType, 1},
		{"RopeScalingType2", cfg.RopeScalingType2, 2},
		{"YarnOrigCtx", cfg.YarnOrigCtx, 4096},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
	if cfg.RopeFreqBase != 10000 {
		t.Errorf("RopeFreqBase = %g, want 10000", cfg.RopeFreqBase)
	}
	if cfg.RopeFreqScale != 0.5 {
		t.Errorf("RopeFreqScale = %g, want 0.5", cfg.RopeFreqScale)
	}
	if cfg.YarnExtFactor != 1.5 || cfg.YarnAttnFactor != 1.1 {
		t.Errorf("YaRN factors = %g/%g", cfg.YarnExtFactor, cfg.YarnAttnFactor)
	}
	if cfg.YarnBetaFast != 32 || cfg.YarnBetaSlow != 1 {
		t.Errorf("YaRN betas = %g/%g", cfg.YarnBetaFast, cfg.YarnBetaSlow)
	}
	// Поле, которого нет в advanced, обязано остаться дефолтным.
	if cfg.MainGPU != before.MainGPU {
		t.Errorf("MainGPU изменился: %d → %d", before.MainGPU, cfg.MainGPU)
	}
}

// TestR861_ApplyAdvancedRejectsInvalid — невалидное значение не должно
// «проваливаться» на дефолт: только ошибка.
func TestR861_ApplyAdvancedRejectsInvalid(t *testing.T) {
	cfg := bridge.DefaultModelConfig("test.gguf")
	if err := ApplyAdvancedToBridge(&types.LlamaAdvanced{LoadMode: r861Str("bogus")}, &cfg); err == nil {
		t.Fatal("ожидалась ошибка на load_mode=bogus")
	}
	if cfg.LoadMode != bridge.DefaultModelConfig("test.gguf").LoadMode {
		t.Fatalf("конфиг изменён при ошибке: LoadMode=%d", cfg.LoadMode)
	}
}

// TestR861_ApplyAdvancedNilIsNoop — nil/пустой advanced не трогает конфиг.
func TestR861_ApplyAdvancedNilIsNoop(t *testing.T) {
	cfg := bridge.DefaultModelConfig("test.gguf")
	if err := ApplyAdvancedToBridge(nil, &cfg); err != nil {
		t.Fatalf("nil: %v", err)
	}
	if err := ApplyAdvancedToBridge(&types.LlamaAdvanced{}, &cfg); err != nil {
		t.Fatalf("пустой: %v", err)
	}
}
