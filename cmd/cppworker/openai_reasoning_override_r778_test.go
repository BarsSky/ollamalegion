//go:build llama_stub

// openai_reasoning_override_r778_test.go — R778 (2026-11-26): выключение
// размышлений обязано работать и на OpenAI-поверхности /v1/chat/completions.
//
// ЖИВОЙ ДЕФЕКТ, который закрепляют эти тесты: до R778 обработчик собирал
// chatPromptOptions{} и не смотрел ни на `think`, ни на `chat_template_kwargs`,
// ни на `reasoning_effort`. Клиент присылал think:false, поле принималось
// (никто не отвечал 400), но шаблон Qwen3 всё равно включал размышления — модель
// съедала num_predict и отдавала done_reason=length без видимого ответа, клиент
// повторял ход. На /api/chat это уже исправлено в R777, здесь — второй вход.
package main

import (
	"encoding/json"
	"testing"
)

// TestR778_ReasoningOverrideSources — таблица источников режима размышлений и
// их приоритета. Ключевое свойство: «не задано» (nil) НЕ должно превращаться в
// «выключено» — иначе фикс молча выключил бы размышления всем клиентам, которые
// о режиме вообще не думают.
func TestR778_ReasoningOverrideSources(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantSet    bool
		wantEnable bool
		wantSource string
	}{
		{name: "ничего не задано", body: `{"model":"m"}`, wantSet: false},
		{name: "think:false", body: `{"think":false}`, wantSet: true, wantEnable: false, wantSource: reasoningSourceThinkR778},
		{name: "think строкой", body: `{"think":"false"}`, wantSet: true, wantEnable: false, wantSource: reasoningSourceThinkR778},
		{name: "think:true", body: `{"think":true}`, wantSet: true, wantEnable: true, wantSource: reasoningSourceThinkR778},
		{name: "think:null — не задано", body: `{"think":null}`, wantSet: false},

		{name: "chat_template_kwargs выключает", body: `{"chat_template_kwargs":{"enable_thinking":false}}`, wantSet: true, wantEnable: false, wantSource: reasoningSourceChatTemplateR778},
		{name: "chat_template_kwargs строкой", body: `{"chat_template_kwargs":{"enable_thinking":"false"}}`, wantSet: true, wantEnable: false, wantSource: reasoningSourceChatTemplateR778},
		{name: "chat_template_kwargs включает", body: `{"chat_template_kwargs":{"enable_thinking":true}}`, wantSet: true, wantEnable: true, wantSource: reasoningSourceChatTemplateR778},
		{name: "chat_template_kwargs без ключа", body: `{"chat_template_kwargs":{"other":1}}`, wantSet: false},
		{name: "chat_template_kwargs мусор", body: `{"chat_template_kwargs":"не объект"}`, wantSet: false},

		{name: "reasoning_effort none", body: `{"reasoning_effort":"none"}`, wantSet: true, wantEnable: false, wantSource: reasoningSourceReasoningEffortR778},
		{name: "reasoning_effort minimal", body: `{"reasoning_effort":"minimal"}`, wantSet: true, wantEnable: false, wantSource: reasoningSourceReasoningEffortR778},
		{name: "reasoning_effort high", body: `{"reasoning_effort":"high"}`, wantSet: true, wantEnable: true, wantSource: reasoningSourceReasoningEffortR778},
		{name: "reasoning_effort мусор — не задано", body: `{"reasoning_effort":"extreme"}`, wantSet: false},

		// Приоритет: явный think важнее стандартных полей.
		{name: "think важнее chat_template_kwargs", body: `{"think":true,"chat_template_kwargs":{"enable_thinking":false}}`, wantSet: true, wantEnable: true, wantSource: reasoningSourceThinkR778},
		{name: "think важнее reasoning_effort", body: `{"think":false,"reasoning_effort":"high"}`, wantSet: true, wantEnable: false, wantSource: reasoningSourceThinkR778},
		{name: "chat_template_kwargs важнее reasoning_effort", body: `{"chat_template_kwargs":{"enable_thinking":false},"reasoning_effort":"high"}`, wantSet: true, wantEnable: false, wantSource: reasoningSourceChatTemplateR778},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var req openAIChatCompletionRequest
			if err := json.Unmarshal([]byte(tc.body), &req); err != nil {
				t.Fatalf("разбор запроса: %v", err)
			}
			override, source := openAIReasoningOverrideR778(&req)
			if !tc.wantSet {
				if override != nil {
					t.Fatalf("клиент режим не задавал, а получено %v (source=%q)", *override, source)
				}
				return
			}
			if override == nil {
				t.Fatalf("режим не распознан (ожидалось включено=%v из %q)", tc.wantEnable, tc.wantSource)
			}
			if *override != tc.wantEnable {
				t.Fatalf("режим = %v, ожидалось %v", *override, tc.wantEnable)
			}
			if source != tc.wantSource {
				t.Fatalf("источник = %q, ожидался %q", source, tc.wantSource)
			}
		})
	}
}

