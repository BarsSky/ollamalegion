// flags_dump.go — R786 (2026-11-27): ПОЛНЫЙ снимок состояния бэкенда по флагам.
//
// ЗАЧЕМ. Разбор зацикливания упёрся в то, что в диагностике видно 4-5 переменных
// воркера (`env.json` собран по узкому белому списку), а фактическое состояние —
// это десятки флагов: окно, KV, слои, mmap, parallel, reasoning-политика,
// пределы удержания, бюджеты и т.д. Без них нельзя ни воспроизвести, ни проверить
// «не перебивают ли один флаг другой» (живой вопрос владельца проекта).
//
// ЧТО ОТДАЁТСЯ. GET /api/v1/cppworker/flags (authMiddleware — тот же токен, что
// у load/unload):
//
//	env       — ВСЕ переменные окружения процесса с префиксами бэкенда, кроме
//	            секретов (токены/ключи/пароли вырезаются с пометкой длины);
//	effective — действующие значения конфига процесса (то, с чем реально
//	            работает воркер: окно по умолчанию, KV, слои, mmap, parallel…);
//	models    — загруженные модели с их РЕАЛЬНЫМИ параметрами (n_ctx, KV, mmap,
//	            слои, reasoning, слоты);
//	version   — идентичность сборки (запечённая, не из окружения).
//
// Тот же снимок кладётся в диагностический архив воркера (`flags.json`) и
// запрашивается балансером при сборке архива — оператор видит флаги бэкенда там
// же, где флаги стенда.
package main

import (
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/version"
)

// flagsEnvPrefixesR786 — какие переменные окружения вообще попадают в снимок.
//
// Не «всё окружение»: в процессе есть токены и ключи. Отбираем только то, что
// относится к бэкенду, сборке и рантайму моделей, а секретоподобные имена
// вырезаем отдельной проверкой (см. flagsIsSecretR786).
var flagsEnvPrefixesR786 = []string{
	"CPPWORKER_",
	"LLAMA_",
	"GGML_",
	"CUDA_",
	"HF_",
	"APP_",
	"GIT_",
	"BUILD_",
	"BALANCER_",
}

// flagsSecretMarkersR786 — подстроки в имени переменной, из-за которых значение
// НЕ отдаётся (только факт «задана, длина N»).
//
// Живая причина: CPPWORKER_API_TOKEN и CPPWORKER_BALANCER_TOKEN лежат в том же
// окружении, и «просто отдать всё» означало бы утечку в архив, который скачивают
// через WebUI.
var flagsSecretMarkersR786 = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "PRIVATE_KEY"}

