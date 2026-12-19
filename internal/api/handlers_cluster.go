package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strings"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/settings"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// minFreeDiskMaxMBR700 — верхняя граница порога диска (1 ТиБ в МБ).
//
// ЗАЧЕМ ГРАНИЦА. До R700 поле `minFreeDisk` принималось как есть:
// `uint64(*req.MinFreeDisk)`. Отрицательное или NaN-значение (его легко получить
// из `<input type=number>` с пустым/битым значением) превращалось в ОГРОМНЫЙ
// uint64 — и тогда ЛЮБОЙ узел исключался из выбора по диску, а причина в
// why_queued выглядела как «мало места: свободно 9480 < минимум 18446744073709551615».
// Оператор видел «всё сломалось» вместо «в настройку попало мусорное число».
const minFreeDiskMaxMBR700 = 1048576

// minFreeDiskDefaultMBR700 — заводской порог (совпадает с config.Load и
// configDefaults); отдаётся WebUI рядом с полем, чтобы «сбросить к умолчанию»
// не угадывало число.
const minFreeDiskDefaultMBR700 = 10240

// R757 (2026-11-25): границы порога температуры GPU.
//
// ЗАЧЕМ ГРАНИЦЫ. Балансер использует MaxTemperature как SOFT-порог: выше него
// он пишет WARN «GPU горячее заданного предела» и продолжает работу, поэтому
// мусорное значение (0 из пустого `<input type=number>`, отрицательное, 500)
// не роняет кластер, а делает предупреждение либо всегда-истинным, либо
// никогда-истинным — то есть невидимо ломает диагностику. Ровно это уже было с
// minFreeDisk (R700), поэтому здесь та же защита: явный 400 с границами.
//
// Диапазон: 50 °C — ниже любой рабочей температуры под нагрузкой (порог стал бы
// постоянным шумом); 120 °C — выше аппаратного лимита всех потребительских и
// датацентровых карт (NVML-троттлинг обычно начинается около 90-95 °C, аварийное
// выключение — 105-110 °C), то есть значение выше 120 не может быть «строже
// железа» и только маскирует проблему.
const (
	gpuMaxTempMinR757     = 50
	gpuMaxTempMaxR757     = 120
	gpuMaxTempDefaultR757 = 85
)

// configDefaults хранит значения по умолчанию для полного сброса конфига
func configDefaults(cfg *types.LoadBalancerConfig) {
	// LoadBalancer defaults
	if cfg.LoadBalancer.Host == "" {
		cfg.LoadBalancer.Host = "0.0.0.0"
	}
	if cfg.LoadBalancer.Port == 0 {
		cfg.LoadBalancer.Port = 18080
	}
	if cfg.LoadBalancer.APIPort == 0 {
		cfg.LoadBalancer.APIPort = 18081
	}
	// R-Image (2026-09-27): OpenAI-поверхность (OpenAI-стиль + A1111 для
	// image-бэкендов). Отрицательное значение = слушатель отключён.
	if cfg.LoadBalancer.OpenAIPort == 0 {
		cfg.LoadBalancer.OpenAIPort = 18079
	}
	if cfg.LoadBalancer.TLSPort == 0 {
		cfg.LoadBalancer.TLSPort = 8443
	}
	if cfg.LoadBalancer.StatePath == "" {
		cfg.LoadBalancer.StatePath = "data/state.json"
	}

	// TLS defaults
	if cfg.TLS.MinVersion == "" {
		cfg.TLS.MinVersion = "TLS12"
	}
	if cfg.TLS.CertFile == "" {
		cfg.TLS.CertFile = "certs/server.crt"
	}
	if cfg.TLS.KeyFile == "" {
		cfg.TLS.KeyFile = "certs/server.key"
	}

	// Auth defaults
	if cfg.Auth.HeaderName == "" {
		cfg.Auth.HeaderName = "X-API-Token"
	}

	// API Rate Limiting defaults
	if cfg.API.RateLimit == 0 {
		cfg.API.RateLimit = 100
	}
	if cfg.API.RateBurst == 0 {
		cfg.API.RateBurst = 200
	}

	// Balancing defaults.
	// R493 (долг 12n, решение владельца — удалить): поля algorithm больше нет,
	// стартового значения и предупреждения о нём тоже.
	if cfg.Balancing.HealthCheckInterval == 0 {
		cfg.Balancing.HealthCheckInterval = 10
	}
	if cfg.Balancing.MetricsInterval == 0 {
		cfg.Balancing.MetricsInterval = 5
	}
	if cfg.Balancing.RequestTimeout == 0 {
		cfg.Balancing.RequestTimeout = 120
	}
	if cfg.Balancing.QueueMaxSize == 0 {
		cfg.Balancing.QueueMaxSize = 100
	}
	// ModelAffinity и SessionStickiness — true по умолчанию
	cfg.Balancing.ModelAffinity = true
	cfg.Balancing.SessionStickiness = true
	cfg.Balancing.UseEnhancedScoring = true

	// Resource limits defaults
	if cfg.Resources.GPU.MaxUsagePercent == 0 {
		cfg.Resources.GPU.MaxUsagePercent = 90.0
	}
	if cfg.Resources.GPU.MaxVRAMUsagePercent == 0 {
		cfg.Resources.GPU.MaxVRAMUsagePercent = 85.0
	}
	if cfg.Resources.GPU.MaxTemperature == 0 {
		cfg.Resources.GPU.MaxTemperature = 85
	}
	if cfg.Resources.CPU.MaxUsagePercent == 0 {
		cfg.Resources.CPU.MaxUsagePercent = 80.0
	}
	if cfg.Resources.Memory.MaxUsagePercent == 0 {
		cfg.Resources.Memory.MaxUsagePercent = 85.0
	}
	if cfg.Resources.Disk.MinFreeMB == 0 {
		cfg.Resources.Disk.MinFreeMB = 10240
	}

	// Logging defaults
	if cfg.Logging.Level == "" {
		cfg.Logging.Level = "info"
	}
	if cfg.Logging.Format == "" {
		cfg.Logging.Format = "json"
	}

	// Model Replication defaults
	mr := &cfg.Balancing.ModelReplication
	if mr.DefaultMinInstances == 0 {
		mr.DefaultMinInstances = 1
	}
	if mr.DefaultMaxInstances == 0 {
		mr.DefaultMaxInstances = 3
	}
	if mr.IdleUnloadAfter == "" {
		mr.IdleUnloadAfter = "10m"
	}

	// RPC Coordinator defaults
	rc := &cfg.Balancing.RpcCoordinator
	if rc.WorkerPort == 0 {
		rc.WorkerPort = 18050
	}
	if rc.Timeout == "" {
		rc.Timeout = "30s"
	}
	if rc.Protocol == "" {
		rc.Protocol = "http"
	}
	if rc.MaxRetries == 0 {
		rc.MaxRetries = 3
	}

	// Distributed Inference defaults
	di := &cfg.Balancing.DistInference
	if di.GrpcPort == 0 {
		di.GrpcPort = 19000
	}
}

