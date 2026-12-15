package cppbackend

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/logger"
)

// R901: RPC-протокол llama.cpp не передаёт тип удалённого устройства
// (ggml_backend_rpc_device_get_type всегда возвращает GPU). При этом
// rpc-server с -d CUDA0,CPU реально отдаёт CPU/RAM донора как RPC-устройство.
// Чтобы не считать эту RAM за VRAM, мастер получает манифест устройств по
// control-plane HTTP у донорского worker'а и только для планировщика помечает
// CPU-устройства как память (Type=0), не меняя тип для самого llama.cpp —
// слои по-прежнему можно размещать на RPC-устройстве.
//
// Donor's worker API is read-only and lightweight:
//
//	GET http://<donor>:<rpcPeerHttpPort>/api/v1/cppworker/rpc-devices
//	{"devices":["CUDA0","CPU"]}
const (
	DefaultRPCPeerHTTPPort = 18092
	rpcPeerManifestTimeout = 700 * time.Millisecond
)

var rpcPeerManifestClient = &http.Client{Timeout: rpcPeerManifestTimeout}

type rpcPeerDevicesR901 struct {
	Devices []string `json:"devices"`
}

// rpcPeerManifestR901 — запросить у донора фактический -d манифест rpc-server.
// Пустой/отсутствующий ответ = метаданных нет (старый донор, внешний
// rpc-server или другой HTTP-порт): классификация остаётся прежней (GPU).
func (b *Backend) rpcPeerManifestR901(endpoint string) ([]string, bool) {
	if b == nil || b.cfg.RPCPeerHTTPPort <= 0 {
		return nil, false
	}
	endpoint = strings.TrimSpace(endpoint)
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil || strings.TrimSpace(host) == "" {
		return nil, false
	}
	port := b.cfg.RPCPeerHTTPPort
	url := fmt.Sprintf("http://%s/api/v1/cppworker/rpc-devices",
		net.JoinHostPort(host, strconv.Itoa(port)))
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, false
	}
	resp, err := rpcPeerManifestClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, false
	}
	var body rpcPeerDevicesR901
	if err := json.Unmarshal(raw, &body); err != nil || len(body.Devices) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(body.Devices))
	for _, name := range body.Devices {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out, len(out) > 0
}

// applyRPCPeerManifestsR901 — совместимая обёртка: вернуть только снимок.
func (b *Backend) applyRPCPeerManifestsR901(snapshot []bridge.DeviceInfo) []bridge.DeviceInfo {
	out, _, _ := b.applyRPCPeerManifestsR902(snapshot)
	return out
}

// rpcManifestStatusR902 — зафиксировать manifest↔device сверку прямо в момент
// сборки снимка. bridge endpoint-карта позднее сбрасывается началом загрузки,
// поэтому нельзя пересчитывать это при чтении метаданных.
func rpcManifestStatusR902(snapshot []bridge.DeviceInfo, manifests map[string][]string) rpcSnapshotMetaR902 {
	status := rpcSnapshotMetaR902{Classification: "none"}
	remote := 0
	counts := make(map[string]int)
	for _, dev := range snapshot {
		if !dev.IsRemote {
			continue
		}
		remote++
		if ep := strings.TrimSpace(bridge.RPCEndpointForDeviceR901(dev.Name)); ep != "" {
			counts[ep]++
		}
	}
	if len(manifests) > 0 {
		status.Classification = "manifest"
		status.Peers = len(manifests)
		for ep, kinds := range manifests {
			status.Expected += len(kinds)
			status.Actual += counts[ep]
			if counts[ep] != len(kinds) {
				status.Stale = true
				status.Classification = "manifest-mismatch"
			}
		}
	} else if remote > 0 {
		status.Classification = "fallback-gpu"
	}
	return status
}

