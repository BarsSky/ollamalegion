// turn_guard_r832_test.go — R832 (2026-12-03): подсказка на «пустое
// продолжение» без вызова инструмента (no-thinking путь).
//
// Фикстуры — из живого дампа Cline-сессии: msg 16/20 (assistant без вызова,
// проза-заголовок) и msg 17/21 (user: «продолжи»).
package main

import (
	"strings"
	"testing"
)

func turnGuardHistoryR832(prevAssistantCalls bool, lastUser string) []chatMessage {
	prev := chatMessage{
		Role:    "assistant",
		Content: "Теперь создаю основную логику веб-панели управления:\n\n# Создание веб-панели управления Docker Registry",
	}
	if prevAssistantCalls {
		prev.ToolCalls = []ollamaToolCall{{
			ID:       "call_editor",
			Function: ollamaToolCallFunction{Name: "editor", Arguments: []byte(`{"path":"a","new_text":"b"}`)},
		}}
	}
	return []chatMessage{
		{Role: "user", Content: "Помоги сделать веб проект"},
		prev,
		{Role: "user", Content: lastUser},
	}
}

// Живой сценарий: предыдущий ход без вызова + «продолжи» → подсказка есть.
func TestR832_ContinuationAfterCallelessTurnGetsHint(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_GUARD", "")
	msgs := turnGuardHistoryR832(false, "продолжи")
	got := turnGuardHintForR832(msgs, true)
	if got != turnGuardHintR832 {
		t.Fatalf("подсказка = %q, ожидалась turnGuardHintR832", got)
	}
	// Подсказка называет причину и требование — и не содержит внутренних номеров.
	if !strings.Contains(got, "без вызова инструмента") {
		t.Errorf("подсказка не объясняет причину: %q", got)
	}
	for _, bad := range []string{"R404", "R832", "R455"} {
		if strings.Contains(got, bad) {
			t.Errorf("в тексте подсказки внутренний номер %q: %q", bad, got)
		}
	}
}

// Предыдущий ход С вызовом — модель работает, подсказка была бы шумом.
func TestR832_PreviousCallSuppressesHint(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_GUARD", "")
	if got := turnGuardHintForR832(turnGuardHistoryR832(true, "продолжи"), true); got != "" {
		t.Fatalf("подсказка при рабочем цикле: %q", got)
	}
}

// Новая задача, а не продолжение.
func TestR832_NewTaskSuppressesHint(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_GUARD", "")
	if got := turnGuardHintForR832(turnGuardHistoryR832(false, "Добавь healthcheck в docker-compose и прогони проверку"), true); got != "" {
		t.Fatalf("подсказка на новый запрос: %q", got)
	}
}

// Без инструментов подсказка бессмысленна.
func TestR832_NoToolsNoHint(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_GUARD", "")
	if got := turnGuardHintForR832(turnGuardHistoryR832(false, "продолжи"), false); got != "" {
		t.Fatalf("подсказка без инструментов: %q", got)
	}
}

// Вопрос-уточнение («продолжить?») — не команда продолжать.
func TestR832_QuestionIsNotContinuation(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_GUARD", "")
	if got := turnGuardHintForR832(turnGuardHistoryR832(false, "продолжить?"), true); got != "" {
		t.Fatalf("вопрос принят за продолжение: %q", got)
	}
}

// Английский вариант — тоже продолжение (Cline может писать на любом языке).
func TestR832_EnglishContinuation(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_GUARD", "")
	if got := turnGuardHintForR832(turnGuardHistoryR832(false, "continue"), true); got == "" {
		t.Fatal("«continue» не распознан как продолжение")
	}
}

// Рубильник.
func TestR832_SwitchOff(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_GUARD", "off")
	if got := turnGuardHintForR832(turnGuardHistoryR832(false, "продолжи"), true); got != "" {
		t.Fatalf("при CPPWORKER_TURN_GUARD=off подсказка есть: %q", got)
	}
}

// Подсказка физически доезжает до system через upsertSystemMessage.
func TestR832_InjectedIntoSystem(t *testing.T) {
	t.Setenv("CPPWORKER_TURN_GUARD", "")
	msgs := append([]chatMessage{{Role: "system", Content: "Ты Cline."}}, turnGuardHistoryR832(false, "продолжи")...)
	next, system := injectTurnGuardHintR832(msgs, "Ты Cline.", "qwen", true)
	if !strings.Contains(system, turnGuardHintR832) {
		t.Fatalf("system без подсказки: %q", system)
	}
	if !strings.Contains(system, "Ты Cline.") {
		t.Fatalf("исходный system потерян: %q", system)
	}
	// Ровно одно system-сообщение (upsert, а не второй блок).
	count := 0
	for _, m := range next {
		if strings.EqualFold(m.Role, "system") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("system-сообщений %d, ожидалось 1", count)
	}
}

// Внутренние номера убраны из текста подсказок R455/R457 (R832).
func TestR832_GuidanceTextHasNoTicketNumbers(t *testing.T) {
	msgs := []chatMessage{
		{Role: "assistant", Content: "Сейчас выполню: "},
		{Role: "tool", ToolName: "run_commands", Content: `[{"result":"[Command exited with code 1]","success":false}]`},
	}
	hint := clientToolGuidanceHint(msgs)
	if hint == "" {
		t.Fatal("подсказка R455 не собралась — проверка на номера бессмысленна")
	}
	for _, bad := range []string{"R455:", "R456:", "R457:"} {
		if strings.Contains(hint, bad) {
			t.Errorf("в тексте подсказки остался внутренний номер %q: %q", bad, hint)
		}
	}
	if !strings.Contains(hint, "ОШИБКОЙ") {
		t.Errorf("содержание подсказки потеряно: %q", hint)
	}
}

// Проводка: подсказка стоит в сборке промпта ДО рендера tools[].
func TestR832_WiringInPromptBuilder(t *testing.T) {
	src := mustReadSourceR831(t, "handlers_chat_prompt.go")
	toolsIdx := strings.Index(src, "if prompt, ok := tryRenderToolsPromptR434(")
	guardIdx := strings.Index(src, "injectTurnGuardHintR832(msgs, system, modelName, true)")
	if guardIdx < 0 {
		t.Fatal("в buildChatPromptWithOptions нет вызова injectTurnGuardHintR832")
	}
	if toolsIdx < 0 || guardIdx > toolsIdx {
		t.Fatal("подсказка R832 стоит ПОСЛЕ рендера tools[] — шаблон её не увидит")
	}
}