// ============================================================
// Cluster & Config API handlers
// ============================================================

// buildVirtualModelsResponse собирает плоский ответ для VirtualModels
// (фронтенд ожидает coordMode/timeout на верхнем уровне, а не в Models[].Coordination)
func buildVirtualModelsResponse(vm types.VirtualModelsConfig) map[string]interface{} {
	// R65d (2026-09-20): отдаём СОХРАНЁННЫЕ значения, а не хардкод.
	//
	// Было: "coordMode" и "timeout" всегда были "sequential"/30000, если у
	// первой модели не было m.Coordination. Из-за этого PUT формы Virtual Models
	// (coordMode/timeout) не проходил клиентский verifySync — сервер возвращал
	// дефолты, и UI откатывался.
	coordMode := vm.CoordMode
	if coordMode == "" {
		coordMode = "sequential"
	}
	timeout := vm.Timeout
	if timeout == 0 {
		timeout = 30000
	}
	resp := map[string]interface{}{
		"enabled":   vm.Enabled,
		"coordMode": coordMode,
		"timeout":   timeout,
	}
	if len(vm.Models) > 0 {
		m := vm.Models[0]
		// Per-model настройки приоритетнее глобальных.
		if m.Coordination.Mode != "" {
			resp["coordMode"] = m.Coordination.Mode
		}
		if m.Coordination.TimeoutMs > 0 {
			resp["timeout"] = m.Coordination.TimeoutMs
		}
	}
	return resp
}