// flagsIsSecretR786 — имя переменной выглядит как секрет.
func flagsIsSecretR786(name string) bool {
	upper := strings.ToUpper(name)
	for _, marker := range flagsSecretMarkersR786 {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return false
}

// flagsEnvSnapshotR786 — все пригодные переменные окружения, отсортированные по
// имени (детерминированный JSON — иначе diff архива шумит перестановками).
func flagsEnvSnapshotR786() map[string]string {
	all := os.Environ()
	out := make(map[string]string, len(all))
	for _, kv := range all {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		name, value := kv[:idx], kv[idx+1:]
		matched := false
		for _, prefix := range flagsEnvPrefixesR786 {
			if strings.HasPrefix(name, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if flagsIsSecretR786(name) {
			out[name] = "<redacted len=" + itoaLenR786(len(value)) + ">"
			continue
		}
		out[name] = value
	}
	_ = sort.Strings // детерминированность даёт encoding/json для map; импорт оставлен явно
	return out
}

// itoaLenR786 — длина значения без strconv (мелочь, но лишний импорт не нужен).
func itoaLenR786(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// flagsEffectiveSnapshotR786 — действующий конфиг процесса (curated, без секретов).
//
// Почему curated, а не «сериализовать currentConfig»: в структуре конфига есть
// токены и пути, а оператору нужны РЕШЕНИЯ (окно по умолчанию, KV, mmap, слои,
// параллелизм, политика размышлений). Полный дамп структуры дал бы шум и риск
// утечки.
func flagsEffectiveSnapshotR786() map[string]interface{} {
	out := map[string]interface{}{}
	if currentConfig != nil {
		// Имена полей — как в Config (см. internal/cppbackend/config.go): «действующее
		// значение» означает то, с чем воркер реально грузит модели, а не то, что
		// лежит в .env (у части флагов env → поле конфига).
		out["default_ctx_size"] = currentConfig.DefaultCtxSize
		out["default_batch_size"] = currentConfig.DefaultBatchSize
		out["default_gpu_layers"] = currentConfig.DefaultGPULayers
		out["default_flash_attn_type"] = currentConfig.DefaultFlashAttnType
		out["default_numa"] = currentConfig.DefaultNUMA
		out["default_use_mmap"] = currentConfig.DefaultUseMmap
		out["default_use_mlock"] = currentConfig.DefaultUseMlock
		out["default_kv_cache_type"] = currentConfig.DefaultKVCacheType
		out["default_no_kv_offload"] = currentConfig.DefaultNoKVOffload
		out["default_n_parallel"] = currentConfig.DefaultNParallel
		out["default_split_mode"] = currentConfig.DefaultSplitMode
		out["default_tensor_split"] = currentConfig.DefaultTensorSplit
		out["auto_gpu_distribution"] = currentConfig.AutoGPUDistribution
		out["models_dir"] = currentConfig.ModelsDir
		out["downloads_dir"] = currentConfig.DownloadsDir
		out["cache_dir"] = currentConfig.CacheDir
		out["enable_reasoning"] = currentConfig.EnableReasoning
		out["reasoning_budget_soft"] = currentConfig.ReasoningBudget
		out["default_enable_reasoning"] = currentConfig.DefaultEnableReasoning
		out["default_reasoning_budget"] = currentConfig.DefaultReasoningBudget
		out["rpc_enabled"] = currentConfig.RPCEnabled
		out["rpc_servers"] = currentConfig.RPCServers
		// R1218: effective operator gates must be visible. Before this snapshot
		// omitted them, so a failed nCpuMoe load could not be explained from
		// the diagnostics archive. They are effective process config values.
		out["enable_moe_cache"] = currentConfig.EnableMoECache
		out["enable_n_cpu_moe"] = currentConfig.EnableNCPUMoe
		out["enable_mtp"] = currentConfig.EnableMTP
		out["operator_load_shadow"] = currentConfig.OperatorLoadShadow
		out["enable_batched_parallel"] = currentConfig.EnableBatchedParallel
	}
	// MTP parallel is a direct env gate, not a Config field.
	out["mtp_parallel"] = cppbackend.MTPParallelEnabledR1177()
	// Флаги, которые читаются напрямую из окружения (нет полей в конфиге).
	out["env_effective"] = map[string]interface{}{
		"log_level":                    os.Getenv("CPPWORKER_LOG_LEVEL"),
		"log_buffer_entries":           os.Getenv("CPPWORKER_LOG_BUFFER_ENTRIES"),
		"diag_ring":                    os.Getenv("CPPWORKER_DIAG_RING"),
		"stream_trace":                 os.Getenv("CPPWORKER_STREAM_TRACE"),
		"tools_thinking":               os.Getenv("CPPWORKER_TOOLS_THINKING"),
		"tools_hold_max_sec":           os.Getenv("CPPWORKER_TOOLS_HOLD_MAX_SEC"),
		"tools_hold_max_bytes":         os.Getenv("CPPWORKER_TOOLS_HOLD_MAX_BYTES"),
		"tools_hold_release_reasoning": os.Getenv("CPPWORKER_TOOLS_HOLD_RELEASE_REASONING"),
		"template_tools":               os.Getenv("CPPWORKER_TEMPLATE_TOOLS"),
		"tool_loop_limit":              os.Getenv("CPPWORKER_TOOL_LOOP_LIMIT"),
		"reasoning_min_n_predict":      os.Getenv("CPPWORKER_REASONING_MIN_N_PREDICT"),
		"reasoning_fallback_no_think":  os.Getenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING"),
		"reasoning_token_budget":       os.Getenv("CPPWORKER_REASONING_TOKEN_BUDGET"),
		"reasoning_budget_message_set": os.Getenv("CPPWORKER_REASONING_BUDGET_MESSAGE") != "",
		"prefix_cache":                 os.Getenv("CPPWORKER_PREFIX_CACHE"),
		"prefix_state":                 os.Getenv("CPPWORKER_PREFIX_STATE"),
		"prefix_state_max_mb":          os.Getenv("CPPWORKER_PREFIX_STATE_MAX_MB"),
		"rpc_enable":                   os.Getenv("CPPWORKER_RPC_ENABLE"),
		"rpc_servers":                  os.Getenv("CPPWORKER_RPC_SERVERS"),
		"enable_moe_cache":             os.Getenv("CPPWORKER_ENABLE_MOE_CACHE"),
		"enable_n_cpu_moe":             os.Getenv("CPPWORKER_ENABLE_N_CPU_MOE"),
		"enable_mtp":                   os.Getenv("CPPWORKER_ENABLE_MTP"),
		"operator_load_shadow":         os.Getenv("CPPWORKER_OPERATOR_LOAD_SHADOW"),
		"enable_batched_parallel":      os.Getenv("CPPWORKER_ENABLE_BATCHED_PARALLEL"),
		"enable_mtp_parallel":          os.Getenv("CPPWORKER_ENABLE_MTP_PARALLEL"),
	}
	return out
}

// flagsModelsSnapshotR786 — параметры загруженных моделей (по факту, а не по
// умолчаниям): mmap, слои, KV, окно, слоты, reasoning.
func flagsModelsSnapshotR786() []map[string]interface{} {
	// backend может быть nil (ранний старт, тесты без загруженного моста):
	// ModelManager() на nil-получателе паникует, а снимок флагов обязан
	// работать всегда — это диагностика, а не горячий путь.
	if backend == nil {
		return nil
	}
	mm := backend.ModelManager()
	if mm == nil {
		return nil
	}
	infos := backend.ListModels()
	out := make([]map[string]interface{}, 0, len(infos))
	for _, m := range infos {
		item := map[string]interface{}{
			"name":              m.Name,
			"state":             m.State,
			"context_size":      m.ContextSize,
			"context_per_seq":   m.ContextPerSeq,
			"gguf_context":      m.GGUFContextLength,
			"gpu_layers":        m.GPULayers,
			"kv_cache_type":     m.KVCacheType,
			"use_mmap":          m.UseMmap,
			"parallel":          m.Parallel,
			"reasoning_enabled": m.ReasoningEnabled,
			"architecture":      m.Architecture,
			"n_layers":          m.NLayers,
			"size_bytes":        m.SizeBytes,
			"vision":            m.Vision,
		}
		// R1218: requested/planned/applied operatorLoad and the capability
		// reason belong in the same snapshot as the gates. Previously only
		// /api/models exposed them, so flags/diagnostics lost the context of
		// a rejected MoE/MTP request.
		if m.OperatorLoad != nil {
			item["operator_load"] = m.OperatorLoad
		}
		if m.OperatorLoadPlanned != nil {
			item["operator_load_planned"] = m.OperatorLoadPlanned
		}
		if m.OperatorLoadApplied != nil {
			item["operator_load_applied"] = m.OperatorLoadApplied
		}
		if m.LoadCapabilities != nil {
			item["load_capabilities"] = m.LoadCapabilities
		}
		if len(m.BatchedSessions) > 0 {
			item["batched_sessions"] = m.BatchedSessions
		}
		out = append(out, item)
	}
	return out
}

// flagsSnapshotR786 — полный снимок для эндпоинта и архива.
func flagsSnapshotR786() map[string]interface{} {
	env := flagsEnvSnapshotR786()
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	sort.Strings(names)
	orderedEnv := make(map[string]interface{}, len(env))
	for _, name := range names {
		orderedEnv[name] = env[name]
	}
	return map[string]interface{}{
		"generated_at": time.Now().UTC().Format(time.RFC3339Nano),
		"version": map[string]interface{}{
			"service":      version.Service,
			"version":      version.Version,
			"image_tag":    version.ImageTag,
			"commit":       version.Commit,
			"commit_full":  version.CommitFull,
			"build_date":   version.BuildDate,
			"llama_commit": version.LlamaCommit,
		},
		"env":       orderedEnv,
		"env_count": len(env),
		"effective": flagsEffectiveSnapshotR786(),
		"models":    flagsModelsSnapshotR786(),
	}
}

// handleFlagsR786 — GET /api/v1/cppworker/flags.
//
// Ответ — обычный JSON (не zip): его читает и WebUI, и балансер при сборке
// диагностики. Тяжёлых операций нет, поэтому ограничений на частоту не нужно.
func handleFlagsR786(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	snapshot := flagsSnapshotR786()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(snapshot); err != nil {
		logger.Get().Warnw("flags: encode failed", "error", err)
	}
}
