// nctx_plan.go — R872 (2026-12-11): ЕДИНЫЙ предикат окна в балансере.
//
// ЗАЧЕМ. Аудит по архиву diag-a1af3c1e нашёл 28 мест, где считаются окно,
// память и кэш, и пять независимых «потолков» окна: GGUF-контекст модели, cap
// профиля, операторский cap, потолок воркера (CPPWORKER_MAX_N_CTX) и feasible
// из памяти. Каждый потребитель (объявление клиенту, preflight, рост окна,
// reload, холодная загрузка) брал своё подмножество, поэтому один и тот же
// вопрос «какое окно можно обещать» получал разные ответы:
//
//	объявление клиенту: min(GGUF, профиль, feasible)
//	preflight-рост:     min(GGUF, профиль, операторский cap) — БЕЗ памяти
//	reload:             цель из strategy.NCtx ВОРКЕРА, а не из плана балансера
//
// Здесь — ОДНА функция: все потолки, один порядок, один источник истины для
// ответа «обещать / грузить / расти». Она чистая: вызывающий приносит числа,
// которые уже собрал (метрики, профиль, конфиг), сама она ничего не читает.
//
// ДОКТРИНА (задана владельцем проекта): балансер РЕШАЕТ окно, воркер
// ИСПОЛНЯЕТ и сообщает факты. Поэтому память входит в потолок через
// опубликованные воркером числа (feasible/exact), а не через собственную
// формулу балансера: считать память — работа воркера (internal/memfit), а
// складывать ограничения — работа этой функции.
//
// FAIL-CLOSED. Если воркер сказал «измерено и не помещается ни при каком окне»
// (FeasibleKnown && FeasibleDoesNotFit), потолок НЕ подменяется GGUF: числа
// нет, и объявлять клиенту нечего. Раньше здесь пропускался ноль, и окно
// объявлялось по GGUF (262144) при max_vram_n_ctx=0.
package balancer

import (
	"fmt"

	"ollama-loadbalancer/internal/cppbackend"
)

// nctxWindowInput — все потолки окна для одной модели на одном бэкенде.
//
// Единица ВСЕХ суммарных полей — n_ctx модели (то, что уходит в /load как
// contextSize и делится между слотами внутри llama.cpp). Ноль = «источник
// неизвестен», в минимумах не участвует.
type nctxWindowInput struct {
	// GGUFMaxContext — обучающий контекст модели (n_ctx_train).
	GGUFMaxContext int
	// PerModelMax — maxContext из метрик загруженной копии (может быть ниже
	// GGUF, если загружено меньше).
	PerModelMax int
	// ProfileCap — contextLengthMax профиля модели.
	ProfileCap int
	// OperatorCap — операторский потолок авто-роста (LB_NCTX_RELOAD_MAX_N_CTX,
	// с учётом заявленного в профиле окна — правило R255/R267).
	OperatorCap int
	// PhysicalCeiling — уже сведённый физический потолок (resolvePhysicalMaxContext:
	// GGUF + cap профиля + операторский cap). Задаётся, когда вызывающий собрал
	// состояние preflight и не хочет собирать те же входы второй раз.
	PhysicalCeiling int
	// WorkerMaxNCtx — жёсткий потолок воркера (CPPWORKER_MAX_N_CTX).
	WorkerMaxNCtx int
	// MemoryCeiling — потолок окна по ПАМЯТИ, как его посчитал воркер
	// (feasible_max_context). Действует только при MemoryKnown.
	MemoryCeiling int
	// MemoryExact — потолок «целиком в VRAM» (feasible_exact_max_context).
	// 0 при MemoryKnown=true означает «целиком не влезает» — это не неизвестность.
	MemoryExact int
	// MemoryPartial — обещаемое окно получено из частичной раскладки.
	MemoryPartial bool
	// MemoryKnown — воркер ИЗМЕРИЛ память и дал ответ (0 = не влезает).
	MemoryKnown bool
	// MemoryNotFits — измерено и не помещается ни при каком окне.
	MemoryNotFits bool
	// LoadedPerSeq — окно слота, с которым модель реально загружена (факт).
	LoadedPerSeq int
	// Slots — число слотов модели (>=1).
	Slots int
	// RequestedTotal — запрошенное суммарное окно (0 = запроса нет). Нужно
	// только для текста отказа с числами.
	RequestedTotal int
}

