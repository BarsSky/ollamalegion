// empty_parse_recovery_r909_test.go - R909: Qwen4/Cline.
//
// Живой архив: PEG-парсер вернул пустые content/reasoning/tool_calls при
// 157-617 сгенерированных токенах. Воркер закрыл поток done_reason=length, и
// Cline трижды повторил nudge, затем упал с "maximum output token limit".
// Эти тесты фиксируют восстановление сырого вывода и общее правило R783 для
// tools-пути, пока клиенту не отправлен видимый текст.
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func toolsR909() []openAITool {
	return []openAITool{{
		Type: "function",
		Function: openAIFunction{
			Name:       "run_commands",
			Parameters: json.RawMessage(`{"type":"object","properties":{"commands":{"type":"array","items":{"type":"string"}}},"required":["commands"]}`),
		},
	}}
}

func TestR909RecoverEmptyParse_ToolCallAfterClosedReasoning(t *testing.T) {
	t.Setenv("CPPWORKER_TOOLS_THINKING", "auto")
	prompt := "<|im_start|>user\nпрочитай файл<|im_end|>\n<|im_start|>assistant\n<think>"
	raw := "Нужно проверить файл</think>\n" +
		"<tool_call>\n<function=run_commands>\n<parameter=commands>\n[\"dir\"]\n</parameter>\n</function>\n</tool_call>"
	rec := recoverEmptyParseR909(prompt, raw, nil, toolsR909())
	if !rec.hasReasoning {
		t.Fatal("закрытый reasoning не распознан")
	}
	if strings.Contains(rec.outputForParse, "<tool_call>") {
		t.Fatalf("разметка вызова осталась в видимом тексте: %q", rec.outputForParse)
	}
	if len(rec.toolCalls) != 1 || rec.toolCalls[0].Function.Name != "run_commands" {
		t.Fatalf("tool_calls = %+v, ожидался run_commands", rec.toolCalls)
	}
	if !strings.Contains(rec.toolCalls[0].Function.Arguments, `"commands"`) {
		t.Fatalf("аргументы вызова потеряны: %q", rec.toolCalls[0].Function.Arguments)
	}
}

func TestR909RecoverEmptyParse_ReasoningOnlyStaysHidden(t *testing.T) {
	t.Setenv("CPPWORKER_TOOLS_THINKING", "auto")
	prompt := "<|im_start|>user\nвопрос<|im_end|>\n<|im_start|>assistant\n<think>"
	raw := "Модель думала, но не закрыла размышления"
	rec := recoverEmptyParseR909(prompt, raw, nil, toolsR909())
	if !rec.hasReasoning {
		t.Fatal("незакрытые размышления не распознаны")
	}
	if rec.reasoningOut != "" || rec.outputForParse != "" || len(rec.toolCalls) != 0 {
		t.Fatalf("размышления утекли в клиентский ответ: %+v", rec)
	}

	// Явный think=true — эхо разрешено, но видимого ответа всё равно нет.
	yes := true
	wantReasoning := recoverEmptyParseR909(prompt, raw, &yes, toolsR909())
	if wantReasoning.reasoningOut != raw || wantReasoning.outputForParse != "" {
		t.Fatalf("think=true: reasoning=%q content=%q", wantReasoning.reasoningOut, wantReasoning.outputForParse)
	}
}

func TestR909RecoverEmptyParse_VisibleAnswerAfterReasoning(t *testing.T) {
	t.Setenv("CPPWORKER_TOOLS_THINKING", "auto")
	prompt := "<|im_start|>user\nвопрос<|im_end|>\n<|im_start|>assistant\n<think>"
	raw := "кратко подумал</think>\nОтвет"
	rec := recoverEmptyParseR909(prompt, raw, nil, toolsR909())
	if !strings.HasSuffix(strings.TrimSpace(rec.outputForParse), "Ответ") {
		t.Fatalf("видимый ответ не восстановлен: %q", rec.outputForParse)
	}
	if strings.Contains(rec.outputForParse, "кратко подумал") {
		t.Fatalf("размышления попали в content: %q", rec.outputForParse)
	}
}

func TestR909Wiring(t *testing.T) {
	src := readChatSurfaceR627(t)
	for _, want := range []string{
		"recoverEmptyParseR909(prompt",
		"applyEmptyParseRecoveryR909()",
		"toolsShouldRetryWithoutThinkingR783R909(prompt",
		"reasoning_ate_visible_answer",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("в поверхности чата нет %q — проводка R909 потеряна", want)
		}
	}
}

func TestR909RetryWithoutThinking_ReasoningAteAnswer(t *testing.T) {
	t.Setenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING", "1")
	prompt := "<|im_start|>assistant\n<think>"
	raw := "думаю и не отвечаю"
	if !toolsShouldRetryWithoutThinkingR783R909(prompt, raw, "", "alt", false, 0) {
		t.Fatal("пустой ответ после размышлений обязан дать повтор без thinking")
	}
	if toolsShouldRetryWithoutThinkingR783R909(prompt, raw, "", "alt", true, 0) {
		t.Fatal("повтор запрещён, когда видимый текст уже отдан")
	}
	if toolsShouldRetryWithoutThinkingR783R909(prompt, raw, "", "alt", false, 1) {
		t.Fatal("повтор запрещён, когда вызов инструмента уже распознан")
	}
	if toolsShouldRetryWithoutThinkingR783R909(prompt, raw, "Ответ", "alt", false, 0) {
		t.Fatal("повтор запрещён, когда есть видимый ответ")
	}
	if toolsShouldRetryWithoutThinkingR783R909(prompt, raw, "", "", false, 0) {
		t.Fatal("без promptNoThink повтор невозможен")
	}

	t.Setenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING", "0")
	if toolsShouldRetryWithoutThinkingR783R909(prompt, raw, "", "alt", false, 0) {
		t.Fatal("выключатель аварийного повтора не соблюдён")
	}
}
