// cluster_rpc_last_known_r883_test.go — R883 (2026-12-12).
//
// ЖИВОЙ СИМПТОМ, который фиксируют тесты. После R881g Monitor показывал у
// загруженной модели remote_free=0, и это читалось как «у донора 0 памяти».
// Ноль ожидаем: rpc-server донора занят генерацией, живой замер VRAM
// невозможен; но последний ИЗМЕРЕННЫЙ снимок (vram_remote_last_known_*, R348)
// уже приходит в types.LlamaCppMetrics — до R883 он не доезжал до
// GET /api/v1/cluster, поэтому панели было нечего показать, кроме нуля.
//
// Что проверяется:
//  1. снапшот и его возраст есть в cluster state, возраст пересчитан НА ЧТЕНИИ
//     (возраст от поллера + время с последнего успешного опроса);
//  2. живые значения не подменяются снапшотом (последний известный замер —
//     только показ, в решениях он не участвует);
//  3. donorServes у донора: totalLayers + разбивка по модели/мастеру;
//  4. имена полей JSON — контракт с WebUI (rpcRemoteLastKnown/donorServes);
//  5. без метрик Known=false у обоих полей: 0 нельзя читать как факт.
package balancer

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

const (
	r883MasterID  = "cppworker-gpu-bundled"
	r883DonorID   = "cppworker-cyborg-bundled"
	r883DonorHost = "127.0.0.2"
	r883Model     = "Ternary-Bonsai-2.5-27B-Q2_0"
)

// newR883Proxy — мастер + донор раскладки. Порты 1: фоновый поллер обязан
// получать отказ, чтобы тест не зависел от живого стенда на этой машине.
func newR883Proxy(t *testing.T) *Proxy {
	t.Helper()
	p := newProxyWithCleanup(t, &types.LoadBalancerConfig{
		LoadBalancer: types.LoadBalancerSettings{
			Host: "localhost", Port: 8080, APIPort: 8081,
			StatePath: filepath.Join(t.TempDir(), "state.json"),
		},
		Backends: []types.Backend{
			{
				ID: r883MasterID, Name: "master", Host: "127.0.0.1", CppWorkerPort: 1,
				Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy, MaxConcurrentReqs: 1,
			},
			{
				ID: r883DonorID, Name: "donor", Host: r883DonorHost, CppWorkerPort: 1,
				Type: types.BackendTypeLlamaCpp, Status: types.StatusHealthy, MaxConcurrentReqs: 1,
			},
		},
		Balancing: types.BalancingSettings{OperatingMode: "standard"},
	})
	// R883: тест подменяет кэш метрик напрямую. Фоновый поллер, стреляющий в
	// порт 1, мог бы перезаписать подмену между setLlamaMetrics и чтением —
	// останавливаем его и ждём, как setup_plan_r96_test (R737). Иначе на
	// медленном раннере тест «плавает» между двумя состояниями кэша.
	if p.llamaCppMetricsPoller != nil {
		p.llamaCppMetricsPoller.Stop()
		if !p.llamaCppMetricsPoller.WaitStopped(5 * time.Second) {
			t.Fatalf("поллер метрик не остановился за 5 с: подмена кэша гоняется с его записью")
		}
	}
	return p
}

// setLlamaMetricsR883 — подменить снапшот поллера (как его наполняет
// llamacpp_metrics_poller.go).
func setLlamaMetricsR883(p *Proxy, id string, lm *types.LlamaCppMetrics) {
	p.metricsMgr.mu.Lock()
	p.metricsMgr.llamaMetrics[id] = lm
	p.metricsMgr.mu.Unlock()
}

