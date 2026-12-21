// tool_followup_greedy.go — R248 (2026-10-27): детерминированный ход
// после результата инструмента.
//
// ЖИВОЙ ДЕФЕКТ (стенд, Qwen3.8/gemma-4, DeepSeek Harness). Один и тот же
// двухходовой запрос «вызов → результат → ответ» вёл себя по-разному: иногда
// модель использовала результат, а иногда СНОВА выдавала тот же tool_call с
// пустым content. При дефолтной температуре (0.7) это лотерея, а клиент в цикле
// исполняет повторный вызов, получает его опять и уходит в таймауты — снаружи
// «бесконечные запросы, а модель продолжает работать».
//
// ПОЛИТИКА (R1092). Если в истории есть результат инструмента для последнего
// вызова ассистента и НЕ задан эффективный сэмплинг, ход остаётся
// детерминированным fallback'ом R249: greedy (temperature=0, top_p=1, top_k=1).
// Если клиент явно прислал sampling (включая явный 0), либо балансер подставил
// рекомендацию модели, R249 не вмешивается. Явный R249-лог обязателен: по нему
// видно, что сэмплинг не дошёл/не задан и предохранитель сработал.
package main

import (
	"strings"

	"ollama-loadbalancer/c/bridge"
)

// hasToolResultForLastCall — есть ли в истории сообщение role="tool", которое
// относится к последнему вызову ассистента (по tool_call_id, либо безусловно,
// когда клиент прислал результат без id — так делает часть клиентов).
func hasToolResultForLastCall(msgs []chatMessage) bool {
	var lastCallIDs []string
	sawToolAfterLastCall := false
	for _, m := range msgs {
		switch strings.TrimSpace(m.Role) {
		case "assistant":
			lastCallIDs = lastCallIDs[:0]
			sawToolAfterLastCall = false
			for _, c := range m.ToolCalls {
				if id := strings.TrimSpace(c.ID); id != "" {
					lastCallIDs = append(lastCallIDs, id)
				}
			}
		case "tool":
			if len(lastCallIDs) == 0 {
				// Вызова в истории не видно, но результат есть — тоже повод
				// ответить детерминированно, иначе модель «додумывает» вызов.
				sawToolAfterLastCall = true
				continue
			}
			id := strings.TrimSpace(m.ToolCallID)
			if id == "" {
				sawToolAfterLastCall = true
				continue
			}
			for _, cid := range lastCallIDs {
				if cid == id {
					sawToolAfterLastCall = true
					break
				}
			}
		}
	}
	return sawToolAfterLastCall
}

// applyToolFollowupDeterminism — R249 fallback для хода с результатом
// инструмента. Возвращает true, если greedy применён (для лога/тестов).
//
// R1092: fallback включается только когда НЕТ эффективного сэмплинга. Явный
// sampling клиента (включая 0) или рекомендация модели из профиля (её
// инъектирует балансер) имеют приоритет. R249 раньше перетирал даже явный
// temperature; с Qwen3.8 greedy сам является известным источником repetition-loop,
// поэтому оставлять его поверх эффективного сэмплинга нельзя. Условия «есть
// результат инструмента» и отсутствие sampling сохраняют прежнюю защиту от
// пустого content при finish=stop.
func applyToolFollowupDeterminism(msgs []chatMessage, params *bridge.GenerationParams, explicitSampling bool) bool {
	if params == nil {
		return false
	}
	if !hasToolResultForLastCall(msgs) {
		return false
	}
	if explicitSampling {
		return false
	}
	params.Temperature = 0
	params.TopP = 1
	params.TopK = 1
	return true
}

// nativeChatHasExplicitSamplingR1092 — есть ли на /api/chat эффективный
// клиентский/рекомендованный sampling. options.*=0 трактуется как «не задано»
// (Cline шлёт нули); top-level temperature — указатель, поэтому явный 0
// считается заданным.
func nativeChatHasExplicitSamplingR1092(req chatRequest) bool {
	return req.Temperature != nil ||
		req.Options.Temperature != 0 ||
		req.Options.TopP != 0 ||
		req.Options.TopK != 0
}

// openAIChatHasExplicitSamplingR1092 — то же для OpenAI-поверхности: все поля
// указатели, поэтому присутствие (включая 0) означает явное решение клиента.
func openAIChatHasExplicitSamplingR1092(req openAIChatCompletionRequest) bool {
	return req.Temperature != nil || req.TopP != nil || req.TopK != nil
}