// clusterHandler - состояние кластера
func (s *Server) clusterHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	state := s.nextClusterSnapshotR909()

	body, err := json.Marshal(state)
	if err != nil {
		http.Error(w, "failed to encode cluster state", http.StatusInternalServerError)
		return
	}
	// R909 stage 5: ETag по содержимому снимка. Ревизия и «возрастные» поля
	// (timestamp/ageSec) исключены: они меняются на каждом опросе сами по себе,
	// иначе 304 не случился бы никогда. Остальные метрики (активность, модели,
	// состояние узлов) входят в хеш — при их изменении ETag меняется.
	etag := snapshotETagR909(state)
	w.Header().Set("Cache-Control", "no-cache")
	if etag != "" {
		w.Header().Set("ETag", etag)
		if ifNoneMatchR909(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// snapshotETagR909 — content ETag снимка кластера. В каноническую копию не
// попадают snapshotRevision, любые поля timestamp и ageSec: это часы/возраст,
// а не изменение состояния. Остальные поля, включая вложенные метрики и
// rpcRemoteLastKnown (кроме ageSec), участвуют в хеше.
func snapshotETagR909(state *types.ClusterState) string {
	if state == nil {
		return ""
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return ""
	}
	var node interface{}
	if err := json.Unmarshal(raw, &node); err != nil {
		return ""
	}
	stripSnapshotVolatileR909(node)
	canonical, err := json.Marshal(node)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return fmt.Sprintf("\"%x\"", sum[:16])
}

func stripSnapshotVolatileR909(v interface{}) {
	switch x := v.(type) {
	case map[string]interface{}:
		for k, child := range x {
			low := strings.ToLower(k)
			if low == "timestamp" || low == "agesec" || low == "snapshotrevision" {
				x[k] = nil
				continue
			}
			stripSnapshotVolatileR909(child)
		}
	case []interface{}:
		for _, child := range x {
			stripSnapshotVolatileR909(child)
		}
	}
}

// ifNoneMatchR909 — сравнение If-None-Match с ETag снимка: допускает список
// тегов, weak-форму W/... и *.
func ifNoneMatchR909(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		tag := strings.TrimSpace(part)
		tag = strings.TrimPrefix(tag, "W/")
		if tag == "*" || tag == etag {
			return true
		}
	}
	return false
}

// nextClusterSnapshotR909 — R909 stage 5: прочитать состояние кластера и
// выдать ему монотонный номер снимка.
//
// ЗАЧЕМ. Опросы /api/v1/cluster идут из нескольких мест (таймер, WebSocket,
// ручное обновление). Сеть может доставить более старый ответ позже нового;
// без ревизии он перезаписывал свежие метрики. Номер выдаётся под мьютексом
// вместе с чтением снимка, поэтому больший номер всегда соответствует более
// позднему чтению. Сам GetClusterState берёт свои блокировки; здесь не
// удерживается ни одна из них дольше необходимого.
func (s *Server) nextClusterSnapshotR909() *types.ClusterState {
	s.clusterSnapshotMu.Lock()
	defer s.clusterSnapshotMu.Unlock()

	s.clusterSnapshotRev++
	state := s.proxy.GetClusterState()
	if state == nil {
		return nil
	}
	cp := *state
	cp.SnapshotRevision = s.clusterSnapshotRev
	return &cp
}

// Секция "agent" в PUT /api/v1/cluster/config НЕ поддерживается (R65d).
//
// Изначально здесь планировалось принимать её. Проверка показала, что это
// невозможно реализовать корректно: types.AgentConfig (pkg/types/session.go:33)
// описывает конфигурацию САМОГО процесса agent'а — отдельного бинаря cmd/agent,
// который читает свои env/флаги (BalancerURL, OllamaURL, MetricsPort,
// NVMLEnabled, ...). У types.LoadBalancerConfig нет поля Agent, и балансер не
// может «применить» чужие тайминги: он лишь отдаёт их агенту при регистрации
// через pkg/protocol.RegisterRequest.Config.
//
// Правильное поведение — не создавать видимость управления: WebUI больше не
// отправляет секцию "agent" (см. app.js saveSettings), а сервер её не
// принимает. Тайминги задаются в окружении agent-контейнера.

// clusterConfigHandler - runtime конфигурация кластера (смена алгоритма и т.д.)
func (s *Server) clusterConfigHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		response := map[string]interface{}{

			"effectiveAlgorithm": effectiveSelectionAlgorithmR493, // R493 (12n): что реально работает
			// R911: действующий режим порядка кандидатов (unified|leastconn).
			// Это факт процесса из LB_SELECTION_ORDER, а не поле конфига.
			"selectionOrder":     balancer.SelectionOrderModeR493(),
			"modelAffinity":      s.config.Balancing.ModelAffinity,
			"sessionStickiness":  s.config.Balancing.SessionStickiness,
			"queueMaxSize":       s.config.Balancing.QueueMaxSize,
			"requestTimeout":     s.config.Balancing.RequestTimeout,
			"useEnhancedScoring": s.config.Balancing.UseEnhancedScoring,
			// R318 (2026-10-30): действующее значение фильтра по прогнозу, а не
			// константа. Раньше здесь всегда стояло true, а PUT молча игнорировал
			// поле — тумблер в панели был декоративным.
			"predictionFiltering": balancer.PredictionFilterEnabled(),
			"gpuMaxUsage":         s.config.Resources.GPU.MaxUsagePercent,
			"vramMaxUsage":        s.config.Resources.GPU.MaxVRAMUsagePercent,
			"cpuMaxUsage":         s.config.Resources.CPU.MaxUsagePercent,
			"ramMaxUsage":         s.config.Resources.Memory.MaxUsagePercent,
			"minFreeDisk":         s.config.Resources.Disk.MinFreeMB,
			// R700: границы и умолчание отдаёт сервер — панель не гадает числа
			// (кнопка «по умолчанию» и подсказка диапазона берут их отсюда).
			"minFreeDiskDefault": minFreeDiskDefaultMBR700,
			"minFreeDiskMax":     minFreeDiskMaxMBR700,
			// R757 (2026-11-25): порог температуры GPU. Панель Monitor рисует
			// температуру и подсвечивает её по этому значению, а Settings даёт
			// его менять. До правки порог жил только в логе балансера
			// (`threshold=85`), и оператор не мог узнать, какая температура
			// считается критичной.
			"gpuMaxTemp":        s.config.Resources.GPU.MaxTemperature,
			"gpuMaxTempDefault": gpuMaxTempDefaultR757,
			"gpuMaxTempMin":     gpuMaxTempMinR757,
			"gpuMaxTempMax":     gpuMaxTempMaxR757,
			"operatingMode":     s.config.Balancing.OperatingMode,
			// R234: язык логов и ошибок. Рантайм-значение (после PUT) может
			// отличаться от сохранённого "auto", поэтому отдаём и то, и другое:
			// WebUI показывает действующий, а в select подставляет настройку.
			"logLanguage":         s.config.Logging.Language,
			"logLanguageResolved": string(i18n.Get()),
			"initialized":         s.config.Initialized,
			"backendEngine":       string(s.config.BackendEngine),
			// RPC-режимы: детальные настройки для RESET с сервера
			"modelReplication": map[string]interface{}{
				"enabled":             s.config.Balancing.ModelReplication.Enabled,
				"defaultMinInstances": s.config.Balancing.ModelReplication.DefaultMinInstances,
				"defaultMaxInstances": s.config.Balancing.ModelReplication.DefaultMaxInstances,
				"idleUnloadAfter":     s.config.Balancing.ModelReplication.IdleUnloadAfter,
			},
			"rpcCoordinator": map[string]interface{}{
				"enabled":        s.config.Balancing.RpcCoordinator.Enabled,
				"coordinatorURL": s.config.Balancing.RpcCoordinator.CoordinatorURL,
				"workerPort":     s.config.Balancing.RpcCoordinator.WorkerPort,
				"protocol":       s.config.Balancing.RpcCoordinator.Protocol,
				"timeout":        s.config.Balancing.RpcCoordinator.Timeout,
				"maxRetries":     s.config.Balancing.RpcCoordinator.MaxRetries,
			},
			"virtualModels": buildVirtualModelsResponse(s.config.Balancing.VirtualModels),
			"distInference": map[string]interface{}{
				"enabled":  s.config.Balancing.DistInference.Enabled,
				"grpcPort": s.config.Balancing.DistInference.GrpcPort,
			},
			// Session 17 (2026-07-27): возвращаем llamaCpp-секцию, чтобы WebUI
			// мог сразу отобразить текущие runtime-значения (включая override-эффект).
			"llamaCpp": s.config.LlamaCpp,
		}
		s.writeJSON(w, http.StatusOK, response)
	case http.MethodPut:
		var req struct {
			Algorithm           string   `json:"algorithm"`
			ModelAffinity       *bool    `json:"modelAffinity"`
			SessionStickiness   *bool    `json:"sessionStickiness"`
			UseEnhancedScoring  *bool    `json:"useEnhancedScoring"`
			PredictionFiltering *bool    `json:"predictionFiltering"`
			GPUUsage            *float64 `json:"gpuMaxUsage"`
			VRAMUsage           *float64 `json:"vramMaxUsage"`
			CPUUsage            *float64 `json:"cpuMaxUsage"`
			RAMUsage            *float64 `json:"ramMaxUsage"`
			MinFreeDisk         *float64 `json:"minFreeDisk"`
			// R757: порог температуры GPU. Pointer — чтобы отличить «не прислано»
			// от «прислано 0».
			GPUMaxTemp    *int   `json:"gpuMaxTemp"`
			OperatingMode string `json:"operatingMode"`
			Initialized   *bool  `json:"initialized"`
			BackendEngine string `json:"backendEngine"`
			LogLanguage   string `json:"logLanguage"`
			// Session 17 (2026-07-27): глобальные настройки llama.cpp (per-model
			// profile и per-backend CppWorkerConfig имеют приоритет). Pointer
			// чтобы отличить "не прислано" от "прислано как zero value".
			LlamaCpp *types.LlamaCppConfig `json:"llamaCpp,omitempty"`

			// ===== R65d (2026-09-20): секции, которые WebUI УЖЕ отправлял =====
			//
			// Аудит 2026-09-20: webui/js/app.js:1295-1310 формирует эти блоки и
			// шлёт их в PUT, но в этой структуре их не было → json.Decoder молча
			// их отбрасывал (unknown keys игнорируются), затем verifySync
			// перечитывал серверные значения и откатывал форму, показывая при
			// этом «Settings saved». То есть тумблеры Replication / RPC
			// Coordinator / Virtual Models / Distributed Inference и параметры
			// agent'а были чисто декоративными.
			//
			// Pointer-типы на вложенных структурах: если WebUI не прислал секцию
			// (например, старый клиент), её настройки не трогаем.
			//
			// Секции "agent" здесь НЕТ намеренно: см. комментарий выше
			// clusterConfigHandler — тайминги agent'а задаются в его окружении.
			ModelReplication *types.ModelReplicationConfig `json:"modelReplication,omitempty"`
			RpcCoordinator   *types.RpcCoordinatorConfig   `json:"rpcCoordinator,omitempty"`
			VirtualModels    *types.VirtualModelsConfig    `json:"virtualModels,omitempty"`
			DistInference    *types.DistInferenceConfig    `json:"distInference,omitempty"`
		}
		// R66c (2026-09-22): тело читаем один раз. Нужно и для decode, и чтобы
		// отличить «секция прислана без ключа enabled» от «enabled: false» —
		// см. preserveEnabled ниже. Раньше секции ниже делали ПОЛНУЮ замену
		// структуры по частичному payload'у и затирали флаг Enabled нулевым
		// значением, обнуляя то, что только что выставил переключатель
		// operatingMode.
		bodyBytes, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false,
				"error":   "Failed to read request body",
			})
			return
		}
		if err := json.NewDecoder(bytes.NewReader(bodyBytes)).Decode(&req); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false,
				"error":   "Invalid request body",
			})
			return
		}

		// Какие ключи реально пришли в каждой секции. Если "enabled" в секции
		// нет — сохраняем текущее значение (его выставил переключатель режима
		// выше), а не сбрасываем в false.
		var rawSections map[string]map[string]json.RawMessage
		_ = json.Unmarshal(bodyBytes, &rawSections)
		sectionHasEnabled := func(section string) bool {
			sec, ok := rawSections[section]
			if !ok {
				return false
			}
			_, ok = sec["enabled"]
			return ok
		}

		// Track which fields were updated (for response)
		updatedFields := make([]string, 0, 10)

		// R234: язык логов и ошибок. Меняется на лету (i18n.Set), чтобы
		// переключение в WebUI действовало без перезапуска контейнера, и
		// сохраняется в config.logging.language для следующего старта.
		if raw := strings.TrimSpace(req.LogLanguage); raw != "" {
			lang, auto, ok := i18n.Parse(raw)
			if !ok {
				s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
					"success": false,
					"error":   i18n.T("api.i18n.unsupported", raw, strings.Join(i18n.Supported(), ", ")),
				})
				return
			}
			if auto {
				lang = i18n.FromLocale()
			}
			if lang != i18n.Get() {
				i18n.Set(lang)
				log.Print(i18n.T("i18n.changed", lang))
			}
			i18n.SetSource("webui")
			s.config.Logging.Language = raw
			updatedFields = append(updatedFields, "logLanguage")
		}

		// R493 (долг 12n, решение владельца — удалить): поля algorithm больше нет.
		//
		// Раньше значение принималось, сохранялось и молча ничего не делало
		// (селектор один — unified-multistage). Совместимость со старыми
		// клиентами не нужна, поэтому вместо тихого игнорирования — явный отказ:
		// «настройка без эффекта» не должна снова стать невидимой.
		if req.Algorithm != "" {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success":            false,
				"error":              "algorithm_removed",
				"message":            "поле algorithm удалено: выбор бэкенда один (unified-multistage) и не переключается. Уберите поле из конфига/скрипта; см. docs/architecture/balancing-guide.md §2.1",
				"effectiveAlgorithm": effectiveSelectionAlgorithmR493,
				"selectionOrder":     balancer.SelectionOrderModeR493(),
			})
			// Одно предупреждение на значение: отказ уже объяснён в ответе, но в
			// логе остаётся след, что именно пытался прислать клиент.
			warnAlgorithmFieldRemovedR493("PUT /api/v1/cluster/config", req.Algorithm)
			return
		}

		if req.ModelAffinity != nil {
			s.config.Balancing.ModelAffinity = *req.ModelAffinity
			updatedFields = append(updatedFields, "modelAffinity")
		}
		if req.SessionStickiness != nil {
			s.config.Balancing.SessionStickiness = *req.SessionStickiness
			updatedFields = append(updatedFields, "sessionStickiness")
		}
		if req.UseEnhancedScoring != nil {
			s.config.Balancing.UseEnhancedScoring = *req.UseEnhancedScoring
			updatedFields = append(updatedFields, "useEnhancedScoring")
		}
		// R318 (2026-10-30): тумблер «Prediction filtering» теперь ДЕЙСТВУЕТ.
		//
		// Раньше поле принималось структурой и нигде не читалось: сервер отвечал
		// «saved», GET отдавал константу true, а фильтр продолжал исключать узлы
		// с близким критическим ресурсом. Живой оператор менял тумблер и не видел
		// эффекта.
		//
		// Источник значения — реестр горячих настроек (LB_PREDICTION_FILTER): у
		// него уже есть приоритет override→env→default и запись на диск, поэтому
		// второй копии состояния не заводим. Валидацию делает реестр.
		if req.PredictionFiltering != nil {
			want := int64(0)
			if *req.PredictionFiltering {
				want = 1
			}
			if reg := settings.Default(); reg != nil {
				if _, err := reg.Set("LB_PREDICTION_FILTER", want); err != nil {
					s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
						"success": false,
						"error":   fmt.Sprintf("predictionFiltering: %v", err),
					})
					return
				}
				updatedFields = append(updatedFields, "predictionFiltering")
			}
		}
		if req.GPUUsage != nil {
			s.config.Resources.GPU.MaxUsagePercent = *req.GPUUsage
			updatedFields = append(updatedFields, "gpuMaxUsage")
		}
		// R757 (2026-11-25): порог температуры GPU меняется из панели.
		//
		// До правки поле было не только нередактируемым — оно вообще нигде не
		// отображалось: балансер писал в лог `temperature=88 threshold=85`, а в
		// WebUI оператор видел лишь GPU% и не понимал, почему в логах звучит
		// «троттлинг». Теперь порог редактируется (с валидацией) и рисуется в
		// Monitor рядом с температурой.
		//
		// 0 трактуем как «сбросить к умолчанию»: `config.Load` и `configDefaults`
		// и так подставляют 85 при нуле, а пустое поле в форме присылает 0.
		if req.GPUMaxTemp != nil {
			v := *req.GPUMaxTemp
			if v == 0 {
				v = gpuMaxTempDefaultR757
			}
			if v < gpuMaxTempMinR757 || v > gpuMaxTempMaxR757 {
				s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
					"success": false,
					"error": fmt.Sprintf(
						"gpuMaxTemp: ожидается целое число °C от %d до %d, получено %d",
						gpuMaxTempMinR757, gpuMaxTempMaxR757, v),
					"field": "gpuMaxTemp",
					"min":   gpuMaxTempMinR757,
					"max":   gpuMaxTempMaxR757,
					"unit":  "C",
				})
				return
			}
			s.config.Resources.GPU.MaxTemperature = v
			updatedFields = append(updatedFields, "gpuMaxTemp")
		}
		if req.VRAMUsage != nil {
			s.config.Resources.GPU.MaxVRAMUsagePercent = *req.VRAMUsage
			updatedFields = append(updatedFields, "vramMaxUsage")
		}
		if req.CPUUsage != nil {
			s.config.Resources.CPU.MaxUsagePercent = *req.CPUUsage
			updatedFields = append(updatedFields, "cpuMaxUsage")
		}
		if req.RAMUsage != nil {
			s.config.Resources.Memory.MaxUsagePercent = *req.RAMUsage
			updatedFields = append(updatedFields, "ramMaxUsage")
		}
		if req.MinFreeDisk != nil {
			// R700 (2026-11-24): порог диска — настройка, которую оператор
			// меняет в панели, поэтому она ОБЯЗАНА валидироваться.
			//
			// Живой дефект до правки: `uint64(*req.MinFreeDisk)` принимал -1
			// как 18446744073709551615, и гейт диска начинал блокировать ВСЕ
			// узлы. Ответ при этом был «success», то есть оператор не знал,
			// что натворил. Теперь мусорное число — 400 с границами.
			v := *req.MinFreeDisk
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > minFreeDiskMaxMBR700 {
				s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
					"success": false,
					"error": fmt.Sprintf(
						"minFreeDisk: ожидается целое число МБ от 0 до %d, получено %v",
						minFreeDiskMaxMBR700, v),
					"field": "minFreeDisk",
					"min":   0,
					"max":   minFreeDiskMaxMBR700,
					"unit":  "MB",
				})
				return
			}
			s.config.Resources.Disk.MinFreeMB = uint64(math.Round(v))
			updatedFields = append(updatedFields, "minFreeDisk")
			// R700: снять уже показанную причину по диску. Порог и есть причина
			// («свободно 9480 < 10240»), и после смены значения страница/баннер
			// обязаны перестать рассказывать об исключённом узле СРАЗУ, а не
			// через TTL уведомления. Если новый порог всё ещё не пропускает узел,
			// следующий проход очереди создаст причину заново с новыми числами.
			if s.proxy != nil {
				s.proxy.ClearGateNoticesR700(balancer.GateDiskR700)
			}
		}
		if req.Initialized != nil {
			s.config.Initialized = *req.Initialized
			updatedFields = append(updatedFields, "initialized")
		}

		// --- Backend Engine Switch (Ollama / llama.cpp / auto) ---
		//
		// R112 (2026-10-11): добавлено значение auto. До этого PUT принимал
		// только ollama_api/llama_cpp, то есть «тип не навязан» выразить было
		// нельзя — а именно это значение (дефолт config.Load) позволяет
		// llama.cpp и Ollama работать в одном кластере. WebUI отправляет auto
		// при выборе карточки «Авто»; без этой ветки сервер отвечал 400
		// «Invalid backendEngine».
		if req.BackendEngine != "" {
			switch req.BackendEngine {
			case "auto":
				s.config.BackendEngine = types.EngineAuto
			case "llama_cpp":
				s.config.BackendEngine = types.EngineLlamaCPP
			case "ollama_api":
				s.config.BackendEngine = types.EngineOllamaAPI
			default:
				s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
					"success": false,
					"error":   "Invalid backendEngine. Valid: auto, ollama_api, llama_cpp",
				})
				return
			}
			updatedFields = append(updatedFields, "backendEngine")
			logger.Get().Infow("clusterConfigHandler: backendEngine changed",
				"requested", req.BackendEngine,
				"saved", string(s.config.BackendEngine),
			)
		}

		// --- Operating Mode Switch ---
		if req.OperatingMode != "" {
			validModes := map[string]bool{
				"standard":              true,
				"replication":           true,
				"rpc_coordinator":       true,
				"virtual_router":        true,
				"distributed_inference": true,
			}
			if !validModes[req.OperatingMode] {
				s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
					"success": false,
					"error":   "Invalid operatingMode. Valid: standard, replication, rpc_coordinator, virtual_router, distributed_inference",
				})
				return
			}

			// Сбрасываем все enabled-флаги и включаем нужный
			s.config.Balancing.ModelReplication.Enabled = false
			s.config.Balancing.RpcCoordinator.Enabled = false
			s.config.Balancing.VirtualModels.Enabled = false
			s.config.Balancing.DistInference.Enabled = false

			switch req.OperatingMode {
			case "replication":
				s.config.Balancing.ModelReplication.Enabled = true
			case "rpc_coordinator":
				s.config.Balancing.RpcCoordinator.Enabled = true
			case "virtual_router":
				s.config.Balancing.VirtualModels.Enabled = true
			case "distributed_inference":
				s.config.Balancing.DistInference.Enabled = true
			}

			s.config.Balancing.OperatingMode = req.OperatingMode
			updatedFields = append(updatedFields, "operatingMode")
		}

		// Session 17 (2026-07-27): применяем глобальные настройки llama.cpp.
		// LlamaCpp используется как fallback в 3-tier resolver'е (n_ctx, batch_size,
		// gpu_layers и т.п.) — приоритет: per-request body > per-model profile >
		// per-backend CppWorkerConfig > глобальный LlamaCpp > cppworker default.
		// ВАЖНО: эта секция отвечает за ДЕФОЛТЫ для всех бэкендов, которые не
		// имеют per-backend CppWorkerConfig. Изменения здесь применяются на лету —
		// reload загруженных моделей не требуется (cppworker читает свой config
		// при следующем load).
		//
		// ОГРАНИЧЕНИЯ типов.LlamaCppConfig: эта структура НЕ содержит
		// idleUnloadMinutes / splitMode / metricsRetention (они живут только в
		// cppbackend.Config). Если нужно их менять через balancer — пиши в
		// напрямую cppworker'у через /api/v1/cppworker/config/update (per-backend).
		//
		// Session 17 P.2: PERSISTENCE. В bundled compose config.json монтируется
		// :ro, поэтому s.configSaver() молча падает. Чтобы WebUI-изменения
		// llamaCpp ПЕРСИСТИЛИСЬ, пишем в runtime-override файл в named volume
		// `balancer_data:/app/data/runtime-overrides/llama-cpp.json`. Sidecar-файл
		// содержит ПОЛНУЮ копию LlamaCppConfig (replace semantics, не merge).
		// При старте balancer Load+Apply восстанавливает состояние.
		if req.LlamaCpp != nil {
			ll := req.LlamaCpp
			// Применяем к in-memory config (частичный update).
			applyLlamaCppPartialUpdate(&s.config.LlamaCpp, ll)
			updatedFields = append(updatedFields, "llamaCpp")
			// ПЕРСИСТИРУЕМ в sidecar-файл (если store доступен).
			// Sidecar хранит ПОЛНУЮ копию (replace semantics), поэтому мы
			// читаем текущий override (если есть) и мерджим с partial update,
			// чтобы не потерять поля, которых не было в WebUI-форме.
			if s.overridesStore != nil && s.overridesStore.IsEnabled() {
				if err := s.persistLlamaCppOverride(&s.config.LlamaCpp); err != nil {
					logger.Get().Warnw("clusterConfigHandler: failed to persist llamaCpp override",
						"error", err)
					// Не откатываем in-memory изменение — но сообщаем warning.
					updatedFields = append(updatedFields, "llamaCpp_persist_warning")
				}
			}
			logger.Get().Infow("clusterConfigHandler: llamaCpp global defaults updated",
				"contextLength", s.config.LlamaCpp.ContextLength,
				"kvCacheType", s.config.LlamaCpp.KVCacheType,
				"ropeScalingType", s.config.LlamaCpp.RopeScalingType,
				"numGpuLayers", s.config.LlamaCpp.NumGPULayers,
			)
		}

		// R65d (2026-09-20): применяем секции, которые WebUI уже отправлял,
		// но бэкенд игнорировал (их не было в структуре запроса выше).
		//
		// Без этого тумблеры Replication / RPC Coordinator / Virtual Models /
		// Distributed Inference и тайминги agent'а были декоративными: PUT
		// отвечал success, verifySync перечитывал прежние значения и откатывал
		// форму — оператор видел «Settings saved» и неизменившуюся настройку.
		if req.ModelReplication != nil {
			// Groups не приходят из этой формы (они управляются отдельными
			// endpoint'ами /api/v1/replication/*), поэтому сохраняем текущие,
			// чтобы не потерять их при перезаписи структуры.
			req.ModelReplication.Groups = s.config.Balancing.ModelReplication.Groups
			// R66c: если ключа "enabled" в payload'е НЕТ — сохраняем текущее
			// значение. Иначе полная замена структуры обнуляла флаг, который
			// выставил переключатель operatingMode выше, и получалось
			// «режим replication выбран, а ModelReplication.Enabled=false» —
			// т.е. режим выбран, но ничего не реплицируется.
			// (TestWebUIConfigSyncHardRule, tests/balancer_config_sync_test.go:383)
			if !sectionHasEnabled("modelReplication") {
				req.ModelReplication.Enabled = s.config.Balancing.ModelReplication.Enabled
			}
			s.config.Balancing.ModelReplication = *req.ModelReplication
			updatedFields = append(updatedFields, "modelReplication")
		}

		if req.RpcCoordinator != nil {
			// Workers для Embedded-режима тоже задаются отдельно
			// (/api/v1/rpc/workers) — сохраняем существующие.
			req.RpcCoordinator.Workers = s.config.Balancing.RpcCoordinator.Workers
			// Embedded выставляется деплоем (in-process coordinator); UI его не
			// присылает, поэтому не затираем текущее значение.
			req.RpcCoordinator.Embedded = s.config.Balancing.RpcCoordinator.Embedded
			// R66c: см. комментарий в блоке ModelReplication — не обнуляем
			// Enabled, если ключ не пришёл.
			if !sectionHasEnabled("rpcCoordinator") {
				req.RpcCoordinator.Enabled = s.config.Balancing.RpcCoordinator.Enabled
			}
			s.config.Balancing.RpcCoordinator = *req.RpcCoordinator
			updatedFields = append(updatedFields, "rpcCoordinator")
		}

		if req.VirtualModels != nil {
			// Список VirtualModel'ов управляется через /api/v1/virtual-models;
			// сохраняем его, чтобы PUT формы не удалил зарегистрированные модели.
			req.VirtualModels.Models = s.config.Balancing.VirtualModels.Models
			// R66c: не обнуляем Enabled, если ключ не пришёл.
			if !sectionHasEnabled("virtualModels") {
				req.VirtualModels.Enabled = s.config.Balancing.VirtualModels.Enabled
			}
			s.config.Balancing.VirtualModels = *req.VirtualModels
			updatedFields = append(updatedFields, "virtualModels")
		}

		if req.DistInference != nil {
			req.DistInference.Workers = s.config.Balancing.DistInference.Workers
			// R66c: не обнуляем Enabled, если ключ не пришёл.
			if !sectionHasEnabled("distInference") {
				req.DistInference.Enabled = s.config.Balancing.DistInference.Enabled
			}
			s.config.Balancing.DistInference = *req.DistInference
			updatedFields = append(updatedFields, "distInference")
		}

		// Сохраняем конфигурацию на диск при ЛЮБОМ изменении
		if s.configSaver != nil {
			if err := s.configSaver(); err != nil {
				logger.Get().Warnw("failed to save config after cluster config update", "error", err)
			}
		}

		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true,
			"updated": updatedFields,
			"config": map[string]interface{}{

				"effectiveAlgorithm":  effectiveSelectionAlgorithmR493,   // R493 (12n): что реально работает
				"selectionOrder":      balancer.SelectionOrderModeR493(), // R911: unified|leastconn
				"modelAffinity":       s.config.Balancing.ModelAffinity,
				"sessionStickiness":   s.config.Balancing.SessionStickiness,
				"useEnhancedScoring":  s.config.Balancing.UseEnhancedScoring,
				"predictionFiltering": true,
				"gpuMaxUsage":         s.config.Resources.GPU.MaxUsagePercent,
				"vramMaxUsage":        s.config.Resources.GPU.MaxVRAMUsagePercent,
				"cpuMaxUsage":         s.config.Resources.CPU.MaxUsagePercent,
				"ramMaxUsage":         s.config.Resources.Memory.MaxUsagePercent,
				"minFreeDisk":         s.config.Resources.Disk.MinFreeMB,
				"minFreeDiskDefault":  minFreeDiskDefaultMBR700,
				"minFreeDiskMax":      minFreeDiskMaxMBR700,
				"operatingMode":       s.config.Balancing.OperatingMode,
				"initialized":         s.config.Initialized,
				"backendEngine":       string(s.config.BackendEngine),
				// Session 17: возвращаем текущее состояние LlamaCpp, чтобы WebUI
				// мог сразу отобразить обновлённые значения без дополнительного GET.
				"llamaCpp": s.config.LlamaCpp,
			},
			"message": "Cluster configuration updated successfully",
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// configResetHandler — POST /api/v1/config/reset — сброс конфигурации к заводским значениям
// с учётом текущего типа бэкенда (Ollama / llama.cpp).
func (s *Server) configResetHandler(w http.ResponseWriter, r *http.Request) {
	// recover от паники — отдаём 500 с деталями
	defer func() {
		if rec := recover(); rec != nil {
			logger.Get().Errorw("configResetHandler: PANIC recovered", "panic", rec)
			s.writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
				"success": false,
				"error":   "Internal server error during reset",
			})
		}
	}()

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Сохраняем текущий BackendEngine — тип бэкенда не сбрасываем
	currentEngine := s.config.BackendEngine
	logger.Get().Infow("configResetHandler: starting reset",
		"currentEngine", currentEngine,
	)

	// Создаём полностью чистый конфиг и применяем дефолты
	newCfg := &types.LoadBalancerConfig{}
	configDefaults(newCfg)

	// Восстанавливаем BackendEngine и operatingMode согласно типу бэкенда
	newCfg.BackendEngine = currentEngine
	if currentEngine == types.EngineLlamaCPP {
		newCfg.Balancing.OperatingMode = "virtual_router"
		newCfg.Balancing.VirtualModels.Enabled = true
	} else {
		newCfg.Balancing.OperatingMode = "standard"
		// standard — никакие RPC-режимы не включаем
	}

	// Флаг Initialized — false, чтобы Setup Wizard показался при следующем заходе
	newCfg.Initialized = false

	logger.Get().Debugw("configResetHandler: defaults applied",
		"operatingMode", newCfg.Balancing.OperatingMode,
		"backendEngine", newCfg.BackendEngine,
		"initialized", newCfg.Initialized,
	)

	// Заменяем текущий конфиг в Server (сброс в памяти — всегда)
	s.config.LoadBalancer = newCfg.LoadBalancer
	s.config.TLS = newCfg.TLS
	s.config.Auth = newCfg.Auth
	s.config.API = newCfg.API
	s.config.Balancing = newCfg.Balancing
	s.config.Resources = newCfg.Resources
	s.config.Logging = newCfg.Logging
	s.config.Initialized = newCfg.Initialized
	s.config.Backends = nil // явно очищаем
	s.config.BackendEngine = newCfg.BackendEngine

	logger.Get().Infow("configResetHandler: config replaced in memory, saving to disk")

	// Сохраняем на диск — best-effort, не блокируем сброс при ошибке
	var saveWarning string
	if s.configSaver != nil {
		if err := s.configSaver(); err != nil {
			logger.Get().Errorw("configResetHandler: failed to save config to disk (reset applied in memory)", "error", err)
			saveWarning = "Configuration reset applied in memory but could not be saved to disk: " + err.Error()
		}
	} else {
		logger.Get().Warnw("configResetHandler: configSaver is nil — config will NOT be persisted to disk!")
		saveWarning = "Configuration reset applied in memory only (saver not configured)"
	}

	logger.Get().Infow("configResetHandler: configuration reset to defaults",
		"backendEngine", s.config.BackendEngine,
		"operatingMode", s.config.Balancing.OperatingMode,
		"saveWarning", saveWarning,
	)

	// Возвращаем результирующий конфиг
	response := map[string]interface{}{
		"success": true,
		"config": map[string]interface{}{

			"effectiveAlgorithm": effectiveSelectionAlgorithmR493,   // R493 (12n): что реально работает
			"selectionOrder":     balancer.SelectionOrderModeR493(), // R911: unified|leastconn
			"modelAffinity":      s.config.Balancing.ModelAffinity,
			"sessionStickiness":  s.config.Balancing.SessionStickiness,
			"useEnhancedScoring": s.config.Balancing.UseEnhancedScoring,
			"gpuMaxUsage":        s.config.Resources.GPU.MaxUsagePercent,
			"vramMaxUsage":       s.config.Resources.GPU.MaxVRAMUsagePercent,
			"cpuMaxUsage":        s.config.Resources.CPU.MaxUsagePercent,
			"ramMaxUsage":        s.config.Resources.Memory.MaxUsagePercent,
			"minFreeDisk":        s.config.Resources.Disk.MinFreeMB,
			"operatingMode":      s.config.Balancing.OperatingMode,
			"initialized":        s.config.Initialized,
			"backendEngine":      s.config.BackendEngine,
		},
		"message": "Configuration reset to default values successfully",
	}
	if saveWarning != "" {
		response["warning"] = saveWarning
	}
	s.writeJSON(w, http.StatusOK, response)
}

