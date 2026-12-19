// numa_profile_r924_test.go — R924: legacy /api/models/load обязан применять
// NUMA из профиля модели, если запрос его не задал.
package main

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR924_LegacyLoadNUMAFromProfileAndRequest(t *testing.T) {
	seed := loadProfileSeedR364{Numa: boolPtrR364(true)}

	got := resolveLoadParamsR364(loadModelRequest{}, seed, loadDefaultsR364{Numa: false})
	if !got.Numa {
		t.Fatalf("numa из профиля не попал в параметры legacy-загрузки: %+v", got)
	}

	got = resolveLoadParamsR364(loadModelRequest{NUMA: boolPtrR364(false)}, seed, loadDefaultsR364{Numa: false})
	if got.Numa {
		t.Fatalf("явный numa=false обязан победить профиль: %+v", got)
	}

	got = resolveLoadParamsR364(loadModelRequest{}, loadProfileSeedR364{}, loadDefaultsR364{Numa: true})
	if !got.Numa {
		t.Fatalf("без профиля и запроса обязан действовать env-дефолт NUMA: %+v", got)
	}
}

func TestR924_ReadProfileSeedsNUMA(t *testing.T) {
	oldSyncer := profileSyncer
	defer func() { profileSyncer = oldSyncer }()
	profileSyncer = &profileSyncerT{cache: map[string]types.LlamaCppModelProfile{
		"m": {NUMA: boolPtrR364(true)},
	}}

	got := readProfileForLoadR364("m", "")
	if got == nil {
		t.Fatal("профиль модели не найден")
	}
	if got.Seed.Numa == nil || !*got.Seed.Numa {
		t.Fatalf("NUMA профиля потерян в seed: %+v", got.Seed)
	}
}
