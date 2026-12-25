// history_compact.go — R838 (2026-12-03): сжатие СТАРЫХ тел вызовов и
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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

const (
	// historyCompactMinBodyR838 — с какой длины тело аргумента считается большим.
	//
	// R864: порог К (сколько последних вызовов не трогать) и пороги усечения
	// РЕЗУЛЬТАТОВ инструментов удалены вместе с самим усечением. Результат,
	// который модель уже наблюдала, больше не вырезается: именно он заставлял её
	// повторять чтения и команды («логические повторы» в живом архиве A10).
	// Компакция теперь применяется только к закрытым ходам — до последнего
	// пользовательского сообщения (см. historyCompactR838).
	historyCompactMinBodyR838 = 1200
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
	if currentConfig != nil && currentConfig.HistoryCompact != nil {
		switch strings.ToLower(strings.TrimSpace(*currentConfig.HistoryCompact)) {
		case "on", "off":
			return strings.ToLower(strings.TrimSpace(*currentConfig.HistoryCompact))
		default:
			return "auto"
		}
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_HISTORY_COMPACT"))) {
	case "on", "1", "true", "yes", "enabled":
		return "on"
	case "off", "0", "false", "no", "disabled":
		return "off"
	}
	return "auto"
}

// prefixStateForcedR860 — оператор включил полный снимок состояния с первого
// хода (CPPWORKER_PREFIX_STATE=1/force/always).
//
// R861: в этом режиме auto-сжатие истории ОБЯЗАНО молчать. Снимок R860
// восстанавливается только при точном совпадении префикса; сжатие меняет
// старую часть промпта на каждом ходу, поэтому снимок никогда не совпадает, а
// auto-режим R839 по наблюдению «частичный откат не удался» продолжает сжимать
// историю — замкнутый круг. Живой архив A10 2026-12-07: R838 срабатывал каждый
// ход, prefix-снимок не давал ни одного hit, первый токен 140-250 с.
func prefixStateForcedR860() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_PREFIX_STATE"))) {
	case "1", "true", "yes", "on", "force", "always":
		return true
	default:
		return false
	}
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
	// R861: явный force-снимок R860 приоритетнее auto-сжатия: иначе сжатие
	// гарантированно ломает точный префикс, ради которого снимок и включён.
	if prefixStateForcedR860() {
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
//
// R864 (2026-12-08): СЖАТИЕ ТОЛЬКО МЕЖДУ ПОЛЬЗОВАТЕЛЬСКИМИ ХОДАМИ.
//
// ЖИВОЙ АРХИВ A10: за одну сессию R838 срабатывал 98 раз и удалял 10.58 МБ
// истории, причём внутри активной агентской цепочки. Старые результаты
// инструментов заменялись на «получи заново» — модель честно повторяла те же
// чтения файлов и команды, и это выглядело как «логические повторы в ответах».
// Дополнительно каждый ход менял середину промпта, поэтому переиспользование
// префикса было невозможно в принципе.
//
// НОВОЕ ПРАВИЛО. Граница — индекс ПОСЛЕДНЕГО пользовательского сообщения:
// всё, что после него (текущая агентская цепочка), не трогаем вообще. Старые
// результаты инструментов не усекаем: модель имеет право видеть то, что уже
// наблюдала, — иначе она повторяет работу. Тела аргументов (то, что модель
// сама отправляла) сжимаем в стабильный дайджест БЕЗ приглашения «перечитай»:
// дайджест зависит только от исходной строки, поэтому между ходами не меняется
// и префикс остаётся стабильным.
func historyCompactR838(msgs []chatMessage, modelName string) []chatMessage {
	if !historyCompactEnabledForR838(modelName) || len(msgs) == 0 {
		return msgs
	}
	// keepFrom — граница текущего пользовательского хода. Если пользовательских
	// сообщений нет (продолжение цепочки после system) — компакция запрещена:
	// непонятно, что модель считает свежим, и ошибка дороже экономии.
	keepFrom := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if strings.EqualFold(msgs[i].Role, "user") {
			keepFrom = i
			break
		}
	}
	if keepFrom <= 0 {
		return msgs
	}

	out := make([]chatMessage, len(msgs))
	copy(out, msgs)
	changed := 0
	removed := 0

	for i := 0; i < keepFrom; i++ {
		msg := out[i]
		// Только тела аргументов СТАРЫХ (закрытых) вызовов ассистента.
		// Результаты инструментов не трогаем ни при каких условиях: «сокращённый
		// вывод» заставляет модель перечитывать его заново.
		if strings.EqualFold(msg.Role, "assistant") && len(msg.ToolCalls) > 0 {
			calls, saved := compactToolCallsR838(msg.ToolCalls)
			if saved > 0 {
				msg.ToolCalls = calls
				out[i] = msg
				changed++
				removed += saved
			}
		}
	}

	if changed == 0 {
		return msgs
	}
	logger.Get().Infow("R838: тела закрытых вызовов сжаты до стабильного дайджеста",
		"model", modelName, "messages_changed", changed, "bytes_removed", removed,
		"boundary", "last_user_turn", "tool_results", "kept_verbatim",
		"why", "R864: результат инструмента не вырезаем — иначе модель повторяет чтения; тела аргументов заменяются стабильным дайджестом без «получи заново»")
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
				t[k] = stableBodyDigestR866(s)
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
				t[i] = stableBodyDigestR866(s)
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

// stableBodyDigestR866 — стабильное представление вырезанного тела аргумента.
//
// Почему не «прочитай файл заново» (R838-редакция): такая подсказка прямо
// провоцировала повторные чтения и команды — модель видела «тела нет, получи
// заново» и повторяла шаг. Дайджест сообщает только, что тело было и сколько
// в нём было: хеш даёт стабильную идентичность (тот же вход — та же строка),
// поэтому промпт между ходами не меняется.
func stableBodyDigestR866(body string) string {
	sum := sha256.Sum256([]byte(body))
	return fmt.Sprintf("[тело аргумента было передано инструменту: %d символов, sha256=%x]", len(body), sum[:4])
}
