// nctx_feasibility.go — R83 (2026-09-25): пред-загрузочная оценка n_ctx.
//
// ЗАЧЕМ. Живая проверка на A10 (Qwen3.8-27B-UD-Q4_K_M, 15.3 GB, 64 слоя):
// при n_ctx=32768 модель отвечает без ошибок, при 65536 и 128000 — нет.
// По коду граница объясняется сменой РЕЖИМА, а не тем, что «не влезло»:
//
//   - 32768 → SelectStrategyWithKV выбирает exact_fit (все слои на GPU);
//   - 65536 → уже не укладывается в safeVRAM → partial_offload (часть слоёв
//     в RAM через mmap): резко медленнее, упирается в таймауты клиента;
//   - дальше → cpu_only / fallback_no_fit.
//
// При этом MaxViableNCtx в обеих ветках просто равен requestedNCtx
// (adaptive_loader.go), то есть наружу НЕ сообщается, что режим деградировал:
// оператор видит «загрузилось» и не понимает, почему стало плохо.
//
// ГИБРИДНАЯ ПОЛИТИКА (выбор владельца проекта, R83):
//   1. режим показываем ВСЕГДА (эта функция + лог; UI — отдельным шагом);
//   2. отказ (422) — только когда запрошенное физически невыполнимо, то есть
//      выше RAM-границы или выше обучающего контекста модели.
//      partial_offload / cpu_only остаются РАЗРЕШЁННЫМИ: это легитимный способ
//      запустить большую модель на маленьком GPU, запрещать его нельзя.
//
// ВАЖНО про провод: cppworker декодирует тела строгим декодером
// (types.DecodeJSONRequest, DisallowUnknownFields), и в репозитории есть
// guard-тесты (internal/balancer/contract/cppworker_contract_test.go,
// nctx_reload_payload_test.go), которые требуют, чтобы балансер НЕ слал поля
// `reason` / `adaptiveStage`. Поэтому новые поля нельзя просто «добавить в
// запрос» — сначала структура на обеих сторонах, потом тесты. Эта функция
// намеренно ничего не меняет на проводе: она только считает и логирует.

package main

import (
	"fmt"
	"net/http"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
)

// Стадии режима загрузки. Строки совпадают со `Stage` из LoadStrategyResult
// (adaptive_loader.go) там, где это возможно, чтобы лог читался одинаково.
const (
	nctxStageExactFit   = "exact_fit"  // всё влезает в VRAM
	nctxStageDegraded   = "degraded"   // partial_offload / cpu_only: часть в RAM
	nctxStageInfeasible = "infeasible" // выше RAM-границы или обучающего контекста
	nctxStageUnknown    = "unknown"    // метаданных нет — не судим (fail-open)
)

// NCtxFeasibility — результат пред-загрузочной оценки.
type NCtxFeasibility struct {
	Model           string
	RequestedNCtx   int
	MaxVRAMNCtx     int // макс. n_ctx, влезающий в свободную VRAM (exact_fit)
	MaxRAMNCtx      int // макс. n_ctx с выгрузкой весов в RAM
	GGUFMaxContext  int // обучающий контекст модели (жёсткий верх)
	FeasibleMaxNCtx int // min(VRAM, RAM, GGUF) — то, что уходит в /api/models
	HardMaxNCtx     int // min(RAM, GGUF) — физический предел без учёта VRAM
	Degraded        bool
	Known           bool   // удалось ли вообще что-то посчитать
	Stage           string // см. nctxStage*
	// PartialOnly — R872 (2026-12-11): окно НЕ помещается в VRAM целиком
	// (MaxVRAMNCtx == 0), а FeasibleMaxNCtx получен из «частичной» раскладки
	// (часть весов/KV на CPU). Потребитель обязан отличать это от реального
	// потолка VRAM: живой архив diag-a1af3c1e показывал
	// max_vram_n_ctx=0 и feasible_max_context=262144, и это число уходило в
	// решения о загрузке.
	PartialOnly bool
	// DoesNotFit — R872: потолки посчитаны (VRAM и RAM измерены, метаданные
	// есть) и оба равны нулю: модель не помещается ни при каком окне. Это НЕ
	// «неизвестно»: загрузку нужно отклонять с числами, а не подставлять
	// обучающий контекст модели. Раньше нули игнорировались в минимумах, и
	// feasible_max_context становился 262144 при max_vram_n_ctx=0.
	DoesNotFit bool
	// VerdictSuggestion — текст подсказки из internal/memfit (R83 шаг 3). Если
	// задан, он предпочтительнее собранного здесь: memfit добавляет к нему причину
	// «поможет квантизация KV», которую прежняя логика не знала.
	VerdictSuggestion string
	// Breakdown — раскладка того же вердикта по статьям расхода (R115):
	// сколько свободно в VRAM (включая RPC-узлы), сколько в RAM, сколько просят
	// веса и KV, какие потолки n_ctx из этого следуют. Заполняется из memfit,
	// не пересчитывается. nil, если вердикта не было.
	Breakdown *memoryBreakdown
}

