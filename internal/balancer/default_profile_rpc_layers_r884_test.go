// default_profile_rpc_layers_r884_test.go — R884 (2026-12-12).
//
// ЖИВОЙ ДЕФЕКТ. defaultModelProfile.numGpuLayers=30 применялся к модели без
// своего профиля и уезжал в загрузку как явное намерение. С активной
// раскладкой это дало 30/64 слоёв: 17 локально, 13 на доноре, 35 на CPU, хотя
// memfit с бюджетом мастер+донор помещает модель целиком. Провенанс в
// /api/v1/cluster прямо указывал source=default_profile, value=30.
//
// Правило: при активной раскладке и НЕзаданных слоях запроса/профиля модели
// положительное число из default-профиля заменяется на -2 (AUTO), чтобы число
// выбрал memfit. Профиль модели и явный запрос не переписываются.
package balancer

import (
	"os"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR884_DefaultProfileStaticLayersBecomesAutoWithRPC(t *testing.T) {
	dp := types.LlamaCppModelProfile{ContextLength: 32768, NumGPULayers: 30}
	got, pinned := defaultProfileForLoadR884(dp, nil, true)

	if got.NumGPULayers != autoGPULayersR884 {
		t.Errorf("defaultProfileForLoadR884: numGpuLayers = %d, want %d (AUTO): "+
			"статический дефолт не должен ограничивать раскладку с донором",
			got.NumGPULayers, autoGPULayersR884)
	}
	if pinned != 30 {
		t.Errorf("pinned = %d, want 30: значение из конфига обязано попасть в лог", pinned)
	}

	// Через настоящее правило подстановки: в запрос должен уехать AUTO, а не 30.
	var req ModelOpRequest
	applyProfileLoadParams(&req, got)
	if req.GPULayers == nil || *req.GPULayers != autoGPULayersR884 {
		t.Fatalf("req.GPULayers = %v, want %d: воркер должен получить AUTO",
			req.GPULayers, autoGPULayersR884)
	}
}

func TestR884_ExplicitLayersWinOverDefaultProfile(t *testing.T) {
	// Явные слои (запрос/профиль модели) — намерение оператора. default-профиль
	// и так не перебивает их (applyProfileLoadParams заполняет только пустое).
	explicit := 20
	dp := types.LlamaCppModelProfile{ContextLength: 32768, NumGPULayers: 30}
	got, pinned := defaultProfileForLoadR884(dp, &explicit, true)
	if got.NumGPULayers != 30 || pinned != 0 {
		t.Errorf("явные 20 слоёв не должны переписываться: got=%d pinned=%d",
			got.NumGPULayers, pinned)
	}

	var req ModelOpRequest
	req.GPULayers = &explicit
	applyProfileLoadParams(&req, got)
	if req.GPULayers == nil || *req.GPULayers != 20 {
		t.Errorf("req.GPULayers = %v, want 20 (явное намерение главнее)", req.GPULayers)
	}
}

func TestR884_NoRPCKeepsLocalDefault(t *testing.T) {
	// Без раскладки дефолт «30 локальных слоёв» — законный локальный подбор;
	// правило R884 не должно его трогать.
	dp := types.LlamaCppModelProfile{ContextLength: 32768, NumGPULayers: 30}
	got, pinned := defaultProfileForLoadR884(dp, nil, false)
	if got.NumGPULayers != 30 || pinned != 0 {
		t.Errorf("без раскладки дефолт изменён: got=%d pinned=%d", got.NumGPULayers, pinned)
	}
}

func TestR884_NonPositiveDefaultsUntouched(t *testing.T) {
	// 0 = не задано, -1 = все слои, -2 = AUTO: ограничением раскладки они не
	// являются, переписывать нечего.
	for _, layers := range []int{0, -1, -2} {
		dp := types.LlamaCppModelProfile{ContextLength: 32768, NumGPULayers: layers}
		got, pinned := defaultProfileForLoadR884(dp, nil, true)
		if got.NumGPULayers != layers || pinned != 0 {
			t.Errorf("numGpuLayers=%d изменён: got=%d pinned=%d", layers, got.NumGPULayers, pinned)
		}
	}
}

// TestR884_CallSiteUsesHelper — сторож: правило обязано применяться в
// executeLlamaCppLoadOnce, иначе helper есть, а дефект жив. Тест читает
// исходник, как соседние сторожа проекта (R404/R320).
func TestR884_CallSiteUsesHelper(t *testing.T) {
	const marker = "defaultProfileForLoadR884(dp, req.GPULayers"
	src, err := os.ReadFile("model_management_llamacpp.go")
	if err != nil {
		t.Fatalf("read model_management_llamacpp.go: %v", err)
	}
	if !strings.Contains(string(src), marker) {
		t.Fatalf("в model_management_llamacpp.go нет вызова %q: "+
			"default-профиль снова сможет прошить статическое число слоёв", marker)
	}
}
