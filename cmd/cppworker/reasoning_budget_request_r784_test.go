//go:build llama_stub

// reasoning_budget_request_r784_test.go — R784 (2026-11-27): бюджет размышлений
// с принудительным закрытием блока — Go-сторона.
//
// ЗАЧЕМ. C-контроллер (c/bridge/reasoning_budget.c) проверен отдельным ctest'ом;
// здесь проверяется то, что он получает от Go: бюджет, признак «блок уже открыт
// промптом» и ТЕКСТЫ маркеров. Ошибка тут не падает, а тихо портит ответ:
// неверный маркер не совпадёт с выводом модели, бюджет не сработает, и клиент
// снова получит пустой content при маленьком num_predict.
package main

import (
	"os"
	"strings"
	"testing"

	"ollama-loadbalancer/c/bridge"
)

// TestR784_EnvParsing — мусор и отрицательные значения не включают механизм.
func TestR784_EnvParsing(t *testing.T) {
	cases := []struct {
		env  string
		want int
	}{
		{"", -1},
		{"0", 0},
		{"128", 128},
		{" 64 ", 64},
		{"мусор", -1},
		{"-5", -1},
	}
	for _, tc := range cases {
		t.Setenv("CPPWORKER_REASONING_TOKEN_BUDGET", tc.env)
		if got := reasoningBudgetEnvR784(); got != tc.want {
			t.Fatalf("CPPWORKER_REASONING_TOKEN_BUDGET=%q → %d, ожидалось %d", tc.env, got, tc.want)
		}
	}
}

// TestR900_ReasoningBudgetAlias — compose передавал CPPWORKER_REASONING_BUDGET,
// а R784 читал только CPPWORKER_REASONING_TOKEN_BUDGET. Ненулевой alias должен
// включать принудительное закрытие; 0 из soft-настройки — нет.
func TestR900_ReasoningBudgetAlias(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_TOKEN_BUDGET", "")
	t.Setenv("CPPWORKER_REASONING_BUDGET", "2048")
	if got := reasoningBudgetEnvR784(); got != 2048 {
		t.Fatalf("alias 2048 → %d", got)
	}
	t.Setenv("CPPWORKER_REASONING_BUDGET", "0")
	if got := reasoningBudgetEnvR784(); got != -1 {
		t.Fatalf("soft 0 → %d, want disabled (-1)", got)
	}
	t.Setenv("CPPWORKER_REASONING_BUDGET", "2048")
	t.Setenv("CPPWORKER_REASONING_TOKEN_BUDGET", "128")
	if got := reasoningBudgetEnvR784(); got != 128 {
		t.Fatalf("приоритет TOKEN_BUDGET: %d", got)
	}
}

// TestR784_ResolvePriority — приоритет: поле запроса → env → выключено;
// при выключенных размышлениях бюджет не применяется вообще.
func TestR784_ResolvePriority(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_TOKEN_BUDGET", "256")
	req128 := 128

	if got, src := resolveReasoningBudgetR784(&req128, true); got != 128 || src != "request" {
		t.Fatalf("поле запроса: (%d, %q), ожидалось (128, request)", got, src)
	}
	if got, src := resolveReasoningBudgetR784(nil, true); got != 256 || src != "env" {
		t.Fatalf("env: (%d, %q), ожидалось (256, env)", got, src)
	}
	if got, src := resolveReasoningBudgetR784(&req128, false); got != -1 || src != "reasoning_disabled" {
		t.Fatalf("размышления выключены: (%d, %q), ожидалось (-1, reasoning_disabled)", got, src)
	}

	t.Setenv("CPPWORKER_REASONING_TOKEN_BUDGET", "")
	if got, src := resolveReasoningBudgetR784(nil, true); got != -1 || src != "default" {
		t.Fatalf("по умолчанию: (%d, %q), ожидалось (-1, default)", got, src)
	}
}

// TestR784_TagsFollowOpenedPair — маркер закрытия берётся из ТОЙ ЖЕ пары, что
// открыл шаблон. Это главное свойство: `</think>` в gemma-шаблоне не закроет
// `<|channel>thought`, и блок останется открытым.
func TestR784_TagsFollowOpenedPair(t *testing.T) {
	cases := []struct {
		name      string
		prompt    string
		wantStart string
		wantClose string
	}{
		{
			name:      "qwen3: шаблон открыл think",
			prompt:    "<|im_start|>user\nвопрос<|im_end|>\n<|im_start|>assistant\n<think>\n",
			wantStart: "<think>",
			wantClose: "</think>",
		},
		{
			name:      "gemma-4: канал thought",
			prompt:    "<start_of_turn>user\nвопрос<end_of_turn>\n<start_of_turn>model\n<|channel>thought\n",
			wantStart: "<|channel>thought\n",
			// Закрывающий маркер канала в gemma включает перевод строки
			// (`\n<channel|>`) — ровно та пара, которой пользуется парсер
			// размышлений (thinkTagPairs). Форсируем ИМЕННО её: `<channel|>` без
			// новой строки в этой паре не совпадёт с естественным концом блока.
			wantClose: "\n<channel|>",
		},
		{
			name:      "deepseek-style: thought",
			prompt:    "User: вопрос\nAssistant: <thought>",
			wantStart: "<thought>",
			wantClose: "</thought>",
		},
		{
			name:      "нет открытого блока — формат по умолчанию",
			prompt:    "User: вопрос\nAssistant:",
			wantStart: "<think>",
			wantClose: "</think>",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, end, force := reasoningBudgetTagsR784(tc.prompt)
			if start != tc.wantStart {
				t.Fatalf("start=%q, ожидалось %q", start, tc.wantStart)
			}
			if end != tc.wantClose {
				t.Fatalf("end=%q, ожидалось %q", end, tc.wantClose)
			}
			// Форс — подсказка + закрывающий маркер + переводы строк. Маркер
			// обязан быть В КОНЦЕ (иначе блок не закроется), подсказка — в начале
			// (она должна попасть ВНУТРЬ размышлений, как у llama.cpp).
			if !strings.HasSuffix(force, tc.wantClose+"\n\n") {
				t.Fatalf("форс=%q, ожидался хвост %q", force, tc.wantClose+"\n\n")
			}
			if !strings.HasPrefix(force, reasoningBudgetMessageR784()) {
				t.Fatalf("форс=%q, ожидалась подсказка в начале", force)
			}
		})
	}
}