// evaluateNCtxFeasibility применяет гибридную политику R83 к посчитанным
// лимитам ресурсов. Ноль в любом из полей означает «неизвестно» и НЕ участвует
// в минимумах — иначе отсутствие метрик GPU превращалось бы в отказ всем.
func evaluateNCtxFeasibility(model string, l cppbackend.ResourceLimits, requested int) NCtxFeasibility {
	minPositive := func(vals ...int) int {
		out := 0
		for _, v := range vals {
			if v > 0 && (out == 0 || v < out) {
				out = v
			}
		}
		return out
	}

	// R872: те же потолки и тот же предикат, что в memfit-пути (см. memfit_gate.go).
	// Legacy-путь оставлен для путей без метаданных модели, но «влезает ли» он
	// теперь отвечает fail-closed: нулевые потолки не разбавляются GGUF.
	ceilings := memfit.WindowCeilings{
		Exact:          l.MaxVRAMNCtx,
		Hard:           l.MaxRAMNCtx,
		Train:          l.ModelMaxContext,
		ResourcesKnown: l.VRAMKnown && l.RAMKnown,
	}
	feas := ceilings.Feasible()
	f := NCtxFeasibility{
		Model:           model,
		RequestedNCtx:   requested,
		MaxVRAMNCtx:     ceilings.Exact,
		MaxRAMNCtx:      ceilings.Hard,
		GGUFMaxContext:  ceilings.Train,
		FeasibleMaxNCtx: feas.Ctx,
		PartialOnly:     feas.PartialOnly,
		DoesNotFit:      feas.DoesNotFit,
		Known:           feas.Known,
	}
	if feas.DoesNotFit {
		f.HardMaxNCtx = 0
	} else {
		f.HardMaxNCtx = minPositive(ceilings.Hard, ceilings.Train)
	}

	switch {
	case !f.Known:
		// Метрик нет (нет GPU/GGUF/агента) — не отказываем и не врём про режим.
		f.Stage = nctxStageUnknown
	case f.DoesNotFit:
		// R872: измерено и не помещается ни при каком окне — это отказ, а не
		// «неизвестно» и не «влезает до обучающего контекста».
		f.Stage = nctxStageInfeasible
	case f.HardMaxNCtx > 0 && requested > f.HardMaxNCtx:
		f.Stage = nctxStageInfeasible
	case f.MaxVRAMNCtx == 0:
		// VRAM неизвестна (например, нет GPU-метрик): про режим сказать нечего,
		// поэтому НЕ выдаём exact_fit — иначе лог утверждал бы то, чего мы не знаем.
		f.Stage = nctxStageUnknown
	case requested > f.MaxVRAMNCtx:
		f.Stage = nctxStageDegraded
		f.Degraded = true
	default:
		f.Stage = nctxStageExactFit
	}
	return f
}

