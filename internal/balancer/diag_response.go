// diag_response.go — R873 (2026-12-11): каждая ошибка, отданная КЛИЕНТУ,
// видна в логе балансера вместе с request_id, стадией, бэкендом и телом.
//
// ЗАЧЕМ. Живой случай (Cline после долгой работы): «text part … not found» и
// оборванный стрим. Балансер уже вёл request trace (R476) и кольцо сбоев R477,
// но у записи не было ТЕЛА ответа и однозначного «кто отдал»: своя ветка
// балансера (очередь/preflight/отказ) или passthrough ошибки воркера. Найти
// инициатора без этого можно только по косвенным строкам.
//
// РЕШЕНИЕ. Одна обёртка (observability.ErrorResponseMiddleware) вокруг ServeHTTP:
// покрывает ВСЕ ветки, включая будущие, и пишет request_id + тело. Плюс
// отдельные метки для кадров-ошибок внутри уже начатого стрима (SSE/NDJSON):
// их статус 200, поэтому middleware их не видит.
package balancer

import (
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/observability"
	"ollama-loadbalancer/pkg/redact"
)

// diagBodyLimitR873Bal — сколько символов тела ответа писать в лог.
const diagBodyLimitR873Bal = 400

// logClientErrorR873 — «ответ-ошибка отдан клиенту» на уровне балансера.
//
// Поля совпадают с логом воркера (source=cppworker), чтобы один ход склеивался
// по request_id и X-Upstream-Request-Id.
func logClientErrorR873(r *http.Request, rec observability.ResponseErrorRecord) {
	log := logger.Get()
	if log == nil || r == nil {
		return
	}
	stage := ""
	if v, _ := CurrentStageR477(r.Context()); v != "" {
		stage = v
	}
	backend := strings.TrimSpace(rec.Headers.Get("X-Backend-ID"))
	log.Errorw("client_error_emitted: ответ-ошибка отдан клиенту (source=balancer)",
		"request_id", RequestIDFromContext(r.Context()),
		"method", r.Method,
		"path", r.URL.Path,
		"route", rec.Route,
		"status", rec.Status,
		"backend", backend,
		"stage", stage,
		"model", diagModelR873Bal(r),
		"initiator", diagInitiatorR873Bal(r),
		"remote", r.RemoteAddr,
		"user_agent", diagTruncR873Bal(r.UserAgent(), 80),
		"elapsed_ms", observability.ElapsedSinceStart(r.Context()).Milliseconds(),
		"upstream_request_id", strings.TrimSpace(rec.Headers.Get("X-Upstream-Request-Id")),
		// R761: тело ошибки логируется только через redact (длина+отпечаток по
		// умолчанию); сырой текст - только при LB_ALLOW_SENSITIVE_LOG_TEXT=1.
		"body", redact.Preview(rec.BodySnippet, diagBodyLimitR873Bal),
		"hint", "source=balancer: ошибку отдал балансер (своя ветка или passthrough воркера); "+
			"upstream_request_id — id ответа воркера, тот же ищите в логе воркера")
}

// logStreamingClientErrorR873 — кадр-ошибка ВНУТРИ уже начатого стрима.
//
// Статус такого ответа — 200 (заголовки уже ушли), поэтому middleware его не
// видит. emitted_at — файл:строка вызывающего кода: именно это отвечает на
// «кто выдал».
func logStreamingClientErrorR873(kind, backendID, code, message string) {
	log := logger.Get()
	if log == nil {
		return
	}
	_, file, line, ok := runtime.Caller(2)
	site := "unknown"
	if ok {
		site = diagShortFileR873Bal(file) + ":" + strconv.Itoa(line)
	}
	log.Errorw("client_error_frame_sent: кадр-ошибка в стрим (source=balancer)",
		"kind", kind,
		"backend", backendID,
		"code", code,
		"message", diagTruncR873Bal(oneLineR873Bal(message), diagBodyLimitR873Bal),
		"emitted_at", site,
		"hint", "статус ответа уже 200 — middleware эту ошибку не видит; "+
			"site указывает ветку балансера, которая закрыла стрим")
}

// diagInitiatorR873Bal — кто инициировал запрос: прямой клиент или внутренний
// self-proxy балансера (loopback).
func diagInitiatorR873Bal(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && (host == "127.0.0.1" || host == "::1") {
		return "loopback(self-proxy или локальный оператор)"
	}
	return "client"
}

// diagModelR873Bal — модель из query (тело в middleware недоступно).
func diagModelR873Bal(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	q := r.URL.Query()
	for _, key := range []string{"model", "name", "model_name"} {
		if v := strings.TrimSpace(q.Get(key)); v != "" {
			return v
		}
	}
	return ""
}

// diagTruncR873Bal — обрезка строки по рунам (не рвём UTF-8).
func diagTruncR873Bal(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

// oneLineR873Bal — тело ответа в одну строку.
func oneLineR873Bal(s string) string {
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
			// прочие управляющие символы не логируем
		default:
			b.WriteRune(r)
			prevSpace = false
		}
	}
	return b.String()
}

// diagShortFileR873Bal — имя файла без каталогов.
func diagShortFileR873Bal(file string) string {
	if i := strings.LastIndexAny(file, `/\`); i >= 0 {
		return file[i+1:]
	}
	return file
}
