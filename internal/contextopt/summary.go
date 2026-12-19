package contextopt

// summary.go — C2: детерминированные помощники для сводки и её безопасной
// вставки в запрос. Здесь нет вызовов модели: сама сводка выполняется
// балансером асинхронно и кладётся в память сессии (sessions.go).
//
// ВАЖНО: cppworker не переносит ДВА system-сообщения (живой дефект R914).
// Поэтому и маркер, и сводка дописываются в существующий system; отдельный
// system создаётся только если его не было вовсе.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// SummaryHeader возвращает обязательную шапку сводки по §2.4 плана.
func SummaryHeader(messagesDropped, toolOutputsTrimmed int) string {
	return fmt.Sprintf("[сжато балансером: %d сообщений, вычищено %d; полная история у клиента]",
		messagesDropped, toolOutputsTrimmed)
}

// SummaryBudgetTokens — бюджет сводки по §2.5: keepRelevancePct от исходного
// куска. Это верхняя граница max_tokens для исполнителя; модель не обязана
// выбирать весь бюджет. 100% запрещено валидацией конфигурации.
func SummaryBudgetTokens(sourceTokens, keepRelevancePct int) int {
	if sourceTokens <= 0 || keepRelevancePct <= 0 {
		return 0
	}
	if keepRelevancePct > 100 {
		keepRelevancePct = 100
	}
	n := sourceTokens * keepRelevancePct / 100
	if n < 1 {
		n = 1
	}
	return n
}

// HashMessages — стабильный короткий хеш набора сообщений (для привязки
// сводки к выброшенному префиксу). Текст наружу не отдаётся.
func HashMessages(msgs []json.RawMessage) string {
	h := sha256.New()
	for _, m := range msgs {
		// JSON-пробелы и форматирование не должны инвалидировать сводку:
		// хешируем компактную форму сообщения (порядок ключей сохраняем).
		var compact bytes.Buffer
		if err := json.Compact(&compact, m); err == nil {
			m = compact.Bytes()
		}
		_, _ = fmt.Fprintf(h, "%d:", len(m))
		_, _ = h.Write(m)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// TurnID — отпечаток последнего пользовательского хода. Используется только
// для сброса maxCompactionsPerTurn при новом ходе, не для идентичности сессии.
func TurnID(body []byte) string {
	_, msgs, err := parseChatBody(body)
	if err != nil {
		return ""
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].role != "user" {
			continue
		}
		h := sha256.Sum256(msgs[i].raw)
		return hex.EncodeToString(h[:])[:16]
	}
	return ""
}

// InjectSystemText дописывает text в существующее system-сообщение (или
// создаёт одно system, если его не было). Второй system не создаётся — иначе
// cppworker падает. Возвращает исходное тело и false, если вставить не удалось.
func InjectSystemText(body []byte, text string) ([]byte, bool) {
	text = strings.TrimSpace(text)
	if len(body) == 0 || text == "" {
		return body, false
	}
	top, msgs, err := parseChatBody(body)
	if err != nil || len(msgs) == 0 {
		return body, false
	}
	for i := range msgs {
		if msgs[i].role != "system" {
			continue
		}
		updated, ok := appendTextToMessage(msgs[i].raw, text)
		if !ok {
			return body, false
		}
		msgs[i] = updated
		out, err := marshalChatBody(top, msgs)
		if err != nil {
			return body, false
		}
		return out, true
	}
	raw, err := json.Marshal(map[string]string{"role": "system", "content": text})
	if err != nil {
		return body, false
	}
	msgs = append([]trimMessage{parseTrimMessage(raw)}, msgs...)
	out, err := marshalChatBody(top, msgs)
	if err != nil {
		return body, false
	}
	return out, true
}
