// effective_window_advertise.go — R469 (2026-11-06): клиенту нельзя
// обещать окно, которое балансер больше не даст.
//
// ЖИВОЙ СИМПТОМ (жалоба оператора, два измерения одного хода):
//   - Cline показывал занятый контекст 63.6k и НЕ запускал сжатие — по его
//     данным запас до 130k ещё есть;
//   - балансер в это же время отвечал «требуется 151743 на контекстное окно»
//     (до R466) и не поднимал окно выше операторского потолка
//     LB_NCTX_RELOAD_MAX_N_CTX=65536.
//
// Причина расхождения — НАШИ числа. На успешном ответе мы отдавали
// X-Model-Max-Context=131072 (это GGUF-потолок модели), а физически обслужить
// могли не больше 65536: min(GGUF, потолок профиля, операторский cap). Клиент,
// который строит историю по нашей подсказке, не имеет причин сжимать до 130k —
// и упирается в наш же потолок на 65k.
//
// ПРАВИЛО: X-Model-Max-Context = ДЕЙСТВУЮЩИЙ потолок обслуживания
// (min из GGUF, профиля модели и операторского cap). Сырой GGUF-потолок остаётся
// отдельным заголовком X-Model-Gguf-Max-Context — терять метаданные незачем,
// но подменять ими предел обслуживания нельзя.
package balancer

