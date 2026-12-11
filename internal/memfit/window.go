// window.go — R872 (2026-12-11): ОДИН предикат «какое окно можно обещать».
//
// ЗАЧЕМ. Аудит по архиву diag-a1af3c1e показал 28 мест, где считаются окно,
// память и кэш, и четыре разных ответа на один вопрос «влезает ли». Самый
// дорогой из них — fail-open «feasible_max_context»:
//
//	max_vram_n_ctx=0  max_ram_n_ctx=0  gguf_max_context=262144
//	→ feasible_max_context=262144
//
// Ноль в потолках означал «не влезает» (или «неизвестно»), но в минимумах не
// участвовал, и наружу уходил обучающий контекст модели. Это число читали
// WebUI, балансер и preflight, после чего в /load отправлялись окна
// 200 944 / 237 771 — «окно влезает» при живом max_vram_n_ctx=0.
//
// ПРАВИЛО (fail-closed). Потолок окна берётся ТОЛЬКО из предиката памяти:
//
//  1. Exact > 0  → всё влезает в VRAM, обещаем exact (не больше Train).
//  2. Exact == 0, Hard > 0 → влезает частично (часть весов/KV в RAM). Число
//     hard — настоящее, но помечено PartialOnly: выдавать его за «окно влезает
//     целиком» нельзя.
//  3. Exact == 0, Hard == 0, ресурсы ИЗМЕРЕНЫ → модель не помещается ни при
//     каком окне. feasible = 0, DoesNotFit = true: отказ с числами, а не
//     подстановка TrainCtx.
//  4. Ресурсы не измерены → числа нет (Known=false). Потребитель обязан
//     оставить прежнее поведение и НЕ выдавать GGUF за потолок памяти.
//
// Функция чистая и не зависит ни от cppworker, ни от балансера: её зовут оба,
// поэтому «воркер посчитал одно, балансер другое» невозможно по построению.
package memfit

// WindowCeilings — три потолка окна для одной модели на одном железе.
//
// Терминология совпадает с Verdict: Exact = MaxExactFitCtx (целиком в VRAM),
// Hard = MaxHardCtx (с частичной выгрузкой), Train = обучающий контекст модели
// (жёсткий верх, не связанный с памятью).
type WindowCeilings struct {
	// Exact — потолок окна, при котором модель целиком помещается в VRAM.
	Exact int
	// Hard — наибольшее окно, которое помещается на этом железе с частичной
	// раскладкой (часть весов/KV в RAM).
	Hard int
	// Train — обучающий контекст модели (GGUF n_ctx_train). 0 = неизвестен.
	Train int
	// ResourcesKnown — VRAM и RAM ИЗМЕРЕНЫ и метаданных модели достаточно,
	// чтобы считать потолки. Отличает «не влезает» (измерено и не помещается)
	// от «неизвестно» (нечем считать): ноль в потолках сам по себе этого не
	// говорит — ровно та перегрузка нуля, из-за которой появился этот файл.
	ResourcesKnown bool
}

// WindowFeasibility — ответ на вопрос «какое окно можно обещать и грузить».
type WindowFeasibility struct {
	// Ctx — потолок окна на СУММАРНОЕ окно модели (n_ctx). 0 — числа нет:
	// либо модель не помещается (DoesNotFit), либо ресурсы не измерены.
	Ctx int
	// PartialOnly — потолок получен из ЧАСТИЧНОЙ раскладки: окно не помещается
	// в VRAM целиком, часть весов/KV живёт в RAM.
	PartialOnly bool
	// Known — предикат памяти вообще применим (метаданные и ресурсы есть).
	Known bool
	// DoesNotFit — измерено и НЕ помещается ни при каком окне. Это не «ноль
	// неизвестности»: загрузку нужно отклонять с числами, а не пробовать.
	DoesNotFit bool
}

// Feasible — единственное место, где из потолков получается обещаемое окно.
func (c WindowCeilings) Feasible() WindowFeasibility {
	capTrain := func(v int) int {
		if c.Train > 0 && v > c.Train {
			return c.Train
		}
		return v
	}
	switch {
	case c.Exact > 0:
		return WindowFeasibility{Ctx: capTrain(c.Exact), Known: true}
	case c.Hard > 0:
		return WindowFeasibility{Ctx: capTrain(c.Hard), PartialOnly: true, Known: true}
	case c.ResourcesKnown:
		return WindowFeasibility{Known: true, DoesNotFit: true}
	default:
		// Ресурсы не измерены: числа нет, но и «не влезает» утверждать нельзя.
		return WindowFeasibility{}
	}
}

// CeilingsFor — потолки окна из уже посчитанного вердикта. Одна сборка для всех
// путей: гейт загрузки и справочный /api/models обязаны видеть одни и те же три
// числа.
//
// resourcesKnown — измерены ли VRAM И RAM (Budget.VRAMKnown && Budget.RAMKnown).
// Метаданные модели проверяются здесь же: без них потолки нулевые не потому,
// что «не влезает», а потому что считать нечем.
func (v Verdict) CeilingsFor(train int, resourcesKnown bool) WindowCeilings {
	return WindowCeilings{
		Exact:          v.MaxExactFitCtx,
		Hard:           v.MaxHardCtx,
		Train:          train,
		ResourcesKnown: resourcesKnown && v.KVPerToken > 0 && v.TotalLayers > 0,
	}
}
