//go:build llama_stub

// handlers_chat_prompt_r777_test.go — R777/R777b (2026-11-26): «выключенные
// размышления обязаны доходить до модели» и «блок выключения размышлений стоит
// ПОСЛЕ рендера инструментов».
//
// ЖИВОЙ ДЕФЕКТ, который эти тесты закрепляют (стенд, qwen3.8-9B-Distill Q4_K_M,
// num_predict=400): при think:false промпт собирался LEGACY-путём без
// enable_thinking, шаблон Qwen3 оставлял размышления включёнными по умолчанию,
// модель съедала весь бюджет клиента и возвращала done_reason=length без
// видимого ответа. Замеры: thinking_len=1752, content_len=0; после исправления —
// done_reason=stop, thinking_len=0, content_len=83.
//
// ПОЧЕМУ ПОДМЕНА ФУНКЦИИ, А НЕ РЕАЛЬНЫЙ ШАБЛОН: настоящий путь зовёт
// common_chat_templates_apply на загруженной модели; под -tags llama_stub
// chat template недоступен (bridge.ErrNoChatTemplate), поэтому проверяемое
// свойство — «какой путь выбран и с какими сообщениями» — фиксируется через
// chatPromptNoThinkingFn (см. комментарий у переменной).
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// withNoThinkingPromptFnR777 — подмена chatPromptNoThinkingFn на время теста.
func withNoThinkingPromptFnR777(t *testing.T, fn func([]chatMessage, string) string) {
	t.Helper()
	saved := chatPromptNoThinkingFn
	chatPromptNoThinkingFn = fn
	t.Cleanup(func() { chatPromptNoThinkingFn = saved })
}

// TestR777_ExplicitThinkFalseUsesNativeNoThinkingPath — тот самый прогон 4:
// клиент прислал think:false, шаблон обязан получить enable_thinking=false.
//
// До исправления этот запрос уходил в legacy-шаблон (R777 не существовало), и
// модель отвечала размышлениями вместо ответа.
func TestR777_ExplicitThinkFalseUsesNativeNoThinkingPath(t *testing.T) {
	calls := 0
	var seenModel string
	withNoThinkingPromptFnR777(t, func(msgs []chatMessage, modelName string) string {
		calls++
		seenModel = modelName
		// system-инструкции native-путь читает ТОЛЬКО из messages — проверяем,
		// что к моменту рендера system уже записан (R66b).
		if extractSystemFromMessages(msgs) != "будь краток" {
			t.Errorf("в сообщениях нет system-инструкции клиента: %q", extractSystemFromMessages(msgs))
		}
		return "PROMPT-WITH-ENABLE-THINKING-FALSE"
	})

	off := false
	msgs := []chatMessage{
		{Role: "system", Content: "будь краток"},
		{Role: "user", Content: "сколько будет 2+2?"},
	}
	prompt, err := buildChatPromptWithOptions(msgs, "qwen3.8-9b", chatPromptOptions{ReasoningOverride: &off})
	if err != nil {
		t.Fatalf("сборка промпта вернула ошибку: %v", err)
	}
	if calls != 1 {
		t.Fatalf("native-путь без размышлений вызван %d раз, ожидался 1", calls)
	}
	if seenModel != "qwen3.8-9b" {
		t.Errorf("native-путь без размышлений получил модель %q", seenModel)
	}
	if prompt != "PROMPT-WITH-ENABLE-THINKING-FALSE" {
		t.Fatalf("промпт собран НЕ путём enable_thinking=false: %q", prompt)
	}
}

// TestR777_ThinkTrueKeepsReasoningPath — обратная сторона: включённые
// размышления не должны подменяться «выключенным» промптом. Иначе фикс превратил
// бы «иногда думает» в «никогда не думает».
func TestR777_ThinkTrueKeepsReasoningPath(t *testing.T) {
	calls := 0
	withNoThinkingPromptFnR777(t, func([]chatMessage, string) string {
		calls++
		return "НЕ-ДОЛЖНО-ИСПОЛЬЗОВАТЬСЯ"
	})

	on := true
	msgs := []chatMessage{{Role: "user", Content: "подумай и ответь"}}
	prompt, err := buildChatPromptWithOptions(msgs, "qwen3.8-9b", chatPromptOptions{ReasoningOverride: &on})
	if err != nil {
		t.Fatalf("сборка промпта вернула ошибку: %v", err)
	}
	if calls != 0 {
		t.Fatalf("при think:true вызван путь без размышлений (%d раз)", calls)
	}
	if strings.TrimSpace(prompt) == "" {
		t.Fatal("промпт пуст: при think:true обязателен обычный путь")
	}
	if strings.Contains(prompt, "НЕ-ДОЛЖНО-ИСПОЛЬЗОВАТЬСЯ") {
		t.Fatal("при think:true использован промпт без размышлений")
	}
}

