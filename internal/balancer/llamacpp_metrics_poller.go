package balancer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// llamaCppMetricsPoller периодически опрашивает /api/models у каждого
// зарегистрированного llama.cpp бэкенда и обновляет кэш
// metricsMgr.llamaMetrics[backendID].LoadedModels, чтобы WebUI страница
// GGUF Models и API /api/v1/gguf/backends показывали актуальный список
// загруженных в VRAM моделей.
//
// Также опрашивает /api/models/load/progress для отслеживания текущих
// загрузок (State="loading") и заполняет LoadingModels. UI (монитор,
// вкладка бэкендов, GGUF-таб) использует LoadingModels для отображения
// спиннера и elapsed-time «Загружается model-name 25s».
//
// Без этого поллера LoadedModels заполнялись бы только когда balancer
// сам инициирует warmup (см. updateLlamaCppRunningModelInMetrics).
// Но если модель загружена напрямую через cppworker API в обход
// балансера (например, через UI cppworker, или руками), балансер об
// этом не узнает и покажет пустой список.
//
// Адаптивный интервал: при наличии loading-моделей poll идёт раз в 2 сек
// (чтобы UI обновлялся почти в реальном времени), иначе — раз в 30 сек
// (чтобы не нагружать cppworker).
type llamaCppMetricsPoller struct {
	proxy        *Proxy
	interval     time.Duration // базовый интервал (default 30s)
	fastInterval time.Duration // интервал при loading (default 2s)
	httpClient   *http.Client

	mu      sync.Mutex
	running bool
	stopCh  chan struct{}
	// doneCh закрывается, когда цикл опроса ДЕЙСТВИТЕЛЬНО завершился.
	//
	// ЗАЧЕМ (R161, 2026-10-17). Stop() только сигналит о остановке, но не ждёт:
	// тик, уже начатый, продолжает ходить по бэкендам и ПИСАТЬ в кэш метрик.
	// Тесты гейта инжектируют «живой» снимок соседа (400 MB) — а этот поздний
	// тик переписывал его настоящими числами реального стенда
	// (127.0.0.1:18092), и гейт пропускал генерацию:
	//   status = 200, want 503 (рабочий набор 1024 MB, у соседа свободно 400 MB)
	// Флейк воспроизводился и в изоляции: 9 падений из 40 прогонов БЕЗ правок
	// кода продукта. Теперь после Stop() можно дождаться цикла (WaitStopped) и
	// инжектить снимок в уже неподвижное состояние.
	doneCh chan struct{}

	// lastLoadingSeen — время последнего наблюдения loading-моделей.
	// Используется для решения, какой интервал использовать в следующем цикле.
	lastLoadingSeen time.Time

	// R230: кэш параметров архитектуры (n_kv_heads/head_dim_k), добранных из
	// /api/show — /api/models их не отдаёт, а без них AutoTune не может
	// посчитать KV cache (см. arch_enrich.go).
	archMu    sync.Mutex
	archCache map[string]archParams
	// R493-12i: TTL-состояние «свежести» идентичности воркера (см.
	// worker_identity_refresh.go). Идентичность из config.json стареет молча
	// после пересборки воркера, поэтому её нужно переспрашивать у самого узла.
	identityRefresh identityRefreshR493

	// R245: фоновое обновление каталога моделей (refreshStaleModelCatalogs)
	// запускается отдельной горутиной из pollAll. Без учёта в WaitGroup
	// Stop()+WaitStopped() не гарантировали, что чтение p.modelCatalog уже
	// закончилось: тест, который после остановки поллера подменял
	// p.modelCatalog, ловил data race на -race (CI: TestPlacementPlanR96_*).
	catalogWg sync.WaitGroup

	// R528 (2026-11-18): фоновое обновление идентичности воркера
	// (refreshWorkerIdentityR493) идёт отдельной горутиной и пишет в
	// state.Backend под state.mu. Без учёта в WaitGroup Stop()+WaitStopped()
	// НЕ гарантировали, что эти записи закончились: читатель, берущий снимок
	// бэкенда без state.mu (image_lock_followup_test.go:191), ловил data race
	// на -race:
	//   Read at ... TestGPUIndexLock_ExplicitGPUZeroConflictsWithItself
	//   Previous write at ... setNonEmptyR493 <- refreshWorkerIdentityR493
	// Ровно та же история уже была с каталогом моделей (R245) — лечится так же:
	// WaitStopped обязан дождаться и этих горутин.
	identityWg sync.WaitGroup
}

// newLlamaCppMetricsPoller создаёт poller с интервалом по умолчанию 30 секунд.
func newLlamaCppMetricsPoller(proxy *Proxy) *llamaCppMetricsPoller {
	return &llamaCppMetricsPoller{
		proxy:        proxy,
		interval:     30 * time.Second,
		fastInterval: 2 * time.Second,
		httpClient: &http.Client{
			Timeout: 5 * time.Second,
		},
		stopCh: make(chan struct{}),
	}
}

// Start запускает фоновый poll в отдельной горутине. Идемпотентно —
// повторный вызов игнорируется.
func (p *llamaCppMetricsPoller) Start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		return
	}
	p.running = true
	p.stopCh = make(chan struct{})
	// R161: свой канал завершения на каждый запуск — WaitStopped ждёт именно его.
	done := make(chan struct{})
	p.doneCh = done
	go p.loop(done)
	logger.Get().Infow("llamaCppMetricsPoller started", "interval", p.interval)
}

// Stop останавливает фоновый poll.
func (p *llamaCppMetricsPoller) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running {
		return
	}
	p.running = false
	close(p.stopCh)
}

// WaitStopped ждёт, пока цикл опроса действительно завершится (или истечёт d).
//
// Нужен там, где после Stop() состояние кэша должно стать НЕПОДВИЖНЫМ: тесты
// гейта инжектируют снимок соседа, и поздний тик не должен его переписать
// (см. комментарий у doneCh — это и был флейк R161).
func (p *llamaCppMetricsPoller) WaitStopped(d time.Duration) bool {
	deadline := time.Now().Add(d)
	p.mu.Lock()
	done := p.doneCh
	p.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(time.Until(deadline)):
			return false
		}
	}
	// R245: дождаться и фонового обновления каталога (см. catalogWg): иначе
	// возврат из WaitStopped не означает, что p.modelCatalog больше не читают.
	// R528: и фонового обновления идентичности воркера (см. identityWg): иначе
	// поздняя запись в state.Backend гоняется с читателями снимка.
	if !waitGroupWithin(&p.catalogWg, deadline) {
		return false
	}
	return waitGroupWithin(&p.identityWg, deadline)
}

// waitGroupWithin — дождаться группы до дедлайна. Вынесено, чтобы два ожидания
// в WaitStopped (каталог и идентичность) не дублировали код и одинаково
// уважали один и тот же бюджет времени.
func waitGroupWithin(wg *sync.WaitGroup, deadline time.Time) bool {
	waitCh := make(chan struct{})
	go func() { wg.Wait(); close(waitCh) }()
	select {
	case <-waitCh:
		return true
	case <-time.After(time.Until(deadline)):
		return false
	}
}

