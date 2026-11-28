package mediaengine

// errors.go — R-Media (2026-11-27): ошибки движка с МАШИННЫМ кодом.
//
// ЗАЧЕМ. Клиенту нужен текст, а метрикам — код: «доля отказов по кодам» по
// свободному тексту не считается. До этой правки адаптер складывал и то и другое
// в fmt.Errorf, поэтому единственным машинным следом отказа оставалась строка в
// карточке задания.
//
// ЧТО СОХРАНЕНО. Текст ошибки — прежний байт в байт («движок "x": code: message»):
// на него опираются сквозные проверки и привычные сообщения в карточке задания.
// Тип добавляет только структуру.

import (
	"context"
	"errors"
	"fmt"
)

// EngineError — ошибка движка: кто, машинный код, человеческий текст.
type EngineError struct {
	Engine  string
	Code    string
	Message string
}

// Error — прежний формат сообщений, к которому привыкли тесты и оператор.
func (e *EngineError) Error() string {
	if e == nil {
		return ""
	}
	switch {
	case e.Engine != "" && e.Code != "":
		return fmt.Sprintf("движок %q: %s: %s", e.Engine, e.Code, e.Message)
	case e.Engine != "":
		return fmt.Sprintf("движок %q: %s", e.Engine, e.Message)
	case e.Code != "":
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

// newEngineError — конструктор (код может быть пустым: тогда это «просто текст»).
func newEngineError(engine, code, message string) *EngineError {
	return &EngineError{Engine: engine, Code: code, Message: message}
}

// CodeOf — машинный код ошибки для счётчиков.
//
// Порядок: свой код движка → отмена/таймаут контекста → «error». Отдельные коды
// у canceled/timeout важны: это не отказ движка, и мешать их с «cuda_oom» в одной
// колонке значило бы показывать оператору виноватого движок.
func CodeOf(err error) string {
	if err == nil {
		return ""
	}
	var engineErr *EngineError
	if errors.As(err, &engineErr) && engineErr.Code != "" {
		return engineErr.Code
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "error"
}