// logNCtxFeasibility пишет оценку в лог. Это «нулевая половина» гибридной
// политики: режим становится видимым, ничего не ломая. Отказ (422) и вывод в UI
// добавляются отдельно.
//
// Раньше этот случай не логировался вообще: /api/models/load рапортовал успех,
// а оператор видел только «стало медленно» без причины.
func logNCtxFeasibility(f NCtxFeasibility) {
	log := logger.Get()
	fields := []interface{}{
		"model", f.Model,
		"requested_n_ctx", f.RequestedNCtx,
		"stage", f.Stage,
		"max_vram_n_ctx", f.MaxVRAMNCtx,
		"max_ram_n_ctx", f.MaxRAMNCtx,
		"gguf_max_context", f.GGUFMaxContext,
		"feasible_max_context", f.FeasibleMaxNCtx,
		"feasible_partial_only", f.PartialOnly,
		"feasible_does_not_fit", f.DoesNotFit,
		"feasible_exact_max_context", f.MaxVRAMNCtx,
	}
	switch f.Stage {
	case nctxStageInfeasible:
		log.Warnw(i18n.T("cppworker.nctx_feasibility.log_infeasible"), fields...)
	case nctxStageDegraded:
		// R815 (2026-11-30): это ПРЕДВАРИТЕЛЬНАЯ оценка, а не факт.
		//
		// ЖИВОЙ ЗАМЕР (локальный стенд): запрос окна 28672 при занятой карте дал
		// `stage=degraded, max_vram_n_ctx=21798`, а загрузчик после выгрузки
		// соседней модели поднял ВСЕ 28/28 слоёв — то есть «уйдёт в
		// partial_offload/cpu_only» было неправдой, а оператор читал это как факт.
		// Что загрузилось на самом деле, печатает подтверждение загрузки (R815).
		fields = append(fields,
			"note", "оценка предварительная: считается до освобождения VRAM, "+
				"итоговую раскладку выбирает загрузчик (факт — в подтверждении загрузки)")
		log.Warnw(i18n.T("cppworker.nctx_feasibility.log_degraded"), fields...)
	case nctxStageExactFit:
		log.Infow(i18n.T("cppworker.nctx_feasibility.log_exact_fit"), fields...)
	default:
		log.Debugw(i18n.T("cppworker.nctx_feasibility.log_unknown"), fields...)
	}
}

// nctxSuggestion — что оператору/клиенту сделать вместо отклонённого n_ctx.
// Возвращает конкретные числа, а не общий совет: это интерфейс между отказом и
// уведомлением в WebUI (блок 6 плана).
func nctxSuggestion(f NCtxFeasibility) string {
	// R83 (2026-09-27): сначала случай «не влезает вообще». Проверять его раньше
	// остальных обязательно: при нулевом потолке HardMaxNCtx равен обучающему
	// контексту модели, и ветка про «ограничен обучающим контекстом» давала
	// совет «укажите n_ctx <= 262144» модели, которой не хватает памяти при
	// любом n_ctx. Живой прогон дал ровно такую подсказку, поэтому порядок
	// веток здесь — не стилистика, а исправление.
	if f.HardMaxNCtx <= 0 {
		return i18n.T("cppworker.nctx_feasibility.suggest_no_fit")
	}
	// R83 шаг 3: если решение принял memfit, его подсказка конкретнее (в ней есть
	// и потолок, и — когда применимо — выигрыш от kvCacheType=q4_0).
	if f.VerdictSuggestion != "" {
		return f.VerdictSuggestion
	}
	switch {
	case f.GGUFMaxContext > 0 && f.HardMaxNCtx == f.GGUFMaxContext:
		return i18n.T("cppworker.nctx_feasibility.suggest_train_ctx",
			f.GGUFMaxContext, f.GGUFMaxContext)
	case f.FeasibleMaxNCtx > 0:
		return i18n.T("cppworker.nctx_feasibility.suggest_exact_fit",
			f.FeasibleMaxNCtx, f.HardMaxNCtx)
	default:
		return i18n.T("cppworker.nctx_feasibility.suggest_reduce_ctx")
	}
}

