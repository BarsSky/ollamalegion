// grammar_r862_test.go — R862 (2026-12-07).
//
// GBNF-грамматика структурированного вывода: маршрут «запрос → buildGenerationParams
// → bridge.GenerationParams.Grammar → llama_sampler_init_grammar».
//
// ЗАЧЕМ ТЕСТ. Поле grammar принималось HTTP-слоем и раньше, но до моста не
// доходило: клиент просил JSON по грамматике, модель отвечала свободным
// текстом. Тест держит оба входа (свой /api/generate и /api/chat), чтобы поле
// снова не потерялось на одном из них.
package main

import (
	"testing"
)

// TestR862_GenerateGrammarReachesBridge — grammar из тела generate-запроса
// попадает в параметры моста.
func TestR862_GenerateGrammarReachesBridge(t *testing.T) {
	g := `root ::= "OK"`
	req := generateRequest{Model: "m", Grammar: &g}
	params := buildGenerationParams(req)
	if params.Grammar != g {
		t.Fatalf("Grammar = %q, want %q", params.Grammar, g)
	}
}

// TestR862_ChatGrammarReachesBridge — тот же маршрут для /api/chat:
// buildGenerateRequestFromChat копирует grammar в generateRequest.
func TestR862_ChatGrammarReachesBridge(t *testing.T) {
	g := `root ::= "{\"ok\":true}"`
	chat := chatRequest{Model: "m", Grammar: &g}
	gen := buildGenerateRequestFromChat(chat, "prompt")
	if gen.Grammar == nil || *gen.Grammar != g {
		t.Fatalf("chat grammar потерян: %#v", gen.Grammar)
	}
	// Копия, а не тот же указатель: правка запроса не должна менять исходный.
	if gen.Grammar == chat.Grammar {
		t.Fatal("grammar проксируется указателем вместо копии значения")
	}
	params := buildGenerationParams(gen)
	if params.Grammar != g {
		t.Fatalf("Grammar = %q, want %q", params.Grammar, g)
	}
}

// TestR862_NoGrammarKeepsFreeText — без grammar поведение прежнее (пустая
// строка), и C-мост не ставит фильтр.
func TestR862_NoGrammarKeepsFreeText(t *testing.T) {
	params := buildGenerationParams(generateRequest{Model: "m"})
	if params.Grammar != "" {
		t.Fatalf("Grammar = %q, want empty", params.Grammar)
	}
}