// TestR777_EmptyNoThinkingPromptFallsBack — если шаблон модели не умеет
// enable_thinking (native-путь вернул пусто), промпт всё равно обязан быть
// собран: отказ шаблона не имеет права превратиться в пустой запрос к модели.
func TestR777_EmptyNoThinkingPromptFallsBack(t *testing.T) {
	withNoThinkingPromptFnR777(t, func([]chatMessage, string) string { return "" })

	off := false
	msgs := []chatMessage{{Role: "user", Content: "привет"}}
	prompt, err := buildChatPromptWithOptions(msgs, "gemma-4-e4b", chatPromptOptions{ReasoningOverride: &off})
	if err != nil {
		t.Fatalf("сборка промпта вернула ошибку: %v", err)
	}
	if strings.TrimSpace(prompt) == "" {
		t.Fatal("промпт пуст: при отказе native-пути обязателен legacy/ручной fallback")
	}
	if !strings.Contains(prompt, "привет") {
		t.Fatalf("в fallback-промпте потерялся текст клиента: %q", prompt)
	}
}

// TestR777b_ToolsPreambleReachesNoThinkingRender — R777b: инструменты обязаны
// попадать в промпт ДО того, как выключение размышлений вернёт свой промпт.
//
// Первая версия R777 стояла выше рендера tools[] и возвращала промпт без секции
// инструментов — агентский клиент (Cline/OpenWebUI/DSH) остался бы без вызовов
// вообще. Дефект поймали разбором места вставки, а не тестом; этот тест его
// закрепляет.
func TestR777b_ToolsPreambleReachesNoThinkingRender(t *testing.T) {
	// Режим «текстовая преамбула»: шаблон инструменты не рисует, список
	// добавляется в system — именно его и должен увидеть native-путь.
	t.Setenv("CPPWORKER_TEMPLATE_TOOLS", "prompt")

	var seenSystem string
	withNoThinkingPromptFnR777(t, func(msgs []chatMessage, _ string) string {
		seenSystem = extractSystemFromMessages(msgs)
		return "PROMPT"
	})

	off := false
	msgs := []chatMessage{{Role: "user", Content: "прочитай файл"}}
	opts := chatPromptOptions{
		ReasoningOverride: &off,
		Tools: []openAITool{{
			Type: "function",
			Function: openAIFunction{
				Name:        "read_file",
				Description: "читает файл",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
			},
		}},
	}
	if _, err := buildChatPromptWithOptions(msgs, "qwen3.8-9b", opts); err != nil {
		t.Fatalf("сборка промпта вернула ошибку: %v", err)
	}
	if !strings.Contains(seenSystem, "read_file") {
		t.Fatalf("инструменты потеряны до рендера без размышлений; system=%q", seenSystem)
	}
}

// TestR777b_NoThinkingBlockStaysAfterToolsRender — сторож по ИСХОДНИКУ (приём
// handler_sources_r510_test.go): блок выключения размышлений должен стоять
// после блока рендера tools[] и до native-блока включённых размышлений.
//
// Живой смысл порядка: выше tools[] — теряются инструменты (R777b), ниже
// native-блока размышлений — недостижим (think:false уже обработан раньше).
func TestR777b_NoThinkingBlockStaysAfterToolsRender(t *testing.T) {
	src := readHandlerSourcesR510(t, "handlers_chat_prompt")

	toolsAt := strings.Index(src, "if len(opts.Tools) > 0 {")
	if toolsAt < 0 {
		t.Fatal("в handlers_chat_prompt*.go не найден блок рендера tools[] — сторож потерял точку отсчёта")
	}
	noThinkAt := strings.Index(src, "if !reasoningEnabled {")
	if noThinkAt < 0 {
		t.Fatal("в handlers_chat_prompt*.go не найден блок выключения размышлений (R777)")
	}
	thinkAt := strings.Index(src, "if reasoningEnabled {")
	if thinkAt < 0 {
		t.Fatal("в handlers_chat_prompt*.go не найден native-блок включённых размышлений")
	}
	if noThinkAt < toolsAt {
		t.Fatal("блок выключения размышлений стоит ВЫШЕ рендера tools[] — инструменты будут потеряны (R777b)")
	}
	if noThinkAt > thinkAt {
		t.Fatal("блок выключения размышлений стоит НИЖЕ блока включённых — при think:false он недостижим")
	}
	if !strings.Contains(src[noThinkAt:thinkAt], "chatPromptNoThinkingFn(msgs, modelName)") {
		t.Fatal("блок выключения размышлений не зовёт native-путь с enable_thinking=false")
	}
}
