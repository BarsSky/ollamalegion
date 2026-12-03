// history_compact_r838.go — R838 (2026-12-03): сжатие СТАРЫХ тел вызовов и
// результатов инструментов в истории.
//
// ЖИВОЙ ЗАМЕР (стенд 8 ГБ, один и тот же ход «как у агента»):
//
//	не-гибридная Qwen3-4B: 1-й ход 1156 мс, 2-4-й — 96/106/110 мс
//	    (мост: "reused 1631 of 1660 tokens") — префикс переиспользуется;
//	гибридная Qwen3.8-9B: 1-й ход 1427 мс, 2-4-й — 1242/1375/1358 мс
//	    (мост: "partial rollback unsupported ... full prefill") — каждый ход
//	    префиллит ВСЮ историю заново.
//
// То есть на гибридной памяти цена хода = размер истории. А историю раздувают
// именно тела файлов: в живом дампе Cline один вызов editor нёс new_text на
// 71827 символов (≈13k токенов ≈ 200 МБ KV), и такие тела переигрываются в
// каждом следующем промпте. Файлы при этом уже лежат на диске у клиента.
//
// ЧТО ДЕЛАЕМ. У СТАРЫХ (не последних) сообщений ассистента с tool_calls тела
// аргументов больше порога заменяются маркером, у старых результатов
// инструментов оставляется начало. Последние K вызовов и их результаты не
// трогаем: модель должна видеть, что делает прямо сейчас.
//
// ГРАНИЦЫ.
//   - Только assistant с tool_calls и role=tool; прозаические ответы, system и
//     user не меняются (проза — это то, что модель «сказала», её не сжимаем).
//   - Аргументы-«якоря» (path, имя файла) остаются: маркер говорит, что тело
//     вырезано и файл на диске, поэтому модель может перечитать его сама.
//   - Рубильник CPPWORKER_HISTORY_COMPACT=off возвращает историю как есть.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

const (
	// historyCompactKeepTurnsR838 — сколько ПОСЛЕДНИХ сообщений ассистента с
	// tool_calls (и их результаты) оставить нетронутыми.
	historyCompactKeepTurnsR838 = 2
	// historyCompactMinBodyR838 — с какой длины тело аргумента считается большим.
	historyCompactMinBodyR838 = 1200
	// historyCompactToolResultR838 — с какой длины старый результат инструмента
	// начинает сжиматься.
	historyCompactToolResultR838 = 1500
	// historyCompactToolHeadR838 — сколько символов старого результата оставить.
	historyCompactToolHeadR838 = 600
)

// prefixReuseStatusFnR839 — точка подмены для тестов: (supported, known).
//
// По умолчанию спрашиваем мост: он запоминает результат фактической попытки
// откатить префикс (pc_prepare → llama_memory_seq_rm). См.
// cppbackend.Backend.PrefixReuseStatus и R839.
var prefixReuseStatusFnR839 = func(modelName string) (bool, bool) {
	if backend == nil {
		return false, false
	}
	return backend.PrefixReuseStatus(modelName)
}

// historyCompactModeR838 — режим сжатия из CPPWORKER_HISTORY_COMPACT:
//
//	"on"   — всегда;
//	"off"  — никогда;
//	"auto" (по умолчанию, а также пусто/неизвестное) — только если мост уже
//	         наблюдал НЕУДАЧНЫЙ откат префикса, то есть модель его не
//	         переиспользует (гибридная память).
func historyCompactModeR838() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_HISTORY_COMPACT"))) {
	case "on", "1", "true", "yes", "enabled":
		return "on"
	case "off", "0", "false", "no", "disabled":
		return "off"
	}
	return "auto"
}

// historyCompactEnabledForR838 — включено ли сжатие для этой модели.
//
// ПОЧЕМУ НЕ ПРОСТО ФЛАГ (R839). На модели с ОБЫЧНОЙ attention префикс-KV
// переиспользуется, и полное тело в истории почти ничего не стоит (живой замер:
// второй ход 78-110 мс). Сжатие меняет старую часть промпта и заставляет
// пересчитывать префикс с места изменения — там это МИНУС. На гибридной памяти
// (qwen35) переиспользования нет, цена хода = размер истории — там сжатие
// выигрывает (замер: 6074 байта, промпт 31204 → 27674). Поэтому режим auto
// спрашивает мост о фактическом результате попытки откатить префикс.
func historyCompactEnabledForR838(modelName string) bool {
	switch historyCompactModeR838() {
	case "on":
		return true
	case "off":
		return false
	}
	supported, known := prefixReuseStatusFnR839(modelName)
	if !known {
		// Наблюдений ещё нет (модель только загружена): первый промпт не сжимаем.
		// После первого хода мост скажет, переиспользуется ли префикс.
		return false
	}
	return !supported
}