// TestR784_BudgetMessage — подсказка при принудительном закрытии.
//
// ЖИВОЙ ФАКТ (стенд r799): compose передаёт переменную как `${...:-}` — то есть
// в контейнере она ВСЕГДА определена, просто пустой строкой. Первая версия
// трактовала пустую строку как «подсказки нет», и подсказка не применялась ни в
// одном прогоне: механизм срабатывал (forced=1), а модель снова уходила в
// планирование. Правило теперь: ПУСТО = умолчание, отключить можно словом.
func TestR784_BudgetMessage(t *testing.T) {
	// Пустая (как из compose) → умолчание, а не «без подсказки».
	t.Setenv("CPPWORKER_REASONING_BUDGET_MESSAGE", "")
	if reasoningBudgetMessageR784() == "" {
		t.Fatal("пустая переменная (обычный случай из compose) не должна отключать подсказку")
	}
	_, _, force := reasoningBudgetTagsR784("User: q\nAssistant:\n<think>")
	if !strings.Contains(force, "final answer now") {
		t.Fatalf("пустая переменная: форс=%q, ожидалась подсказка по умолчанию", force)
	}

	// Осознанный отказ словом → только закрывающий маркер.
	t.Setenv("CPPWORKER_REASONING_BUDGET_MESSAGE", "none")
	_, _, force = reasoningBudgetTagsR784("User: q\nAssistant:\n<think>")
	if force != "</think>\n\n" {
		t.Fatalf("none: форс=%q, ожидалось </think>\\n\\n", force)
	}

	// Своя подсказка оператора.
	t.Setenv("CPPWORKER_REASONING_BUDGET_MESSAGE", "СТОП, отвечай.\n")
	_, _, force = reasoningBudgetTagsR784("User: q\nAssistant:\n<think>")
	if force != "СТОП, отвечай.\n</think>\n\n" {
		t.Fatalf("своя подсказка: форс=%q", force)
	}

	// Не задана вовсе — тоже умолчание.
	os.Unsetenv("CPPWORKER_REASONING_BUDGET_MESSAGE")
	if reasoningBudgetMessageR784() == "" {
		t.Fatal("подсказка по умолчанию пуста — модель после закрытия снова уйдёт в планирование")
	}
}

// TestR784_ApplyToParams — бюджет и маркеры доезжают до параметров генерации;
// при выключенном бюджете параметры чистые (не тащим прошлый запрос).
func TestR784_ApplyToParams(t *testing.T) {
	params := bridge.GenerationParams{NPredict: 400}
	prompt := "User: вопрос\nAssistant:\n<think>"

	if !applyReasoningBudgetToParamsR784(&params, 64, prompt, true) {
		t.Fatal("бюджет 64 при включённых размышлениях обязан примениться")
	}
	if params.ReasoningBudget != 64 {
		t.Fatalf("ReasoningBudget=%d, ожидалось 64", params.ReasoningBudget)
	}
	if !params.ReasoningStartsInside {
		t.Fatal("промпт заканчивается открытым <think> — признак «уже внутри» обязателен")
	}
	if params.ReasoningEndText != "</think>" {
		t.Fatalf("end=%q, ожидалось </think>", params.ReasoningEndText)
	}
	if !strings.HasSuffix(params.ReasoningForceText, "</think>\n\n") {
		t.Fatalf("force=%q, ожидался маркер закрытия и переводы строк", params.ReasoningForceText)
	}
	// n_predict бюджет размышлений НЕ меняет: он лишь ограничивает, сколько из
	// него модель может думать.
	if params.NPredict != 400 {
		t.Fatalf("NPredict изменён: %d", params.NPredict)
	}

	// Повторное применение с выключенным бюджетом обязано очистить поля.
	if applyReasoningBudgetToParamsR784(&params, -1, prompt, true) {
		t.Fatal("бюджет -1 не должен считаться применённым")
	}
	if params.ReasoningBudget != -1 || params.ReasoningForceText != "" || params.ReasoningStartsInside {
		t.Fatalf("поля не очищены: %+v", params)
	}
}

// TestR784_ReasoningOffLeavesParamsInert — при выключенных размышлениях механизм
// не включается даже с положительным бюджетом: считать нечего.
func TestR784_ReasoningOffLeavesParamsInert(t *testing.T) {
	params := bridge.GenerationParams{NPredict: 400}
	if applyReasoningBudgetToParamsR784(&params, 64, "User: hi\nAssistant:", false) {
		t.Fatal("при выключенных размышлениях бюджет применяться не должен")
	}
	if params.ReasoningBudget != -1 || params.ReasoningForceText != "" {
		t.Fatalf("поля не сброшены: %+v", params)
	}
}