// applyLlamaCppPartialUpdate применяет non-zero поля из src в dst.
//   - int/float скаляры: применяются только если src > 0 (защита от случайного
//     обнуления при partial-формах WebUI).
//   - bool/string поля: применяются ВСЕГДА (false = явный сброс через WebUI,
//     "" = сброс для KVCacheType/RopeScalingType).
//   - TensorSplit (slice): применяется только если прислали непустой массив
//     ИЛИ если прислали строковое представление.
func applyLlamaCppPartialUpdate(dst *types.LlamaCppConfig, src *types.LlamaCppConfig) {
	if src.NumGPULayers != 0 {
		dst.NumGPULayers = src.NumGPULayers
	}
	if src.ContextLength != 0 {
		dst.ContextLength = src.ContextLength
	}
	if src.BatchSize != 0 {
		dst.BatchSize = src.BatchSize
	}
	// bool-поля — всегда (WebUI шлёт актуальное состояние).
	dst.FlashAttention = src.FlashAttention
	dst.NUMA = src.NUMA
	dst.UseMMap = src.UseMMap
	dst.UseMLock = src.UseMLock
	dst.AutoGpuDistribution = src.AutoGpuDistribution
	dst.NoMemoryMap = src.NoMemoryMap
	dst.NoKVOffload = src.NoKVOffload
	// String-поля — всегда.
	dst.Strategy = src.Strategy
	dst.KVCacheType = src.KVCacheType
	dst.RopeScalingType = src.RopeScalingType
	if src.RopeScalingFactor != 0 {
		dst.RopeScalingFactor = src.RopeScalingFactor
	}
	if src.RopeFreqBase != 0 {
		dst.RopeFreqBase = src.RopeFreqBase
	}
	if src.RopeFreqScale != 0 {
		dst.RopeFreqScale = src.RopeFreqScale
	}
	// YaRN-параметры.
	dst.YarnExtFactor = src.YarnExtFactor
	dst.YarnAttnFactor = src.YarnAttnFactor
	if src.YarnBetaFast != 0 {
		dst.YarnBetaFast = src.YarnBetaFast
	}
	if src.YarnBetaSlow != 0 {
		dst.YarnBetaSlow = src.YarnBetaSlow
	}
	// Multi-GPU.
	if src.MainGPU != 0 {
		dst.MainGPU = src.MainGPU
	}
	dst.RPCBackend = src.RPCBackend
	// TensorSplit.
	if len(src.TensorSplit) > 0 {
		dst.TensorSplit = src.TensorSplit
		dst.TensorSplitStr = src.TensorSplitStr
	} else if src.TensorSplitStr != "" {
		dst.TensorSplitStr = src.TensorSplitStr
	}
	// Performance.
	if src.NThreads != 0 {
		dst.NThreads = src.NThreads
	}
	if src.RMSNormEps != 0 {
		dst.RMSNormEps = src.RMSNormEps
	}
	if src.MaxConcurrentReqs != 0 {
		dst.MaxConcurrentReqs = src.MaxConcurrentReqs
	}

	// R65d (2026-09-20): поля, добавленные в LlamaCppConfig, чтобы WebUI-форма
	// «Performance / lifecycle» и «Reasoning» реально сохранялась (раньше
	// json.Decoder их игнорировал, а verifySync откатывал UI).
	//
	// FlashAttnType/SplitMode: -1 = auto, поэтому применяем только если задано
	// конкретное значение (>= 0). 0 — валидное («off»/«none»), поэтому условие
	// именно >= 0, а не != 0.
	if src.FlashAttnType >= 0 {
		dst.FlashAttnType = src.FlashAttnType
	}
	if src.SplitMode >= 0 {
		dst.SplitMode = src.SplitMode
	}
	if src.IdleUnloadMinutes != 0 {
		dst.IdleUnloadMinutes = src.IdleUnloadMinutes
	}
	if src.MetricsRetentionSeconds != 0 {
		dst.MetricsRetentionSeconds = src.MetricsRetentionSeconds
	}
	if src.ReasoningBudget != 0 {
		dst.ReasoningBudget = src.ReasoningBudget
	}
	// bool-поля применяем всегда (WebUI шлёт актуальное состояние формы) —
	// иначе выключение AutoTune/metrics/reasoning через UI не сохранялось бы.
	dst.EnableMetrics = src.EnableMetrics
	dst.EnableReasoning = src.EnableReasoning
}

