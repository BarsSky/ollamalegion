// reload_report_r815_test.go — R815 (2026-11-30): отчёт о reload берётся по
// ФАКТУ загрузки, а не по плану хендлера.
//
// ЖИВОЙ ДЕФЕКТ (ASTRA-I9, 10:34:28): план сказал cpu_only/gpu_layers=0 (вердикт
// memfit считался до выгрузки старой копии, её VRAM была занята — usable_vram_mb=0),
// загрузчик после выгрузки поднял 13 слоёв на GPU, а подтверждение и регистр
// деградации остались от плана: «подтверждена деградированная загрузка
// gpu_layers=0» при модели, реально работающей на 13 слоях.
//
// КОНТРФАКТУАЛЬНОСТЬ: на прежнем коде отчёт брал opts.GPULayers (0) и
// расхождение с фактом не замечалось вовсе — тест «факт главнее плана» был бы
// красным.
package main

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

// TestR815ReportTakesAppliedParams — факт загруженной модели главнее плана.
func TestR815ReportTakesAppliedParams(t *testing.T) {
	planned := cppbackend.LoadModelOpts{GPULayers: 0, ContextSize: 65536, KVCacheType: ""}
	info := &cppbackend.ModelInfo{GPULayers: 13, ContextSize: 65536, KVCacheType: "f16", UseMmap: true}

	rep := reloadReportForR815(planned, info)
	if !rep.Known {
		t.Fatal("параметры загруженной модели не прочитаны, хотя info передана")
	}
	if rep.AppliedGPULayers != 13 {
		t.Fatalf("в отчёт ушло gpu_layers=%d, ожидалось 13 (факт, а не план 0)", rep.AppliedGPULayers)
	}
	if !rep.Discrepancy {
		t.Fatal("расхождение план/факт (0 против 13 слоёв) не отмечено: журнал снова покажет два числа без объяснения")
	}
	if rep.PlannedGPULayers != 0 {
		t.Fatalf("план в отчёте = %d, ожидался 0 (его нельзя терять: по разнице видно причину)", rep.PlannedGPULayers)
	}

	applied := rep.appliedOptsR815(planned)
	if applied.GPULayers != 13 || applied.KVCacheType != "f16" || !applied.UseMmap {
		t.Fatalf("регистр деградации получил план, а не факт: %+v", applied)
	}
}

// TestR815ReportUnknownParamsFallsBackToPlan — параметры прочитать не удалось:
// отчёт обязан сказать это прямо, а не выдать план за факт молча.
func TestR815ReportUnknownParamsFallsBackToPlan(t *testing.T) {
	planned := cppbackend.LoadModelOpts{GPULayers: 0, ContextSize: 32768}
	rep := reloadReportForR815(planned, nil)
	if rep.Known {
		t.Fatal("Known=true без параметров загруженной модели")
	}
	if rep.Discrepancy {
		t.Fatal("расхождение выдумано там, где факта нет")
	}
	if rep.AppliedGPULayers != 0 || rep.AppliedNCtx != 32768 {
		t.Fatalf("фолбэк на план сломан: %+v", rep)
	}
}

// TestR815ReportNoDiscrepancyWhenPlanMatches — план совпал с фактом: лишнего
// предупреждения быть не должно (иначе R815 сам станет источником шума).
func TestR815ReportNoDiscrepancyWhenPlanMatches(t *testing.T) {
	planned := cppbackend.LoadModelOpts{GPULayers: 13, ContextSize: 65536}
	info := &cppbackend.ModelInfo{GPULayers: 13, ContextSize: 65536}

	rep := reloadReportForR815(planned, info)
	if rep.Discrepancy {
		t.Fatalf("совпадающие план и факт помечены как расхождение: %+v", rep)
	}
}

// TestR815ReportAutoLayersIsNotDiscrepancy — «реши сам» (−1/−2) не план, спорить
// с ним не о чем.
//
// ЖИВОЙ ЗАМЕР (локальный стенд): загрузка с gpuLayers=-1 применила 28 слоёв, и
// без этой нормализации журнал получал ложное «план и факт разошлись» на каждой
// автоматической загрузке — то есть R815 сам стал бы шумом, который убирал R813.
func TestR815ReportAutoLayersIsNotDiscrepancy(t *testing.T) {
	for _, auto := range []int{-1, -2} {
		planned := cppbackend.LoadModelOpts{GPULayers: auto, ContextSize: 28672}
		info := &cppbackend.ModelInfo{GPULayers: 28, ContextSize: 28672}
		if rep := reloadReportForR815(planned, info); rep.Discrepancy {
			t.Fatalf("auto gpuLayers=%d помечен как расхождение при факте 28 слоёв: %+v", auto, rep)
		}
	}
	// Окно 0 = «не задано»: смена окна загрузчиком тут тоже не расхождение.
	planned := cppbackend.LoadModelOpts{GPULayers: 28, ContextSize: 0}
	info := &cppbackend.ModelInfo{GPULayers: 28, ContextSize: 8192}
	if rep := reloadReportForR815(planned, info); rep.Discrepancy {
		t.Fatalf("незаданное окно (0) помечено как расхождение: %+v", rep)
	}
}

// TestR815NCtxDiscrepancyCounts — окно тоже часть раскладки: если загрузчик
// поднял модель с другим окном, это расхождение, о котором надо сказать.
func TestR815NCtxDiscrepancyCounts(t *testing.T) {
	planned := cppbackend.LoadModelOpts{GPULayers: 13, ContextSize: 65536}
	info := &cppbackend.ModelInfo{GPULayers: 13, ContextSize: 40960}

	if rep := reloadReportForR815(planned, info); !rep.Discrepancy {
		t.Fatal("смена окна загрузчиком (65536 -> 40960) не отмечена как расхождение")
	}
}