// writeNCtxInfeasibleResponse — HTTP 422 со всеми числами.
//
// ВАЖНО про код ответа: 422, а НЕ 503. Балансер ретраит только 503 с признаком
// «model is loading» (internal/balancer/model_management.go:1223); на любой
// другой не-2xx он возвращает ошибку сразу («Другая ошибка — не повторяем»,
// :1245). Поэтому 422 доходит до клиента как внятный отказ, а не превращается
// в retry-шторм и не даёт 503-поллинг до 3-15 минут (см. load_failures.go).
//
// Тело намеренно содержит поле "error" — его читают и балансер (:1218), и
// WebUI/клиенты, не разбирающие структуру.
func writeNCtxInfeasibleResponse(w http.ResponseWriter, f NCtxFeasibility) {
	// R83 (2026-09-25): запоминаем причину провала с числами — её заберёт agent
	// из /api/models и покажет оператору уведомление (cppworker → agent → webui).
	// Пишем здесь, а не у вызывающих: это единственная воронка этого исхода.
	//
	// R83 B3 (2026-09-27): при нулевом потолке запись тоже должна говорить «не
	// влезает вообще», а не «превышен максимум 262144» — иначе оператор в
	// уведомлении видит то же противоречие, что и клиент в ответе.
	recordErr := fmt.Errorf("requested n_ctx=%d exceeds the physically feasible maximum %d",
		f.RequestedNCtx, f.HardMaxNCtx)
	if f.HardMaxNCtx <= 0 {
		recordErr = fmt.Errorf("model %s does not fit in available memory at any n_ctx "+
			"(requested n_ctx=%d)", f.Model, f.RequestedNCtx)
	}
	loadFailures.recordDetailed(f.Model, LoadFailureConfigOutOfBounds, recordErr,
		map[string]interface{}{
			"requested_n_ctx":      f.RequestedNCtx,
			"feasible_max_context": f.FeasibleMaxNCtx,
			"max_vram_n_ctx":       f.MaxVRAMNCtx,
			"max_ram_n_ctx":        f.MaxRAMNCtx,
			"gguf_max_context":     f.GGUFMaxContext,
			"hard_max_n_ctx":       f.HardMaxNCtx,
			"suggestion":           nctxSuggestion(f),
			"memory_breakdown":     breakdownFieldsOrNil(f.Breakdown),
		})

	// R83 §9.4 шаг 2 / B3 (2026-09-27): текст отказа должен быть непротиворечивым.
	//
	// ЧТО БЫЛО: при абсолютной нехватке памяти (max_ram_n_ctx=0, max_vram_n_ctx=0)
	// HardMaxNCtx равен обучающему контексту модели, и клиент получал
	// «requested n_ctx=4096 exceeds the physically feasible maximum 262144» —
	// потолок 262144 и «влезает 0» в одном предложении. Живой прогон на стенде
	// дал ровно такую строку (см. plans/...-handoff, раздел про шаг 2).
	//
	// Потолок = 0 означает «не влезает ничего»: говорим это прямо и показываем
	// доступную память, по которой решение и принято.
	errText := fmt.Sprintf(
		"requested n_ctx=%d exceeds the physically feasible maximum %d for model %q "+
			"on this hardware (max_vram_n_ctx=%d, max_ram_n_ctx=%d, gguf_max_context=%d)",
		f.RequestedNCtx, f.HardMaxNCtx, f.Model,
		f.MaxVRAMNCtx, f.MaxRAMNCtx, f.GGUFMaxContext)
	if f.HardMaxNCtx <= 0 {
		errText = fmt.Sprintf(
			"model %q does not fit on this hardware at any n_ctx: weights + KV exceed "+
				"available memory (max_ram_n_ctx=0, max_vram_n_ctx=0, gguf_max_context=%d, "+
				"requested n_ctx=%d). Use a smaller quantization/model.",
			f.Model, f.GGUFMaxContext, f.RequestedNCtx)
	}

	// R115: к отказу прикладываем раскладку того же решения. Причина отказа
	// теперь читается из ответа, а не восстанавливается по логам: видно, чего
	// именно не хватило — локальной VRAM, памяти RPC-узла, RAM или лимита
	// cgroup. Текст — та же структура, что уходит полем memory_breakdown.
	body := map[string]interface{}{
		"error":                      errText,
		"code":                       "n_ctx_infeasible",
		"model":                      f.Model,
		"requested_n_ctx":            f.RequestedNCtx,
		"feasible_max_context":       f.FeasibleMaxNCtx,
		"feasible_partial_only":      f.PartialOnly,
		"feasible_does_not_fit":      f.DoesNotFit,
		"feasible_exact_max_context": f.MaxVRAMNCtx,
		"max_vram_n_ctx":             f.MaxVRAMNCtx,
		"max_ram_n_ctx":              f.MaxRAMNCtx,
		"gguf_max_context":           f.GGUFMaxContext,
		"hard_max_n_ctx":             f.HardMaxNCtx,
		"suggestion":                 nctxSuggestion(f),
	}
	if f.Breakdown != nil {
		body["error"] = errText + ". " + f.Breakdown.Text()
		body["memory_breakdown"] = f.Breakdown.Fields()
	}
	writeJSON(w, http.StatusUnprocessableEntity, body)
}