// applyRPCPeerManifestsR902 — запросить манифесты для удалённых устройств
// снимка, применить классификацию и вернуть манифесты/метаданные для детектора
// stale RPC-реестра. Снимок уже собран C-мостом; endpoint каждого
// RPC-устройства известен по bridge_rpc_map.
func (b *Backend) applyRPCPeerManifestsR902(snapshot []bridge.DeviceInfo) ([]bridge.DeviceInfo, map[string][]string, rpcSnapshotMetaR902) {
	if b == nil || len(snapshot) == 0 || b.cfg.RPCPeerHTTPPort <= 0 {
		return snapshot, nil, rpcManifestStatusR902(snapshot, nil)
	}
	manifests := make(map[string][]string)
	seen := make(map[string]bool)
	// Берём endpoints из уже собранного снимка, а не только из servers: мост
	// мог отфильтровать/не подключить часть узлов, классифицировать надо только
	// реально присутствующие устройства.
	for _, dev := range snapshot {
		if !dev.IsRemote {
			continue
		}
		ep := strings.TrimSpace(bridge.RPCEndpointForDeviceR901(dev.Name))
		if ep == "" || seen[ep] {
			continue
		}
		seen[ep] = true
		if devices, ok := b.rpcPeerManifestR901(ep); ok {
			manifests[ep] = devices
		}
	}
	status := rpcManifestStatusR902(snapshot, manifests)
	if len(manifests) == 0 {
		return snapshot, manifests, status
	}
	out := applyRPCDeviceKindsR901(snapshot, manifests, bridge.RPCEndpointForDeviceR901)
	if logger.Get() != nil {
		cpu, total := 0, 0
		for _, d := range out {
			if d.IsRemote {
				total++
				if d.Type == 0 {
					cpu++
				}
			}
		}
		logger.Get().Infow("R901: манифест RPC-устройств учтён",
			"rpc_remote_devices", total,
			"rpc_remote_ram_devices", cpu,
			"peers_with_manifest", len(manifests))
	}
	return out, manifests, status
}

// applyRPCDeviceKindsR901 — чистая функция классификации: только планировочный
// снимок, без сети. endpointOf — mapping device name → RPC endpoint; для
// production это bridge.RPCEndpointForDeviceR901, для тестов — подмена.
//
// Манифест применяется, только если число удалённых устройств этого endpoint
// совпадает с числом устройств в манифесте. Иначе порядок/состав не доказан и
// классификация не применяется (консервативный fallback GPU).
func applyRPCDeviceKindsR901(
	snapshot []bridge.DeviceInfo,
	manifests map[string][]string,
	endpointOf func(string) string,
) []bridge.DeviceInfo {
	if len(snapshot) == 0 || len(manifests) == 0 || endpointOf == nil {
		return snapshot
	}
	out := append([]bridge.DeviceInfo(nil), snapshot...)
	counts := make(map[string]int)
	for _, d := range out {
		if !d.IsRemote {
			continue
		}
		if ep := strings.TrimSpace(endpointOf(d.Name)); ep != "" {
			counts[ep]++
		}
	}
	idx := make(map[string]int)
	for i := range out {
		d := &out[i]
		if !d.IsRemote {
			continue
		}
		ep := strings.TrimSpace(endpointOf(d.Name))
		kinds, ok := manifests[ep]
		if ep == "" || !ok || len(kinds) != counts[ep] {
			continue
		}
		j := idx[ep]
		idx[ep] = j + 1
		if j >= len(kinds) {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(kinds[j])) {
		case "CPU":
			// Только для планировочного снимка: llama.cpp продолжает видеть
			// RPC-устройство как GPU и может раскладывать на него слои.
			d.Type = 0
		case "GPU", "CUDA", "IGPU", "ACCEL":
			d.Type = 1
		}
	}
	return out
}

// RPCRAMCapacityBytes — удалённая CPU/RAM-ёмкость доноров.
func (b *Backend) RPCRAMCapacityBytes() (free, total uint64, devices int) {
	return b.remoteRAMBytes()
}
