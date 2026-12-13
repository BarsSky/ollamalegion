// tool_call_ids_r891.go — R891 (2026-12-12): уникальные tool_call ID на ходу.
//
// ЖИВОЙ ЗАПРОС Cline: все вызовы run_commands имели id="call_run_commands".
// Для модели это повторяющиеся «части» одного и того же вызова; Qwen Code
// отдельно защищает duplicate provider tool-call ids (см. PR #9436): ID могут
// быть уникальны только внутри одного ответа и повторяться в следующих раундах.
// Мы делаем новые ID уникальными относительно уже присланной истории, не
// переписывая прошлые сообщения.
package main

import (
	"fmt"
	"strings"
	"sync/atomic"
)

var toolCallIDSeqR891 atomic.Uint64

// ensureUniqueToolCallIDsR891 — если новый ID уже встречался в истории или
// продублирован в этом ответе, выдать уникальный call_<tool>_<seq>.
func ensureUniqueToolCallIDsR891(calls []openAIToolCall, history []chatMessage) {
	if len(calls) == 0 {
		return
	}
	used := make(map[string]bool, len(history)*2)
	for _, m := range history {
		if id := strings.TrimSpace(m.ToolCallID); id != "" {
			used[id] = true
		}
		for _, tc := range m.ToolCalls {
			if id := strings.TrimSpace(tc.ID); id != "" {
				used[id] = true
			}
		}
	}
	for i := range calls {
		id := strings.TrimSpace(calls[i].ID)
		if id != "" && !used[id] {
			used[id] = true
			calls[i].ID = id
			continue
		}
		base := strings.TrimSpace(calls[i].Function.Name)
		if base == "" {
			base = "tool"
		}
		// Чистим имя для ID: OpenAI-клиенты ожидают call_xxx, без пробелов.
		var b strings.Builder
		for _, r := range base {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
				b.WriteRune(r)
			}
		}
		if b.Len() == 0 {
			b.WriteString("tool")
		}
		for {
			seq := toolCallIDSeqR891.Add(1)
			newID := fmt.Sprintf("call_%s_%d", b.String(), seq)
			if !used[newID] {
				used[newID] = true
				calls[i].ID = newID
				break
			}
		}
	}
}
