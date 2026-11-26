// openai_reasoning_override.go — R778 (2026-11-26): режим размышлений на
// OpenAI-поверхности /v1/chat/completions.
//
// ЖИВОЙ ДЕФЕКТ (тот же корень, что R777 на /api/chat, но другая поверхность).
// Поле `think` в openAIChatCompletionRequest ПРИНИМАЛОСЬ (R65d — чтобы клиент,
// использующий один код для Ollama и OpenAI API, не получал 400), но обработчик
// собирал `chatPromptOptions{}` и режим размышлений не выставлял вовсе. Значит
// `think:false` на этой поверхности молча игнорировался: шаблон Qwen3 оставлял
// размышления ВКЛЮЧЁННЫМИ по умолчанию, модель съедала весь num_predict клиента
// и отдавала done_reason=length без видимого ответа — клиент повторял ход.
//
// ПОЧЕМУ ЭТО ВАЖНО, А НЕ ЭКЗОТИКА: балансер приводит всех агентских клиентов
// (Cline / OpenWebUI / DSH) именно сюда, а не в /api/chat. То есть R777 лечил
// поверхность, которой агентские клиенты пользуются реже.
//
// ПРИОРИТЕТ (первое заданное выигрывает, остальные не смотрятся):
//  1. think — наше поле, клиенты шлют его и на OpenAI-поверхность как алиас;
//  2. chat_template_kwargs.enable_thinking — стандарт llama.cpp/vLLM;
//  3. reasoning_effort — OpenAI-поле ("none"/"minimal" — выключено,
//     "low"/"medium"/"high" — включено).
//
// nil = клиент режим НЕ задавал: работает профиль модели / глобальный конфиг,
// как и раньше.
package main

import (
	"encoding/json"
	"strings"
)

// reasoningOverrideSourceR778 — откуда взялся режим (для лога и тестов).
const (
	reasoningSourceNoneR778            = ""
	reasoningSourceThinkR778           = "think"
	reasoningSourceChatTemplateR778    = "chat_template_kwargs.enable_thinking"
	reasoningSourceReasoningEffortR778 = "reasoning_effort"
)

// openAIReasoningOverrideR778 — режим размышлений для одного запроса
// OpenAI-поверхности. См. приоритет в шапке файла.
func openAIReasoningOverrideR778(req *openAIChatCompletionRequest) (*bool, string) {
	if req == nil {
		return nil, reasoningSourceNoneR778
	}
	// 1. think — тот же разбор, что на /api/chat (bool или строка,
	// "low"/"medium"/"high" считаются включёнными, null/пусто — «не задано»).
	if enabled, explicit := thinkEnabledFromRaw(req.Think); explicit {
		return boolPtrR778(enabled), reasoningSourceThinkR778
	}
	// 2. chat_template_kwargs.enable_thinking — как у llama.cpp/vLLM.
	if enabled, ok := chatTemplateKwargsEnableThinkingR778(req.ChatTemplateKwargs); ok {
		return boolPtrR778(enabled), reasoningSourceChatTemplateR778
	}
	// 3. reasoning_effort — OpenAI-поле.
	if enabled, ok := reasoningEffortToOverrideR778(req.ReasoningEffort); ok {
		return boolPtrR778(enabled), reasoningSourceReasoningEffortR778
	}
	return nil, reasoningSourceNoneR778
}

// openAIChatPromptOptionsR778 — ЕДИНСТВЕННАЯ точка сборки per-request опций
// промпта на OpenAI-поверхности.
//
// Зачем отдельная функция: проводка «поле запроса → режим размышлений» до этого
// отсутствовала именно здесь, и её отсутствие не замечалось ни тестами, ни
// живыми прогонами (прогоны с think:false шли в /api/chat). Теперь проводку
// можно проверить тестом, не поднимая HTTP-обработчик целиком.
func openAIChatPromptOptionsR778(req *openAIChatCompletionRequest) chatPromptOptions {
	opts := chatPromptOptions{}
	if req == nil {
		return opts
	}
	if len(req.Tools) > 0 && !toolsDisabledByChoice(req.ToolChoice) {
		opts.Tools = req.Tools
		opts.ToolChoice = req.ToolChoice
	}
	if override, _ := openAIReasoningOverrideR778(req); override != nil {
		opts.ReasoningOverride = override
	}
	return opts
}

// chatTemplateKwargsEnableThinkingR778 — значение enable_thinking из
// chat_template_kwargs. ok=false означает «ключ не задан / задан мусором» —
// тогда решает следующий по приоритету источник, а не «выключено по умолчанию».
func chatTemplateKwargsEnableThinkingR778(raw json.RawMessage) (bool, bool) {
	if len(raw) == 0 {
		return false, false
	}
	var kwargs map[string]json.RawMessage
	if err := json.Unmarshal(raw, &kwargs); err != nil {
		return false, false
	}
	value, ok := kwargs["enable_thinking"]
	if !ok {
		return false, false
	}
	return boolFromJSONR778(value)
}

// reasoningEffortToOverrideR778 — OpenAI reasoning_effort → режим размышлений.
//
//	"none", "minimal"            → выключено
//	"low", "medium", "high"      → включено
//	прочее/не задано             → «клиент не задавал»
//
// Почему "minimal" считается выключенным: у нас нет уровней размышлений, есть
// только «думать/не думать». "minimal" в OpenAI-контракте — «почти не думать»;
// трактовать его как «думать полностью» означало бы ровно ту ошибку, из-за
// которой разбирательство и началось (бюджет клиента уходит в размышления).
func reasoningEffortToOverrideR778(raw json.RawMessage) (bool, bool) {
	if len(raw) == 0 {
		return false, false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "minimal":
		return false, true
	case "low", "medium", "high":
		return true, true
	default:
		return false, false
	}
}

// boolFromJSONR778 — булево значение, пришедшее как bool ИЛИ как строка
// ("false"/"true", регистр и пробелы не важны). Клиенты присылают оба варианта:
// llama.cpp/vLLM ждут bool, часть прокси — строку.
func boolFromJSONR778(raw json.RawMessage) (bool, bool) {
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "1", "on", "yes":
			return true, true
		case "false", "0", "off", "no", "none":
			return false, true
		}
	}
	return false, false
}

// boolPtrR778 — адрес локальной копии (иначе все указатели указывали бы на одну
// переменную цикла при сборке опций в нескольких ветках).
func boolPtrR778(v bool) *bool { return &v }
