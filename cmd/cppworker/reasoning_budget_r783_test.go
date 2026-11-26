//go:build llama_stub

// reasoning_budget_r783_test.go — R783 (2026-11-27): бюджет ответа при
// ВКЛЮЧЁННЫХ размышлениях.
//
// ЖИВОЙ ВОПРОС ВЛАДЕЛЬЦА: «если включён флаг reasoning специально — как быть,
// чтобы не вырабатывался бюджет клиента?».
//
// Физика: размышления — токены ТОГО ЖЕ num_predict/max_tokens, и модель пишет их
// первыми. Клиентский «короткий» бюджет при reasoning ON даёт не короткий ответ,
// а пустой. Замер на стенде (Qwen3.8-9B-Distill Q4_K_M, окно 8192):
// think:true + num_predict=400 → thinking_len=1752, content_len=0.
//
// Здесь закреплены обе защиты: минимальный бюджет при reasoning ON и аварийный
// повтор без размышлений, если бюджет всё равно ушёл в них.
package main

import (
	"testing"
)

// TestR783_BudgetRaisedForReasoning — маленький клиентский бюджет при включённых
// размышлениях поднимается до минимума.
func TestR783_BudgetRaisedForReasoning(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_MIN_N_PREDICT", "1024")
	t.Setenv("CPPWORKER_MAX_N_PREDICT", "16384")

	cases := []struct {
		name     string
		nPredict int
		want     int
		raised   bool
	}{
		{name: "400 → минимум", nPredict: 400, want: 1024, raised: true},
		{name: "1 → минимум", nPredict: 1, want: 1024, raised: true},
		{name: "1023 → минимум", nPredict: 1023, want: 1024, raised: true},
		{name: "ровно минимум — не трогаем", nPredict: 1024, want: 1024},
		{name: "больше минимума — не уменьшаем", nPredict: 4096, want: 4096},
		{name: "нет бюджета (0) — не наше дело", nPredict: 0, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, raised := raiseBudgetForReasoningR783(tc.nPredict, true)
			if got != tc.want || raised != tc.raised {
				t.Fatalf("raiseBudgetForReasoningR783(%d, true) = (%d, %v), ожидалось (%d, %v)",
					tc.nPredict, got, raised, tc.want, tc.raised)
			}
		})
	}
}

// TestR783_BudgetUntouchedWhenReasoningOff — при выключенных размышлениях
// клиентский бюджет не меняется вообще: тратить его на размышления некому.
func TestR783_BudgetUntouchedWhenReasoningOff(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_MIN_N_PREDICT", "1024")
	if got, raised := raiseBudgetForReasoningR783(400, false); got != 400 || raised {
		t.Fatalf("при reasoning off бюджет изменён: (%d, %v)", got, raised)
	}
}

// TestR783_BudgetSwitchOff — CPPWORKER_REASONING_MIN_N_PREDICT=0 отключает
// защиту: клиент, которому нужен ровно его бюджет, получает его.
func TestR783_BudgetSwitchOff(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_MIN_N_PREDICT", "0")
	if got, raised := raiseBudgetForReasoningR783(400, true); got != 400 || raised {
		t.Fatalf("выключатель не сработал: (%d, %v)", got, raised)
	}
}

// TestR783_BudgetGarbageEnv — мусор в переменной не выключает защиту молча:
// непонятное значение трактуется как умолчание.
func TestR783_BudgetGarbageEnv(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_MIN_N_PREDICT", "много")
	if got, raised := raiseBudgetForReasoningR783(400, true); got != defaultReasoningMinNPredictR783 || !raised {
		t.Fatalf("мусор в env: (%d, %v), ожидалось (%d, true)", got, raised, defaultReasoningMinNPredictR783)
	}
}

// TestR783_BudgetRespectsCeiling — минимум не может превысить общий потолок
// CPPWORKER_MAX_N_PREDICT: иначе защита сама стала бы источником обрыва.
func TestR783_BudgetRespectsCeiling(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_MIN_N_PREDICT", "8192")
	t.Setenv("CPPWORKER_MAX_N_PREDICT", "2048")
	if got, raised := raiseBudgetForReasoningR783(200, true); !raised || got != 2048 {
		t.Fatalf("потолок не учтён: (%d, %v), ожидалось (2048, true)", got, raised)
	}
}