// loop — основной цикл поллера. Сначала делает немедленный poll
// (чтобы не ждать первый интервал после старта), затем спит interval.
//
// Адаптивный интервал:
//   - Если в предыдущем poll'е были loading-модели (lastLoadingSeen свежее) →
//     следующий poll через fastInterval (2s), чтобы UI обновлялся в реальном времени.
//   - Иначе → через interval (30s), чтобы не нагружать cppworker.
//
// Это позволяет:
//   - мгновенно показывать прогресс загрузки в UI (каждые 2 сек)
//   - не тратить ресурсы, когда загрузок нет (каждые 30 сек)
func (p *llamaCppMetricsPoller) loop(done chan struct{}) {
	// R161: цикл завершается только через этот defer — WaitStopped узнаёт, что
	// поздних записей в кэш метрик больше не будет.
	defer close(done)
	// Немедленный первый poll (для быстрого старта после перезапуска)
	p.pollAll()

	for {
		// Выбираем интервал в зависимости от того, видели ли loading недавно.
		sleepDur := p.interval
		p.mu.Lock()
		seenRecently := !p.lastLoadingSeen.IsZero() && time.Since(p.lastLoadingSeen) < 30*time.Second
		p.mu.Unlock()
		if seenRecently {
			sleepDur = p.fastInterval
		}

		timer := time.NewTimer(sleepDur)
		select {
		case <-p.stopCh:
			timer.Stop()
			return
		case <-timer.C:
			p.pollAll()
		}
	}
}

// pollAll опрашивает все llama.cpp бэкенды параллельно.
func (p *llamaCppMetricsPoller) pollAll() {
	if p.proxy.llamaCppRouter == nil {
		logger.Get().Debugw("llamaCppMetricsPoller: router is nil, skipping")
		return
	}
	backends := p.proxy.llamaCppRouter.getLlamaCppBackendsAll()
	if len(backends) == 0 {
		return
	}

	var wg sync.WaitGroup
	for _, b := range backends {
		wg.Add(1)
		go func(bi backendInfo) {
			defer wg.Done()
			p.pollBackend(bi)
		}(b)
		// R493-12i: раз в TTL переспрашиваем идентичность сборки у самого воркера.
		// Идентичность из config.json/регистрации стареет молча после пересборки
		// узла: живой случай — образ gpu-r261112-2146, а /api/v1/backends показывал
		// 261110-1925.
		//
		// ОТДЕЛЬНОЙ горутиной и БЕЗ wg цикла метрик: узел может не ответить
		// (5-секундный таймаут), и тогда ожидание идентичности удлиняло бы цикл
		// метрик — этим уже ломался тайминг тестов (CI поймал на R6047: ровно
		// 5.01 с). R528: но в identityWg горутина учитывается, чтобы
		// Stop()+WaitStopped() действительно ждали окончания записи в бэкенд.
		p.identityWg.Add(1)
		go func(bi backendInfo) {
			defer p.identityWg.Done()
			p.refreshWorkerIdentityR493(bi)
		}(b)
	}
	wg.Wait()

	// R91 (2026-10-09): тот же цикл обновляет каталог моделей НА ДИСКЕ
	// (LB_MODEL_CATALOG_REFRESH_SEC, default 300 с; 0 = выключить). В отдельной
	// горутине: опрос /api/models/files не должен удлинять цикл метрик.
	p.catalogWg.Add(1)
	go func() {
		defer p.catalogWg.Done()
		p.proxy.refreshStaleModelCatalogs()
	}()
}

