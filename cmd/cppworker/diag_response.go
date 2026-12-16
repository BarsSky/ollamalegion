// diag_response.go — R873 (2026-12-11): ответ-ошибка клиенту виден в логе
// вместе с ТЕМ, КТО его отдал (файл:строка обработчика) и инициатором.
//
// ЗАЧЕМ. Живой случай: Cline после долгой работы получил «text part … not found»
// и оборванный стрим; в логах не было видно, какая именно ветка воркера отдала
// клиенту ошибочный ответ. Искать причину по косвенным строкам — долго, а
// добавлять метку «когда повторится» — слишком дорого (решение владельца:
// покрыть сразу все места, где ответ уходит клиенту).
//
// ДВА УРОВНЯ.
//  1. observability.ErrorResponseMiddleware (router.go) — покрывает ВСЕ
//     обработчики: request_id, метод, путь, статус, тело, инициатор, время.
//  2. logErrorResponseSourceR873 из writeJSON — точное место в коде, которое
//     сформировало ответ (первые три кадра стека вне служебных функций).
package main

import (
	"net/http"
	"runtime"
	"strconv"
	"strings"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/observability"
	"ollama-loadbalancer/pkg/redact"
)

// diagBodyLimitR873 — сколько символов тела ответа-ошибки писать в лог.
const diagBodyLimitR873 = 400

// logResponseErrorR873 — «ответ-ошибка отдан клиенту» на уровне обработчика.
//
// Вызывается из observability.ErrorResponseMiddleware для каждого статуса >= 400.
// Поля намеренно совпадают с балансерным логом (source=balancer), чтобы запись
// одного хода можно было склеить по request_id.
func logResponseErrorR873(r *http.Request, rec observability.ResponseErrorRecord) {
	log := logger.Get()
	if log == nil || r == nil {
		return
	}
	ctx := r.Context()
	log.Errorw("client_error_emitted: ответ-ошибка отдан клиенту (source=cppworker)",
		"request_id", observability.RequestIDFromContext(ctx),
		"method", r.Method,
		"path", r.URL.Path,
		"route", rec.Route,
		"status", rec.Status,
		"model", diagModelR873(r),
		"initiator", diagInitiatorR873(r),
		"remote", r.RemoteAddr,
		"user_agent", diagTruncR873(r.UserAgent(), 80),
		"elapsed_ms", observability.ElapsedSinceStart(ctx).Milliseconds(),
		// R761: по умолчанию в лог уходит длина и отпечаток; текст тела - только
		// при явном LB_ALLOW_SENSITIVE_LOG_TEXT=1 (redact.Preview).
		"body", redact.Preview(rec.BodySnippet, diagBodyLimitR873),
		"hint", "source=cppworker: ошибку отдал воркер; тот же request_id ищите в логе балансера")
}

// logErrorResponseSourceR873 — точное место в коде, сформировавшее ответ-ошибку.
//
// Вызывается из writeJSON. Стек пропускается через служебные кадры (writeJSON,
// writeError, logErrorResponseSourceR873), чтобы «source» был обработчиком, а не
// utils.go. Три кадра — достаточно, чтобы увидеть и обработчик, и его обёртку.
func logErrorResponseSourceR873(status int, body []byte) {
	if status < http.StatusBadRequest {
		return
	}
	log := logger.Get()
	if log == nil {
		return
	}
	log.Infow("error_response_source: кто отдал ответ-ошибку",
		"status", status,
		"source", diagCallSitesR873(3),
		"body", redact.Preview(oneLineR873(string(body)), diagBodyLimitR873),
		"origin", "cppworker writeJSON",
		"hint", "цепочка вызовов от обработчика к writeJSON; request_id — в строке client_error_emitted")
}

// diagCallSitesR873 — первые n кадров стека, кроме служебных функций воркера.
func diagCallSitesR873(n int) string {
	pcs := make([]uintptr, 16)
	got := runtime.Callers(1, pcs)
	frames := runtime.CallersFrames(pcs[:got])
	sites := make([]string, 0, n)
	for {
		fr, more := frames.Next()
		if !diagSkipFrameR873(fr.Function) {
			sites = append(sites, diagFnNameR873(fr.Function)+"@"+diagShortFileR873(fr.File)+":"+strconv.Itoa(fr.Line))
			if len(sites) >= n {
				break
			}
		}
		if !more {
			break
		}
	}
	if len(sites) == 0 {
		return "unknown"
	}
	return strings.Join(sites, " <- ")
}

func diagSkipFrameR873(fn string) bool {
	switch {
	case strings.Contains(fn, "logErrorResponseSourceR873"):
		return true
	case strings.HasSuffix(fn, ".writeJSON"), strings.HasSuffix(fn, ".writeError"):
		return true
	case strings.HasSuffix(fn, ".ServeHTTP"), strings.Contains(fn, "net/http"):
		return true
	case strings.Contains(fn, "runtime."):
		return true
	}
	return false
}

func diagFnNameR873(fn string) string {
	if i := strings.LastIndex(fn, "/"); i >= 0 {
		fn = fn[i+1:]
	}
	return fn
}

func diagShortFileR873(file string) string {
	if i := strings.LastIndexAny(file, `/\`); i >= 0 {
		return file[i+1:]
	}
	return file
}

// diagInitiatorR873 — кто инициировал запрос с точки зрения воркера.
func diagInitiatorR873(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	if strings.TrimSpace(r.Header.Get("X-Real-IP")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != "" {
		return "balancer"
	}
	if strings.TrimSpace(r.Header.Get("X-Balancer-Id")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Balancer-Request")) != "" {
		return "balancer"
	}
	return "direct"
}

// diagModelR873 — модель из запроса (query/header), если её видно без чтения тела.
func diagModelR873(r *http.Request) string {
	if r == nil {
		return ""
	}
	q := r.URL.Query()
	for _, key := range []string{"model", "name", "model_name"} {
		if v := strings.TrimSpace(q.Get(key)); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(r.Header.Get("X-Model")); v != "" {
		return v
	}
	return ""
}

// diagTruncR873 — обрезка строки для лога (по рунам, чтобы не рвать UTF-8).
func diagTruncR873(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

// oneLineR873 — тело ответа в одну строку (для читаемости лога).
func oneLineR873(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
		case r < 0x20:
			// управляющие символы не логируем
		default:
			b.WriteRune(r)
			prevSpace = false
		}
	}
	return b.String()
}
