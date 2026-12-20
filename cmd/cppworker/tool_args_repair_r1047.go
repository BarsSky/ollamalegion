// tool_args_repair_r1047.go — R1047 (2026-12-20): восстановление
// stringified/truncated JSON в аргументах инструментов.
//
// ЖИВОЙ ФАКТ (Cline + Qwen3.8-9B, 2026-12-20 17:24–17:26 UTC):
// модель отдала аргументы вызова как JSON-строку с вложенным объектом,
//
//	"{\"commands\":[\"cd D:\\\\...; $content = @'...\"]}"   // без закрывающих " ] }
//
// Coerce R887 видел строку, не мог разобрать её как JSON-объект и по старому
// fallback заворачивал ВСЁ в первый скалярный параметр:
//
//	{"commands":"{\"commands\":[\"...\"]}"}  // Cline выполняет JSON как команду
//	{"path":"{\"path\":\"...\",\"new_text\":\"...\"}"}  // Cline: new_text undefined
//
// После этого модель повторяла усечённую вложенную строку, а R776/R887
// останавливали уже третий вызов. Здесь чинится первопричина на границе
// аргументов: строка, которая является JSON-объектом/массивом (пусть даже
// не закрытым в конце), разбирается и разворачивается, а не превращается в
// скалярный параметр. Никаких имён моделей и никаких команд: только форма
// JSON, объявленная схемой инструмента клиента.
package main

import (
	"encoding/json"
	"strings"
)

// maxJSONCompletionR1047 ограничивает спекулятивное восстановление
// усечённого JSON: дописываем только закрывающие символы (" ] }), а не
// выдуманное содержимое. Это защищает от выполнения обрезанной середины
// команды; если JSON нельзя закрыть только хвостом, исправление не делаем.
const maxJSONCompletionR1047 = 12

// looksLikeJSONContainerR1047 — строка начинается с JSON-объекта/массива
// (возможно, с пробелами). Не использует json.Valid: как раз битый хвост и
// надо восстановить.
func looksLikeJSONContainerR1047(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")
}

// completeTruncatedJSONR1047 — дописать отсутствующие закрывающие кавычки и
// скобки JSON-контейнера, если они являются только хвостом.
//
// Сканер учитывает строки и escape-последовательности, поэтому `}` внутри
// строки (например, Python-кода new_text) не считается закрытием объекта.
func completeTruncatedJSONR1047(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if !looksLikeJSONContainerR1047(s) {
		return "", false
	}
	// R439 уже умеет чинить Windows-пути/недопустимые escape; применяем до
	// сканирования, чтобы обратный слэш не съел следующую кавычку.
	if repaired, changed := repairInvalidJSONEscapesR439(s); changed {
		s = repaired
	}
	var stack []byte
	inString := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) == 0 || stack[len(stack)-1] != c {
				return "", false
			}
			stack = stack[:len(stack)-1]
		}
	}
	var b strings.Builder
	b.Grow(len(s) + 4 + len(stack))
	b.WriteString(s)
	if inString {
		b.WriteByte('"')
	}
	for i := len(stack) - 1; i >= 0; i-- {
		b.WriteByte(stack[i])
	}
	if b.Len()-len(s) > maxJSONCompletionR1047 {
		return "", false
	}
	out := b.String()
	if !json.Valid([]byte(out)) {
		return "", false
	}
	return out, true
}

// completeTruncatedJSONStringR1047 — закрыть JSON-строку, если она оборвалась
// на конце. Возвращает декодированную строку; содержимое не меняется.
func completeTruncatedJSONStringR1047(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, `"`) {
		return "", false
	}
	if repaired, changed := repairInvalidJSONEscapesR439(s); changed {
		s = repaired
	}
	inString, escaped := false, false
	closed := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			inString = true
			continue
		}
		if !inString {
			// После закрывающей кавычки допустимы только пробелы.
			if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
				return "", false
			}
			continue
		}
		if escaped {
			escaped = false
			continue
		}
		switch c {
		case '\\':
			escaped = true
		case '"':
			inString = false
			closed = true
		}
	}
	if inString {
		s += `"`
	} else if !closed {
		return "", false
	}
	var out string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return "", false
	}
	return out, true
}

// decodeLooseJSONR1047 — разобрать JSON или восстановить усечённый JSON-хвост.
// depth ограничивает разворачивание двойного кодирования строк.
func decodeLooseJSONR1047(raw string, depth int) (interface{}, bool) {
	if depth > 4 {
		return nil, false
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	if v, ok := decodeJSONValue(s); ok {
		return v, true
	}
	if repaired, changed := repairInvalidJSONEscapesR439(s); changed {
		s = repaired
		if v, ok := decodeJSONValue(s); ok {
			return v, true
		}
	}
	// Gemma-диалект иногда заворачивает массив в лишние фигурные скобки:
	// `{["ls -A"]}`. Это не JSON-объект, но по смыслу — тот самый массив
	// аргументов. Снимаем только пустую оболочку `{}`, если внутри валидный
	// JSON-массив (иначе не угадываем).
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		if inner := strings.TrimSpace(s[1 : len(s)-1]); strings.HasPrefix(inner, "[") {
			if v, ok := decodeJSONValue(inner); ok {
				return v, true
			}
		}
	}
	if looksLikeJSONContainerR1047(s) {
		if repaired, ok := completeTruncatedJSONR1047(s); ok {
			if v, ok := decodeJSONValue(repaired); ok {
				return v, true
			}
		}
	}
	if strings.HasPrefix(s, `"`) {
		if inner, ok := completeTruncatedJSONStringR1047(s); ok {
			if innerLooksJSON(inner) {
				if v, ok := decodeLooseJSONR1047(inner, depth+1); ok {
					return v, true
				}
			}
			return inner, true
		}
	}
	return nil, false
}

