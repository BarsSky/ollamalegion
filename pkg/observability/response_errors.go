// response_errors.go — R873 (2026-12-11): КАЖДЫЙ ОТВЕТ-ОШИБКА, ОТДАННЫЙ КЛИЕНТУ,
// логируется вместе с запросом, который его вызвал.
//
// ЗАЧЕМ. Живой симптом (Cline, после долгой работы): «text part … not found» и
// оборванный стрим. В логах было не видно, КТО именно отдал клиенту ответ:
// балансер или воркер, на каком маршруте, с каким request_id и каким телом.
// Без этого причину приходится искать по косвенным строкам, а «добавить метку,
// когда случай повторится» — стратегия по мере возникновения, которая уже
// стоила нескольких раундов.
//
// РЕШЕНИЕ. Одна обёртка http.Handler на КАЖДОМ звене (воркер и балансер):
// она запоминает статус и тело ответа и, если статус >= 400, отдаёт запись
// логгеру звена. Так покрываются ВСЕ обработчики сразу, включая будущие, и у
// каждой ошибки есть: request_id (X-Request-Id), путь, статус, тело (snippet),
// кто инициировал (балансер/прямой клиент), время и звено (source=worker|balancer).
//
// ВАЖНО про SSE/стрим: обёртка обязана сохранять http.Flusher и Unwrap (для
// http.NewResponseController), иначе стриминг ломается. Тело пишется в буфер
// только когда статус >= 400; у успешных стримов память не растёт.
package observability

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"net/http"
	"strings"
)

// errorBodyCaptureLimit — сколько байт тела ошибки сохраняем в лог.
const errorBodyCaptureLimit = 1024

// errorSnippetLimit — сколько символов тела попадает в одну строку лога.
const errorSnippetLimit = 400

// ResponseErrorRecord — один ответ-ошибка, отданный клиенту.
type ResponseErrorRecord struct {
	// Status — HTTP-код ответа (>= 400).
	Status int
	// BodySnippet — начало тела ответа (только для ошибок), в одну строку.
	BodySnippet string
	// Route — шаблон маршрута, если mux его сообщил (r.Pattern), иначе "".
	Route string
	// Headers — снимок заголовков ответа на момент записи (для корреляции:
	// X-Upstream-Request-Id, Retry-After и т.п.).
	Headers http.Header
}

// ErrorResponseLogger вызывается для каждого ответа со статусом >= 400.
//
// Реализация обязана быть быстрой и не блокировать запись клиенту: это
// диагностика, а не путь управления.
type ErrorResponseLogger func(r *http.Request, rec ResponseErrorRecord)

// errorResponseRecorder запоминает статус и (для ошибок) начало тела.
type errorResponseRecorder struct {
	http.ResponseWriter
	status  int
	body    bytes.Buffer
	capture bool
}

func (e *errorResponseRecorder) WriteHeader(code int) {
	if e.status == 0 {
		e.status = code
		// Тело ошибки сохраняем только для ошибочных статусов: у SSE-стрима
		// тело — это вся генерация, держать её в памяти нельзя.
		e.capture = code >= 400
	}
	e.ResponseWriter.WriteHeader(code)
}

func (e *errorResponseRecorder) Write(p []byte) (int, error) {
	if e.status == 0 {
		e.status = http.StatusOK
	}
	if e.capture && e.body.Len() < errorBodyCaptureLimit {
		remain := errorBodyCaptureLimit - e.body.Len()
		if len(p) > remain {
			e.body.Write(p[:remain])
		} else {
			e.body.Write(p)
		}
	}
	return e.ResponseWriter.Write(p)
}

// Flush — обязательная часть контракта: SSE-стрим вызывает Flush на каждом
// кадре. Без этого метода обёртка скрыла бы http.Flusher и ответы буферизовались
// бы до конца генерации.
func (e *errorResponseRecorder) Flush() {
	if f, ok := e.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap — для http.NewResponseController (таймауты/сброс) в Go 1.20+.
func (e *errorResponseRecorder) Unwrap() http.ResponseWriter {
	return e.ResponseWriter
}

// errorResponseRecorderHijack — вариант с сохранением http.Hijacker.
//
// ЗАЧЕМ. Балансер выбирает «hijacked» путь стрима, только если ResponseWriter
// реализует http.Hijacker (proxy_request.go, preflight_stream_dialog.go). Обёртка
// без этого метода молча переключила бы ВСЕ стримы на fallback-путь — это
// изменение поведения ради логов, которого быть не должно.
type errorResponseRecorderHijack struct {
	errorResponseRecorder
}

// Hijack — проброс к нижележащему writer'у.
func (e *errorResponseRecorderHijack) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := e.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("observability: underlying ResponseWriter is not http.Hijacker")
	}
	return h.Hijack()
}

// ErrorResponseMiddleware оборачивает next и сообщает о каждом ошибочном ответе.
//
// Порядок в цепочке: ПОСЛЕ RequestIDMiddleware (нужен request_id в контексте) и
// ДО loggingMiddleware — так запись содержит и request_id, и итоговый статус.
func ErrorResponseMiddleware(next http.Handler, logf ErrorResponseLogger) http.Handler {
	if logf == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rec *errorResponseRecorder
		var wrapped http.ResponseWriter
		if _, ok := w.(http.Hijacker); ok {
			hijack := &errorResponseRecorderHijack{errorResponseRecorder{ResponseWriter: w}}
			rec = &hijack.errorResponseRecorder
			wrapped = hijack
		} else {
			rec = &errorResponseRecorder{ResponseWriter: w}
			wrapped = rec
		}
		next.ServeHTTP(wrapped, r)
		status := rec.status
		if status == 0 {
			// Handler ничего не написал — для клиента это 200 без тела.
			return
		}
		if status < 400 {
			return
		}
		logf(r, ResponseErrorRecord{
			Status:      status,
			BodySnippet: oneLineSnippet(rec.body.String()),
			Route:       routePattern(r),
			Headers:     rec.Header().Clone(),
		})
	})
}

// routePattern — шаблон маршрута, который записал ServeMux (Go 1.23+).
func routePattern(r *http.Request) string {
	if r == nil {
		return ""
	}
	return r.Pattern
}

// oneLineSnippet — тело ошибки в одну строку, без управляющих символов.
func oneLineSnippet(body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(body))
	prevSpace := false
	for _, r := range body {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
		case r < 0x20:
			// прочие управляющие символы не логируем
		default:
			b.WriteRune(r)
			prevSpace = false
		}
		if b.Len() >= errorSnippetLimit {
			break
		}
	}
	out := b.String()
	if len(out) > errorSnippetLimit {
		out = out[:errorSnippetLimit]
	}
	return out
}
