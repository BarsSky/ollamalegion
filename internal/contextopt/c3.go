package contextopt

// c3.go — C3: минимальные детекторы самостоятельного сжатия истории клиентом.
//
// Модуль не должен спорить с клиентом, который уже сжимает историю сам:
// это ломает его контекст и может приводить к потере важных фактов. Детекторы
// здесь консервативные и не содержат текста сообщений в плане/логах:
//   - заголовок X-Client-Compaction (обрабатывается интеграцией);
//   - сообщение-маркер в начале system/assistant;
//   - уменьшение числа сообщений между ходами (делает Store для сессии).
//
// Наш собственный маркер [context compacted by balancer ...] и шапка сводки
// [сжато балансером ...] не должны считаться клиентским сжатием.

import (
	"strings"
	"unicode"
)

// HistoryInfo — безопасная сводка об истории запроса (без текста).
type HistoryInfo struct {
	Messages int
	// ClientCompactionReason непуст, если в history найден клиентский маркер
	// сжатия. Сейчас возможное значение — "marker".
	ClientCompactionReason string
}

// InspectHistory разбирает chat-тело и возвращает только счётчик сообщений
// и признак клиентского маркера. Текст наружу не отдаётся.
func InspectHistory(body []byte) (HistoryInfo, error) {
	_, msgs, err := parseChatBody(body)
	if err != nil {
		return HistoryInfo{}, err
	}
	info := HistoryInfo{Messages: len(msgs)}
	for _, m := range msgs {
		if m.role != "system" && m.role != "assistant" {
			continue
		}
		if isClientCompactionMarker(m.content) {
			info.ClientCompactionReason = "marker"
			break
		}
	}
	return info, nil
}

// isClientCompactionMarker — начало сообщения похоже на собственный маркер
// клиентского сжатия. Требование «в начале» намеренно строгое: обычное
// упоминание слова summary в инструкции не должно выключать оптимизатор.
func isClientCompactionMarker(content string) bool {
	s := strings.TrimSpace(content)
	if s == "" {
		return false
	}
	if strings.Contains(s, CompactedMarker) {
		return false
	}
	lower := strings.ToLower(s)
	lower = strings.TrimLeftFunc(lower, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("#*>-_[(\"'`", r)
	})
	if lower == "" {
		return false
	}
	for _, prefix := range []string{
		"summary", "compressed", "compression", "compacted",
		"сводка", "сводка:",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// historyHasClientCompactionMarker — внутренняя проверка для PlanTrim/preview;
// возвращает причину ("" если маркера нет).
func historyHasClientCompactionMarker(msgs []trimMessage) string {
	for _, m := range msgs {
		if m.role != "system" && m.role != "assistant" {
			continue
		}
		if isClientCompactionMarker(m.content) {
			return "marker"
		}
	}
	return ""
}