func innerLooksJSON(s string) bool {
	s = strings.TrimSpace(s)
	return looksLikeJSONContainerR1047(s) || strings.HasPrefix(s, `"`)
}

// stringifiedObjectR1047 — JSON-объект из строки (валидной или усечённой).
func stringifiedObjectR1047(s string) (map[string]interface{}, bool) {
	v, ok := decodeLooseJSONR1047(s, 1)
	if !ok {
		return nil, false
	}
	obj, ok := v.(map[string]interface{})
	return obj, ok
}

// hasDeclaredFieldR1047 — объект содержит хотя бы одно объявленное свойство
// схемы. Так мы не принимаем случайный JSON-текст за аргументы инструмента.
func hasDeclaredFieldR1047(obj map[string]interface{}, schema toolSchemaInfo) bool {
	for k := range obj {
		if schema.paramType(k) != "" {
			return true
		}
	}
	return false
}

// unwrapStringifiedObjectValueR1047 — {"path":"{...}"} / {"commands":"{...}"}:
// единственное поле содержит целый объект аргументов. Разворачиваем его.
func unwrapStringifiedObjectValueR1047(obj map[string]interface{}, schema toolSchemaInfo) (map[string]interface{}, bool) {
	if len(obj) != 1 {
		return nil, false
	}
	for _, val := range obj {
		s, ok := val.(string)
		if !ok {
			return nil, false
		}
		inner, ok := stringifiedObjectR1047(s)
		if !ok || !hasDeclaredFieldR1047(inner, schema) {
			return nil, false
		}
		// Не подменяем объект, если у него нет ни одного реального поля схемы;
		// проверка hasDeclaredField уже это гарантирует. Возвращаем копию,
		// чтобы не мутировать исходный map из другого вызова.
		out := make(map[string]interface{}, len(inner))
		for k, v := range inner {
			out[k] = v
		}
		return out, true
	}
	return nil, false
}

// unwrapStringifiedFieldValueR1047 — поле-массив/объект, значением которого
// стала JSON-строка. Для commands: строка "{\"commands\":[...]}" или
// "[...]" должна стать настоящим массивом. Если внутри объект с тем же
// объявленным именем — берём его значение.
// toolCallArgsMalformedR1047 — аргументы вызова имеют stringified/nested форму,
// которую старый worker уже отправил клиенту как есть. Модель видит такие
// примеры в истории и копирует их; из промпта их лучше убрать.
func toolCallArgsMalformedR1047(args string) bool {
	if commandArgsNestedJSONR887(args) {
		return true
	}
	s := strings.TrimSpace(args)
	return strings.HasPrefix(s, `"`) && strings.Contains(s, `commands`)
}

// toolResultLooksFailedR1047 — результат инструмента, который Cline пометил
// ошибкой (не только команда: сюда попадает и ошибка валидации editor).
func toolResultLooksFailedR1047(content string) bool {
	low := strings.ToLower(content)
	if commandFailedR455(content) {
		return true
	}
	for _, marker := range []string{
		`"error":`, `"success":false`, "invalid input:", "editor operation failed",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// dropMalformedToolHistoryR1047 — убрать из ПРОМПТА пары старых assistant
// tool_calls + failed tool result, если аргументы вызова были вложенным JSON.
// Клиентскую историю не переписываем: это только гигиена контекста, как R887.
func dropMalformedToolHistoryR1047(msgs []chatMessage) ([]chatMessage, int) {
	if len(msgs) == 0 {
		return msgs, 0
	}
	drop := make([]bool, len(msgs))
	for i := 0; i < len(msgs); i++ {
		if !strings.EqualFold(strings.TrimSpace(msgs[i].Role), "assistant") || len(msgs[i].ToolCalls) == 0 {
			continue
		}
		malformed := false
		for _, tc := range msgs[i].ToolCalls {
			if toolCallArgsMalformedR1047(string(tc.Function.Arguments)) {
				malformed = true
				break
			}
		}
		if !malformed {
			continue
		}
		j := i + 1
		failed := false
		for j < len(msgs) && strings.EqualFold(strings.TrimSpace(msgs[j].Role), "tool") {
			if toolResultLooksFailedR1047(msgs[j].Content) {
				failed = true
			}
			j++
		}
		if !failed {
			continue
		}
		for k := i; k < j; k++ {
			drop[k] = true
		}
		i = j - 1
	}
	out := make([]chatMessage, 0, len(msgs))
	dropped := 0
	for i, m := range msgs {
		if drop[i] {
			dropped++
			continue
		}
		out = append(out, m)
	}
	return out, dropped
}

func unwrapStringifiedFieldValueR1047(value interface{}, field string, schema toolSchemaInfo) (interface{}, bool) {
	s, ok := value.(string)
	if !ok || !looksLikeJSONContainerR1047(s) {
		return value, false
	}
	v, ok := decodeLooseJSONR1047(s, 1)
	if !ok {
		return value, false
	}
	switch tv := v.(type) {
	case []interface{}:
		return tv, true
	case map[string]interface{}:
		if direct, exists := tv[field]; exists {
			if arr, isArr := direct.([]interface{}); isArr {
				return arr, true
			}
		}
		// Иногда модель повторяет весь объект аргументов внутри поля.
		// Разворачиваем единственное объявленное поле нужного типа.
		var found interface{}
		count := 0
		for k, val := range tv {
			if schema.paramType(k) != "" {
				if arr, isArr := val.([]interface{}); isArr {
					found = arr
					count++
				}
			}
		}
		if count == 1 {
			return found, true
		}
	}
	return value, false
}
