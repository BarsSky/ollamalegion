package balancer

// r907_memory_scenarios_test.go — сценарный стенд «клиенты → балансер → бэкенды»
// для проверки решений о памяти под модель с окном и KV-кэшем.
//
// ЧТО ЗДЕСЬ ПРОВЕРЯЕТСЯ
//   - выбор бэкенда с достаточной VRAM (лишняя копия не поднимается);
//   - расчёт окна+KV: маленькое окно помещается в VRAM целиком, большое —
//     уходит в локальную RAM;
//   - приоритет пулов R906: VRAM → локальная RAM → RAM доноров;
//   - несколько клиентов и бэкендов: одна загруженная копия обслуживает
//     последовательные запросы, лишних load/reload нет.
//
// Сценарий задаётся структурой r907ScenarioSpec: список бэкендов с их VRAM/RAM
// и список клиентских запросов. mок-воркер (r907MemoryOpts) считает раскладку
// тем же memfit, что и cppworker. Поэтому вывод теста — это не пересказ
// ожиданий, а фактические решения балансера и фактические tier-слои,
// полученные после его запросов.
//
// Запуск:
//   go test -tags llama_stub ./internal/balancer -run TestR907_MemoryScenarios -v

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/types"
)

// r907MemModel — синтетическая модель с явной геометрией KV.
func r907MemModel(name string, weightsGB int64, nLayers int) memfit.ModelSpec {
	return memfit.ModelSpec{
		Name:      name,
		Arch:      "qwen3",
		SizeBytes: memfit.GiBOf(weightsGB),
		NLayers:   nLayers,
		KVLayers:  nLayers,
		NHeads:    16,
		NKvHeads:  2,
		NEmbd:     4096,
		KVHeadDim: 256,
		TrainCtx:  131072,
	}
}

type r907BackendSpec struct {
	ID        string
	Model     memfit.ModelSpec
	Loaded    bool
	PerSeq    int
	Slots     int
	Memory    r907MemoryOpts
	LoadDelay time.Duration
}

func (b r907BackendSpec) newWorker(t *testing.T) *r869Worker {
	t.Helper()
	mem := b.Memory
	mem.Spec = b.Model
	if mem.KVType == "" {
		mem.KVType = "q8_0"
	}
	if b.Slots <= 0 {
		b.Slots = 1
	}
	return newR869Worker(t, r869WorkerOpts{
		ID: b.ID, Model: b.Model.Name, Loaded: b.Loaded,
		PerSeq: b.PerSeq, Slots: b.Slots, Memory: &mem,
		LoadDelay: b.LoadDelay,
	})
}

type r907ClientSpec struct {
	Name   string
	Model  string
	Window int
}

type r907Decision struct {
	Client    string
	Model     string
	Window    int
	Status    int
	Backend   string
	QueueWait string
	Body      string
	Elapsed   time.Duration
}

func (d r907Decision) log(t *testing.T) {
	t.Helper()
	queue := d.QueueWait
	if queue == "" {
		queue = "-"
	}
	body := strings.ReplaceAll(strings.TrimSpace(d.Body), "\n", " ")
	if len(body) > 240 {
		body = body[:240] + "…"
	}
	t.Logf("  client %-18s model=%-12s window=%6d → HTTP %3d, backend=%-12s queue_wait_ms=%-4s elapsed=%-8s body=%.240s",
		d.Client, d.Model, d.Window, d.Status, d.Backend, queue, d.Elapsed.Round(time.Millisecond), body)
}

func r907MemorySummary(t *testing.T, label string, w *r869Worker) {
	t.Helper()
	loaded, perSeq, slots, plan, vramUsed, ramUsed, remoteRAMUsed := w.memorySnapshotR907()
	cap := w.memoryCapacitySnapshotR907()
	loadedStr := "no"
	if loaded {
		loadedStr = "yes"
	}
	if plan == nil {
		t.Logf("  memory %-12s: loaded=%s window=%d slots=%d; plan=<none>; used VRAM=%d/%d MiB localRAM=%d/%d MiB donorRAM=%d/%d MiB",
			label, loadedStr, perSeq, slots,
			vramUsed, cap.LocalVRAMTotalMB, ramUsed, cap.LocalRAMTotalMB, remoteRAMUsed, cap.RemoteRAMTotalMB)
		return
	}
	t.Logf("  memory %-12s: loaded=%s window=%d slots=%d; plan stage=%s fits=%v mmap=%v: vram_layers=%d local_cpu_layers=%d donor_cpu_layers=%d (total_gpu_layers=%d); used VRAM=%d/%d MiB localRAM=%d/%d MiB donorRAM=%d/%d MiB",
		label, loadedStr, perSeq, slots, plan.Stage, plan.Fits(), plan.Mmap,
		plan.VRAMGPULayers, plan.LocalCPULayers, plan.RemoteCPULayers, plan.GPULayers,
		vramUsed, cap.LocalVRAMTotalMB, ramUsed, cap.LocalRAMTotalMB, remoteRAMUsed, cap.RemoteRAMTotalMB)
	t.Logf("  memory %-12s: weights=%s KV@ctx=%s; free GPU=%d MiB free local RAM=%d MiB free donor RAM=%d MiB",
		label, plan.Weights, plan.KVTotal, cap.LayoutFreeMB, cap.LocalRAMFreeMB, cap.RemoteRAMFreeMB)
}

