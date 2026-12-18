// request_trace.go — R476 (2026-11-07): одна строка на каждый запрос,
// по которой этот запрос можно найти в логах обеих сторон.
//
// ЧТО БЫЛО. Балансер уже выдавал correlation-id (requestid.go), клал его в
// контекст, отдавал клиенту заголовком X-Request-ID и передавал воркеру
// (R376). Воркер даже писал его в лог старта. Но НАЙТИ по нему ход было
// нельзя: у балансера не было ни одной строки уровня INFO с длительностью и
// кодом ответа — только Debug «request received», который в проде не виден,
// а у воркера в сводке хода (/api/chat stream response summary) id не было
// вовсе. Следствие — разбор дефекта превращался в сопоставление по времени.
//
// ЧТО ЗДЕСЬ. Обёртка над http.ResponseWriter считает код ответа, объём и
// длительность, а на выходе пишет одну строку INFO:
//
//	request trace request_id=… method=POST path=/api/chat status=200
//	              duration_ms=64201 bytes=18244 backend=cppworker-gpu
//
// backend берётся из заголовка X-Backend-ID, который обработчики уже ставят
// (менять их не нужно). Обёртка обязана сохранять Flusher/Hijacker/Unwrap —
// иначе ломаются стриминговые ответы (SSE/NDJSON) и hijacked-стримы.
//
// Управление: LB_REQUEST_TRACE=off|summary|full (по умолчанию summary).
//   - off     — строки нет (заголовок X-Request-ID остаётся);
//   - summary — одна строка на запрос;
//   - full    — summary + DEBUG-строки о старте (размер тела, клиент).
package balancer

import (
	"bufio"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// requestTraceDefault — режим по умолчанию: одна строка на запрос. Это дешевле,
// чем потом гадать по времени, и не забивает лог построчными подробностями.
const requestTraceDefault = "summary"

// requestTraceModeR476 — режим трассировки из LB_REQUEST_TRACE.
func requestTraceModeR476() string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("LB_REQUEST_TRACE")))
	switch raw {
	case "off", "0", "false", "no":
		return "off"
	case "full":
		return "full"
	case "", "summary", "on", "1", "true", "yes":
		return requestTraceDefault
	default:
		// Неизвестное значение не должно молча выключать трассировку.
		return requestTraceDefault
	}
}

// traceStateR476 — то, что считаем про ответ (код, байты).
//
// R478 (2026-11-09): состояние вынесено из обёртки, потому что обёрток ДВЕ.
// Было: один тип объявлял Hijack() ВСЕГДА, даже когда нижний writer перехват не
// умеет. Из-за этого код, проверяющий `w.(http.Hijacker)`, шёл в hijack-ветку и
// получал ErrNotSupported вместо Plain-фолбэка (живой риск:
// preflight_stream_dialog.go — диалог ожидания перезагрузки просто не
// показывался). Теперь тип обёртки выбирается по возможностям нижнего writer.
type traceStateR476 struct {
	status int
	bytes  int64
	// R483: момент первого байта клиенту. Нужен, чтобы отличить «балансер ждал
	// воркер» от «воркер отдал сразу, а клиент получил всё в конце»: duration_ms
	// этого не показывает.
	firstByteAt time.Time
}

func (s *traceStateR476) onWriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
}

func (s *traceStateR476) onWrite(n int) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	if n > 0 && s.firstByteAt.IsZero() {
		s.firstByteAt = time.Now()
	}
	s.bytes += int64(n)
}

// traceRecorderR476 — базовая обёртка: код, байты, Flush, Unwrap. Без Hijack.
type traceRecorderR476 struct {
	http.ResponseWriter
	state *traceStateR476
}

func (t *traceRecorderR476) WriteHeader(code int) {
	t.state.onWriteHeader(code)
	t.ResponseWriter.WriteHeader(code)
}

func (t *traceRecorderR476) Write(p []byte) (int, error) {
	n, err := t.ResponseWriter.Write(p)
	t.state.onWrite(n)
	return n, err
}

// Flush — сохранить стриминг (SSE/NDJSON).
func (t *traceRecorderR476) Flush() {
	if f, ok := t.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap — для http.ResponseController в Go 1.20+.
func (t *traceRecorderR476) Unwrap() http.ResponseWriter {
	return t.ResponseWriter
}

// traceRecorderHijackR476 — обёртка для ResponseWriter, который УМЕЕТ hijack:
// тип добавляет метод Hijack() честно, только когда перехват реально доступен.
type traceRecorderHijackR476 struct {
	traceRecorderR476
}

// Hijack — перехват соединения для hijacked-стримов.
func (t *traceRecorderHijackR476) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := t.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return h.Hijack()
}

// slowFirstByteWarnMsR758 — порог «клиент мог отвалиться по таймауту».
//
// 60 с: у Cline/DSH/OpenWebUI штатные таймауты запроса лежат в диапазоне
// 60-180 с, и живой архив второго стенда показывает 68-153 с до первого байта —
// то есть ровно те случаи, когда клиент повторял ход (и получал похожий ответ).
const slowFirstByteWarnMsR758 = int64(60000)

