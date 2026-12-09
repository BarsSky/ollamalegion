// advanced_diff_r862_test.go — R862 (2026-12-07).
//
// Сравнение параметров загрузки: меняется ли advanced и надо ли из-за него
// перезагружать модель.
//
// ЗАЧЕМ. handleReloadModel отвечает `already_loaded`, если sameLoadOptions
// считает параметры прежними. Пока advanced не входил в сравнение, «Применить
// профиль» с другими n_ubatch/load_mode возвращал already_loaded — профиль
// сохранён, инстанс работает по-старому. Обратная ошибка тоже плоха: если
// сравнивать «сырые» указатели, каждый reload без advanced (preflight, рост
// окна) выгружал бы модель без причины.
package main

import (
	"strings"
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/types"
)

func r862Int(v int) *int       { return &v }
func r862Str(v string) *string { return &v }

func advancedDiffs(info *types.LlamaAdvanced, opts *types.LlamaAdvanced) []string {
	return loadOptionDiffs(
		cppbackend.ModelInfo{State: cppbackend.StateLoaded, Advanced: info},
		cppbackend.LoadModelOpts{Advanced: opts},
	)
}

func hasAdvancedDiff(diffs []string) bool {
	for _, d := range diffs {
		if strings.HasPrefix(d, "advanced ") {
			return true
		}
	}
	return false
}

// TestR862_LoadOptionDiffs_AdvancedChangeTriggersReload — изменили advanced →
// это видно как разница параметров.
func TestR862_LoadOptionDiffs_AdvancedChangeTriggersReload(t *testing.T) {
	cur := &types.LlamaAdvanced{NUbatch: r862Int(256)}
	next := &types.LlamaAdvanced{NUbatch: r862Int(512)}
	diffs := advancedDiffs(cur, next)
	if !hasAdvancedDiff(diffs) {
		t.Fatalf("изменение n_ubatch 256→512 не попало в diffs: %v", diffs)
	}
}

// TestR862_LoadOptionDiffs_AdvancedSameNoReload — те же значения (в т.ч. копия)
// не тянут перезагрузку.
func TestR862_LoadOptionDiffs_AdvancedSameNoReload(t *testing.T) {
	cur := &types.LlamaAdvanced{NUbatch: r862Int(256), LoadMode: r862Str("mmap")}
	same := &types.LlamaAdvanced{NUbatch: r862Int(256), LoadMode: r862Str("mmap")}
	if diffs := advancedDiffs(cur, same); hasAdvancedDiff(diffs) {
		t.Fatalf("одинаковые advanced дали diff: %v", diffs)
	}
	// Копия через Clone — тоже «те же».
	if diffs := advancedDiffs(cur, cur.Clone()); hasAdvancedDiff(diffs) {
		t.Fatalf("Clone() дал diff: %v", diffs)
	}
}

// TestR862_LoadOptionDiffs_NilAndEmptyEqual — nil и {} означают «дефолты
// llama.cpp», а не «изменение»: иначе reload без advanced сбрасывал бы модель.
func TestR862_LoadOptionDiffs_NilAndEmptyEqual(t *testing.T) {
	if diffs := advancedDiffs(nil, nil); hasAdvancedDiff(diffs) {
		t.Fatalf("nil vs nil дал diff: %v", diffs)
	}
	if diffs := advancedDiffs(nil, &types.LlamaAdvanced{}); hasAdvancedDiff(diffs) {
		t.Fatalf("nil vs {} дал diff: %v", diffs)
	}
	if diffs := advancedDiffs(&types.LlamaAdvanced{}, nil); hasAdvancedDiff(diffs) {
		t.Fatalf("{} vs nil дал diff: %v", diffs)
	}
}

// TestR862_LoadOptionDiffs_ClearTriggersReload — явное {} (снять настройки)
// против заданных в инстансе — разница, значит reload нужен.
func TestR862_LoadOptionDiffs_ClearTriggersReload(t *testing.T) {
	cur := &types.LlamaAdvanced{NUbatch: r862Int(256)}
	if diffs := advancedDiffs(cur, &types.LlamaAdvanced{}); !hasAdvancedDiff(diffs) {
		t.Fatalf("снятие advanced не попало в diffs: %v", diffs)
	}
}
