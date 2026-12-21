// turn_loop_guard.go — R898 (2026-12-13): предохранитель цикла по
// ПОЛНОЙ истории запроса, до reset/repair и до вызова модели.
//
// ЗАЧЕМ. R891 reset переписывал историю и после Cline compaction оставлял в
// промпте только последнюю пару read_files. Полная история Cline при этом
// содержала цикл A→B→A→B, но R776 видел только один вызов и не срабатывал.
// В результате задача тихо перечитывала файлы, а не двигалась.
//
// ПРАВИЛО. Анализируем исходные req.Messages:
//   - повторяющийся цикл периода 2..4 (минимум 2 полных цикла для read-only,
//     3 полных цикла для не-read-only периода 4);
//   - если весь цикл состоит только из read-only инструментов, это отдельный
//     явный признак «читаем одно и то же без правок»;
//   - consecutive identical calls are owned by R776, not R898 (R1064).
//
// Меняющийся результат (polling) циклом не считается: в подписи пары есть
// sha256 результата. Аргументы в трассу и в текст не попадают.
//
// МОДУЛЬНОСТЬ. CPPWORKER_LOOP_GUARD_MODE:
//
//	on (default)  — записать и вернуть guard-текст клиенту;
//	shadow        — записать в трассу, поведение не менять;
//	off/0/false   — не анализировать.
//
// Это НЕ terminal: история не переписывается, следующий ход с новыми
// аргументами/правкой проходит нормально.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

const (
	loopGuardOffR898    = "off"
	loopGuardShadowR898 = "shadow"
	loopGuardOnR898     = "on"

	loopGuardPeriodMaxR898         = 4
	loopGuardCycleMinR898          = 2
	loopGuardNonReadCycleMinCycles = 3
	loopGuardReadOnlyStreakR898    = 12
)

// loopGuardModeR898 — операторский выключатель. Пустое значение = on:
// full-history guard должен работать по умолчанию, как и R776.
func loopGuardModeR898() string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_LOOP_GUARD_MODE")))
	switch raw {
	case "off", "0", "false", "no":
		return loopGuardOffR898
	case loopGuardShadowR898:
		return loopGuardShadowR898
	default:
		return loopGuardOnR898
	}
}

// loopPairR898 — наблюдённая пара «вызов → tool-результат».
type loopPairR898 struct {
	ObsSig   string
	CallSig  string
	Name     string
	ReadOnly bool
}

// loopDecisionR898 — решение full-history guard.
type loopDecisionR898 struct {
	Trip      bool
	Reason    string
	Period    int
	Cycles    int
	Pairs     int
	Repeats   int
	ReadOnly  bool
	ToolNames string
}

func (d loopDecisionR898) fields() []interface{} {
	return []interface{}{
		"trip", d.Trip,
		"reason", d.Reason,
		"period", d.Period,
		"cycles", d.Cycles,
		"pairs", d.Pairs,
		"repeats", d.Repeats,
		"read_only", d.ReadOnly,
		"tool_names", d.ToolNames,
	}
}

// isReadOnlyToolR898 — инструменты, которые только читают/ищут. Имена
// нормализуются как в R859: Cline/Roo/общие варианты.
func isReadOnlyToolR898(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	if i := strings.LastIndexAny(n, "./\\"); i >= 0 {
		n = n[i+1:]
	}
	switch n {
	case "read_files", "read_file", "read_text", "read_file_content",
		"search_files", "search_codebase", "search_code", "grep", "file_search",
		"list_files", "list_directory", "find_files", "find_references",
		"get_file_content", "view_file", "open_file":
		return true
	}
	return false
}