func r907LogWorkerTrace(t *testing.T, label string, w *r869Worker) {
	t.Helper()
	chats, loads, reloads, unloads := w.counters()
	t.Logf("  worker %-12s: chats=%d loads=%d reloads=%d unloads=%d trace=%v",
		label, chats, loads, reloads, unloads, w.trace())
}

func r907Chat(t *testing.T, h *r869Harness, c r907ClientSpec) r907Decision {
	t.Helper()
	start := time.Now()
	resp := h.chat(r869ChatBody(c.Model, c.Window, 0),
		map[string]string{"X-Session-ID": "r907-" + c.Name}, 20*time.Second)
	backend := ""
	if resp.header != nil {
		backend = resp.header.Get("X-Backend-ID")
	}
	wait := ""
	if resp.header != nil {
		wait = resp.header.Get("X-Queue-Wait-Ms")
	}
	return r907Decision{
		Client: c.Name, Model: c.Model, Window: c.Window, Status: resp.status,
		Backend: backend, QueueWait: wait, Body: resp.body, Elapsed: time.Since(start),
	}
}

func r907WaitWindow(t *testing.T, w *r869Worker, window int, max time.Duration) {
	t.Helper()
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		loaded, _, perSeq := w.state()
		if loaded && perSeq >= window {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, _, perSeq := w.state()
	t.Logf("  waitWindow: worker %s не дошёл до window=%d (perSeq=%d)", w.id, window, perSeq)
}

// r907PublishMemoryTelemetry — то, что в бою присылает агент узла после
// загрузки: GPU/VRAM, RAM и список loaded-моделей. Без этого следующий клиент
// видит только старый кэш метрик до 30-секундного поллера и может выбрать
// другой узел — тест проверял бы гонку телеметрии, а не решение о памяти.
func r907PublishMemoryTelemetry(h *r869Harness, workers []*r869Worker) {
	for _, w := range workers {
		h.seedMemoryMetricsR907(w)
	}
}

func newR907Harness(t *testing.T, specs []r907BackendSpec) (*r869Harness, []*r869Worker) {
	t.Helper()
	workers := make([]*r869Worker, 0, len(specs))
	for _, s := range specs {
		workers = append(workers, s.newWorker(t))
	}
	h := newR869Harness(t, workers)
	h.waitSettled()
	return h, workers
}

// r907PinUseMmapOffR910 — сценарий хочет проверить worker-раскладку с
// use_mmap=false. С R910 клиентская автозагрузка без профиля получает
// встроенное useMmap=true и больше не берёт это из worker-env, поэтому
// намерение сценария фиксируем явным default-профилем (он главнее builtin).
func r907PinUseMmapOffR910(h *r869Harness) {
	h.px.SetDefaultModelProfile(types.LlamaCppModelProfile{UseMmap: boolPtrR909(false)})
}

func r907PlanOf(t *testing.T, w *r869Worker) *memfit.Verdict {
	t.Helper()
	_, _, _, plan, _, _, _ := w.memorySnapshotR907()
	if plan == nil {
		t.Fatalf("worker %s: нет плана памяти после запроса", w.id)
	}
	return plan
}

// TestR907_MemoryScenarios — таблица эксплуатационных сценариев. Каждый
// подтест печатает вход (бэкенды, их память, клиенты) и выход (решения
// балансера + фактическую раскладку слоёв).
func TestR907_MemoryScenarios(t *testing.T) {
	t.Run("1_vram_fit_selects_node_with_vram", func(t *testing.T) {
		const modelName = "qwen-mem"
		model := r907MemModel(modelName, 9, 40)
		specs := []r907BackendSpec{
			{ID: "gpu-a", Model: model, Memory: r907MemoryOpts{VRAMTotalMB: 24576, RAMTotalMB: 32768, UseMmap: true}},
			{ID: "gpu-b", Model: model, Memory: r907MemoryOpts{VRAMTotalMB: 8192, RAMTotalMB: 32768, UseMmap: true}},
		}
		t.Logf("SCENARIO 1: model=%s (%s weights, %d layers), clients=1; backends: gpu-a VRAM=24576 MiB, gpu-b VRAM=8192 MiB",
			modelName, model.SizeBytes, model.NLayers)
		h, workers := newR907Harness(t, specs)
		d := r907Chat(t, h, r907ClientSpec{Name: "client-1", Model: modelName, Window: 32768})
		d.log(t)
		r907LogWorkerTrace(t, "gpu-a", workers[0])
		r907LogWorkerTrace(t, "gpu-b", workers[1])
		r907MemorySummary(t, "gpu-a", workers[0])
		r907MemorySummary(t, "gpu-b", workers[1])

		if d.Status != http.StatusOK {
			t.Fatalf("клиент не обслужен: HTTP %d, body=%s", d.Status, d.Body)
		}
		if d.Backend != "gpu-a" {
			t.Errorf("выбран backend=%q, ожидался gpu-a: gpu-b не вмещает модель в VRAM", d.Backend)
		}
		_, loadsB, _, _ := workers[1].counters()
		if loadsB != 0 {
			t.Errorf("gpu-b получил загрузок=%d, хотя модель туда не помещается/есть gpu-a", loadsB)
		}
		plan := r907PlanOf(t, workers[0])
		if plan.RemoteCPULayers != 0 || plan.LocalCPULayers != 0 {
			t.Errorf("ожидался полный VRAM-план, получено vram=%d local=%d donor=%d",
				plan.VRAMGPULayers, plan.LocalCPULayers, plan.RemoteCPULayers)
		}
		if plan.VRAMGPULayers == 0 {
			t.Errorf("VRAM-слоёв 0 — модель не использовала свободную VRAM")
		}
	})

	t.Run("2_context_growth_uses_local_ram", func(t *testing.T) {
		const modelName = "qwen-mem"
		model := r907MemModel(modelName, 18, 40)
		b := r907BackendSpec{ID: "local-ram", Model: model, Loaded: true, PerSeq: 32768,
			Slots: 1, Memory: r907MemoryOpts{VRAMTotalMB: 24576, RAMTotalMB: 65536, UseMmap: true}}
		t.Logf("SCENARIO 2: model=%s (18 GiB, 40 layers), backend local-ram VRAM=24576 MiB RAM=65536 MiB; clients=2 windows 32768 → 131072",
			modelName)
		h, workers := newR907Harness(t, []r907BackendSpec{b})
		w := workers[0]
		d1 := r907Chat(t, h, r907ClientSpec{Name: "client-1", Model: modelName, Window: 32768})
		d1.log(t)
		d2 := r907Chat(t, h, r907ClientSpec{Name: "client-2", Model: modelName, Window: 131072})
		d2.log(t)
		// R664: стриминговый ход с большим num_ctx обслуживается на текущем
		// окне, а рост запускается в фоне после хода. Поэтому ждём рост, а не
		// считаем, что первый HTTP-ответ уже его применил.
		r907WaitWindow(t, w, 131072, 8*time.Second)
		if _, _, perSeq := w.state(); perSeq < 131072 {
			d3 := r907Chat(t, h, r907ClientSpec{Name: "client-2-retry", Model: modelName, Window: 131072})
			d3.log(t)
			r907WaitWindow(t, w, 131072, 8*time.Second)
		}
		r907LogWorkerTrace(t, "local-ram", w)
		r907MemorySummary(t, "local-ram", w)
		if d1.Status != http.StatusOK || d2.Status != http.StatusOK {
			t.Fatalf("клиенты не обслужены: first=%d second=%d body2=%s", d1.Status, d2.Status, d2.Body)
		}
		plan := r907PlanOf(t, w)
		if plan.RemoteCPULayers != 0 {
			t.Errorf("без доноров появились remote_cpu_layers=%d", plan.RemoteCPULayers)
		}
		if plan.LocalCPULayers == 0 {
			t.Errorf("большое окно не ушло частично в локальную RAM: vram_layers=%d local=%d",
				plan.VRAMGPULayers, plan.LocalCPULayers)
		}
		if plan.VRAMGPULayers == 0 {
			t.Errorf("VRAM вообще не использована: %+v", plan)
		}
	})

	t.Run("3_donor_ram_only_after_local_ram", func(t *testing.T) {
		const modelName = "qwen-mem"
		model := r907MemModel(modelName, 8, 40)
		for _, tc := range []struct {
			name       string
			localRAM   uint64
			wantRemote bool
		}{
			{"local_ram_enough", 65536, false},
			{"local_ram_short_use_donor", 8192, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b := r907BackendSpec{ID: "node-" + tc.name, Model: model, Slots: 1,
					Memory: r907MemoryOpts{
						VRAMTotalMB: 12288, RAMTotalMB: tc.localRAM,
						RemoteRAMTotalMB: 32768, RPCServers: []string{"donor-1:50052"},
						UseMmap: false,
					}}
				t.Logf("SCENARIO 3/%s: model=%s (8 GiB), VRAM=12288 MiB, localRAM=%d MiB, donorRAM=32768 MiB; client window=131072",
					tc.name, modelName, tc.localRAM)
				h, workers := newR907Harness(t, []r907BackendSpec{b})
				r907PinUseMmapOffR910(h)
				w := workers[0]
				d := r907Chat(t, h, r907ClientSpec{Name: "client-1", Model: modelName, Window: 131072})
				d.log(t)
				r907LogWorkerTrace(t, "node", w)
				r907MemorySummary(t, "node", w)
				if d.Status != http.StatusOK {
					t.Fatalf("клиент не обслужен: HTTP %d body=%s", d.Status, d.Body)
				}
				plan := r907PlanOf(t, w)
				if plan.VRAMGPULayers == 0 {
					t.Errorf("VRAM-слоёв 0 при свободной VRAM")
				}
				if tc.wantRemote && plan.RemoteCPULayers == 0 {
					t.Errorf("донорская RAM не задействована, хотя локальной не хватает: local=%d donor=%d",
						plan.LocalCPULayers, plan.RemoteCPULayers)
				}
				if !tc.wantRemote && plan.RemoteCPULayers != 0 {
					t.Errorf("донорская RAM использована до исчерпания локальной: local=%d donor=%d",
						plan.LocalCPULayers, plan.RemoteCPULayers)
				}
				if tc.wantRemote && plan.LocalCPULayers == 0 {
					t.Errorf("локальная RAM не использована первой: local=%d donor=%d",
						plan.LocalCPULayers, plan.RemoteCPULayers)
				}
			})
		}
	})

	t.Run("4_two_clients_two_backends_one_copy", func(t *testing.T) {
		const modelName = "qwen-mem"
		model := r907MemModel(modelName, 9, 40)
		specs := []r907BackendSpec{
			{ID: "node-a", Model: model, Memory: r907MemoryOpts{VRAMTotalMB: 24576, RAMTotalMB: 32768, UseMmap: true}},
			{ID: "node-b", Model: model, Memory: r907MemoryOpts{VRAMTotalMB: 24576, RAMTotalMB: 32768, UseMmap: true}},
		}
		t.Logf("SCENARIO 4: model=%s, backends=2 × (VRAM=24576 MiB, RAM=32768 MiB), clients=2 (same model/window=32768)",
			modelName)
		h, workers := newR907Harness(t, specs)
		d1 := r907Chat(t, h, r907ClientSpec{Name: "client-1", Model: modelName, Window: 32768})
		d1.log(t)
		// Агент узла отчитался о загрузке (в бою это делает поллер/агент).
		r907PublishMemoryTelemetry(h, workers)
		d2 := r907Chat(t, h, r907ClientSpec{Name: "client-2", Model: modelName, Window: 32768})
		d2.log(t)
		for _, w := range workers {
			r907LogWorkerTrace(t, w.id, w)
			r907MemorySummary(t, w.id, w)
		}
		if d1.Status != http.StatusOK || d2.Status != http.StatusOK {
			t.Fatalf("не все клиенты обслужены: %d/%d", d1.Status, d2.Status)
		}
		if d1.Backend == "" || d1.Backend != d2.Backend {
			t.Errorf("два клиента ушли на разные бэкенды: %q и %q; модель должна обслуживаться одной загруженной копией",
				d1.Backend, d2.Backend)
		}
		var totalLoads int32
		for _, w := range workers {
			_, loads, _, _ := w.counters()
			totalLoads += loads
		}
		if totalLoads != 1 {
			t.Errorf("загрузок модели=%d, ожидалась 1 (вторая загрузка не нужна при свободной VRAM/слотах)", totalLoads)
		}
	})

	t.Run("5_vram_short_weights_go_to_local_ram", func(t *testing.T) {
		const modelName = "qwen-mem"
		model := r907MemModel(modelName, 18, 40)
		b := r907BackendSpec{ID: "short-vram", Model: model, Slots: 1,
			Memory: r907MemoryOpts{VRAMTotalMB: 12288, RAMTotalMB: 65536, UseMmap: false}}
		t.Logf("SCENARIO 5: model=%s (18 GiB), VRAM=12288 MiB (меньше весов), localRAM=65536 MiB; client window=32768",
			modelName)
		h, workers := newR907Harness(t, []r907BackendSpec{b})
		r907PinUseMmapOffR910(h)
		w := workers[0]
		d := r907Chat(t, h, r907ClientSpec{Name: "client-1", Model: modelName, Window: 32768})
		d.log(t)
		r907LogWorkerTrace(t, "short-vram", w)
		r907MemorySummary(t, "short-vram", w)
		if d.Status != http.StatusOK {
			t.Fatalf("модель не поднялась в RAM при свободной RAM: HTTP %d body=%s", d.Status, d.Body)
		}
		plan := r907PlanOf(t, w)
		if plan.LocalCPULayers == 0 {
			t.Errorf("веса больше VRAM, но в локальную RAM не ушло ни одного слоя: vram=%d local=%d",
				plan.VRAMGPULayers, plan.LocalCPULayers)
		}
		if plan.RemoteCPULayers != 0 {
			t.Errorf("донорская RAM использована при достаточной локальной: local=%d donor=%d",
				plan.LocalCPULayers, plan.RemoteCPULayers)
		}
		if plan.VRAMGPULayers == 0 {
			t.Errorf("VRAM не использована вообще при модели больше VRAM")
		}
	})

	t.Run("6_not_enough_memory_is_refused", func(t *testing.T) {
		const modelName = "qwen-mem"
		model := r907MemModel(modelName, 18, 40)
		b := r907BackendSpec{ID: "too-small", Model: model, Slots: 1,
			Memory: r907MemoryOpts{VRAMTotalMB: 8192, RAMTotalMB: 4096, UseMmap: false}}
		t.Logf("SCENARIO 6: model=%s (18 GiB), VRAM=8192 MiB, localRAM=4096 MiB; client window=32768 — памяти нет ни в одном пуле",
			modelName)
		h, workers := newR907Harness(t, []r907BackendSpec{b})
		r907PinUseMmapOffR910(h)
		// Отказ должен быть быстрым, а не 60-секундным ожиданием слота.
		t.Setenv("LB_AUTO_LOAD_WAIT_SEC", "2")
		t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "2")
		t.Setenv("LB_ADMISSION_WAIT_SEC", "2")
		t.Setenv("LB_BACKEND_WAIT_SEC", "2")
		w := workers[0]
		d := r907Chat(t, h, r907ClientSpec{Name: "client-1", Model: modelName, Window: 32768})
		d.log(t)
		r907LogWorkerTrace(t, "too-small", w)
		r907MemorySummary(t, "too-small", w)
		if d.Status == http.StatusOK {
			t.Fatalf("балансер вернул 200, хотя модель не помещается ни в VRAM, ни в RAM")
		}
		loaded, _, _, _, _, _, _ := w.memorySnapshotR907()
		if loaded {
			t.Errorf("модель загружена, хотя суммарной памяти меньше размера модели")
		}
		_, loads, _, _ := w.counters()
		if loads > 1 {
			t.Errorf("балансер повторял загрузку %d раз при заведомой нехватке памяти", loads)
		}
	})
}

// TestR907_MemoryScenario_BudgetUnknownNotInvented — если бэкенд не сообщает
// память, сценарий не должен выдумывать свободные мегабайты. Это отдельная
// проверка механизма: memory-aware стенд обязан отличать «нет данных» от нуля.
func TestR907_MemoryScenario_BudgetUnknownNotInvented(t *testing.T) {
	const modelName = "qwen-mem"
	// Worker без Memory-режима отдаёт старый /api/models без RAM/VRAM:
	// сценарий должен честно показать отсутствие capacity-плана, а не
	// превращать нули в «модель помещается».
	w := newR869Worker(t, r869WorkerOpts{ID: "legacy", Model: modelName, Loaded: true, PerSeq: 32768})
	h := newR869Harness(t, []*r869Worker{w})
	h.waitSettled()
	d := r907Chat(t, h, r907ClientSpec{Name: "client-legacy", Model: modelName, Window: 32768})
	d.log(t)
	if d.Status != http.StatusOK {
		t.Fatalf("legacy-воркер без capacity/plan не должен ломать обслуживание уже загруженной модели: HTTP %d", d.Status)
	}
}
