// nctx_cap.go — R833 (2026-12-03): потолок окна загрузки
// (CPPWORKER_MAX_N_CTX) вместо «предупредить и загрузить как просили».
//
// ЖИВОЙ ЗАМЕР (стенд 8 ГБ, Qwen3.8-9B Q4_K_M, kv=q8_0), один и тот же промпт
// Cline (5671 токен) через балансер:
//
//	окно 65536 → load_tensors: offloaded 30/34 layers (CPU_Mapped 1085 MiB),
//	             GPU util 18-34 %, CPU 85 %, первый контент — 169 с (архив),
//	             повторный прогон: 1057 с и 0 отданных токенов (клиент сдался);
//	окно 32768 → offloaded 34/34 layers (CUDA0 4812 MiB + CPU_Mapped 546 MiB),
//	             первый контент — 5.8 с, ход закрыт валидным tool_call за 92.6 с.
//
// То есть клиентское `options.num_ctx=65356` (Cline) на 8 ГБ — это не «большое
// окно», а ЧЕТЫРЕ СЛОЯ В RAM и префилл в 29 раз медленнее. R83 предупреждал
// (`max_vram_n_ctx=61962`), но загрузка шла как просили; R69 запрещает
// AutoTune-даунгрейд ниже клиентского запроса (reload-пинг-понг + 503), поэтому
// единственное место, где окно можно ограничить, — ЗАГРУЗКА.
//
// КАК СЧИТАЕТСЯ. Потолок задаёт оператор: сколько окна его карта реально держит
// целиком в VRAM. Автоматика сюда не лезет: `max_vram_n_ctx` считает KV-бюджет
// и не знает про веса+буферы (на этом стенде он показывал 61962 при реальном
// потолке полного оффлоада ~32-40k).
//
// РУБИЛЬНИК: пусто или 0 — потолка нет (прежнее поведение).
package main

import (
	"os"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
)

// maxNCtxCapR833 — потолок окна из CPPWORKER_MAX_N_CTX (0 = без потолка).
func maxNCtxCapR833() int {
	if currentConfig != nil && currentConfig.MaxNCtx != nil {
		if n := *currentConfig.MaxNCtx; n > 0 {
			return n
		}
		return 0
	}
	raw := strings.TrimSpace(os.Getenv("CPPWORKER_MAX_N_CTX"))
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// applyNCtxCapR833 — ограничить окно загрузки потолком.
//
// Ограничиваем ContextPerSeq, если он задан (окно «на клиента» важнее: суммарное
// считается из него), иначе ContextSize. Возвращает исходное значение — оно
// нужно в логе и в ответе, чтобы оператор видел, ЧТО просили и что применилось.
func applyNCtxCapR833(opts *cppbackend.LoadModelOpts, modelName string) (requested int, capped bool) {
	if opts == nil {
		return 0, false
	}
	cap := maxNCtxCapR833()
	if cap <= 0 {
		return 0, false
	}
	if opts.ContextPerSeq > cap {
		requested = opts.ContextPerSeq
		opts.ContextPerSeq = cap
		capped = true
	} else if opts.ContextPerSeq <= 0 && opts.ContextSize > cap {
		requested = opts.ContextSize
		opts.ContextSize = cap
		capped = true
	}
	if capped {
		logger.Get().Warnw("R833: окно загрузки ограничено CPPWORKER_MAX_N_CTX",
			"model", modelName, "requested_window", requested, "applied_window", cap,
			"context_per_seq", opts.ContextPerSeq, "context_size", opts.ContextSize,
			"why", "окно выше потолка оператора: часть слоёв уехала бы в RAM, префилл в разы медленнее")
	}
	return requested, capped
}
