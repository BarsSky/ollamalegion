// stream_tool_fallback_r1048.go — R1048 (2026-12-20): не отдавать клиенту
// обрезанный streaming-парсером tool-call, если полный raw-вывод модели
// восстанавливается прежним (legacy) разбором.
//
// ЖИВОЙ ФАКТ (Cline + Qwen3.8-9B, 2026-12-20):
// модель выдала полный Qwen XML-вызов run_commands с командой
// `cd D:\docker_view_reg\hub-server; Remove-Item ...`. Schema-aware PEG
// парсер llama.cpp не принял одинарные `\` внутри JSON-массива (это
// невалидные JSON-escapes `\d`/`\h`) и вернул только префикс `["cd D:`.
// R1047 дописал `"]}` и отправил клиенту `["cd D:"]`; команда успешно
// выполнилась, модель повторила полный вызов, а R776 остановил третий.
//
// ЛЕЧЕНИЕ. Структурный парсер остаётся основным для content/reasoning, но
// если он отдал префикс, а полный raw-вывод разбирается legacy-парсером в
// те же tool_calls с более длинными аргументами, предпочитаем ПОЛНЫЕ
// аргументы. Никаких догадок и дописывания закрывающих скобок: только
// доказанное отношение «структурный аргумент — строгий префикс полного».
package main

import (
	"reflect"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

// preferCompleteRawToolCallsR1048 — заменить обрезанные структурные вызовы
// на полные из raw-вывода. Возвращает (calls, changed).
func preferCompleteRawToolCallsR1048(
	fullOutput string, structural []openAIToolCall, tools []openAITool,
) ([]openAIToolCall, bool) {
	if strings.TrimSpace(fullOutput) == "" || len(tools) == 0 {
		return structural, false
	}
	if toolCallMarkupStartR429(fullOutput) < 0 {
		return structural, false
	}
	legacy := parseToolCallsForRequest(fullOutput, tools)
	if len(legacy) == 0 {
		return structural, false
	}
	// Структурный парсер не увидел вызова, но raw содержит разметку Qwen XML:
	// именно так теряется вызов при невалидном JSON-escape. Восстанавливаем
	// вызовы, только если raw действительно содержит parameter-разметку.
	if len(structural) == 0 {
		if strings.Contains(fullOutput, "<parameter=") {
			return legacy, true
		}
		return structural, false
	}
	if len(legacy) != len(structural) {
		return structural, false
	}
	out := make([]openAIToolCall, len(structural))
	changed := false
	for i := range structural {
		if !strings.EqualFold(strings.TrimSpace(structural[i].Function.Name),
			strings.TrimSpace(legacy[i].Function.Name)) {
			return structural, false
		}
		if rawArgsTruncatedPrefixR1048(structural[i].Function.Arguments, legacy[i].Function.Arguments) {
			out[i] = legacy[i]
			// Сохраняем id, который уже видел клиент в этом ходе.
			if id := strings.TrimSpace(structural[i].ID); id != "" {
				out[i].ID = id
			}
			changed = true
			continue
		}
		out[i] = structural[i]
	}
	if !changed {
		return structural, false
	}
	return out, true
}

// rawArgsTruncatedPrefixR1048 — аргументы short являются строгим JSON-префиксом
// аргументов full (строки, массивы, объекты). Так выглядит обрезание парсером
// на невалидной escape-последовательности; обычные отличия/ошибки сюда не
// попадают.
func rawArgsTruncatedPrefixR1048(short, full string) bool {
	short = strings.TrimSpace(short)
	full = strings.TrimSpace(full)
	if short == "" || full == "" || short == full {
		return false
	}
	sv, okShort := decodeJSONValue(short)
	fv, okFull := decodeJSONValue(full)
	if !okShort || !okFull {
		return false
	}
	prefix, longer := jsonTruncatedPrefixR1048(sv, fv)
	return prefix && longer
}

// jsonTruncatedPrefixR1048 — рекурсивное сравнение. Возвращает (short является
// префиксом full, есть ли хотя бы одно реальное удлинение).
func jsonTruncatedPrefixR1048(short, full interface{}) (bool, bool) {
	switch s := short.(type) {
	case string:
		f, ok := full.(string)
		if !ok {
			return false, false
		}
		return strings.HasPrefix(f, s), len(f) > len(s)
	case []interface{}:
		f, ok := full.([]interface{})
		if !ok || len(s) != len(f) {
			return false, false
		}
		longer := false
		for i := range s {
			okPrefix, partLonger := jsonTruncatedPrefixR1048(s[i], f[i])
			if !okPrefix {
				return false, false
			}
			longer = longer || partLonger
		}
		return true, longer
	case map[string]interface{}:
		f, ok := full.(map[string]interface{})
		if !ok || len(s) != len(f) {
			return false, false
		}
		longer := false
		for k, v := range s {
			fv, exists := f[k]
			if !exists {
				return false, false
			}
			okPrefix, partLonger := jsonTruncatedPrefixR1048(v, fv)
			if !okPrefix {
				return false, false
			}
			longer = longer || partLonger
		}
		return true, longer
	default:
		return reflect.DeepEqual(short, full), false
	}
}

// logRawToolFallbackR1048 — безопасная для логов запись факта fallback.
func logRawToolFallbackR1048(model string, calls []openAIToolCall) {
	if logger.Get() == nil {
		return
	}
	names := make([]string, 0, len(calls))
	for _, c := range calls {
		names = append(names, strings.TrimSpace(c.Function.Name))
	}
	logger.Get().Warnw("R1048: streaming-парсер отдал обрезанный tool-call; восстановлены полные аргументы из raw-вывода",
		"model", model, "tool_calls", len(calls), "tool_names", strings.Join(names, ","))
}
