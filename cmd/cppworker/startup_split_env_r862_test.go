// startup_split_env_r862_test.go — R862 (2026-12-07).
//
// РЕГРЕСС на живой дефект: `CPPWORKER_SPLIT_MODE` из env печатался в логе как
// применённый («applied CPPWORKER_SPLIT_MODE from env mode=1»), но в
// `/api/v1/cppworker/config` оставался `defaultSplitMode: 0` из
// `cppworker-defaults.json`.
//
// ПРИЧИНА. `applyEnvOverrides` снимал копию конфига ДО вызова
// `applyLayoutEnvOverrides` (тот пишет прямо в *cfgPtr), а в конце записывал
// обратно СВОЮ УСТАРЕВШУЮ копию — env-значения tensor_split/split_mode/main_gpu
// молча терялись.
//
// ПОСЛЕДСТВИЕ. split_mode=0 (NONE): llama.cpp оставляет из списка устройств
// только main_gpu, поэтому RPC-узел отбрасывался. В логе загрузки было
// «RPC: устройств в раскладке 2», «список устройств передан (устройств 2)», а
// все слои — на CUDA0 и предупреждение «раскладка НЕ применилась: узлы
// переданы, а RPC-устройств в загрузке нет». Живая проверка RPC-раскладки на
// одном хосте (мастер + rpc-server) воспроизвела это 1:1.
package main

import (
	"testing"

	"go.uber.org/zap"

	"ollama-loadbalancer/internal/cppbackend"
)

// TestR862_ApplyEnvOverrides_KeepsSplitModeFromEnv — значение из env обязано
// пережить applyEnvOverrides целиком, а не только первую половину.
func TestR862_ApplyEnvOverrides_KeepsSplitModeFromEnv(t *testing.T) {
	t.Setenv("CPPWORKER_SPLIT_MODE", "2")
	cfg := cppbackend.DefaultConfig()
	cfg.ModelsDir = t.TempDir()
	cfg.DefaultSplitMode = 0 // как в cppworker-defaults.json

	applyEnvOverrides(&cfg, zap.NewNop().Sugar())

	if cfg.DefaultSplitMode != 2 {
		t.Fatalf("defaultSplitMode = %d после applyEnvOverrides, want 2 (env CPPWORKER_SPLIT_MODE=2 "+
			"затёрт копией конфига — с split_mode=0 llama.cpp отбрасывает RPC-устройства)", cfg.DefaultSplitMode)
	}
}

// TestR862_ApplyEnvOverrides_KeepsTensorSplitFromEnv — та же ошибка для
// пропорций: без них авто-распределение по RPC-устройствам тоже теряется.
func TestR862_ApplyEnvOverrides_KeepsTensorSplitFromEnv(t *testing.T) {
	t.Setenv("CPPWORKER_TENSOR_SPLIT", "0.7,0.3")
	cfg := cppbackend.DefaultConfig()
	cfg.ModelsDir = t.TempDir()
	cfg.DefaultTensorSplit = nil

	applyEnvOverrides(&cfg, zap.NewNop().Sugar())

	if len(cfg.DefaultTensorSplit) != 2 || cfg.DefaultTensorSplit[0] != 0.7 || cfg.DefaultTensorSplit[1] != 0.3 {
		t.Fatalf("defaultTensorSplit = %v после applyEnvOverrides, want [0.7 0.3]", cfg.DefaultTensorSplit)
	}
}