func TestR883_ClusterCarriesRpcLastKnownWithReadTimeAge(t *testing.T) {
	p := newR883Proxy(t)
	// Живой вклад узлов обнулён (R132/R881g), история последнего замера есть.
	setLlamaMetricsR883(p, r883MasterID, &types.LlamaCppMetrics{
		RPCEnabled:                 true,
		VramRemoteSource:           "none",
		VramRemoteLastKnownFreeMB:  7019,
		VramRemoteLastKnownTotalMB: 8123,
		VramRemoteLastKnownNodes:   1,
		VramRemoteLastKnownAgeSec:  720, // 12 min на момент ответа воркера
	})
	// Ответ воркера получен 90 с назад: возраст снимка на чтении = 720+90.
	p.metricsMgr.MarkLlamaCppPolled(r883MasterID, time.Now().Add(-90*time.Second))

	got := clusterBackend(t, p, r883MasterID)
	lk := got.RpcRemoteLastKnown
	if !lk.Known {
		t.Fatal("RpcRemoteLastKnown.Known=false: снапшот vram_remote_last_known_* " +
			"не доехал до cluster state — Monitor снова покажет «0 памяти у донора»")
	}
	if lk.FreeMB != 7019 || lk.TotalMB != 8123 || lk.Nodes != 1 {
		t.Errorf("снапшот = %d/%d МБ, %d узлов; want 7019/8123, 1",
			lk.FreeMB, lk.TotalMB, lk.Nodes)
	}
	// Возраст обязан включать время с последнего опроса, иначе «12 min ago»
	// показывается про замер, которому уже 13.5 минут.
	if lk.AgeSec < 810 || lk.AgeSec > 815 {
		t.Errorf("AgeSec = %d, want ~810 (720 от воркера + 90 с с опроса): "+
			"возраст снимка должен пересчитываться на чтении", lk.AgeSec)
	}

	// ЖИВЫЕ значения не подменяются снапшотом: иначе протухшее снова начнёт
	// участвовать в решениях о загрузке (класс дефекта R132).
	if got.LlamaCpp.VramRemoteFreeMB != 0 || got.LlamaCpp.VramRemoteNodes != 0 {
		t.Errorf("живой вклад узлов = %d МБ / %d узлов, want 0/0: "+
			"последний известный замер не должен подменять текущую ёмкость",
			got.LlamaCpp.VramRemoteFreeMB, got.LlamaCpp.VramRemoteNodes)
	}
}