import (
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// advertisedMaxContextR469 — действующий потолок окна для КЛИЕНТСКОЙ подсказки.
//
// Возвращает:
//
//	eff      — минимум из известных ограничений (>0), в единице «НА СЛОТ»;
//	ggufMax  — потолок из метаданных модели (для отдельного заголовка), 0 если unknown.
//
// Все источники берутся из уже посчитанных значений: GGUF и max из снимка
// метрик, профиль — p.profileCapCtx, операторский cap — effectiveAutoReloadCeiling
// (он же учитывает заявленное оператором окно профиля, правило R255/R267).
//
// R505 / аудит N-8: единица — НА СЛОТ. Клиент трактует `num_ctx` как окно
// своего запроса (одного слота), а операторский cap и загруженное окно у нас
// СУММАРНЫЕ: объявлять их как есть — обещать вдвое больше при parallel=2. Клиент
// ставил наше же число и получал либо 413, либо вторую перезагрузку. GGUF-потолок
// (n_ctx_train) и MaxContext модели — уже на последовательность, поэтому берутся
// как есть. Суммарный потолок уходит отдельным заголовком
// (X-Model-Max-Context-Total) — см. advertisedMaxContextTotalR505.
func (p *Proxy) advertisedMaxContextR469(modelName string) (eff, ggufMax int) {
	if p == nil || modelName == "" {
		return 0, 0
	}
	_, maxCtx := p.modelContextInfo(modelName)
	facts := p.modelWindowFactsR872(modelName)
	ggufMax = facts.GGUFMaxContext
	if ggufMax <= 0 {
		ggufMax = maxCtx
	}
	// Модели нет в метриках: её СОБСТВЕННЫЙ потолок неизвестен. Операторский cap
	// сам по себе не потолок этой модели (у неё может быть меньше), поэтому ничего
	// не обещаем — остаётся прежнее значение из caps.Headers().
	if ggufMax <= 0 && facts.ModelMax <= 0 {
		return 0, 0
	}
	operatorCap := 0
	if p.nctxReload != nil {
		operatorCap = p.effectiveAutoReloadCeiling(modelName, p.nctxReload.Config().AutoReloadMaxNCtx)
	}
	// R505 / аудит N-8: суммарные источники приводим к единице «на слот» ОДИН раз
	// (это делает planNCtxWindow), ggufMax и facts.ModelMax — уже на
	// последовательность, их не делим. Загруженное окно сюда НЕ входит: это
	// текущее состояние инстанса, а не потолок.
	perModelMax := facts.ModelMax
	memoryCeiling := 0
	if facts.Known {
		// R872: потолок по памяти — из единого предиката воркера.
		memoryCeiling = facts.FeasibleMax
	} else {
		// Старый воркер: feasible — обычный cap (прежнее поведение R521):
		// объявлять больше, чем модель влезает, нельзя.
		perModelMax = minPositiveInt(perModelMax, facts.FeasibleMax)
	}
	plan := planNCtxWindow(nctxWindowInput{
		GGUFMaxContext: ggufMax,
		PerModelMax:    perModelMax,
		OperatorCap:    operatorCap,
		MemoryCeiling:  memoryCeiling,
		MemoryExact:    facts.FeasibleExact,
		MemoryPartial:  facts.PartialOnly,
		MemoryKnown:    facts.Known,
		MemoryNotFits:  facts.NotFits,
		Slots:          p.windowSlotsR505(modelName),
	})
	if plan.MemoryNotFits {
		// R872 fail-closed: воркер измерил и сказал, что модель не помещается ни
		// при каком окне. Объявлять GGUF-потолок вместо этого нельзя; остаётся
		// прежнее значение из caps.Headers() (eff=0).
		//
		// Уровень Debug, а не Warn: эта функция зовётся при сборке заголовков
		// КАЖДОГО ответа клиенту, и Warn на живом стенде давал бы строку на
		// каждый запрос. Факт отказа виден там, где принимается решение
		// (preflight/reload), а не в заголовках.
		if logger.Get() != nil {
			logger.Get().Debugw("R872: окно клиенту не объявляется — воркер измерил и модель не помещается ни при каком окне",
				"model", modelName,
				"max_vram_n_ctx", facts.FeasibleExact,
				"feasible_max_context", facts.FeasibleMax,
				"gguf_max_context", ggufMax)
		}
		return 0, ggufMax
	}
	if plan.Source == "memory" && plan.PartialOnly && logger.Get() != nil {
		// Тоже горячий путь (заголовки каждого ответа) — только Debug.
		logger.Get().Debugw("R872: объявленное окно получено из частичной раскладки",
			"model", modelName,
			"advertised_per_seq", plan.AdvertisePerSeq,
			"feasible_total", facts.FeasibleMax,
			"feasible_exact_total", facts.FeasibleExact,
			"gguf_max_context", ggufMax)
	}
	return plan.AdvertisePerSeq, ggufMax
}

// advertisedMaxContextTotalR505 — СУММАРНЫЙ потолок окна для отдельного заголовка.
//
// R505 / аудит N-8: клиенту полезно знать и суммарное окно модели (сколько воркер
// поднимет в contextSize), но оно не должно подменять окно клиента: клиент
// ставит `num_ctx` как окно своего запроса, то есть на слот.
func (p *Proxy) advertisedMaxContextTotalR505(modelName string) int {
	perClient, _ := p.advertisedMaxContextR469(modelName)
	if perClient <= 0 {
		return 0
	}
	return perClientToTotal(perClient, p.windowSlotsR505(modelName))
}

// windowSlotsR505 — число слотов загруженной модели (0/1 = один).
//
// Источник: `maxSlots` из /api/models (cppworker отдаёт его с R83), иначе
// параллельность из профиля модели, иначе 1.
func (p *Proxy) windowSlotsR505(modelName string) int {
	if p == nil || modelName == "" {
		return 1
	}
	slots := 0
	if p.metricsMgr != nil {
		p.metricsMgr.mu.RLock()
		for _, lm := range p.metricsMgr.llamaMetrics {
			if lm == nil {
				continue
			}
			for i := range lm.LoadedModels {
				if !modelNameMatches(lm.LoadedModels[i].Name, modelName) {
					continue
				}
				if v := lm.LoadedModels[i].MaxSlots; v > slots {
					slots = v
				}
			}
		}
		p.metricsMgr.mu.RUnlock()
	}
	if slots <= 0 {
		if prof, ok := profileForReloadHints(p.profilesSnapshotR423(), modelName); ok && prof.Parallel > 0 {
			slots = prof.Parallel
		}
	}
	return normalizedSlotsR504(slots)
}

// modelContextLimitsR469 — GGUF-потолок и max из метрик загруженной модели.
//
// Отдельная функция (а не modelContextInfo) нужна, чтобы не менять уже
// используемое поведение того геттера: он склеивает max/GGUF в одно число, а
// здесь оба значения нужны по отдельности.
// modelContextLimitsR469 — потолки модели из снимка метрик: (GGUF, MaxContext,
// FeasibleMaxContext). Третий источник добавлен R521 (§8.3.2): объявляемое окно
// обязано учитывать, что модель влезает в память не с любым окном.
func (p *Proxy) modelContextLimitsR469(modelName string) (ggufMax, maxCtx, feasibleMax int) {
	if p == nil || p.metricsMgr == nil || modelName == "" {
		return 0, 0, 0
	}
	p.metricsMgr.mu.RLock()
	snapshot := make([]types.LlamaCppModel, 0, 8)
	for _, lm := range p.metricsMgr.llamaMetrics {
		if lm == nil {
			continue
		}
		snapshot = append(snapshot, lm.LoadedModels...)
	}
	p.metricsMgr.mu.RUnlock()
	for i := range snapshot {
		m := &snapshot[i]
		if !modelNameMatches(m.Name, modelName) {
			continue
		}
		return m.GGUFMaxContext, m.MaxContext, m.FeasibleMaxContext
	}
	return 0, 0, 0
}

// modelWindowFactsR872 — все числа окна по модели из снимка метрик, вместе с
// различением «нет данных» / «частичная раскладка» / «не влезает».
//
// R872: объявление окна клиенту обязано видеть ТЕ ЖЕ факты, что preflight и
// решатель reload: раньше advertisement брал только feasible_max_context и
// пропускал ноль, из-за чего при max_vram_n_ctx=0 клиенту объявлялся GGUF
// (262144) — окно, которое физически не создавалось.
func (p *Proxy) modelWindowFactsR872(modelName string) (f modelWindowFacts) {
	if p == nil || p.metricsMgr == nil || modelName == "" {
		return f
	}
	disabled := p.disabledBackendIDsForGlobal()
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	for id, lm := range p.metricsMgr.llamaMetrics {
		if disabled[id] || lm == nil {
			continue
		}
		for i := range lm.LoadedModels {
			m := &lm.LoadedModels[i]
			if !modelNameMatches(m.Name, modelName) {
				continue
			}
			f.GGUFMaxContext = m.GGUFMaxContext
			f.ModelMax = m.MaxContext
			f.FeasibleMax = m.FeasibleMaxContext
			f.FeasibleExact = m.FeasibleExactMaxContext
			f.PartialOnly = m.FeasiblePartialOnly
			f.Known = m.FeasibleKnown
			f.NotFits = m.FeasibleDoesNotFit
			// Старый воркер (до R872): per-model разметки нет — падаем на
			// верхний уровень ЭТОГО же бэкенда, если он её отдал.
			if !f.Known {
				f.Known = lm.FeasibleKnown
				f.NotFits = lm.FeasibleDoesNotFit
				if f.FeasibleMax <= 0 {
					f.FeasibleMax = lm.MaxFeasibleContext
				}
				if f.FeasibleExact <= 0 {
					f.FeasibleExact = lm.MaxFeasibleExactContext
				}
				f.PartialOnly = f.PartialOnly || lm.FeasiblePartialOnly
			}
			return f
		}
	}
	return f
}

// modelWindowFacts — числа окна по одной модели (R872).
type modelWindowFacts struct {
	GGUFMaxContext int
	ModelMax       int
	FeasibleMax    int
	FeasibleExact  int
	PartialOnly    bool
	Known          bool
	NotFits        bool
}