// TestR783_ReasoningAteAnswer — детектор «ход закончился только размышлениями».
//
// Ключевой случай — парный блок `<think>…</think>`: cleanFinalContent снимает
// лишь осиротевшие маркеры, поэтому по нему такой вывод выглядел бы непустым, и
// живой дефект проходил бы мимо повтора.
func TestR783_ReasoningAteAnswer(t *testing.T) {
	cases := []struct {
		name   string
		prompt string
		output string
		want   bool
	}{
		{name: "только размышления в тегах", prompt: "USER: вопрос\nASSISTANT:", output: "<think>думаю долго</think>", want: true},
		{name: "размышления и пустая строка после", prompt: "USER: вопрос\nASSISTANT:", output: "<think>думаю</think>\n\n", want: true},
		{name: "размышления и видимый ответ", prompt: "USER: вопрос\nASSISTANT:", output: "<think>думаю</think>Ответ: 4", want: false},
		{name: "чистый ответ без размышлений", prompt: "USER: вопрос\nASSISTANT:", output: "Ответ: 4", want: false},
		{name: "пустой вывод вообще", prompt: "USER: вопрос\nASSISTANT:", output: "", want: false},
		{name: "размышления пустые внутри", prompt: "USER: вопрос\nASSISTANT:", output: "<think>  </think>", want: false},
		{name: "только открытый тег без пары", prompt: "USER: вопрос\nASSISTANT:", output: "<think>думаю и не закрыл", want: true},
		// ЖИВОЙ СЛУЧАЙ qwen3.5: шаблон открыл размышления В ПРОМПТЕ, маркеров в
		// выводе нет. Именно на нём сорвалась первая версия защиты.
		{name: "промпт открыл размышления — весь вывод размышления", prompt: "USER: вопрос\nASSISTANT:\n<think>", output: "Сначала посмотрю, что тут…", want: true},
		{name: "промпт открыл размышления, модель закрыла и ответила", prompt: "USER: вопрос\nASSISTANT:\n<think>", output: "думаю</think>Ответ: 4", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reasoningAteAnswerR783(tc.prompt, tc.output); got != tc.want {
				t.Fatalf("reasoningAteAnswerR783(%q, %q) = %v, ожидалось %v", tc.prompt, tc.output, got, tc.want)
			}
		})
	}
}

// TestR783_ShouldRetryWithoutThinking — решение о повторе: нужен и включённый
// режим, и готовый промпт, и выключатель.
func TestR783_ShouldRetryWithoutThinking(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING", "1")
	onlyReasoning := "<think>думаю</think>"

	if !shouldRetryWithoutThinkingR783(true, "P", onlyReasoning, "PROMPT-NO-THINK") {
		t.Fatal("reasoning съел ответ — повтор обязателен")
	}
	if shouldRetryWithoutThinkingR783(false, "P", onlyReasoning, "PROMPT-NO-THINK") {
		t.Fatal("при выключенных размышлениях повторять нечего")
	}
	if shouldRetryWithoutThinkingR783(true, "P", onlyReasoning, "") {
		t.Fatal("без промпта без размышлений повтор невозможен")
	}
	if shouldRetryWithoutThinkingR783(true, "P", "<think>думаю</think>ответ", "PROMPT-NO-THINK") {
		t.Fatal("есть видимый ответ — повтор запрещён")
	}

	t.Setenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING", "0")
	if shouldRetryWithoutThinkingR783(true, "P", onlyReasoning, "PROMPT-NO-THINK") {
		t.Fatal("выключатель повтора не сработал")
	}
}

// TestR783_RequestReasoningModePriority — приоритет режима (та же логика, что
// теперь используют и сборка промпта, и расчёт бюджета): явный think клиента
// сильнее per-model профиля и глобального конфига.
func TestR783_RequestReasoningModePriority(t *testing.T) {
	on := true
	off := false
	model := "r783-test-model"

	if !requestReasoningMode(model, chatPromptOptions{ReasoningOverride: &on}) {
		t.Fatal("think:true обязан включать размышления")
	}
	if requestReasoningMode(model, chatPromptOptions{ReasoningOverride: &off}) {
		t.Fatal("think:false обязан выключать размышления")
	}
	if requestReasoningMode(model, chatPromptOptions{}) {
		t.Fatal("без think и без профиля размышления выключены")
	}
}
