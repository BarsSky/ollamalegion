package balancer

// generation_sample.go — R550 (T-10 аудита
// docs/plans/archive/2026-11-19-consistency-audit.md §1.4): замер скорости генерации из
// ЖИВОГО запроса.
//
// ЖИВОЙ ДЕФЕКТ. `ModelLatencyTracker.RecordSample` вызывался ТОЛЬКО из тестов.
// Значит вся его статистика всегда была пустой, и:
//   - карточка группы («измеренная скорость декода») не могла показать число
//     никогда — только «н/д», при том что комментарий обещал «измеренное
//     значение, а если измерений ещё не было — честно н/д»;
//   - комментарии в `proxy_timeout.go` описывали 3-tier приоритет таймаутов, где
//     второй тир — «ModelLatencyTracker (автоматический расчёт на основе
//     истории)», то есть описан механизм, который не получал данных.
//
// ЧТО СДЕЛАНО. Замер пишется там, где ОБА числа реальны и уже посчитаны:
// завершение стрима (`llamacpp_transport.go`, вместе с `recordTokenUsage`) —
// число сгенерированных токенов и время старта/первого дельта. Придуманных
// значений не пишем: нулевые токены, нулевая длительность и «служебные» ответы
// короче 50 мс отбрасываются (иначе tok/s получается 10⁴–10⁵ и «измерение»
// врёт сильнее, чем отсутствие измерения).
//
// ЧЕГО НЕ ДЕЛАЕМ ОСОЗНАННО. Семплы — ДИАГНОСТИКА, а не таймауты: доктрина R83
// («таймаут — только opt-in, по умолчанию его нет») запрещает обрывать работающую
// генерацию по нашей статистике.

import "time"

// minGenerationSampleDuration — нижняя граница длительности замера.
//
// ЗАЧЕМ. Ответ из нескольких токенов отдаётся за единицы миллисекунд, и деление
// на такое время даёт десятки тысяч «токенов в секунду» — это не скорость
// модели, а шум планировщика. Такой замер испортил бы и карточку, и будущий
// анализ, поэтому он не записывается вовсе.
const minGenerationSampleDuration = 50 * time.Millisecond

// recordGenerationSample — записать замер генерации модели.
//
// completionTokens — сколько токенов РЕАЛЬНО сгенерировано (из usage/eval_count);
// start — начало апстрим-запроса; firstDelta — момент первого дельта (может быть
// нулевым, если неизвестен — тогда замер без first-byte latency).
func (p *Proxy) recordGenerationSample(model string, completionTokens int64, start, firstDelta time.Time) {
	if p == nil || p.modelLatencyTracker == nil || model == "" {
		return
	}
	if completionTokens <= 0 || start.IsZero() {
		return
	}
	// R789 (2026-11-27): СКОРОСТЬ ДЕКОДА — ТОЛЬКО ОТ ПЕРВОГО ТОКЕНА.
	//
	// ЖИВОЙ ДЕФЕКТ (жалоба владельца «скорость недостоверная»): DurationMs
	// считался от СТАРТА запроса, то есть включал очередь, загрузку модели и
	// prefill (в архиве 2026-11-27 prefill доходил до 379 808 ms при prompt
	// 50 566 токенов). «Токены в секунду» из такого окна занижают реальную
	// скорость декода в разы и выглядят как «модель медленная», хотя решает
	// prefill длинного контекста.
	//
	// Теперь окно замера — от первого дельта до конца генерации; полная
	// длительность и first-byte остаются отдельными полями. Клиенту в кадре
	// ответа по-прежнему уходит eval_count/eval_duration от самого llama.cpp
	// (это ВНУТРЕННИЕ счётчики декода, их не пересчитываем).
	now := time.Now()
	elapsed := now.Sub(start)
	if elapsed < minGenerationSampleDuration {
		return
	}
	decodeWindow := elapsed
	if !firstDelta.IsZero() && firstDelta.After(start) {
		if d := now.Sub(firstDelta); d >= minGenerationSampleDuration {
			decodeWindow = d
		}
	}
	sample := ModelSample{
		Timestamp:       now,
		TokensGenerated: int(completionTokens),
		DurationMs:      decodeWindow.Milliseconds(),
		TotalMs:         elapsed.Milliseconds(),
	}
	if !firstDelta.IsZero() && firstDelta.After(start) {
		sample.FirstByteLatencyMs = firstDelta.Sub(start).Milliseconds()
	}
	p.modelLatencyTracker.RecordSample(model, sample)
}