func TestR883_LastKnownAgeAndKnownSemantics(t *testing.T) {
	cases := []struct {
		name    string
		lm      *types.LlamaCppMetrics
		pollAge time.Duration
		want    types.RpcRemoteLastKnown
	}{
		{
			name:    "нет снимка — Known=false даже при давнем опросе",
			lm:      &types.LlamaCppMetrics{},
			pollAge: 10 * time.Minute,
			want:    types.RpcRemoteLastKnown{},
		},
		{
			name: "донор БЫЛ полон: free=0 при nodes>0 — это факт, а не «нет данных»",
			lm: &types.LlamaCppMetrics{
				VramRemoteLastKnownTotalMB: 8123,
				VramRemoteLastKnownNodes:   1,
				VramRemoteLastKnownAgeSec:  30,
			},
			want: types.RpcRemoteLastKnown{TotalMB: 8123, Nodes: 1, AgeSec: 30, Known: true},
		},
		{
			name: "отрицательный возраст клампится",
			lm: &types.LlamaCppMetrics{
				VramRemoteLastKnownFreeMB: 100,
				VramRemoteLastKnownAgeSec: -5,
			},
			want: types.RpcRemoteLastKnown{FreeMB: 100, Known: true},
		},
		{
			name: "возраст с последнего опроса добавляется",
			lm: &types.LlamaCppMetrics{
				VramRemoteLastKnownFreeMB: 7019,
				VramRemoteLastKnownAgeSec: 732,
			},
			pollAge: 90 * time.Second,
			want:    types.RpcRemoteLastKnown{FreeMB: 7019, AgeSec: 822, Known: true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rpcRemoteLastKnownR883(tc.lm, tc.pollAge)
			if got != tc.want {
				t.Errorf("rpcRemoteLastKnownR883 = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestR883_ClusterCarriesDonorServesForEachDonor(t *testing.T) {
	p := newR883Proxy(t)
	// Мастер загрузил модель слоями: локально 37, на доноре 27 (Node = его host).
	setLlamaMetricsR883(p, r883MasterID, &types.LlamaCppMetrics{
		RPCEnabled: true,
		LoadedModels: []types.LlamaCppModel{{
			Name: r883Model,
			DeviceLayers: []types.DeviceLayerRange{
				{Device: "CUDA0", From: 0, To: 36, Count: 37},
				{Device: "RPC0", From: 37, To: 63, Count: 27, Node: r883DonorHost + ":50052"},
			},
		}},
	})

	donor := clusterBackend(t, p, r883DonorID)
	if !donor.DonorServes.Known {
		t.Fatal("DonorServes.Known=false: картина слоёв донора не доехала до cluster state")
	}
	if donor.DonorServes.TotalLayers != 27 {
		t.Errorf("donorServes.totalLayers = %d, want 27", donor.DonorServes.TotalLayers)
	}
	if len(donor.DonorServes.Models) != 1 {
		t.Fatalf("donorServes.models = %d записей, want 1 (разбивка по модели мастера)",
			len(donor.DonorServes.Models))
	}
	m := donor.DonorServes.Models[0]
	if m.Model != r883Model || m.Backend != r883MasterID || m.Layers != 27 {
		t.Errorf("donorServes.models[0] = %+v, want {%s %s 27}", m, r883Model, r883MasterID)
	}

	// Мастер сам донором не является: слоёв ему никто не отдаёт.
	master := clusterBackend(t, p, r883MasterID)
	if master.DonorServes.TotalLayers != 0 {
		t.Errorf("у мастера donorServes.totalLayers = %d, want 0", master.DonorServes.TotalLayers)
	}
}

func TestR883_ClusterJSONFieldNames(t *testing.T) {
	p := newR883Proxy(t)
	setLlamaMetricsR883(p, r883MasterID, &types.LlamaCppMetrics{
		RPCEnabled:                 true,
		VramRemoteLastKnownFreeMB:  7019,
		VramRemoteLastKnownTotalMB: 8123,
		VramRemoteLastKnownNodes:   1,
		VramRemoteLastKnownAgeSec:  720,
		LoadedModels: []types.LlamaCppModel{{
			Name: r883Model,
			DeviceLayers: []types.DeviceLayerRange{
				{Device: "RPC0", From: 0, To: 26, Count: 27, Node: r883DonorHost + ":50052"},
			},
		}},
	})

	raw, err := json.Marshal(clusterBackend(t, p, r883DonorID))
	if err != nil {
		t.Fatalf("marshal backend metrics: %v", err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal backend metrics: %v", err)
	}

	lk, ok := got["rpcRemoteLastKnown"].(map[string]interface{})
	if !ok {
		t.Fatalf("в JSON нет поля rpcRemoteLastKnown: %s", raw)
	}
	for _, k := range []string{"freeMb", "totalMb", "nodes", "ageSec", "known"} {
		if _, ok := lk[k]; !ok {
			t.Errorf("rpcRemoteLastKnown.%s отсутствует в JSON: %s", k, raw)
		}
	}

	ds, ok := got["donorServes"].(map[string]interface{})
	if !ok {
		t.Fatalf("в JSON нет поля donorServes: %s", raw)
	}
	for _, k := range []string{"totalLayers", "models", "known"} {
		if _, ok := ds[k]; !ok {
			t.Errorf("donorServes.%s отсутствует в JSON: %s", k, raw)
		}
	}
	models, ok := ds["models"].([]interface{})
	if !ok || len(models) != 1 {
		t.Fatalf("donorServes.models = %v, want 1 запись: %s", ds["models"], raw)
	}
	entry, ok := models[0].(map[string]interface{})
	if !ok {
		t.Fatalf("donorServes.models[0] не объект: %s", raw)
	}
	for _, k := range []string{"model", "backend", "layers"} {
		if _, ok := entry[k]; !ok {
			t.Errorf("donorServes.models[0].%s отсутствует в JSON: %s", k, raw)
		}
	}
}

func TestR883_NoMetricsMeansKnownFalseNotZeroFacts(t *testing.T) {
	p := newR883Proxy(t)

	for _, id := range []string{r883MasterID, r883DonorID} {
		got := clusterBackend(t, p, id)
		if got.RpcRemoteLastKnown.Known {
			t.Errorf("%s: rpcRemoteLastKnown.known=true без метрик", id)
		}
		if got.RpcRemoteLastKnown.FreeMB != 0 || got.RpcRemoteLastKnown.AgeSec != 0 {
			t.Errorf("%s: без снимка числа должны быть нулевыми, got %+v",
				id, got.RpcRemoteLastKnown)
		}
		if got.DonorServes.Known {
			t.Errorf("%s: donorServes.known=true без метрик: 0 нельзя читать как "+
				"«донор ничего не считает»", id)
		}
	}

	// Поля обязаны ПРИСУТСТВОВАТЬ в JSON и при Known=false: старый клиент не
	// путает «нет поля» с «нет данных», а новый показывает явное «нет данных».
	raw, err := json.Marshal(clusterBackend(t, p, r883MasterID))
	if err != nil {
		t.Fatalf("marshal backend metrics: %v", err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal backend metrics: %v", err)
	}
	if _, ok := got["rpcRemoteLastKnown"]; !ok {
		t.Errorf("rpcRemoteLastKnown отсутствует в JSON без метрик: %s", raw)
	}
	if _, ok := got["donorServes"]; !ok {
		t.Errorf("donorServes отсутствует в JSON без метрик: %s", raw)
	}
}