// checkNCtxBeforeLoad — общая точка входа для всех load/reload-хендлеров
// (handleLoadModel, handleLoadWithParams, handleReloadModel).
//
// Возвращает false, если запрос ОТКЛОНЁН — ответ уже записан, вызывающий обязан
// сделать return. Всегда логирует оценку (в т.ч. degraded), чтобы режим загрузки
// был виден оператору до её старта.
//
// kvCacheType — тип KV-cache, с которым пойдёт ИМЕННО эта загрузка ("" = взять
// дефолт конфига). Гейт обязан считать KV тем же типом, что и раскладка слоёв
// (R83 §3.4): иначе для модели, у которой профиль задаёт q8_0, а дефолт q4_0,
// потолок VRAM расходится в 1.88 раза.
//
// useMmap — пойдёт ли эта загрузка с mmap (R396, 2026-11-04). С mmap веса на CPU
// читаются из файла, поэтому в RAM обязаны поместиться только KV и буферы; без
// этого флага гейт отказывал в окне, которое загрузка физически выполняет
// (живой случай A10: 27B Q4_K_M, n_ctx=131072, kv=q4_0, RAM 20 GB).
func checkNCtxBeforeLoad(w http.ResponseWriter, modelName string, requestedNCtx int, kvCacheType string, useMmap bool) bool {
	// R83, шаг 3: решение принимает internal/memfit (memfit_gate.go). Прежний
	// расчёт здесь удалён — он расходился с решением о загрузке.
	if backend == nil {
		return true
	}
	spec, ok := backend.MemfitSpec(modelName)
	if !ok {
		// Метаданных модели нет — судить не о чем. Не отказываем (как и раньше),
		// но говорим об этом явно, а не молча (прежний fail-open был неотличим от
		// «всё хорошо»).
		if logger.Get() != nil {
			logger.Get().Debugw(i18n.T("cppworker.nctx_feasibility.log_metadata_missing"),
				"model", modelName, "requested_n_ctx", requestedNCtx)
		}
		return true
	}
	resolvedKV := effectiveKVCacheTypeForLoad(modelName, kvCacheType)
	logResolvedKVCacheType(modelName, resolvedKV)
	f, verdict, ok := feasibilityFromMemfit(spec, backend.MemfitBudget(), resolvedKV, requestedNCtx, useMmap)
	if !ok {
		return true
	}
	logMemfitVerdict(verdict)
	logNCtxFeasibility(f)

	// R83 (C1): предупреждаем, если ПОТОЛОК ИЗ КОНФИГА недостижим на этом железе.
	//
	// Живой случай: CPPWORKER_RAM_FALLBACK_MAX_N_CTX=128000 и
	// LB_NCTX_RELOAD_MAX_N_CTX=131072 при том, что для 27B Q4_K_M на A10 24 GB
	// физический предел заметно ниже. Конфиг обещал то, чего железо не даёт, и
	// оператор не понимал, почему 65536/128000 «не работают».
	//
	// Отказ при этом выдаётся по ФАКТИЧЕСКОМУ feasible (выше в этой функции),
	// а не по конфигу — значение из .env остаётся верхней границей, но перестаёт
	// молча обещать невозможное.
	if *ramFallbackMaxNCtx > 0 && f.HardMaxNCtx > 0 && *ramFallbackMaxNCtx > f.HardMaxNCtx {
		logger.Get().Warnw(i18n.T("cppworker.nctx_feasibility.log_config_ceiling"),
			"model", f.Model,
			"configured_max_n_ctx", *ramFallbackMaxNCtx,
			"hard_max_n_ctx", f.HardMaxNCtx,
			"feasible_max_context", f.FeasibleMaxNCtx,
			"feasible_partial_only", f.PartialOnly,
			"feasible_exact_max_context", f.MaxVRAMNCtx,
			"max_vram_n_ctx", f.MaxVRAMNCtx,
			"max_ram_n_ctx", f.MaxRAMNCtx)
	}

	if f.Stage == nctxStageInfeasible {
		writeNCtxInfeasibleResponse(w, f)
		return false
	}
	return true
}

