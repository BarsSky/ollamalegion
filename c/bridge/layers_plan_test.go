//go:build llama_stub

// layers_plan_test.go — R118.16 (2026-10-14).
//
// Разбор строк llama.cpp о раскладке слоёв: это ВХОД для точной (а не расчётной)
// раскладки в WebUI. Тесты фиксируют форматы, которые llama.cpp реально печатает
// (взяты из живого лога контейнера), устойчивость к мусорным строкам и сборку
// непрерывных диапазонов по устройствам.
package bridge

import (
	"testing"
)

// Живые строки из лога cppworker (загрузка gemma-4-E4B с раскладкой на узел).
const (
	liveLineCUDA = "load_tensors: layer  33 assigned to device CUDA0, is_swa = 1"
	liveLineRPC  = "load_tensors: layer  39 assigned to device RPC0, is_swa = 0"
	liveLineCPU  = "load_tensors: layer  42 assigned to device CPU, is_swa = 0"
	liveLinePad  = "[bridge] load_tensors: layer  7 assigned to device CUDA0"
)

func TestR118_16_ParseLayerAssignment(t *testing.T) {
	cases := []struct {
		line string
		want int
		dev  string
		ok   bool
	}{
		{liveLineCUDA, 33, "CUDA0", true},
		{liveLineRPC, 39, "RPC0", true},
		{liveLineCPU, 42, "CPU", true},
		{liveLinePad, 7, "CUDA0", true},
		{"load_tensors: loading model tensors", 0, "", false},
		{"", 0, "", false},
		{"assigned to device CUDA0", 0, "", false},
		{"load_tensors: layer abc assigned to device CUDA0", 0, "", false},
	}
	for _, c := range cases {
		layer, dev, ok := parseLayerAssignment(c.line)
		if ok != c.ok || layer != c.want || dev != c.dev {
			t.Errorf("parse(%q) = (%d, %q, %v), want (%d, %q, %v)",
				c.line, layer, dev, ok, c.want, c.dev, c.ok)
		}
	}
}

func TestR118_16_SnapshotAggregatesRanges(t *testing.T) {
	prev := rpcEndpointForDeviceR901
	rpcEndpointForDeviceR901 = func(dev string) string {
		if dev == "RPC0" {
			return "192.0.2.10:50052"
		}
		return ""
	}
	defer func() { rpcEndpointForDeviceR901 = prev }()
	resetDeviceLayers()
	// 1..3 CUDA0, 4..5 RPC0, 6 CPU — как после настоящей загрузки.
	for _, line := range []string{
		"load_tensors: layer   1 assigned to device CUDA0, is_swa = 0",
		"load_tensors: layer   2 assigned to device CUDA0, is_swa = 1",
		"load_tensors: layer   3 assigned to device CUDA0, is_swa = 1",
		"load_tensors: layer   4 assigned to device RPC0, is_swa = 0",
		"load_tensors: layer   5 assigned to device RPC0, is_swa = 1",
		"load_tensors: layer   6 assigned to device CPU, is_swa = 0",
		// R909: строка buffer size НЕ должна подменять узел RPC0. Она
		// относится к локальному буферу сервера, а не к глобальному устройству.
		"load_tensors: RPC0[192.0.2.99:50052] model buffer size =  1251.07 MiB",
	} {
		recordLayerAssignment(line)
	}
	plan := deviceLayersSnapshot()
	if len(plan) != 3 {
		t.Fatalf("диапазонов = %d, want 3 (%+v)", len(plan), plan)
	}
	if plan[0].Device != "CUDA0" || plan[0].From != 1 || plan[0].To != 3 || plan[0].Count != 3 {
		t.Errorf("CUDA0: %+v", plan[0])
	}
	if plan[1].Device != "RPC0" || plan[1].From != 4 || plan[1].To != 5 || plan[1].Count != 2 {
		t.Errorf("RPC0: %+v", plan[1])
	}
	// Узел раскладки — ФАКТ из лога, а не «первый в списке узлов».
	if plan[1].Node != "192.0.2.10:50052" {
		t.Errorf("RPC0.Node = %q, want 192.0.2.10:50052", plan[1].Node)
	}
	if plan[0].Node != "" {
		t.Errorf("у локального CUDA0 не должно быть узла: %+v", plan[0])
	}
	if plan[2].Device != "CPU" || plan[2].From != 6 || plan[2].To != 6 || plan[2].Count != 1 {
		t.Errorf("CPU: %+v", plan[2])
	}

	// Слой, назначенный ПОВТОРНО (перезагрузка), не должен дублироваться.
	recordLayerAssignment("load_tensors: layer   2 assigned to device RPC0, is_swa = 1")
	plan = deviceLayersSnapshot()
	total := 0
	for _, r := range plan {
		total += r.Count
	}
	if total != 6 {
		t.Errorf("слоёв в плане = %d, want 6 (повтор не должен добавлять слой)", total)
	}
}

func TestR909RPCNodeMapNotBufferLog(t *testing.T) {
	prev := rpcEndpointForDeviceR901
	rpcEndpointForDeviceR901 = func(dev string) string {
		switch dev {
		case "RPC0":
			return "192.168.151.103:50052"
		case "RPC2":
			return "192.168.151.151:50052"
		case "RPC4":
			return "192.168.50.126:50052"
		}
		return ""
	}
	defer func() { rpcEndpointForDeviceR901 = prev }()
	resetDeviceLayers()
	for _, line := range []string{
		"load_tensors: layer 0 assigned to device CUDA0",
		"load_tensors: layer 1 assigned to device RPC0",
		"load_tensors: layer 2 assigned to device RPC2",
		"load_tensors: layer 3 assigned to device RPC4",
		// Каждый сервер печатает buffer-имя с ЛОКАЛЬНЫМ номером GPU=0.
		// Последняя строка раньше перезаписывала узел глобального RPC0.
		"load_tensors: RPC0[192.168.151.103:50052] model buffer size = 100 MiB",
		"load_tensors: RPC0[192.168.151.151:50052] model buffer size = 100 MiB",
		"load_tensors: RPC0[192.168.50.126:50052] model buffer size = 100 MiB",
	} {
		recordLayerAssignment(line)
	}
	plan := deviceLayersSnapshot()
	if len(plan) != 4 {
		t.Fatalf("диапазонов = %d, want 4 (%+v)", len(plan), plan)
	}
	want := []string{"", "192.168.151.103:50052", "192.168.151.151:50052", "192.168.50.126:50052"}
	for i, node := range want {
		if plan[i].Node != node {
			t.Fatalf("%s.Node = %q, want %q", plan[i].Device, plan[i].Node, node)
		}
	}
}

func TestR118_16_ResetClearsPlan(t *testing.T) {
	resetDeviceLayers()
	recordLayerAssignment(liveLineCUDA)
	if len(deviceLayersSnapshot()) == 0 {
		t.Fatal("план пуст после записи строки")
	}
	resetDeviceLayers()
	if got := deviceLayersSnapshot(); len(got) != 0 {
		t.Errorf("после сброса план не пуст: %+v", got)
	}
}
