// reasoning_budget_request.go — R784 (2026-11-27): настройка бюджета
// размышлений для ЗАПРОСА (Go-сторона).
//
// ЧТО ЗДЕСЬ. C-сторона (c/bridge/reasoning_budget.h) умеет «считать токены
// внутри блока размышлений и, когда бюджет кончился, принудительно выдать
// маркер закрытия». Ей нужны три вещи, которых она сама не знает:
//   1) текст маркеров начала/конца блока — зависит от шаблона модели;
//   2) открыт ли блок В КОНЦЕ ПРОМПТА (шаблон дописал `<think>` сам) — тогда
//      вывод начинается ВНУТРИ размышлений;
//   3) собственно бюджет: -1 выключено, 0 закрыть сразу, N токенов.
//
// ОТКУДА БЮДЖЕТ. Приоритет: явное поле запроса (`reasoning_budget`) → env
// `CPPWORKER_REASONING_BUDGET` → -1 (выключено). При выключенных размышлениях
// бюджет не применяется вообще: считать нечего, а форсирование закрывающего
// маркера испортило бы обычный ответ.
package main

import (
	"os"
	"strconv"
	"strings"

	"ollama-loadbalancer/c/bridge"
)

// reasoningBudgetEnvR784 — значение CPPWORKER_REASONING_BUDGET.
//
// Пусто → -1 (выключено: поведение до R784). Мусор → -1 с тем же смыслом:
// непонятное значение не должно включать вмешательство в генерацию.
func reasoningBudgetEnvR784() int {
	raw := strings.TrimSpace(os.Getenv("CPPWORKER_REASONING_BUDGET"))
	if raw == "" {
		return -1
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// resolveReasoningBudgetR784 — итоговый бюджет для запроса и его источник
// (для лога: «почему модель перестала думать» должно быть видно).
func resolveReasoningBudgetR784(requestValue *int, reasoningEnabled bool) (int, string) {
	if !reasoningEnabled {
		// Размышления выключены — бюджет бессмысленен.
		return -1, "reasoning_disabled"
	}
	if requestValue != nil {
		if *requestValue < 0 {
			return -1, "request"
		}
		return *requestValue, "request"
	}
	if budget := reasoningBudgetEnvR784(); budget >= 0 {
		return budget, "env"
	}
	return -1, "default"
}

// reasoningOpenPairR784 — какая пара маркеров размышлений ОТКРЫТА в конце
// текста (промпт или уже накопленный вывод).
//
// Нужна именно пара, а не просто «что-то открыто»: закрывать блок надо тем же
// маркером, каким его открыл шаблон. Для Qwen3 это `</think>`, для gemma-4 —
// `<channel|>`, для DeepSeek-style — `<|end_of_thought|>` и т.д.
func reasoningOpenPairR784(s string) (open, close string, ok bool) {
	if s == "" {
		return "", "", false
	}
	best := -1
	for _, pair := range thinkTagPairs {
		if pair.open == "" {
			continue
		}
		i := strings.LastIndex(s, pair.open)
		if i < 0 {
			continue
		}
		// Если этот же маркер уже закрыт позже — блок не открыт.
		if c := strings.LastIndex(s, pair.close); c > i {
			continue
		}
		if i > best {
			best = i
			open, close, ok = pair.open, pair.close, true
		}
	}
	return open, close, ok
}

// reasoningBudgetTagsR784 — маркеры для C-стороны (начало / конец / форс).
//
// Если блок открыт в промпте — берём его пару. Если нет — значения по умолчанию
// `<think>`/`</think>`: это самый распространённый формат, и он же используется
// парсером размышлений (reasoning_content.go).
func reasoningBudgetTagsR784(prompt string) (start, end, force string) {
	if open, close, ok := reasoningOpenPairR784(prompt); ok && close != "" {
		return open, close, close
	}
	return "<think>", "</think>", "</think>"
}

// applyReasoningBudgetToParamsR784 — перенести бюджет и маркеры в параметры
// генерации. Возвращает true, если бюджет включён (>= 0) и применён.
//
// Вызывается ПОСЛЕ финальной подгонки n_predict: бюджет размышлений не меняет
// n_predict, он лишь ограничивает, сколько из него модель может думать.
func applyReasoningBudgetToParamsR784(params *bridge.GenerationParams, budget int, prompt string, reasoningEnabled bool) bool {
	if params == nil {
		return false
	}
	// Всегда сбрасываем: параметры могут переиспользоваться между запросами.
	params.ReasoningBudget = -1
	params.ReasoningStartsInside = false
	params.ReasoningStartText = ""
	params.ReasoningEndText = ""
	params.ReasoningForceText = ""

	if !reasoningEnabled || budget < 0 {
		return false
	}
	start, end, force := reasoningBudgetTagsR784(prompt)
	params.ReasoningBudget = budget
	params.ReasoningStartsInside = PromptOpensReasoning(prompt)
	params.ReasoningStartText = start
	params.ReasoningEndText = end
	params.ReasoningForceText = force
	return true
}