// explicitReadOnlyHintR1090 — явная read-only capability из tool definition.
// Поддерживаем MCP-подобный annotations.readOnlyHint и прямое readOnlyHint,
// на уровне tool или function. Явный false — тоже metadata: он запрещает
// name-fallback и делает инструмент не-read-only.
func explicitReadOnlyHintR1090(t openAITool) (bool, bool) {
	if t.ReadOnlyHint != nil {
		return *t.ReadOnlyHint, true
	}
	if v, ok := t.Annotations["readOnlyHint"].(bool); ok {
		return v, true
	}
	if t.Function.ReadOnlyHint != nil {
		return *t.Function.ReadOnlyHint, true
	}
	if v, ok := t.Function.Annotations["readOnlyHint"].(bool); ok {
		return v, true
	}
	return false, false
}

// readOnlyHintsR1090 — карта имя→явный readOnlyHint из tools[] текущего
// запроса. Отсутствие имени означает «metadata не задана»; для него R898
// сохраняет name-fallback. Наличие false — явный запрет read-only.
func readOnlyHintsR1090(tools []openAITool) map[string]bool {
	out := make(map[string]bool)
	for _, t := range tools {
		name := strings.TrimSpace(t.Function.Name)
		if name == "" {
			continue
		}
		if hint, ok := explicitReadOnlyHintR1090(t); ok {
			out[name] = hint
		}
	}
	return out
}

// isReadOnlyToolR1090 — metadata-first read-only классификатор с name-fallback
// для клиентов, которые не присылают capability (D-L1-5, решение пользователя).
func isReadOnlyToolR1090(name string, hints map[string]bool) bool {
	if v, ok := hints[strings.TrimSpace(name)]; ok {
		return v
	}
	return isReadOnlyToolR898(name)
}

// observedPairsR898 — пары в порядке появления. Логика соответствует
// analyzeHistoryR889: assistant.tool_calls → следующий tool-результат.
// Один assistant с несколькими вызовами даёт несколько пар; результат
// используется один и тот же (как его видит модель), это не мешает циклу.
func observedPairsR898(msgs []chatMessage, readOnlyHints ...map[string]bool) []loopPairR898 {
	var hints map[string]bool
	if len(readOnlyHints) > 0 {
		hints = readOnlyHints[0]
	}
	out := make([]loopPairR898, 0, len(msgs)/2)
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if !strings.EqualFold(strings.TrimSpace(m.Role), "assistant") || len(m.ToolCalls) == 0 {
			continue
		}
		j := i + 1
		for _, tc := range m.ToolCalls {
			for j < len(msgs) {
				role := strings.ToLower(strings.TrimSpace(msgs[j].Role))
				if role == "tool" {
					break
				}
				if role == "assistant" {
					j = len(msgs)
					break
				}
				j++
			}
			if j >= len(msgs) {
				break
			}
			callSig := toolCallSignatureR776(tc.Function.Name, tc.Function.Arguments)
			resSum := sha256.Sum256([]byte(msgs[j].Content))
			out = append(out, loopPairR898{
				ObsSig:   callSig + "|" + hex.EncodeToString(resSum[:8]),
				CallSig:  callSig,
				Name:     strings.TrimSpace(tc.Function.Name),
				ReadOnly: isReadOnlyToolR1090(tc.Function.Name, hints),
			})
			j++
		}
	}
	return out
}