// TestR778_PromptOptionsCarryOverrideAndTools — сборка опций промпта: режим
// размышлений доезжает, инструменты не теряются, tool_choice:"none" их
// по-прежнему отключает.
func TestR778_PromptOptionsCarryOverrideAndTools(t *testing.T) {
	tools := []openAITool{{
		Type:     "function",
		Function: openAIFunction{Name: "read_file"},
	}}

	var req openAIChatCompletionRequest
	body := `{"model":"m","think":false,"tools":[{"type":"function","function":{"name":"read_file"}}]}`
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("разбор запроса: %v", err)
	}
	opts := openAIChatPromptOptionsR778(&req)
	if opts.ReasoningOverride == nil || *opts.ReasoningOverride {
		t.Fatalf("think:false не доехал в опции промпта: %+v", opts.ReasoningOverride)
	}
	if len(opts.Tools) != 1 {
		t.Fatalf("инструменты потеряны при выключении размышлений: %d", len(opts.Tools))
	}

	// tool_choice:"none" — инструменты отключаются, режим размышлений остаётся.
	disabled := `{"model":"m","think":false,"tool_choice":"none","tools":[{"type":"function","function":{"name":"read_file"}}]}`
	var req2 openAIChatCompletionRequest
	if err := json.Unmarshal([]byte(disabled), &req2); err != nil {
		t.Fatalf("разбор запроса: %v", err)
	}
	opts2 := openAIChatPromptOptionsR778(&req2)
	if len(opts2.Tools) != 0 {
		t.Fatalf("tool_choice:none не отключил инструменты: %d", len(opts2.Tools))
	}
	if opts2.ReasoningOverride == nil || *opts2.ReasoningOverride {
		t.Fatal("режим размышлений потерян при tool_choice:none")
	}
	_ = tools
}

// TestR778_EndToEndPromptUsesNoThinkingPath — сквозная проверка проводки:
// запрос OpenAI-поверхности с think:false обязан привести к сборке промпта
// путём enable_thinking=false (тот же путь, что R777 на /api/chat).
//
// Подмена chatPromptNoThinkingFn — тот же приём, что в
// handlers_chat_prompt_r777_test.go: настоящий шаблон требует загруженной
// модели, а проверяется выбор пути.
func TestR778_EndToEndPromptUsesNoThinkingPath(t *testing.T) {
	called := 0
	saved := chatPromptNoThinkingFn
	chatPromptNoThinkingFn = func([]chatMessage, string) string {
		called++
		return "PROMPT-WITH-ENABLE-THINKING-FALSE"
	}
	t.Cleanup(func() { chatPromptNoThinkingFn = saved })

	var req openAIChatCompletionRequest
	if err := json.Unmarshal([]byte(`{"model":"m","think":false,"messages":[{"role":"user","content":"2+2?"}]}`), &req); err != nil {
		t.Fatalf("разбор запроса: %v", err)
	}
	opts := openAIChatPromptOptionsR778(&req)
	prompt, err := buildChatPromptWithOptions(openAIToChatMessage(req.Messages), "qwen3.8-9b", opts)
	if err != nil {
		t.Fatalf("сборка промпта: %v", err)
	}
	if called != 1 {
		t.Fatalf("путь без размышлений вызван %d раз, ожидался 1 — think:false не доехал до промпта", called)
	}
	if prompt != "PROMPT-WITH-ENABLE-THINKING-FALSE" {
		t.Fatalf("промпт собран не путём enable_thinking=false: %q", prompt)
	}
}
