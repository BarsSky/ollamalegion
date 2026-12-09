// logit_bias_r862.go — R862 (2026-12-07): logit_bias доходит до llama.cpp.
//
// ПРОБЛЕМА. OpenAI-поверхность (`/v1/chat/completions`, `/v1/completions`)
// принимала `logit_bias` (map "<token_id>": bias) и на этом останавливалась:
// поле декодировалось, писалась однократная жалоба «принимается, но не
// применяется», и смещения терялись. Ограничить или запретить токен
// (bias -100) было нельзя — клиент получал свободную генерацию.
//
// РЕШЕНИЕ. В b12969 есть llama_sampler_init_logit_bias; мост применяет пары
// первым фильтром цепочки (c/bridge/bridge.c). Здесь — разбор клиентской карты
// и приведение её к безопасному виду.
//
// КОНТРАКТ (OpenAI):
//   - ключ — id токена словаря модели в десятичной записи;
//   - значение — смещение логита, практически [-100, 100] (-100 запрещает токен).
//
// Невалидные элементы НЕ роняют запрос: клиенты (в т.ч. OpenAI SDK) могут слать
// строки с пробелами/диапазоном; такие пары отбрасываются, а факт пишется в лог
// один раз, чтобы «настройка не применилась» не выглядело как рабочая.
package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"ollama-loadbalancer/c/bridge"
)

// logitBiasLimitsR862 — границы OpenAI для значения смещения.
const (
	logitBiasMinR862 = -100.0
	logitBiasMaxR862 = 100.0
)

// parseLogitBiasR862 — карта клиента → пары bridge.LogitBias.
//
// Возвращает отсортированный по token срез (детерминированный порядок — иначе
// один и тот же запрос давал бы разные наборы при итерации map) и число
// отброшенных элементов. Ошибка для нечислового ключа не фатальна: остальные
// смещения применяются.
func parseLogitBiasR862(raw map[string]float64) (out []bridge.LogitBias, dropped int, err error) {
	if len(raw) == 0 {
		return nil, 0, nil
	}
	var firstErr error
	for key, bias := range raw {
		token, convErr := strconv.ParseInt(strings.TrimSpace(key), 10, 32)
		if convErr != nil {
			dropped++
			if firstErr == nil {
				firstErr = fmt.Errorf("logit_bias: key %q is not a token id: %w", key, convErr)
			}
			continue
		}
		if token < 0 {
			dropped++
			if firstErr == nil {
				firstErr = fmt.Errorf("logit_bias: token id %d is negative", token)
			}
			continue
		}
		if bias < logitBiasMinR862 {
			bias = logitBiasMinR862
			dropped++
			if firstErr == nil {
				firstErr = fmt.Errorf("logit_bias: bias for token %d below %.0f, clamped", token, logitBiasMinR862)
			}
		}
		if bias > logitBiasMaxR862 {
			bias = logitBiasMaxR862
			dropped++
			if firstErr == nil {
				firstErr = fmt.Errorf("logit_bias: bias for token %d above %.0f, clamped", token, logitBiasMaxR862)
			}
		}
		if bias == 0 {
			continue // нулевое смещение ничего не меняет
		}
		out = append(out, bridge.LogitBias{Token: int32(token), Bias: float32(bias)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Token < out[j].Token })
	return out, dropped, firstErr
}