// pollBackend опрашивает /api/models у одного бэкенда и обновляет кэш.
//
// R118 (2026-10-14): возвращает true, если состояние бэкенда УДАЛОСЬ узнать
// (запрос прошёл, HTTP 2xx и JSON разобран). Это принципиально для n_ctx-preflight:
// раньше «поллинг не удался» и «модель не загружена» выглядели одинаково
// (loaded_n_ctx=0), и балансер в обоих случаях планировал загрузку — то есть по
// недостоверным данным ВЫГРУЖАЛ подготовленную модель. Теперь вызывающий может
// отличить «состояние неизвестно» от «модели действительно нет».
func (p *llamaCppMetricsPoller) pollBackend(b backendInfo) bool {
	url := fmt.Sprintf("http://%s:%d/api/models", b.host, b.port)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		logger.Get().Debugw("llamaCppMetricsPoller: request failed",
			"backend", b.id, "url", url, "error", err)
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		logger.Get().Debugw("llamaCppMetricsPoller: non-2xx status",
			"backend", b.id, "url", url, "status", resp.StatusCode)
		return false
	}

	// Round 45 (2026-08-19): JSON tags changed from camelCase to snake_case
	// to match cppworker's actual /api/models response. Previous tags caused
	// ALL per-model fields to silently decode to zero values (ContextSize, SizeBytes,
	// NLayers, NEmbd, etc.) because cppworker returns snake_case keys. This broke
	// preflightNCtxReloadIfNeeded which reads LoadedModels[].ContextLength from
	// this cache to decide whether to trigger an async reload. With the bug, the
	// cache always reported loaded_n_ctx=0, causing every /api/chat to trigger
	// a spurious 503 + reload loop.
	//
	// Note: each tag below is "snake,camel" — but Go's encoding/json only
	// honors the FIRST name, so this is effectively snake_case only. The
	// second name is documentation, not a real fallback. If a future cppworker
	// reverts to camelCase, the right fix is a custom UnmarshalJSON, not
	// relying on the comma-list (which doesn't work as expected).
	var data struct {
		Count       int `json:"count"`
		MaxVRAMNCtx int `json:"max_vram_n_ctx"`
		// R857 (2026-12-04): жёсткий потолок окна воркера (CPPWORKER_MAX_N_CTX).
		// 0 = не задан. Нужен preflight, чтобы не планировать reload выше
		// потолка и не ждать полную перезагрузку ради already_loaded.
		MaxNCtx int `json:"max_n_ctx"`
		// R593 (2026-11-19): «тень» резерва VRAM из /api/models — потолок окна с
		// резервом под compute-buffer и размер резерва. Решения по окну НЕ меняют
		// (решение владельца: сначала показать), нужны карточке бэкенда в WebUI,
		// чтобы оператор видел, почему декод упёрся в память.
		MaxVRAMNCtxUnreserved int `json:"max_vram_n_ctx_unreserved"`
		VRAMReserveMB         int `json:"vram_reserve_mb"`
		// R83 §9.2 (2026-09-26): cppworker сообщает, известна ли ему VRAM.
		// Вместе с max_vram_n_ctx==0 это означает «веса не влезают», а не
		// «метрик нет» — см. DecidePreflight.
		VramKnown       bool `json:"vram_known"`
		ModelMaxContext int  `json:"model_max_context"`
		// Round 37 (2026-08-18): feasible + GGUF top-level fields from cppworker.
		// cppworker exposes them since Round 37 in /api/models.
		FeasibleMaxContext int `json:"feasible_max_context"`
		GGUFMaxContext     int `json:"gguf_max_context"`
		// R872: верхнеуровневые поля единого предиката окна (окно, которое
		// воркер обещает по памяти, с различением «нет данных» / «не влезает»).
		FeasibleExactMaxContext int    `json:"feasible_exact_max_context"`
		FeasiblePartialOnly     bool   `json:"feasible_partial_only"`
		FeasibleKnown           bool   `json:"feasible_known"`
		FeasibleDoesNotFit      bool   `json:"feasible_does_not_fit"`
		AvailableVRAMMB         uint64 `json:"available_vram_mb"`
		TotalVRAMMB             uint64 `json:"total_vram_mb"`
		// R115: состав ёмкости раскладки (cppworker R115). Нужен, чтобы балансер
		// и его UI видели, что часть бюджета приходит с удалённых узлов: без этих
		// полей бэкенд в режиме раскладки неотличим от обычного с той же суммой.
		RPCEnabled       bool     `json:"rpc_enabled"`
		RPCServersActive []string `json:"rpc_servers_active"`
		VramLocalFreeMB  uint64   `json:"vram_local_free_mb"`
		VramRemoteFreeMB uint64   `json:"vram_remote_free_mb"`
		VramRemoteNodes  int      `json:"vram_remote_nodes"`
		// R132 (2026-10-16): откуда вклад узлов у СПРАВОЧНЫХ путей —
		// none | cache | probed. Нужен панели: «0 МБ узлов» и «узлы не
		// измерялись» снаружи выглядели одинаково.
		VramRemoteSource string `json:"vram_remote_source"`
		// R348 (2026-10-31): ПОСЛЕДНИЙ измеренный вклад узлов — отдельно от текущего.
		// Через 30 с снимок протухает, и vram_remote_* честно обнуляются (R132), из-за
		// чего «0 МБ узлов» и «7 ГБ донора, измеренные 10 минут назад» в панели
		// выглядели одинаково. Эти поля — только для показа, в решениях не участвуют.
		VramRemoteLastKnownFreeMB  uint64 `json:"vram_remote_last_known_free_mb"`
		VramRemoteLastKnownTotalMB uint64 `json:"vram_remote_last_known_total_mb"`
		VramRemoteLastKnownNodes   int    `json:"vram_remote_last_known_nodes"`
		VramRemoteLastKnownAgeSec  int64  `json:"vram_remote_last_known_age_sec"`
		// R133 (2026-10-16): состояние СОБСТВЕННОГО узла раскладки этой машины
		// (cppworker отдаёт его в /api/models, поле rpc_server). Донор поднимает
		// узел по приказу балансера и обязан отчитаться: enabled (желание),
		// running (процесс), listening (порт) — три разных утверждения.
		RPCServer *struct {
			Enabled   bool   `json:"enabled"`
			Running   bool   `json:"running"`
			Listening bool   `json:"listening"`
			Port      int    `json:"port"`
			Addr      string `json:"addr"`
			PID       int    `json:"pid"`
			Restarts  int    `json:"restarts"`
			LastError string `json:"lastError"`
		} `json:"rpc_server"`
		Models []struct {
			Name             string `json:"name"`
			Path             string `json:"path,omitempty"`
			State            string `json:"state,omitempty"`
			SizeBytes        int64  `json:"size_bytes,sizeBytes,omitempty"`
			LoadingSizeBytes int64  `json:"loading_size_bytes,loadingSizeBytes,omitempty"`
			NLayers          int    `json:"n_layers,nLayers,omitempty"`
			NKvHeads         int    `json:"n_kv_heads,nKvHeads,omitempty"`
			HeadDimK         int    `json:"head_dim_k,headDimK,omitempty"`
			HeadDimV         int    `json:"head_dim_v,headDimV,omitempty"`
			// R705 (2026-11-24): источник ширины головы из /api/models
			// ("gguf" — <arch>.attention.key_length, "computed" — прежняя формула
			// n_embd/n_heads). Пробрасывается в types.LlamaCppModel.HeadDimSource,
			// чтобы R659/AutoTune видели, факт это или оценка.
			HeadDimSource string `json:"head_dim_source,headDimSource,omitempty"`
			// R707 (2026-11-25): раскладка KV по слоям из /api/models. Без неё
			// R659 и AutoTune считают KV по ВСЕМ слоям (плоская формула), что для
			// gemma-4/Qwen3.8 завышает его в 3-7 раз.
			KVPlanSource   string `json:"kv_plan_source,kvPlanSource,omitempty"`
			KVGlobalLayers int    `json:"kv_global_layers,kvGlobalLayers,omitempty"`
			KVSWALayers    int    `json:"kv_swa_layers,kvSwaLayers,omitempty"`
			KVSWAWindow    int    `json:"kv_swa_window,kvSwaWindow,omitempty"`
			HeadDimSWA     int    `json:"head_dim_swa,headDimSwa,omitempty"`
			HeadDimSWAV    int    `json:"head_dim_swa_v,headDimSwaV,omitempty"`
			NKvHeadsSWA    int    `json:"n_kv_heads_swa,nKvHeadsSwa,omitempty"`
			NEmbd          int    `json:"n_embd,nEmbd,omitempty"`
			// R45: ContextSize was the smoking gun. cppworker returns
			// "context_size" but the previous tag was "contextSize", so
			// LoadedModels[].ContextLength was always 0, breaking
			// preflightNCtxReloadIfNeeded's loaded >= requested check.
			ContextSize int `json:"context_size,contextSize,omitempty"`
			// R83 (2026-09-29): слоты модели. Без них балансер держал
			// вместимость 1 и сериализовал запросы, даже когда модель загружена
			// с parallel=2/3 (проверено: два одновременных запроса напрямую в
			// cppworker при parallel=2 — оба 200).
			Parallel int `json:"parallel,omitempty"`
			MaxSlots int `json:"max_slots,maxSlots,omitempty"`
			// R83-fix (2026-09-30): окно одного слота (n_ctx_seq у llama.cpp).
			// Суммарный ContextSize выше слоты делят между собой, поэтому
			// ограничивать клиентский запрос надо именно этим значением.
			ContextPerSeq int `json:"context_per_seq,contextPerSeq,omitempty"`
			// R1101: план классов/слотов и его живая occupancy.
			SlotPlan          *types.SlotPlan              `json:"slot_plan,omitempty"`
			SlotClasses       []types.SlotClassStatus      `json:"slot_classes,omitempty"`
			BatchedSessions   []types.BatchedSessionStatus `json:"batchedSessions,omitempty"`
			KVUnified         bool                         `json:"kv_unified,omitempty"`
			BatchSize         int                          `json:"batch_size,omitempty"`
			GGUFContextLength int                          `json:"gguf_context_length,omitempty"`
			// R1114: спрос из /api/models воркера (snake_case, как и соседние поля).
			Demand *types.SlotDemandSummary `json:"demand,omitempty"`
			// R1115 A+: operator-only MoE/MTP и capability (snake_case).
			OperatorLoad        *types.OperatorLoadOptions `json:"operator_load,omitempty"`
			OperatorLoadPlanned *types.OperatorLoadOptions `json:"operator_load_planned,omitempty"`
			OperatorLoadApplied *types.OperatorLoadOptions `json:"operator_load_applied,omitempty"`
			LoadCapabilities    *types.LoadCapabilities    `json:"load_capabilities,omitempty"`
			MTPStats            *types.MTPStats            `json:"mtp_stats,omitempty"`
			// R346 (2026-10-30): фактический offload. R248 добавил его в ответ
			// воркера (`gpu_layers_actual`), но поллер декодировал только
			// `gpu_layers` — поля, которого в /api/models НЕТ. Из-за этого
			// NumGPULayers приходилось восстанавливать из раскладки слоёв (R213);
			// теперь есть первоисточник, раскладка осталась фолбэком.
			GPULayersActual int `json:"gpu_layers_actual,omitempty"`
			// ActiveQueries/TotalQueries/n_vocab/n_heads здесь НЕ объявляются (R346):
			// поллер их декодировал и выбрасывал — LlamaCppModel таких полей не имеет.
			GPULayers    int    `json:"gpu_layers,gpuLayers,omitempty"`
			Architecture string `json:"architecture,omitempty"`
			Quantization string `json:"quantization,omitempty"`
			VRAMUsage    uint64 `json:"vram_usage,vramUsage,omitempty"`
			SizeVRAM     uint64 `json:"size_vram,sizeVram,omitempty"`
			RAMUsage     uint64 `json:"ram_usage,ramUsage,omitempty"`
			LoadedAt     string `json:"loaded_at,loadedAt,omitempty"`
			// Round 34 (2026-08-12) Phase 2: runtime params (kvCacheType, flashAttnType,
			// useMmap) для profile mismatch detection в preflight_nctx.go.
			KvCacheType   string `json:"kv_cache_type,kvCacheType,omitempty"`
			FlashAttnType int    `json:"flash_attn_type,flashAttnType,omitempty"`
			UseMmap       bool   `json:"use_mmap,useMmap,omitempty"`
			// R933: итоговая раскладка/блокировка из /api/models. Указатели
			// отличают отсутствие поля у старого воркера от 0/false.
			SplitMode *int  `json:"split_mode,splitMode,omitempty"`
			MainGPU   *int  `json:"main_gpu,mainGpu,omitempty"`
			UseMlock  *bool `json:"use_mlock,useMlock,omitempty"`
			// R910: текущие advanced-параметры для owner-сравнения.
			Advanced *types.LlamaAdvanced `json:"advanced,omitempty"`
			// R45 (2026-08-19): per-model feasible + GGUF max context for 3-tier
			// resolution in preflight_helper.go. cppworker has reported these
			// per-model since Round 37 (2026-08-18). The poller used to copy
			// them out of the per-model struct but the struct itself didn't have
			// the fields — they were silently 0. Top-level fallback (line 303)
			// masked the bug, but per-model priority is the whole point of the
			// Round 37 work, so this completes the wire.
			FeasibleMaxContext int `json:"feasible_max_context,omitempty"`
			GGUFMaxContext     int `json:"gguf_max_context,omitempty"`
			// R872 (2026-12-11): поля единого предиката окна. Без них балансер
			// видит только feasible_max_context и не может отличить «числа нет» от
			// «модель не влезает ни при каком окне».
			FeasibleExactMaxContext int  `json:"feasible_exact_max_context,omitempty"`
			FeasiblePartialOnly     bool `json:"feasible_partial_only,omitempty"`
			FeasibleKnown           bool `json:"feasible_known,omitempty"`
			FeasibleDoesNotFit      bool `json:"feasible_does_not_fit,omitempty"`
			// R83 §9.2 (2026-09-26): per-model vram_known (cppworker отдаёт с R83).
			// У загруженной модели он true → preflight может отличить «веса не
			// влезают» от «метрик нет».
			VramKnown bool `json:"vram_known,omitempty"`
			// Round 18 P0.1 (2026-08-03): capabilities (reasoning/vision/tools).
			// cppworker теперь возвращает готовый capabilities объект в /api/models.
			Capabilities *types.ModelCapabilities `json:"capabilities,omitempty"`
			// R83-политика (2026-10-01): указатель, а не bool — «ключ
			// отсутствует» (модель не загружена / старая версия cppworker)
			// должно отличаться от «reasoning выключен». По этому полю
			// балансер решает, расходится ли требование клиента (think=true)
			// с загруженной моделью.
			ReasoningEnabled *bool `json:"reasoning_enabled,reasoningEnabled"`
			// R383 (2026-11-01): раскладка не применилась при загрузке. Воркер
			// отдаёт эти поля с R176, но поллер их не декодировал — балансер не
			// мог ни показать оператору причину, ни лечить (layout_heal.go).
			LayoutDegraded       bool   `json:"layout_degraded,layoutDegraded,omitempty"`
			LayoutDegradedReason string `json:"layout_degraded_reason,layoutDegradedReason,omitempty"`
			// R118.16 (2026-10-14): точная раскладка слоёв из лога llama.cpp
			// (cppworker перехватывает строки `load_tensors: layer N assigned to
			// device X`). Пусто = cppworker не сообщил — потребитель обязан
			// отличить это от «все слои на CPU».
			DeviceLayers []struct {
				Device     string `json:"device"`
				From       int    `json:"from"`
				To         int    `json:"to"`
				Count      int    `json:"count"`
				Node       string `json:"node,omitempty"`
				MemoryType string `json:"memory_type,omitempty"`
			} `json:"device_layers_exact,omitempty"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		logger.Get().Debugw("llamaCppMetricsPoller: decode failed",
			"backend", b.id, "error", err)
		return false
	}

	// Конвертируем в LlamaCppModel
	loadedModels := make([]types.LlamaCppModel, 0, len(data.Models))
	for _, m := range data.Models {
		// Показываем модели в любом состоянии (loaded/loading/error).
		// Фильтрация по "loaded" делается в WebUI при необходимости.
		//
		// R257 (2026-10-28): ПУСТОЕ состояние больше не превращается в "loaded"
		// по умолчанию. Живой дефект (стенд 8 ГБ VRAM): после вытеснения
		// Qwen3.8-27B моделью gemma-4-E4B в снапшот попадали ОБЕ модели как
		// загруженные, и панель предлагала «загруженную» модель, которой нет в
		// памяти (оператор грузил её повторно, получая лишнюю перезагрузку).
		// Пустое состояние = «воркер не сказал»: считаем загруженной только при
		// положительных признаках (время загрузки, окно, занятая память), иначе
		// честно "unknown" — см. resolveModelStateR257.
		state := resolveModelStateR257(m.State, m.LoadedAt, m.ContextSize, m.VRAMUsage, m.RAMUsage)
		// Round 18: cppworker reports sizeBytes=0 для загруженных моделей.
		// loadingSizeBytes содержит реальный file size — fallback на него.
		size := uint64(m.SizeBytes)
		if size == 0 {
			size = uint64(m.LoadingSizeBytes)
		}
		// Round 18b (2026-07-10): cppworker reports quantization="" (баг).
		// Парсим из имени файла (path) если cppworker не вернул.
		quant := m.Quantization
		if quant == "" {
			quant = extractQuantizationFromName(m.Path)
			if quant == "" {
				// Fallback: name без .gguf
				quant = extractQuantizationFromName(m.Name + ".gguf")
			}
		}
		// R66.5: prefer cppworker's size_vram (bytes), fall back to vram_usage (MB legacy).
		// LlamaCppModel.VRAMUsage is in MB, so convert size_vram bytes → MB.
		vram := m.VRAMUsage
		if m.SizeVRAM > 0 {
			vram = m.SizeVRAM / (1024 * 1024)
		}
		// R162 (2026-10-17): переносим ТОЧНУЮ раскладку слоёв по устройствам.
		// Без этого WebUI читал numGpuLayers=0 (cppworker gpu_layers не отдаёт) и
		// показывал «модель целиком на CPU» при фактических слоях на GPU.
		var devLayers []types.DeviceLayerRange
		for _, d := range m.DeviceLayers {
			devLayers = append(devLayers, types.DeviceLayerRange{
				Device: d.Device, From: d.From, To: d.To, Count: d.Count, Node: d.Node,
				MemoryType: d.MemoryType,
			})
		}
		// R213 (2026-10-21): gpu_layers как ФАКТ, а не ноль.
		//
		// Живой дефект (стенд, gemma-4-E4B-it-Q4_K_M загружена с 42/42 слоями на
		// CUDA0): cppworker в /api/models НЕ отдаёт `gpu_layers` вовсе (поля нет в
		// ответе), поэтому NumGPULayers оставался 0, and /api/v1/backends показывал
		// «0 слоёв на GPU». Раскладка device_layers_exact при этом есть и она
		// АВТОРИТЕТНА: если llama.cpp сказал, что N слоёв ушли на GPU, то их N.
		// Считаем только когда сам воркер число не сообщил (>0), чтобы не спорить
		// с явным значением.
		// R346 (2026-10-30): сначала ФАКТ из R248 (`gpu_layers_actual`), затем
		// запрошенное значение (`gpu_layers`, старые воркеры), и только потом
		// восстановление из раскладки (R213). Раньше первого шага не было, и при
		// пустом `gpu_layers` число приходило лишь из device_layers — а если
		// раскладку воркер не перехватил, UI показывал «0 слоёв на GPU».
		gpuLayers := m.GPULayersActual
		if gpuLayers <= 0 {
			gpuLayers = m.GPULayers
		}
		if gpuLayers <= 0 && len(devLayers) > 0 {
			sum := 0
			for _, d := range devLayers {
				if strings.HasPrefix(strings.ToUpper(d.Device), "CPU") {
					continue
				}
				sum += d.Count
			}
			if sum > 0 {
				gpuLayers = sum
			}
		}
		loadedModels = append(loadedModels, types.LlamaCppModel{
			Name:          m.Name,
			Path:          m.Path,
			Size:          size,
			VRAMUsage:     vram,
			RAMUsage:      m.RAMUsage,
			ContextLength: m.ContextSize,
			Parallel:      m.Parallel, // R83: слоты модели (для синхронизации вместимости)
			MaxSlots:      m.MaxSlots, // R83: сколько слотов завёл cppworker (>=1)
			// R83-fix: окно ОДНОГО слота — по нему ограничиваем запрос клиента,
			// а не по суммарному ContextLength.
			ContextPerSeq:       m.ContextPerSeq,
			SlotPlan:            m.SlotPlan,
			SlotClasses:         m.SlotClasses,
			KVUnified:           m.KVUnified,
			Demand:              m.Demand,
			OperatorLoad:        m.OperatorLoad,
			OperatorLoadPlanned: m.OperatorLoadPlanned,
			OperatorLoadApplied: m.OperatorLoadApplied,
			LoadCapabilities:    m.LoadCapabilities,
			MTPStats:            m.MTPStats,
			BatchSize:           m.BatchSize, // R213: было жёстко 0 — воркер это поле отдаёт
			NumGPULayers:        gpuLayers,
			Quantization:        quant,
			State:               state,
			DeviceLayersExact:   devLayers,
			// Round 18: architecture metadata — frontend использует для оценки
			// VRAM/RAM split по слоям (cppworker не сообщает actual per-model usage).
			Architecture: m.Architecture,
			NLayers:      m.NLayers,
			NKvHeads:     m.NKvHeads,
			NEmbd:        m.NEmbd,
			HeadDimK:     m.HeadDimK,
			HeadDimV:     m.HeadDimV,
			// R705: источник ширины ("gguf" | "computed" | "") — без него нельзя
			// отличить измеренную <arch>.attention.key_length от прежней формулы.
			HeadDimSource: m.HeadDimSource,
			// R707: раскладка KV по слоям — из неё R659/AutoTune считают окно,
			// а не по «все слои × одна ширина».
			KVPlanSource:   m.KVPlanSource,
			KVGlobalLayers: m.KVGlobalLayers,
			KVSWALayers:    m.KVSWALayers,
			KVSWAWindow:    m.KVSWAWindow,
			HeadDimSWA:     m.HeadDimSWA,
			HeadDimSWAV:    m.HeadDimSWAV,
			NKvHeadsSWA:    m.NKvHeadsSWA,
			MaxContext:     m.GGUFContextLength,
			LoadedAt:       m.LoadedAt,
			// Round 34 (2026-08-12) Phase 2 + Round 53.2 (2026-08-24):
			// runtime params из /api/models. Pre-R53.2 использовались
			// preflight_nctx.go::paramsMatch() для trigger reload при флаговом
			// mismatch. R53.2 убрал флаговую логику — теперь ТОЛЬКО по n_ctx.
			// Поля остаются в state для отображения в WebUI (/api/v1/backends.loadedModels)
			// и для совместимости с parser (RequestedKvCacheType и т.д. парсятся,
			// но не влияют на reload decision).
			KvCacheType:   m.KvCacheType,
			FlashAttnType: m.FlashAttnType,
			UseMmap:       m.UseMmap,
			SplitMode:     m.SplitMode,
			MainGPU:       m.MainGPU,
			UseMlock:      m.UseMlock,
			Advanced:      m.Advanced,
			// R45 (2026-08-19): wire per-model feasible + GGUF max into the
			// LoadedModels entry so preflight_helper.collectPreflightState can
			// prefer per-model values over top-level (see preflight_helper.go
			// Round 37 per-model block). Without this, the struct held them
			// but the loop never copied them out.
			FeasibleMaxContext: m.FeasibleMaxContext,
			GGUFMaxContext:     m.GGUFMaxContext,
			VramKnown:          m.VramKnown,
			// R872: различение «нет числа» / «не влезает» / «частичная
			// раскладка» доезжает до preflight и объявления окна клиенту.
			FeasibleExactMaxContext: m.FeasibleExactMaxContext,
			FeasiblePartialOnly:     m.FeasiblePartialOnly,
			FeasibleKnown:           m.FeasibleKnown,
			FeasibleDoesNotFit:      m.FeasibleDoesNotFit,
			// Round 18 P0.1 (2026-08-03): capabilities. Если cppworker не вернул
			// (старая версия), вычисляем по имени как fallback.
			// R493-12e (2026-11-12): в fallback передаём ФАКТИЧЕСКОЕ окно
			// загрузки (ContextSize) и GGUF-предел отдельно — раньше сюда
			// дважды шёл GGUFContextLength, и LoadedContextSize показывал
			// физический предел вместо окна копии.
			Capabilities: capabilitiesOrFallback(m.Capabilities, m.Name, m.Architecture, m.ContextSize,
				m.GGUFContextLength, m.ReasoningEnabled != nil && *m.ReasoningEnabled),
			// R83-политика (2026-10-01): nil = cppworker не сообщил.
			ReasoningEnabled: m.ReasoningEnabled,
			// R118.16 (2026-10-14): точная раскладка слоёв — как её напечатал
			// llama.cpp. Копируем как есть: это факт, а не оценка.
			DeviceLayers: deviceLayersFromWire(m.DeviceLayers),
			// R383: факт «раскладка не применена» + слова воркера. Без переноса
			// сюда автолечение и панель видели бы только «загружена».
			LayoutDegraded:       m.LayoutDegraded,
			LayoutDegradedReason: m.LayoutDegradedReason,
			BatchedSessions:      m.BatchedSessions,
		})
	}

	// R230: добрать параметры архитектуры (n_kv_heads/head_dim_k) из /api/show —
	// без них AutoTune не может посчитать KV cache для текущего n_ctx.
	loadedModels = p.enrichLoadedModelsArch(b, loadedModels)

	// R480 (P1-5): отметка «метрика по этому бэкенду СВЕЖАЯ». Отличает «модели
	// нет» от «данные устарели» в гейте переезда сессии (cold_candidate_ttl.go).
	p.proxy.metricsMgr.MarkLlamaCppPolled(b.id, time.Now())

	// Обновляем кэш
	p.proxy.metricsMgr.mu.Lock()
	lm, ok := p.proxy.metricsMgr.llamaMetrics[b.id]
	if !ok {
		lm = &types.LlamaCppMetrics{}
		p.proxy.metricsMgr.llamaMetrics[b.id] = lm
	}
	lm.LoadedModels = loadedModels
	lm.MaxVRAMNCtx = data.MaxVRAMNCtx
	// R857: жёсткий потолок окна воркера. Обновляем из каждого полла: оператор
	// может поднять CPPWORKER_MAX_N_CTX и перезапустить воркер.
	lm.MaxNCtx = data.MaxNCtx
	// R593: «тень» резерва VRAM — справочные числа для карточки бэкенда.
	lm.MaxVRAMNCtxUnreserved = data.MaxVRAMNCtxUnreserved
	lm.VRAMReserveMB = data.VRAMReserveMB
	lm.VramKnown = data.VramKnown
	lm.ModelMaxContext = data.ModelMaxContext
	// Round 37 / R872: per-model feasible/GGUF для 3-tier resolution.
	//
	// R872: верхнеуровневые поля ВОРКЕРА авторитетны — он считает их тем же
	// предикатом памяти, что и решение о загрузке (memfit.WindowCeilings), и
	// публикует различение «нет числа» / «не влезает» / «частичная раскладка».
	// Прежний fallback «максимум по per-model» копил значение между поллами (поле
	// не сбрасывалось), а при не-загруженных моделях подставлял top-level.
	lm.MaxFeasibleContext = data.FeasibleMaxContext
	lm.MaxFeasibleExactContext = data.FeasibleExactMaxContext
	lm.FeasiblePartialOnly = data.FeasiblePartialOnly
	lm.FeasibleKnown = data.FeasibleKnown
	lm.FeasibleDoesNotFit = data.FeasibleDoesNotFit
	lm.GGUFMaxContext = data.GGUFMaxContext
	if !data.FeasibleKnown && len(loadedModels) > 0 {
		// Старый воркер (до R872): top-level не размечен. Прежнее поведение —
		// максимум по per-model — сохраняется, чтобы поля не обнулились там, где
		// раньше они что-то значили.
		for _, m := range loadedModels {
			if m.FeasibleMaxContext > lm.MaxFeasibleContext {
				lm.MaxFeasibleContext = m.FeasibleMaxContext
			}
			if m.GGUFMaxContext > lm.GGUFMaxContext {
				lm.GGUFMaxContext = m.GGUFMaxContext
			}
		}
	}
	lm.AvailableVRAMMB = data.AvailableVRAMMB
	lm.TotalVRAMMB = data.TotalVRAMMB
	// R115: состав ёмкости раскладки. Итог (available_vram_mb) уже включает узлы —
	// эти поля нужны, чтобы различать «всё локально» и «часть по сети», и чтобы
	// WebUI мог показать состав, а не одно число.
	lm.RPCEnabled = data.RPCEnabled
	lm.RPCServersActive = append([]string(nil), data.RPCServersActive...)
	lm.VramLocalFreeMB = data.VramLocalFreeMB
	lm.VramRemoteFreeMB = data.VramRemoteFreeMB
	lm.VramRemoteNodes = data.VramRemoteNodes
	// R132/R133: источник вклада узлов у справочных путей и состояние
	// СОБСТВЕННОГО узла раскладки этого бэкенда (донор отчитывается сам).
	lm.VramRemoteSource = data.VramRemoteSource
	// R348: последний измеренный вклад узлов — для панели, когда текущий снимок
	// протух (иначе «0 МБ узлов» неотличимо от «узлов нет в раскладке»).
	lm.VramRemoteLastKnownFreeMB = data.VramRemoteLastKnownFreeMB
	lm.VramRemoteLastKnownTotalMB = data.VramRemoteLastKnownTotalMB
	lm.VramRemoteLastKnownNodes = data.VramRemoteLastKnownNodes
	lm.VramRemoteLastKnownAgeSec = data.VramRemoteLastKnownAgeSec
	if data.RPCServer != nil {
		// R159: диагностика «что именно воркер сказал про СВОЙ узел». Без неё
		// расхождение «воркер: listening=true / балансер: listening=false»
		// неотличимо от залипшего кэша — ровно это и наблюдалось живьём.
		logger.Get().Debugw(i18n.T("balancer.llamacpp_metrics_poller.rpc_server_from_worker_debug"),
			"backend", b.id, "enabled", data.RPCServer.Enabled,
			"running", data.RPCServer.Running, "listening", data.RPCServer.Listening,
			"pid", data.RPCServer.PID, "port", data.RPCServer.Port)
		lm.RPCNode = &types.RPCNodeStatus{
			Enabled:   data.RPCServer.Enabled,
			Running:   data.RPCServer.Running,
			Listening: data.RPCServer.Listening,
			Port:      data.RPCServer.Port,
			Addr:      data.RPCServer.Addr,
			PID:       data.RPCServer.PID,
			Restarts:  data.RPCServer.Restarts,
			LastError: data.RPCServer.LastError,
		}
	} else {
		lm.RPCNode = nil
	}
	p.proxy.metricsMgr.mu.Unlock()

	// R828 (2026-12-02): снимок «доноров ПО ФАКТУ» следует за метриками: воркер
	// мог поднять или погасить свой rpc-server между тиками, а решение «можно ли
	// этому узлу держать модель» принимается по снимку в горячем пути.
	p.proxy.rebuildDonorIndexR304()

	// R83 (2026-09-29): согласуем вместимость бэкенда с числом слотов модели.
	//
	// Балансер держал MaxConcurrentReqs=1 и СЕРИАЛИЗОВАЛ запросы, хотя модель
	// может обслуживать несколько одновременно (parallel=2/3). Оператору приходилось
	// вручную выставлять вместимость, и при перезагрузке модели её значение
	// расходилось с реальностью. Теперь вместимость подтягивается из факта:
	// сколько слотов завёл cppworker (max_slots), столько запросов балансер и
	// пропускает параллельно; остальные ждут в очереди, как и раньше.
	p.adoptCapacityFromLoadedModels(b.id, loadedModels)

	// R383 (2026-11-01): автолечение вырожденной раскладки. Воркер сообщает
	// layout_degraded, когда узлы переданы, но ни один не стал устройством
	// модели. До этой правки балансер эти поля не читал вовсе, и единственным
	// лечением был ручной перезапуск узла + перезагрузка. Решение «лечить или
	// нет» принимает shouldHealLayoutR383 (только простаивающая модель,
	// раскладка включена, есть узлы, не исчерпаны попытки).
	p.proxy.maybeHealDegradedLayoutR383(b.id, loadedModels)

	// R262 (2026-10-28): «loaded_models» считался как len(списка), то есть с
	// моделями в ЛЮБОМ состоянии (loading/error). Живой факт: в логе стояло
	// «loaded_models:2», когда одна модель ещё грузилась, — диагностика врала и
	// расходилась с API (R257 считает строго state=="loaded"). Теперь поле
	// означает ровно то, что написано, а число пришедших записей — рядом.
	// R813 (2026-11-30): Info — только на ПЕРЕХОД состояния моделей.
	//
	// ЖИВОЙ ФАКТ (прод-архив 12:47): эта строка печаталась каждый опрос каждого
	// бэкенда — ×1086…×2544 в кольце, то есть половина архива. Она не сообщала
	// события: «опять опросили, ничего не изменилось». Оператору нужен переход
	// («загрузилась», «выгрузилась», «сменила окно»), а не тик поллера.
	if changedR813("metrics:"+b.id, modelsFingerprintR813(loadedModels)) {
		logger.Get().Infow("llamaCppMetricsPoller: updated llama.cpp metrics",
			"backend", b.id, "url", url,
			"loaded_models", loadedModelsCountR262(loadedModels),
			"models_reported", len(loadedModels))
	} else {
		logger.Get().Debugw("llamaCppMetricsPoller: состояние моделей не изменилось (R813)",
			"backend", b.id, "url", url,
			"loaded_models", loadedModelsCountR262(loadedModels),
			"models_reported", len(loadedModels))
	}

	// Опрос loading-прогресса (если есть активные загрузки — обновим
	// LoadingModels и переключим poller на быстрый режим).
	p.pollLoadingProgress(b)

	// Состояние бэкенда известно достоверно.
	return true
}

// adoptCapacityFromLoadedModels — R83 (2026-09-29): привести вместимость бэкенда
// в соответствие с числом слотов загруженной модели.
//
// ПОЧЕМУ. cppworker сообщает max_slots (сколько параллельных сессий заведено при
// загрузке: parallel=1 → 1, parallel=3 → 3). Балансер это значение не читал,
// поэтому всегда работал с MaxConcurrentReqs=1 и сериализовал запросы даже к
// модели с тремя слотами. Проверено напрямую: два одновременных запроса к
// cppworker с parallel=2 — оба 200, то есть модель реально готова к параллелизму.
//
// ПРАВИЛА (чтобы не сломать уже настроенные стенды):
//   - берём МАКСИМУМ по загруженным моделям: вместимость бэкенда — это его
//     способность, а не параметр одной модели;
//   - уважаем оператора: если RuntimeMaxConcurrentRequests задан явно (PUT /limits
//     или AGENT_MAX_CONCURRENT_REQUESTS), значение оператора не трогаем;
//   - меняем только когда есть что менять (иначе poller каждые 30 c писал бы
//     состояние и вызывал autosave).
//
// R117 (2026-10-14): пустой список моделей — это НЕ «нечего делать», а факт
// «загруженных моделей нет». Раньше len(models) == 0 отсекался здесь же, поэтому
// слоты выгруженной модели оставались в RuntimeModelSlots (живой замер: unload →
// отчёт всё ещё показывал maxConcurrentRequests=2 при count=0). Теперь пустой
// список приводит к сбросу слотов — см. блок slots <= 0 ниже.
func (p *llamaCppMetricsPoller) adoptCapacityFromLoadedModels(backendID string, models []types.LlamaCppModel) {
	if p == nil || p.proxy == nil || backendID == "" {
		return
	}

	slotsByModel := make(map[string]int)
	for _, m := range models {
		if m.State != "loaded" {
			continue
		}
		n := m.MaxSlots
		if n <= 0 {
			n = m.Parallel
		}
		if n <= 0 || m.Name == "" {
			continue
		}
		slotsByModel[m.Name] = n
	}
	slots := 0
	for _, n := range slotsByModel {
		slots += n
	}
	if slots <= 0 {
		// Слотов нет: либо старая сборка cppworker (не отдаёт max_slots/parallel),
		// либо модель не в состоянии loaded.
		//
		// R117 (2026-10-14): прежнее значение СБРАСЫВАЕМ. Раньше здесь был просто
		// return, и вместимость оставалась от ПРЕДЫДУЩЕЙ загрузки — на живом стенде
		// после unload /api/v1/backends показывал maxConcurrentRequests=2 при
		// count=0 на узле. Выгрузка/загрузка — обычная смена состояния, и «сколько
		// слотов сейчас» обязано следовать за ней; вместо истории резолвер отдаёт
		// консервативную 1 (types.ResolveCapacity).
		state := p.proxy.GetBackend(backendID)
		if state != nil && (state.RuntimeModelSlots != 0 || len(state.RuntimeModelSlotsByModel) != 0) {
			old := state.RuntimeModelSlots
			p.proxy.SetBackendModelSlotsByModel(backendID, nil)
			if logger.Get() != nil {
				logger.Get().Infow(i18n.T("balancer.llamacpp_metrics_poller.slots_missing_capacity_reset_info"),
					"backend", backendID, "old_model_slots", old,
					"loaded_models", len(models),
					"enabled", types.CapacityFromModelSlotsEnabled())
			}
			return
		}
		if logger.Get() != nil {
			logger.Get().Debugw(i18n.T("balancer.llamacpp_metrics_poller.slots_unrecognized_debug"),
				"backend", backendID, "loaded_models", len(models),
				"enabled", types.CapacityFromModelSlotsEnabled())
		}
		return
	}

	state := p.proxy.GetBackend(backendID)
	if state == nil {
		return
	}
	if state.RuntimeModelSlots == slots && slotsEqualR1071(state.RuntimeModelSlotsByModel, slotsByModel) {
		return
	}

	old := state.RuntimeModelSlots
	p.proxy.SetBackendModelSlotsByModel(backendID, slotsByModel)
	logger.Get().Infow(i18n.T("balancer.llamacpp_metrics_poller.capacity_adopted_info"),
		"backend", backendID, "old_model_slots", old, "new_model_slots", slots,
		"models", len(slotsByModel),
		"note", i18n.T("balancer.llamacpp_metrics_poller.capacity_from_slots_note"))
}

// pollLoadingProgress опрашивает /api/models/load/progress у бэкенда и
// обновляет LoadingModels в кэше. Если loading-моделей нет — не трогает
// кэш (оставляет предыдущее значение до следующего успешного опроса).
//
// Также обновляет lastLoadingSeen, чтобы loop() переключился на fastInterval.
func (p *llamaCppMetricsPoller) pollLoadingProgress(b backendInfo) {
	url := fmt.Sprintf("http://%s:%d/api/models/load/progress", b.host, b.port)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		logger.Get().Debugw("llamaCppMetricsPoller: loading-progress request failed",
			"backend", b.id, "url", url, "error", err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 404 — endpoint может быть не реализован в старой версии cppworker.
		// Тихо игнорируем.
		return
	}

	// R65d (2026-09-20) — ИСПРАВЛЕНИЕ ИМЁН ПОЛЕЙ.
	//
	// Было: snake_case-теги (loading_started_at / loading_size_bytes / elapsed_ms)
	// с комментарием «are all snake_case in cppworker». Это НЕВЕРНО: cppworker
	// отдаёт эти поля в camelCase — см. handlers_model.go:838-845:
	//   "loadingStartedAt", "loadingSizeBytes", "elapsedMs"
	// Из-за расхождения ВСЕ три поля декодировались в нули, поэтому:
	//   - balancer не видел реального размера/времени загрузки;
	//   - lastLoadingSeen не обновлялся → поллер не переключался на fastInterval
	//     (2s) и прогресс в мониторе не обновлялся в реальном времени.
	//
	// WebUI-страница GGUF спасалась тем, что ходит напрямую через
	// /api/v1/gguf/backends/{id}/proxy/... и читает camelCase (см.
	// webui/js/modules/gguf-load-progress.js:94-96).
	//
	// Go не поддерживает несколько имён в одном теге, поэтому указываем
	// camelCase (фактический формат) и дополнительно пробуем snake_case через
	// custom fallback ниже — на случай будущего перехода cppworker.
	var data struct {
		Count  int `json:"count"`
		Models []struct {
			Name             string `json:"name"`
			State            string `json:"state"`
			LoadingStartedAt string `json:"loadingStartedAt"`
			LoadingSizeBytes int64  `json:"loadingSizeBytes"`
			ElapsedMs        int64  `json:"elapsedMs"`
			Error            string `json:"error"`

			// snake_case-алиасы (старые версии / другой сериализатор).
			LoadingStartedAtSnake string `json:"loading_started_at"`
			LoadingSizeBytesSnake int64  `json:"loading_size_bytes"`
			ElapsedMsSnake        int64  `json:"elapsed_ms"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		logger.Get().Debugw("llamaCppMetricsPoller: loading-progress decode failed",
			"backend", b.id, "error", err)
		return
	}

	loading := make([]types.LlamaCppModel, 0, len(data.Models))
	for _, m := range data.Models {
		state := m.State
		if state == "" {
			state = "loading"
		}
		// Приоритет camelCase (фактический формат), fallback на snake_case.
		startedAt := m.LoadingStartedAt
		if startedAt == "" {
			startedAt = m.LoadingStartedAtSnake
		}
		sizeBytes := m.LoadingSizeBytes
		if sizeBytes == 0 {
			sizeBytes = m.LoadingSizeBytesSnake
		}
		loading = append(loading, types.LlamaCppModel{
			Name:             m.Name,
			State:            state,
			Size:             uint64(sizeBytes),
			LoadingStartedAt: &startedAt,
			LoadingSizeBytes: sizeBytes,
			LoadingError:     m.Error,
		})
	}

	p.proxy.metricsMgr.mu.Lock()
	lm, ok := p.proxy.metricsMgr.llamaMetrics[b.id]
	if !ok {
		lm = &types.LlamaCppMetrics{}
		p.proxy.metricsMgr.llamaMetrics[b.id] = lm
	}
	lm.LoadingModels = loading
	p.proxy.metricsMgr.mu.Unlock()

	if len(loading) > 0 {
		// Переключаем poller на быстрый режим (если ещё не там).
		p.mu.Lock()
		p.lastLoadingSeen = time.Now()
		p.mu.Unlock()
		logger.Get().Debugw("llamaCppMetricsPoller: loading models observed",
			"backend", b.id, "count", len(loading))
	}
}

