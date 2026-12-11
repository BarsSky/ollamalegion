package observability

// response_errors_test.go — R873: каждый ответ-ошибка логируется с request_id,
// телом, заголовками; успешный ответ — нет; SSE (Flusher) и Hijacker не ломаются.

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR873_ErrorResponseLogged(t *testing.T) {
	var got []ResponseErrorRecord
	var gotRequestID string
	handler := RequestIDMiddleware(ErrorResponseMiddleware(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Upstream-Request-Id", "up-1")
			http.Error(w, `{"error":"text part not found"}`, http.StatusUnprocessableEntity)
		}),
		func(r *http.Request, rec ResponseErrorRecord) {
			got = append(got, rec)
			gotRequestID = RequestIDFromContext(r.Context())
		},
	))
	r := httptest.NewRequest("POST", "/api/chat", nil)
	r.Header.Set(HeaderRequestID, "req-r873")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if len(got) != 1 {
		t.Fatalf("записей об ошибке %d, want 1", len(got))
	}
	rec := got[0]
	if rec.Status != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d, want 422", rec.Status)
	}
	if !strings.Contains(rec.BodySnippet, "text part not found") {
		t.Fatalf("BodySnippet=%q, want тело ошибки", rec.BodySnippet)
	}
	if got := rec.Headers.Get("X-Upstream-Request-Id"); got != "up-1" {
		t.Fatalf("Headers X-Upstream-Request-Id=%q, want up-1 (корреляция с воркером)", got)
	}
	if gotRequestID != "req-r873" {
		t.Fatalf("request_id=%q, want req-r873", gotRequestID)
	}
}

func TestR873_SuccessNotLogged(t *testing.T) {
	calls := 0
	handler := ErrorResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}), func(*http.Request, ResponseErrorRecord) { calls++ })
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	if calls != 0 {
		t.Fatalf("успешный ответ залогирован %d раз", calls)
	}
}

func TestR873_FlusherPreserved(t *testing.T) {
	handler := ErrorResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("обёртка скрыла http.Flusher — SSE-стрим сломался бы")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {}\n\n"))
		f.Flush()
	}), func(*http.Request, ResponseErrorRecord) {
		t.Fatal("стрим 200 не должен логироваться как ошибка")
	})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/api/chat", nil))
	if !w.Flushed {
		t.Fatal("Flush не дошёл до нижележащего writer'а")
	}
}

// hijackWriter — минимальный writer, реализующий http.Hijacker.
type hijackWriter struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

func TestR873_HijackerPreserved(t *testing.T) {
	var wrappedIsHijacker bool
	handler := ErrorResponseMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, ok := w.(http.Hijacker)
		wrappedIsHijacker = ok
		if ok {
			_, _, _ = h.Hijack()
		}
	}), func(*http.Request, ResponseErrorRecord) {})
	hw := &hijackWriter{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(hw, httptest.NewRequest("GET", "/api/chat", nil))
	if !wrappedIsHijacker {
		t.Fatal("обёртка скрыла http.Hijacker — балансер ушёл бы на fallback-путь стрима")
	}
	if !hw.hijacked {
		t.Fatal("Hijack не проброшен до нижележащего writer'а")
	}
}