// detectLoopR898 — полный-history детектор. Консервативен:
//   - consecutive exact pair — только >=3 (как R776);
//   - цикл периода 2..3 — только 2 полных цикла;
//   - read-only цикл взят отдельно, чтобы не ловить нормальное чередование
//     editor/read_files/commands как «цикл» без изменения результатов.
func detectLoopR898(msgs []chatMessage, readOnlyHints ...map[string]bool) loopDecisionR898 {
	pairs := observedPairsR898(msgs, readOnlyHints...)
	d := loopDecisionR898{Pairs: len(pairs)}
	if len(pairs) == 0 {
		return d
	}

	// 0) Длинная серия только read-only вызовов без единой правки. Результаты
	// могут меняться (Cline отдаёт [outdated]/обновлённые файлы), но 12 чтений
	// подряд без editor/run/записи — это уже не исследование, а перечитывание.
	// Живой случай 2026-12-13: 20 read_files подряд, ни одной правки.
	streak := 0
	for i := len(pairs) - 1; i >= 0 && pairs[i].ReadOnly; i-- {
		streak++
	}
	if streak >= loopGuardReadOnlyStreakR898 {
		d.Trip = true
		d.Reason = "read_only_streak"
		d.Period = 0
		d.Cycles = 0
		d.Repeats = streak
		d.ReadOnly = true
		d.ToolNames = pairToolNamesR898(pairs[len(pairs)-streak:])
		return d
	}

	// R1064: consecutive identical calls are owned by R776 (delivery guard).
	// R898 is now only the full-history cycle/read-only guard; it no longer
	// duplicates R776's delivery threshold.

	// Хвостовой цикл периода 2..4. Сравниваем последние p*k пар, требуя
	// одинаковые результаты во всех циклах. Для периода 2..3 оставляем старое
	// ограничение read-only (иначе легко принять нормальное чередование
	// инструментов за loop). Живой Cline 2026-12-20 показал точный 4-шаговый
	// цикл run_commands/run_commands/read_files/run_commands с одинаковыми
	// результатами; для p=4 допускаем и не-read-only, но требуем 3 полных цикла.
	for p := 2; p <= loopGuardPeriodMaxR898; p++ {
		k := loopGuardCycleMinR898
		if p >= 4 {
			k = loopGuardNonReadCycleMinCycles
		}
		need := p * k
		if len(pairs) < need {
			continue
		}
		start := len(pairs) - need
		ok := true
		for i := 0; i < need; i++ {
			if pairs[start+i].ObsSig != pairs[start+(i%p)].ObsSig {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		readOnly := true
		for i := start; i < len(pairs); i++ {
			if !pairs[i].ReadOnly {
				readOnly = false
				break
			}
		}
		if p <= 3 && !readOnly {
			continue
		}
		d.Trip = true
		if readOnly {
			d.Reason = "read_only_cycle"
		} else {
			d.Reason = "exact_cycle"
		}
		d.Period = p
		d.Cycles = k
		d.Repeats = need / p
		d.ReadOnly = readOnly
		d.ToolNames = pairToolNamesR898(pairs[start:])
		return d
	}
	return d
}

func pairToolNamesR898(pairs []loopPairR898) string {
	seen := map[string]bool{}
	var names []string
	for _, p := range pairs {
		n := strings.TrimSpace(p.Name)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		names = append(names, n)
	}
	return strings.Join(names, ",")
}

// loopGuardMessageR898 — обычный текст, не tool_call. Клиент видит причину,
// задача не помечается terminal и может продолжиться с новыми аргументами.
const loopGuardMessageR898 = "Похоже на цикл инструментов: слишком много однотипных вызовов без прогресса. " +
	"Мост не отправлял этот запрос модели. Измени аргументы/выбери другой инструмент или перейди к правке файлов; " +
	"не повторяй те же чтения."

// writeLoopGuardR898 — текстовый кадр без tool_calls, как у terminal, но без
// terminal-состояния. Cline получает обычный ответ модели.
func writeLoopGuardR898(w http.ResponseWriter, r *http.Request, req chatRequest) {
	createdAt := time.Now().UTC().Format(time.RFC3339)
	chunk := map[string]interface{}{
		"model":      req.Model,
		"created_at": createdAt,
		"message": map[string]string{
			"role":    "assistant",
			"content": loopGuardMessageR898,
		},
		"done":        true,
		"done_reason": "stop",
	}
	data, _ := json.Marshal(chunk)
	ct := "application/json"
	if req.Stream {
		ct = "application/x-ndjson"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(data, '\n'))
	if req.Stream {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// logLoopGuardR898 — только структурные поля, без текста клиента/аргументов.
func logLoopGuardR898(requestID string, d loopDecisionR898, mode, action string) {
	logger.Get().Warnw("R898: full-history loop guard",
		"request_id", requestID, "mode", mode, "action", action,
		"reason", d.Reason, "period", d.Period, "cycles", d.Cycles,
		"pairs", d.Pairs, "read_only", d.ReadOnly, "tool_names", d.ToolNames)
}
