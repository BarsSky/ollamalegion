package unimate

// errors.go — ошибки с машинным кодом для карточки задания и статистики.

import (
	"context"
	"errors"
	"fmt"
)

// Error — ошибка сервиса с машинным кодом (Code() string). genjob сохраняет
// код в Job.ErrorCode, JobView отдаёт error: {code,message}.
type Error struct {
	CodeName string
	Message  string
	Status   int
	Hint     string
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.CodeName
}

// Code — реализация интерфейса, который читает genjob.Run.
func (e *Error) Code() string {
	if e == nil {
		return ""
	}
	return e.CodeName
}

func newError(code, message string) *Error {
	return &Error{CodeName: code, Message: message}
}

// EngineError — ошибка движка: кто, машинный код, текст и статус.
type EngineError struct {
	Engine  string
	CodeStr string
	Message string
}

func (e *EngineError) Error() string {
	if e == nil {
		return ""
	}
	switch {
	case e.Engine != "" && e.CodeStr != "":
		return fmt.Sprintf("движок %q: %s: %s", e.Engine, e.CodeStr, e.Message)
	case e.Engine != "":
		return fmt.Sprintf("движок %q: %s", e.Engine, e.Message)
	case e.CodeStr != "":
		return fmt.Sprintf("%s: %s", e.CodeStr, e.Message)
	}
	return e.Message
}

// Code — машинный код для genjob/Score.
func (e *EngineError) Code() string {
	if e == nil {
		return ""
	}
	return e.CodeStr
}

func newEngineError(engine, code, message string) *EngineError {
	return &EngineError{Engine: engine, CodeStr: code, Message: message}
}

// CodeOf — код ошибки для счётчиков. Свой код движка важнее контекста.
func CodeOf(err error) string {
	if err == nil {
		return ""
	}
	var engineErr *EngineError
	if errors.As(err, &engineErr) && engineErr.CodeStr != "" {
		return engineErr.CodeStr
	}
	var coded interface{ Code() string }
	if errors.As(err, &coded) && coded.Code() != "" {
		return coded.Code()
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "error"
}