// startRequestTraceR476 — включить трассировку запроса.
//
// Возвращает обёрнутый ResponseWriter (его и надо передавать дальше) и функцию,
// которую вызывающий ОБЯЗАН вызвать при выходе (defer). Возвращаемая функция
// приходит и как http.Handler-обёртка не нужна: привязки к горутине нет.
func startRequestTraceR476(w http.ResponseWriter, r *http.Request, rid string) (http.ResponseWriter, func()) {
	mode := requestTraceModeR476()
	if mode == "off" {
		return w, func() {}
	}
	start := time.Now()
	state := &traceStateR476{}
	var rec http.ResponseWriter
	if _, ok := w.(http.Hijacker); ok {
		rec = &traceRecorderHijackR476{traceRecorderR476{ResponseWriter: w, state: state}}
	} else {
		rec = &traceRecorderR476{ResponseWriter: w, state: state}
	}
	if mode == "full" && logger.Get() != nil {
		logger.Get().Debugw("request trace: started",
			"request_id", rid, "method", r.Method, "path", r.URL.Path,
			"client", traceClientAddrR476(r), "content_length", r.ContentLength)
	}
	return rec, func() {
		status := state.status
		if status == 0 {
			status = http.StatusOK
		}
		// X-Backend-ID ставят обработчики; если запрос до них не дошёл — пусто.
		backend := strings.TrimSpace(rec.Header().Get("X-Backend-ID"))
		// R477: стадия, на которой ход находится (для 5xx — где сломался).
		stage, stageAt := CurrentStageR477(r.Context())
		stageMs := int64(0)
		if !stageAt.IsZero() {
			stageMs = time.Since(stageAt).Milliseconds()
		}
		// R479: «дошло ли до клиента» — отдельное измерение, не равное коду 200.
		// Оборванный стрим (клиент отключился, контекст отменён) раньше выглядел
		// как успешный ответ и в диагностику не попадал.
		abort := AbortReasonR477(r.Context())
		// R479: финальная стадия. stage выше говорит, ГДЕ ход сейчас/умер;
		// stage_final — дошёл ли он до конца: done только при успехе без обрыва.
		stageFinal := stage
		if status < http.StatusBadRequest && abort == "" {
			stageFinal = stageDoneR477
		}
		// R483: first_byte_ms — когда клиенту ушёл ПЕРВЫЙ байт. Если он близок к
		// duration_ms, ответ пришёл одним куском (держал воркер или балансер);
		// если мал, а клиент всё равно ждал — проблема на стороне клиента/сети.
		firstByteMs := int64(-1)
		if !state.firstByteAt.IsZero() {
			firstByteMs = state.firstByteAt.Sub(start).Milliseconds()
		}
		// R910: закрыть запись диагностики до выхода из запроса. Она попадёт в
		// /api/v1/diag/summary и архив; текст запроса/ответа не сохраняется.
		finishModelRequestDiagR910(r, status, backend, stage, stageFinal, time.Since(start))
		logger.Get().Infow("request trace",
			"request_id", rid, "method", r.Method, "path", r.URL.Path,
			"status", status, "duration_ms", time.Since(start).Milliseconds(),
			"bytes", state.bytes, "first_byte_ms", firstByteMs,
			"transport", TransportR484(r.Context()),
			"backend", backend, "client", traceClientAddrR476(r),
			"stage", stage, "stage_final", stageFinal, "stage_ms", stageMs)
		// R758 (2026-11-25): МЕДЛЕННЫЙ ПЕРВЫЙ БАЙТ — отдельная строка с причиной.
		//
		// Живая жалоба: «модель отвечает одно и то же несколько раз». Разбор архива
		// второго стенда: запросы шли по 68-153 с до первого байта, и клиент
		// (Cline/DSH) успевал отвалиться по своему таймауту и повторить ход — то
		// есть оператор видел «второй такой же ответ», хотя это была вторая
		// генерация по тому же промпту (см. request_repeat_r758.go).
		//
		// Здесь это видно БЕЗ разбора: числа ожидания + модель + узел и подсказка,
		// что именно смотреть (слои на GPU, окно, очередь).
		if firstByteMs >= slowFirstByteWarnMsR758 {
			model := ""
			if m, ok := r.Context().Value(modelContextKey).(string); ok {
				model = m
			}
			logger.Get().Warnw("R758: первый байт пришёл поздно — клиент может отвалиться по таймауту и повторить ход",
				"request_id", rid, "path", r.URL.Path, "backend", backend, "model", model,
				"first_byte_ms", firstByteMs,
				"duration_ms", time.Since(start).Milliseconds(),
				"status", status, "stage", stage, "stage_ms", stageMs,
				"meaning", "ожидание клиента складывается из очереди/загрузки/медленной генерации; повтор хода даёт похожий ответ модели",
				"next_step", "смотрите why_queued (очередь/гейты), gpu_layers в /api/models воркера и n_ctx: частичный offload на 24/48 слоёв даёт десятки секунд до первого токена")
		}
		if abort != "" {
			logger.Get().Warnw("request trace: доставка оборвана",
				"request_id", rid, "path", r.URL.Path, "stage", stage,
				"bytes", state.bytes, "status", status, "reason", abort)
		}
		// R477: сбой (5xx) или обрыв доставки попадают в кольцо — его видно в
		// сводке и в архиве, и по нему понятно, какой компонент не отдал ответ.
		reason := "http " + strconv.Itoa(status)
		if abort != "" {
			reason = abort
		}
		if status >= http.StatusInternalServerError || abort != "" {
			recordFailureR477(diagFailureR477{
				RequestID: rid, Method: r.Method, Path: r.URL.Path,
				Stage: stage, Status: status, Backend: backend,
				Reason: reason,
			})
		}
	}
}

// traceClientAddrR476 — адрес клиента (X-Forwarded-For первый, иначе RemoteAddr).
func traceClientAddrR476(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if i := strings.IndexByte(xff, ','); i > 0 {
			return strings.TrimSpace(xff[:i])
		}
		return xff
	}
	return r.RemoteAddr
}