// nctxModeFields — поля РЕЖИМА загрузки для одной модели в /api/models.
//
// Зачем: context_size модели уже отдавался, но не было видно, ВЛЕЗ ли он в VRAM.
// При 32768 стратегия выбирает exact_fit, при 65536 — partial_offload (часть
// слоёв в RAM, ответ медленнее), и наружу это никак не сообщалось: оператор
// видел «загружено» в обоих случаях. Здесь режим становится машинночитаемым,
// чтобы WebUI показал его, а не только лог.
//
// vramKnown различает «VRAM неизвестна» и «известна, но веса не влезают»:
// раньше ноль в vramMax означал и то и другое, и n_ctx_degraded молчал.
//
// R83 (2026-09-27): добавлен exactFitMax — потолок загрузки ЦЕЛИКОМ в VRAM, и
// именно по нему теперь считается degraded. Причина: на живом стенде
// max_vram_n_ctx равен 0 (веса 27B не влезают даже одним слоем), поэтому условие
// «degraded = contextSize > max_vram_n_ctx» объявляло модель деградированной при
// ЛЮБОМ контексте — оператор видел n_ctx_degraded=true, хотя модель штатно
// работает в partial_offload и физический потолок равен десяткам тысяч токенов.
// Теперь потолок отдаётся отдельным полем (max_exact_fit_n_ctx), и числа сходятся.
func nctxModeFields(vramMax, ggufMax, feasibleMax, exactFitMax, contextSize int, vramKnown bool) map[string]interface{} {
	// Если вызывающий потолок exact-fit не передал — считаем, что он равен vramMax
	// (прежнее поведение: там это было одно и то же число).
	if exactFitMax <= 0 {
		exactFitMax = vramMax
	}
	fields := map[string]interface{}{
		"gguf_max_context":     ggufMax,
		"feasible_max_context": feasibleMax,
		"max_vram_n_ctx":       vramMax,
		"max_exact_fit_n_ctx":  exactFitMax,
		"vram_known":           vramKnown,
		"n_ctx_degraded":       vramKnown && exactFitMax > 0 && contextSize > exactFitMax,
	}
	if vramKnown && exactFitMax > 0 {
		fields["n_ctx_headroom"] = exactFitMax - contextSize
	}
	return fields
}

// nctxShadowFieldsR592 — «тень» резерва VRAM в ответе /api/models.
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. Решение владельца (2026-11-19): сначала ПОКАЗАТЬ оба
// числа, решения не менять. Значит новые поля не должны проходить через
// nctxModeFields: тот формирует применяемые значения, и его сигнатуру правят тесты
// режима загрузки (nctx_feasibility_r83_test.go). Здесь — только справочные поля,
// чистая функция без состояния, чтобы её можно было проверить тестом.
//
// Что отдаём:
//
//	max_vram_n_ctx_unreserved — потолок окна, если НЕ резервировать VRAM под
//	    compute-buffer (так его считает C-мост: свободная VRAM / KV на токен).
//	vram_reserve_mb — сколько MB вычтено из свободной VRAM в применяемом числе
//	    (CPPWORKER_VRAM_OVERHEAD_MB).
//	window_over_unreserved — окно загруженной модели БОЛЬШЕ потолка без резерва.
//	    Практически это «окно не влезло бы даже по правилам моста»: на 27B/A10
//	    2026-11-19 мост сообщил 251254, окно стало 201216, свободной VRAM осталось
//	    414 MB из 22 502, и декод упал. Значение «окно выше и безрезервного потолка»
//	    объясняет оператору, что упёрлось не в GGUF и не в профиль.
//
// Ноль в unreservedMax означает «неизвестно» (нет VRAM/метаданных) — как и у
// остальных потолков; поле не выдумывается.
func nctxShadowFieldsR592(unreservedMax, reserveMB, contextSize int, vramKnown bool) map[string]interface{} {
	fields := map[string]interface{}{
		"max_vram_n_ctx_unreserved": unreservedMax,
		"vram_reserve_mb":           reserveMB,
	}
	if vramKnown && unreservedMax > 0 {
		fields["window_over_unreserved"] = contextSize > unreservedMax
	}
	return fields
}
