package balancer

import (
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// TestR906_AutoTuneDoesNotTouchFixedGPULayers — профиль с конкретным
// numGpuLayers: AutoTune не даёт слоёную рекомендацию и не применят её.
func TestR906_AutoTuneDoesNotTouchFixedGPULayers(t *testing.T) {
	info := &ModelProfileInfo{
		Name:                 "qwen4",
		Architecture:         "qwen4exp",
		NLayers:              40,
		NEmbd:                4096,
		NKvHeads:             4,
		HeadDimK:             128,
		SizeBytes:            8 << 30,
		CurrentContextLength: 8192,
		CurrentKVCacheType:   "q8_0",
		CurrentNumGPULayers:  10,
		FreeVRAMBytes:        30 << 30,
		TotalVRAMBytes:       32 << 30,
		AutoTuneEnabled:      true,
	}
	free := analyzeLoadedModel(info)
	if free == nil {
		t.Fatal("analyzeLoadedModel вернул nil")
	}
	foundLayerRec := false
	for _, rec := range free.Recommendations {
		if rec.Category == "layers" {
			foundLayerRec = true
		}
	}
	if !foundLayerRec {
		t.Fatalf("контрольный случай: AutoTune обязан был предложить layers, получено %+v", free.Recommendations)
	}

	info.GPULayersFixed = true
	fixed := analyzeLoadedModel(info)
	if fixed == nil {
		t.Fatal("analyzeLoadedModel вернул nil для fixed")
	}
	for _, rec := range fixed.Recommendations {
		if rec.Category == "layers" {
			t.Fatalf("fixed GPU layers получили AutoTune-рекомендацию: %+v", rec)
		}
	}
}

// TestR906_PinnedGPULayersWarningOnNewLoad — при загрузке новой модели есть
// уведомление, если другая загруженная модель имеет жёстко заданные GPU-слои.
func TestR906_PinnedGPULayersWarningOnNewLoad(t *testing.T) {
	p := gateTestProxyR700(t, 100000, 1024)
	p.ReplaceModelProfiles(map[string]types.LlamaCppModelProfile{
		gateTestModelR700: {NumGPULayers: 12, Pinned: true},
	})
	fixed := p.fixedGPULayersLoadedR906("Qwen4-35B")
	if len(fixed) != 1 || !strings.Contains(fixed[0], gateTestModelR700) {
		t.Fatalf("fixed loaded models = %v, want %s", fixed, gateTestModelR700)
	}

	_, ch := p.EventBus().Subscribe()
	p.warnPinnedGPULayersOnLoadR906(gateTestBackendR700, "Qwen4-35B")
	select {
	case ev := <-ch:
		if ev.Type != types.EventNotification || ev.Severity != types.SeverityWarning {
			t.Fatalf("неожиданное событие: %+v", ev)
		}
		if ev.Data["event_kind"] != "gpu_layers_pinned" {
			t.Fatalf("event_kind = %v, want gpu_layers_pinned", ev.Data["event_kind"])
		}
		if !strings.Contains(ev.Message, gateTestModelR700) || !strings.Contains(ev.Message, "GPU-слои") {
			t.Fatalf("сообщение без модели/слоёв: %q", ev.Message)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("уведомление о фиксированных GPU-слоях не опубликовано")
	}

	// Повторная попытка с тем же набором не спамит.
	p.warnPinnedGPULayersOnLoadR906(gateTestBackendR700, "Qwen4-35B")
	select {
	case ev := <-ch:
		t.Fatalf("повторное уведомление не дедуплицировано: %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}
}

// TestR906_NoWarningWithoutFixedGPULayers — AUTO/пустой профиль не считается
// жёсткой фиксацией и не создаёт ложное предупреждение.
func TestR906_NoWarningWithoutFixedGPULayers(t *testing.T) {
	p := gateTestProxyR700(t, 100000, 1024)
	p.ReplaceModelProfiles(map[string]types.LlamaCppModelProfile{
		gateTestModelR700: {NumGPULayers: -2, Pinned: true},
	})
	if fixed := p.fixedGPULayersLoadedR906("Qwen4-35B"); len(fixed) != 0 {
		t.Fatalf("AUTO-профиль ошибочно считается фиксированным: %v", fixed)
	}
}