// capabilitiesOrFallback — если cppworker вернул capabilities, используем их.
// Иначе вычисляем по имени модели (fallback для старых cppworker).
//
// Round 18 P0.1 (2026-08-03). R493-12e (2026-11-12): два разных числа —
// окно загруженной копии (contextSize) и физический предел GGUF
// (ggufContextLength); путать их нельзя, иначе одна и та же модель
// показывает с разных узлов разный «размер контекста».
func capabilitiesOrFallback(cppCaps *types.ModelCapabilities, name, architecture string, contextSize, ggufContextLength int, reasoningEnabled bool) *types.ModelCapabilities {
	if cppCaps != nil {
		// cppworker вернул — приоритет.
		return cppCaps
	}
	caps := types.CapabilitiesFromModelInfo(name, reasoningEnabled, architecture, contextSize, ggufContextLength)
	return &caps
}

// deviceLayersFromWire — R118.16 (2026-10-14): перевести точную раскладку слоёв
// из ответа cppworker в тип состояния балансера.
//
// Отдельная функция, потому что поля анонимной структуры-декодера наружу не
// отдаются. Пустой вход остаётся nil («cppworker не сообщил»), а не пустым
// слайсом: потребитель обязан отличать «неизвестно» от «слоёв нет».
func deviceLayersFromWire(in []struct {
	Device     string `json:"device"`
	From       int    `json:"from"`
	To         int    `json:"to"`
	Count      int    `json:"count"`
	Node       string `json:"node,omitempty"`
	MemoryType string `json:"memory_type,omitempty"`
}) []types.DeviceLayerRange {
	if len(in) == 0 {
		return nil
	}
	out := make([]types.DeviceLayerRange, 0, len(in))
	for _, r := range in {
		out = append(out, types.DeviceLayerRange{
			Device:     r.Device,
			From:       r.From,
			To:         r.To,
			Count:      r.Count,
			Node:       r.Node,
			MemoryType: r.MemoryType,
		})
	}
	return out
}