// historyCompactR838 — новый срез сообщений со сжатыми старыми телами.
// Входной срез не мутируется (по нему строится второй промпт).
func historyCompactR838(msgs []chatMessage, modelName string) []chatMessage {
	if !historyCompactEnabledForR838(modelName) || len(msgs) == 0 {
		return msgs
	}
	// Индексы «свежих» вызовов: последние K сообщений ассистента с tool_calls и
	// все сообщения tool после них.
	keepFrom := 0
	seen := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if strings.EqualFold(msgs[i].Role, "assistant") && len(msgs[i].ToolCalls) > 0 {
			seen++
			if seen == historyCompactKeepTurnsR838 {
				keepFrom = i
				break
			}
		}
	}
	if keepFrom == 0 {
		// Свежих вызовов меньше порога — сжимать нечего.
		return msgs
	}

	out := make([]chatMessage, len(msgs))
	copy(out, msgs)
	changed := 0
	removed := 0

	for i := 0; i < keepFrom; i++ {
		msg := out[i]
		// Старые вызовы: тела аргументов → маркер.
		if strings.EqualFold(msg.Role, "assistant") && len(msg.ToolCalls) > 0 {
			calls, saved := compactToolCallsR838(msg.ToolCalls)
			if saved > 0 {
				msg.ToolCalls = calls
				out[i] = msg
				changed++
				removed += saved
			}
			continue
		}
		// Старые результаты инструментов: оставить начало.
		if strings.EqualFold(msg.Role, "tool") && len(msg.Content) > historyCompactToolResultR838 {
			orig := len(msg.Content)
			head := msg.Content[:historyCompactToolHeadR838]
			msg.Content = head + fmt.Sprintf("\n\n[…вывод инструмента сокращён: %d символов из %d; при необходимости получи его заново]",
				orig-historyCompactToolHeadR838, orig)
			out[i] = msg
			changed++
			removed += orig - len(msg.Content)
		}
	}

	if changed == 0 {
		return msgs
	}
	logger.Get().Infow("R838: тела старых вызовов и результаты инструментов сжаты",
		"model", modelName, "messages_changed", changed, "bytes_removed", removed,
		"keep_last_calls", historyCompactKeepTurnsR838,
		"why", "каждый ход префиллит историю: тела файлов уже на диске у клиента")
	return out
}

// compactToolCallsR838 — сжать длинные строковые аргументы вызовов.
// Возвращает (вызовы, сколько байт сэкономлено).
func compactToolCallsR838(calls []ollamaToolCall) ([]ollamaToolCall, int) {
	out := make([]ollamaToolCall, len(calls))
	copy(out, calls)
	saved := 0
	for ci := range out {
		raw := out[ci].Function.Arguments
		if len(raw) == 0 {
			continue
		}
		var parsed interface{}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			continue
		}
		inner := parsed
		// OpenAI-форма: arguments — строка с JSON внутри.
		if s, ok := parsed.(string); ok {
			var obj interface{}
			if json.Unmarshal([]byte(s), &obj) != nil {
				continue
			}
			inner = obj
		}
		changed := compactArgsValueR838(inner, 0, &saved)
		if !changed {
			continue
		}
		var marshaled []byte
		var err error
		if _, isString := parsed.(string); isString {
			innerJSON, jerr := json.Marshal(inner)
			if jerr != nil {
				continue
			}
			marshaled, err = json.Marshal(string(innerJSON))
		} else {
			marshaled, err = json.Marshal(inner)
		}
		if err != nil {
			continue
		}
		out[ci].Function.Arguments = marshaled
	}
	return out, saved
}

// compactArgsValueR838 — рекурсивно заменить большие строки маркером.
// Возвращает true, если что-то заменено.
func compactArgsValueR838(v interface{}, depth int, saved *int) bool {
	if depth > 6 {
		return false
	}
	changed := false
	switch t := v.(type) {
	case map[string]interface{}:
		for k, item := range t {
			if s, ok := item.(string); ok && len(s) > historyCompactMinBodyR838 {
				// Якорь (путь/имя) остаётся как есть — это отдельный ключ, его не
				// трогаем; тело заменяем маркером.
				if isAnchorKeyR838(k) {
					continue
				}
				t[k] = fmt.Sprintf("[…тело вырезано при сжатии истории: %d символов; файл на диске у клиента — при необходимости прочитай его инструментом]",
					len(s))
				*saved += len(s) - len(t[k].(string))
				changed = true
				continue
			}
			if compactArgsValueR838(item, depth+1, saved) {
				changed = true
			}
		}
	case []interface{}:
		for i, item := range t {
			if s, ok := item.(string); ok && len(s) > historyCompactMinBodyR838 {
				t[i] = fmt.Sprintf("[…тело вырезано при сжатии истории: %d символов]", len(s))
				*saved += len(s) - len(t[i].(string))
				changed = true
				continue
			}
			if compactArgsValueR838(item, depth+1, saved) {
				changed = true
			}
		}
	}
	return changed
}

// isAnchorKeyR838 — ключи-«якоря», которые обязаны остаться: по ним модель
// понимает, о каком файле речь (path, file_path, query и т.п.).
func isAnchorKeyR838(key string) bool {
	switch strings.ToLower(key) {
	case "path", "file_path", "filepath", "filename", "name", "url", "query", "command", "commands":
		return true
	}
	return false
}
