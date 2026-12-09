// logit_bias_r862_test.go — R862 (2026-12-07).
//
// logit_bias: разбор клиентской карты и доставка до параметров моста.
//
// ЖИВОЙ ДЕФЕКТ, который закрывается. OpenAI-поля `logit_bias` принимались
// HTTP-слоем и терялись: в логе было однократное «принимается, но не
// применяется», а модель генерировала свободно. Запретить токен (bias -100)
// или усилить нужный было нельзя — при том, что в llama.cpp b12969 есть
// llama_sampler_init_logit_bias.
package main

import (
	"testing"
)

// TestR862_ParseLogitBias_ValidSorted — валидные пары сохраняются и
// сортируются по токену (детерминированный порядок вместо итерации map).
func TestR862_ParseLogitBias_ValidSorted(t *testing.T) {
	lb, dropped, err := parseLogitBiasR862(map[string]float64{
		"15043": 100, // усиливаем
		"13":    -100,
		"220":   0, // нулевое смещение не нужно
	})
	if err != nil {
		t.Fatalf("неожиданная ошибка: %v", err)
	}
	if dropped != 0 {
		t.Fatalf("dropped = %d, want 0", dropped)
	}
	if len(lb) != 2 {
		t.Fatalf("len = %d, want 2 (нулевое смещение пропускается): %+v", len(lb), lb)
	}
	if lb[0].Token != 13 || lb[0].Bias != -100 {
		t.Fatalf("lb[0] = %+v, want token 13 bias -100", lb[0])
	}
	if lb[1].Token != 15043 || lb[1].Bias != 100 {
		t.Fatalf("lb[1] = %+v, want token 15043 bias 100", lb[1])
	}
}

// TestR862_ParseLogitBias_InvalidDroppedNotFatal — мусорный ключ не роняет
// запрос: остальные смещения применяются, факт пишется как ошибка разбора.
func TestR862_ParseLogitBias_InvalidDroppedNotFatal(t *testing.T) {
	lb, dropped, err := parseLogitBiasR862(map[string]float64{
		"not-a-token": 50,
		"-5":          50,
		"42":          10,
	})
	if err == nil {
		t.Fatal("ожидалась ошибка разбора про нечисловой/отрицательный ключ")
	}
	if dropped != 2 {
		t.Fatalf("dropped = %d, want 2", dropped)
	}
	if len(lb) != 1 || lb[0].Token != 42 {
		t.Fatalf("valid entry lost: %+v", lb)
	}
}

// TestR862_ParseLogitBias_Clamped — значения вне [-100,100] обрезаются,
// а не отбрасываются целиком: ограничение вывода важнее точной цифры.
func TestR862_ParseLogitBias_Clamped(t *testing.T) {
	lb, _, _ := parseLogitBiasR862(map[string]float64{"7": -1000, "8": 1000})
	if len(lb) != 2 {
		t.Fatalf("len = %d, want 2", len(lb))
	}
	if lb[0].Bias != -100 || lb[1].Bias != 100 {
		t.Fatalf("bias not clamped: %+v", lb)
	}
}

// TestR862_GenerateLogitBiasReachesParameters — /api/generate: карта доезжает
// до bridge.GenerationParams.LogitBias.
func TestR862_GenerateLogitBiasReachesParameters(t *testing.T) {
	req := generateRequest{Model: "m", LogitBias: map[string]float64{"5": -100}}
	params := buildGenerationParams(req)
	if len(params.LogitBias) != 1 || params.LogitBias[0].Token != 5 || params.LogitBias[0].Bias != -100 {
		t.Fatalf("LogitBias = %+v", params.LogitBias)
	}
}

// TestR862_ChatLogitBiasReachesParameters — /api/chat: поле копируется в
// generateRequest (свой map, не алиас запроса) и доходит до параметров.
func TestR862_ChatLogitBiasReachesParameters(t *testing.T) {
	chat := chatRequest{Model: "m", LogitBias: map[string]float64{"11": 25}}
	gen := buildGenerateRequestFromChat(chat, "prompt")
	if gen.LogitBias == nil || gen.LogitBias["11"] != 25 {
		t.Fatalf("chat logit_bias lost: %+v", gen.LogitBias)
	}
	params := buildGenerationParams(gen)
	if len(params.LogitBias) != 1 || params.LogitBias[0].Token != 11 || params.LogitBias[0].Bias != 25 {
		t.Fatalf("LogitBias = %+v", params.LogitBias)
	}
	// Копия: правка не должна менять исходную карту клиента.
	gen.LogitBias["11"] = 99
	if chat.LogitBias["11"] != 25 {
		t.Fatalf("карта запроса не скопирована: %+v", chat.LogitBias)
	}
}