// nctxWindowPlan — решение по окну: что обещать, до чего расти, чем отказать.
type nctxWindowPlan struct {
	// CeilingTotal — суммарный потолок окна (0 = потолка нет: либо не влезает,
	// либо данных недостаточно — различает MemoryNotFits).
	CeilingTotal int
	// CeilingPerSeq — тот же потолок в единице клиента (окно слота).
	CeilingPerSeq int
	// AdvertisePerSeq — что объявлять клиенту (окно слота). При «не влезает»
	// это ФАКТ загруженного окна, иначе 0: выдумывать число нельзя.
	AdvertisePerSeq int
	// PartialOnly — обещаемое окно не помещается в VRAM целиком.
	PartialOnly bool
	// MemoryKnown / MemoryNotFits — проброс фактов воркера для логов и отказов.
	MemoryKnown   bool
	MemoryNotFits bool
	// Source — какой источник задал потолок: gguf / model_max / profile_cap /
	// operator_cap / worker_max_n_ctx / memory / memory_does_not_fit / none.
	Source string
	// Refusal — текст отказа с числами, если запрошенное окно выше потолка.
	// Пусто, если запрос помещается или его нет.
	Refusal string
}

// planNCtxWindow — единственное место, где потолки окна сводятся вместе.
func planNCtxWindow(in nctxWindowInput) nctxWindowPlan {
	slots := in.Slots
	if slots < 1 {
		slots = 1
	}
	var p nctxWindowPlan
	p.MemoryKnown = in.MemoryKnown
	p.MemoryNotFits = in.MemoryNotFits

	ceiling, source := 0, "none"
	consider := func(v int, name string) {
		if v > 0 && (ceiling == 0 || v < ceiling) {
			ceiling, source = v, name
		}
	}
	consider(in.GGUFMaxContext, "gguf")
	consider(in.PerModelMax, "model_max")
	consider(in.ProfileCap, "profile_cap")
	consider(in.OperatorCap, "operator_cap")
	consider(in.PhysicalCeiling, "physical_ceiling")
	consider(in.WorkerMaxNCtx, "worker_max_n_ctx")

	// R874 (2026-12-11): «потолок по памяти» применим как потолок ЗАГРУЗКИ
	// только если он не ниже УЖЕ ЗАГРУЖЕННОГО окна.
	//
	// ЖИВОЙ ДЕФЕКТ (локальный стенд, Qwen3.8-9B загружена с окном 32768):
	// воркер отдал feasible_max_context=7589 — это замер текущей свободной VRAM
	// (модель уже занимает карту), а не сколько поднимется после выгрузки.
	// Preflight/reload принимали 7589 за потолок, резали цель 65536 → 7424 и
	// отменяли рост окна 503-м, хотя RAM и GGUF-контекст позволяли 65536.
	// Число ниже работающего окна — артефакт, а не потолок: загруженная модель
	// доказывает, что окно не меньше загруженного.
	memoryActionable := in.MemoryKnown &&
		(in.LoadedPerSeq <= 0 || in.MemoryCeiling <= 0 || in.MemoryCeiling >= in.LoadedPerSeq)
	if in.MemoryKnown && memoryActionable {
		if in.MemoryCeiling > 0 {
			consider(in.MemoryCeiling, "memory")
		} else {
			// Измерено и не помещается ни при каком окне. GGUF здесь НЕ потолок:
			// окно не помещается в память при любом значении.
			ceiling, source = 0, "memory_does_not_fit"
		}
	}

	p.CeilingTotal = ceiling
	p.CeilingPerSeq = derivedWindowCapR466(ceiling, slots)
	p.Source = source
	// Окно не помещается в VRAM целиком, если воркер так сказал, или если
	// потолок по памяти выше точного VRAM-потолка (MemoryExact).
	if memoryActionable && in.MemoryCeiling > 0 {
		p.PartialOnly = in.MemoryPartial || in.MemoryExact == 0
	}

	if ceiling > 0 {
		p.AdvertisePerSeq = p.CeilingPerSeq
	} else if in.MemoryKnown && in.MemoryNotFits {
		// Fail-closed: числа «сколько влезает» нет, но есть ФАКТ — модель
		// загружена с таким-то окном. Объявлять GGUF вместо него нельзя.
		p.AdvertisePerSeq = in.LoadedPerSeq
	}

	if in.RequestedTotal > 0 {
		switch {
		case memoryActionable && in.MemoryNotFits:
			p.Refusal = fmt.Sprintf(
				"модель не помещается в память ни при каком окне (измерено воркером): "+
					"запрошено %d, max_vram_n_ctx=%d, gguf_max_context=%d",
				in.RequestedTotal, in.MemoryExact, in.GGUFMaxContext)
		case ceiling > 0 && in.RequestedTotal > ceiling:
			p.Refusal = fmt.Sprintf(
				"запрошено окно %d, потолок %d (%s)%s",
				in.RequestedTotal, ceiling, source, p.partialNote())
		}
	}
	return p
}

