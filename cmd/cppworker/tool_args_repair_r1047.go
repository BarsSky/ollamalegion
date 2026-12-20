// tool_args_repair_r1047.go — R1047/R1048 (2026-12-20): восстановление
// stringified JSON в аргументах инструментов; незакрытые tool-аргументы НЕ
// дописываются (R1048: их восстанавливает fallback по полному raw-выводу).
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
// После этого модель повторяла вызов, а R776/R887 останавливали уже третий.
// Здесь чинится форма stringified-аргументов: валидная JSON-строка объекта
// разворачивается, но оборванный JSON не «дочинивается» (это маскировало бы
// обрезание парсером; R1048 восстанавливает полный raw-вывод отдельно). Никаких имён моделей и никаких команд: только форма
// JSON, объявленная схемой инструмента клиента.
package main

import "strings"

// looksLikeJSONContainerR1047 — строка начинается с JSON-объекта/массива
// (возможно, с пробелами). Не использует json.Valid: как раз битый хвост и
// надо восстановить.
func looksLikeJSONContainerR1047(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")
}

// decodeLooseJSONR1047 — разобрать JSON; допускается только repair
// невалидных escape-последовательностей (R439). Усечённый хвост НЕ
// дописывается — R1048 восстанавливает полный raw-вывод выше по стеку.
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
	// R1048: незакрытый JSON не «дописываем»: частичный tool-call не должен
	// превращаться в валидную, но укороченную команду (именно так R1047
	// превращал `["cd D:` в `["cd D:"]`). Полный raw-вывод восстанавливает
	// streaming-tool-fallback R1048; здесь только валидный JSON (с repair
	// escape-последовательностей).
	return nil, false
}

// stringifiedObjectR1047 — JSON-объект из строки (валидный JSON; усечённый
// не восстанавливается).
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