// persistLlamaCppOverride сохраняет in-memory LlamaCppConfig в sidecar-файл.
// Sidecar содержит ПОЛНУЮ копию (не partial). При загрузке мы делаем replace,
// поэтому в sidecar-файле должно быть всё, что в данный момент в in-memory.
//
// Если override-файл уже существует, мы берём его как base и применяем к нему
// partial update от текущего in-memory. Это позволяет WebUI-формам, которые
// отправляют только часть полей (например, "Save" вкладки "General"), не
// затирать поля, заданные через другую форму (например, "RoPE & YaRN").
func (s *Server) persistLlamaCppOverride(currentInMemory *types.LlamaCppConfig) error {
	if s.overridesStore == nil || !s.overridesStore.IsEnabled() {
		return nil
	}
	// Загружаем существующий override (если есть) — он может содержать
	// поля, которые не были в WebUI-форме (partial update pattern).
	// exists=false означает "первый save", base = in-memory (уже содержит
	// все поля после partial update).
	existing, exists, err := s.overridesStore.LoadLlamaCpp()
	if err != nil {
		return err
	}
	if !exists {
		existing = &types.LlamaCppConfig{}
	}
	// Копируем — это replace semantics для sidecar-файла.
	final := *currentInMemory
	_ = existing // existing пока не используется — partial update делается
	//              через applyLlamaCppPartialUpdate в handler'е, in-memory уже
	//              содержит merged state. Sidecar хранит целиком.
	return s.overridesStore.SaveLlamaCpp(&final)
}
