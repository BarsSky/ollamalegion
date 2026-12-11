package main

// layout_device_observability_r870_test.go — R870: сводка раскладки по
// устройствам, которую воркер пишет в лог после загрузки.
//
// Живой архив diag-a1af3c1e: ни в логе воркера, ни в логе балансера не было
// строки «сколько слоёв ушло донору». Модель на A10-126 загрузилась локально
// (CUDA0 0..64), при этом маркер раскладки в панели был зелёным.

import (
	"strings"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

func TestR870_DeviceLayerSplitLocalAndRemote(t *testing.T) {
	summary, local, remote, cpu := deviceLayerSplitR870([]bridge.DeviceLayerRange{
		{Device: "CUDA0", From: 0, To: 36, Count: 37},
		{Device: "RPC0", From: 37, To: 63, Count: 27, Node: "192.168.151.103:50052"},
	})
	if local != 37 || remote != 27 || cpu != 0 {
		t.Fatalf("local/remote/cpu = %d/%d/%d, want 37/27/0", local, remote, cpu)
	}
	if summary == "" {
		t.Fatal("сводка пустая — в логе не будет видно, что ушло на донора")
	}
	if !strings.Contains(summary, "CUDA0=37(0-36)") {
		t.Fatalf("сводка не содержит CUDA0: %q", summary)
	}
	if !strings.Contains(summary, "RPC0[192.168.151.103:50052]=27(37-63)") {
		t.Fatalf("сводка не содержит RPC0 с адресом узла: %q", summary)
	}
}

func TestR870_DeviceLayerSplitAllLocal(t *testing.T) {
	// Ровно факт A10-126 из архива: все 65 слоёв на CUDA0.
	summary, local, remote, cpu := deviceLayerSplitR870([]bridge.DeviceLayerRange{
		{Device: "CUDA0", From: 0, To: 64, Count: 65},
	})
	if local != 65 || remote != 0 || cpu != 0 {
		t.Fatalf("local/remote/cpu = %d/%d/%d, want 65/0/0", local, remote, cpu)
	}
	if !strings.Contains(summary, "CUDA0=65(0-64)") {
		t.Fatalf("сводка не содержит CUDA0: %q", summary)
	}
}

func TestR870_DeviceLayerSplitCpuLayers(t *testing.T) {
	_, local, remote, cpu := deviceLayerSplitR870([]bridge.DeviceLayerRange{
		{Device: "CUDA0", From: 0, To: 20, Count: 21},
		{Device: "CPU", From: 21, To: 63, Count: 43},
	})
	if local != 21 || remote != 0 || cpu != 43 {
		t.Fatalf("local/remote/cpu = %d/%d/%d, want 21/0/43", local, remote, cpu)
	}
}

func TestR870_DeviceLayerSplitUnknown(t *testing.T) {
	summary, local, remote, cpu := deviceLayerSplitR870(nil)
	if summary != "" || local != 0 || remote != 0 || cpu != 0 {
		t.Fatalf("без раскладки ожидались нули, got %q %d/%d/%d", summary, local, remote, cpu)
	}
}