// partialNote — пояснение к потолку, если он получен из частичной раскладки.
func (p nctxWindowPlan) partialNote() string {
	if !p.PartialOnly {
		return ""
	}
	return "; окно не помещается в VRAM целиком — часть весов/KV будет в RAM"
}

// planForState — план окна из уже собранного состояния preflight.
//
// Одна сборка входов: физические потолки (state.physicalCeiling), потолок
// воркера, память (feasible/exact) и факт загруженного окна.
//
// Совместимость: у старого воркера (без R872) разметки FeasibleKnown нет, и
// MaxFeasibleContext — это прежний min(GGUF, cap, feasible). Такое число
// используется как ОБЫЧНЫЙ cap, а не как потолок памяти: неизвестно, из чего
// оно получено, и пометить окно «частичным» было бы догадкой.
func planForState(s *NCtxBackendState, requestedTotal int) nctxWindowPlan {
	if s == nil {
		return nctxWindowPlan{Source: "none"}
	}
	memoryCeiling, perModelMax := 0, 0
	if s.FeasibleKnown {
		memoryCeiling = s.MaxFeasibleContext
	} else {
		perModelMax = s.MaxFeasibleContext
	}
	return planNCtxWindow(nctxWindowInput{
		PerModelMax:     perModelMax,
		PhysicalCeiling: s.physicalCeiling(),
		WorkerMaxNCtx:   s.WorkerMaxNCtx,
		MemoryCeiling:   memoryCeiling,
		MemoryExact:     s.FeasibleExactMaxContext,
		MemoryPartial:   s.FeasiblePartialOnly,
		MemoryKnown:     s.FeasibleKnown,
		MemoryNotFits:   s.FeasibleDoesNotFit,
		LoadedPerSeq:    s.effectivePerSeqNCtx(),
		Slots:           s.effectiveSlots(),
		RequestedTotal:  requestedTotal,
	})
}

// windowCeilingForGrowth — потолок, до которого можно растить окно: физика +
// потолок воркера + память (R872). 0 = потолка нет (не влезает или неизвестно).
func (s *NCtxBackendState) windowCeilingForGrowth() int {
	p := planForState(s, 0)
	if p.MemoryKnown {
		// Измерено: 0 означает «не влезает ни при каком окне» — физику
		// подставлять нельзя, иначе preflight снова планирует рост в GGUF.
		return p.CeilingTotal
	}
	if p.CeilingTotal > 0 {
		return p.CeilingTotal
	}
	return s.physicalCeiling()
}

// memoryCeilingUsableForHintsR874 — то же правило «потолок не ниже факта» для
// хинтов reload'а: число меньше загруженного окна — артефакт свободной VRAM.
func memoryCeilingUsableForHintsR874(h ReloadHints) bool {
	loadedPerSeq := perSeqFromTotal(h.WindowNCtx, normalizedSlotsR504(h.Parallel))
	return h.MemoryFeasible <= 0 || loadedPerSeq <= 0 || h.MemoryFeasible >= loadedPerSeq
}

// planSlotsTotal — пересчёт «окно на клиента» → суммарное, одна формула.
func planSlotsTotal(perSeq, slots int) int {
	return perClientToTotal(perSeq, normalizedSlotsR504(slots))
}

// padPerSeq — выравнивание окна слота так же, как его выравнивает воркер.
func padPerSeq(v int) int {
	return cppbackend.PadContext(v)
}

// minPositiveInt — минимум по положительным значениям (0 = «источник
// неизвестен» и в минимуме не участвует). Одна копия на пакет: до R872 эта
// операция была переписана в семи местах, и в двух из них ноль считался числом.
func minPositiveInt(vals ...int) int {
	out := 0
	for _, v := range vals {
		if v > 0 && (out == 0 || v < out) {
			out = v
		}
	}
	return out
}
