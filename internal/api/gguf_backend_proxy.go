package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// cppWorkerProxyTimeout — duration-кап на проксирование запросов WebUI → CppWorker.
//
// R83/v67 (2026-10-02): по умолчанию 0 = БЕЗ капа.
//
// БЫЛО: жёсткие 90 секунд на ВСЕ проксируемые пути, включая
// POST /api/models/load, /reload, /api/hf/download. Загрузка 15-гигабайтной
// модели идёт минуты, и WebUI показывал «CppWorker at … is not responding
// (timeout 90s)», хотя cppworker продолжал грузить модель — оператор видел
// «модель не загружается» при полностью здоровой загрузке.
//
// СТАЛО: ждём ответа бэкенда (успех/ошибка/недоступность). Кап возвращается
// только явным opt-in LB_ALLOW_GGUF_PROXY_TIMEOUT_SEC=N (секунды), и при
// взведении печатается WARN с именем переменной.
func cppWorkerProxyTimeout() time.Duration {
	return balancer.OptInTimeoutSeconds("LB_ALLOW_GGUF_PROXY_TIMEOUT_SEC",
		"прокси WebUI → cppworker (load/unload/reload/hf)")
}

// proxyContext — контекст для проксируемого запроса.
//
// ВАЖНО: context.WithTimeout(parent, 0) — это НЕМЕДЛЕННО истёкший контекст, а
// не «без таймаута». Поэтому при выключенном капе берём WithCancel: запрос
// живёт до ответа бэкенда или до ухода клиента. Именно на этом уже один раз
// спотыкались (deadline exceeded до обращения к бэкенду).
func proxyContext(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d > 0 {
		return context.WithTimeout(parent, d)
	}
	return context.WithCancel(parent)
}

// resolveCppWorkerURL — определение базового URL CppWorker для заданного backendID.
// Возвращает host, port, baseURL.
//
// Важно: host.docker.internal сохраняется как есть. Прокси выполняется сервер-сервер
// (balancer → CppWorker), и контейнер balancer'а корректно резолвит этот Docker-алиас
// (в отличие от браузера, для которого изначально и был сделан прокси-эндпоинт).
//
// R-Image (2026-09-27): теперь принимает и image_cpp — путь
// /api/v1/gguf/backends/{id}/proxy/... исторически общий для обоих типов воркеров,
// а порт для image-бэкенда берётся из EffectiveImagePort() (ImagePort → CppWorkerPort
// → 18093), а не из CppWorkerPort: у image-воркера свой порт.
//
// Возвращает ("", 0, "", err) если бэкенд не найден или его тип не воркер.
func (s *Server) resolveCppWorkerURL(backendID string) (string, int, string, error) {
	return s.resolveWorkerURL(backendID, false)
}

// resolveImageWorkerURL — базовый URL image-воркера (sd-server).
// Отдельная обёртка, а не «просто EffectiveImagePort в resolveCppWorkerURL»:
// на image-путях тип обязан быть image_cpp, иначе опечатка в backendID молча
// отправила бы запрос генерации в llama.cpp-воркер.
func (s *Server) resolveImageWorkerURL(backendID string) (string, int, string, error) {
	return s.resolveWorkerURL(backendID, true)
}

// resolveWorkerURL — общая реализация резолва адреса воркера.
func (s *Server) resolveWorkerURL(backendID string, imageOnly bool) (string, int, string, error) {
	if s.proxy == nil {
		return "", 0, "", fmt.Errorf("proxy unavailable")
	}
	backend := s.proxy.GetBackend(backendID)
	if backend == nil {
		return "", 0, "", fmt.Errorf("backend %q not found", backendID)
	}

	if imageOnly {
		if backend.Type != types.BackendTypeImage {
			return "", 0, "", fmt.Errorf("backend %q is not image_cpp (type=%q)", backendID, backend.Type)
		}
		port := backend.EffectiveImagePort()
		return backend.Host, port, fmt.Sprintf("http://%s:%d", backend.Host, port), nil
	}

	if backend.Type != types.BackendTypeLlamaCpp && backend.Type != types.BackendTypeImage {
		return "", 0, "", fmt.Errorf("backend %q is not llama_cpp (type=%q)", backendID, backend.Type)
	}

	host := backend.Host
	// По умолчанию 18092 (актуальный default для современных llama.cpp CppWorker).
	port := backend.CppWorkerPort
	if backend.Type == types.BackendTypeImage {
		port = backend.EffectiveImagePort()
	} else if port <= 0 {
		port = 18092
	}
	return host, port, fmt.Sprintf("http://%s:%d", host, port), nil
}

// imageWorkerAPIToken — токен для авторизации на image-воркере.
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ: у image-воркера нет своего поля токена в
// types.Backend (ImageApiToken в этот контракт не входит), а в bundled-стеке
// все сервисы используют ОДИН токен (deployments/.env → LB_API_TOKEN). Порядок:
// токен бэкенда → IMAGEWORKER_API_TOKEN → CPPWORKER_API_TOKEN → LB_API_TOKEN.
// Тот же приём уже применён в reloadModelOnCppWorker (handlers_cppworker_profiles.go).
func (s *Server) imageWorkerAPIToken(backendID string) string {
	if s.proxy != nil {
		if backend := s.proxy.GetBackend(backendID); backend != nil && backend.CppWorkerApiToken != "" {
			return backend.CppWorkerApiToken
		}
	}
	for _, envVar := range []string{"IMAGEWORKER_API_TOKEN", "CPPWORKER_API_TOKEN", "LB_API_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
			return v
		}
	}
	return ""
}

// cppWorkerAPIToken — токен для авторизации на cppworker для заданного бэкенда.
//
// R65d (2026-09-20): нужен, чтобы прокси использовал СЕРВЕРНЫЙ токен бэкенда,
// а не заголовок клиента (см. proxyToCppWorker).
//
// Возвращает "" если бэкенд не найден или токен не сконфигурирован — в этом
// случае заголовок авторизации удаляется, а не пробрасывается клиентский.
func (s *Server) cppWorkerAPIToken(backendID string) string {
	if s.proxy == nil {
		return ""
	}
	backend := s.proxy.GetBackend(backendID)
	if backend == nil {
		return ""
	}
	return backend.CppWorkerApiToken
}

// proxyToCppWorker — проксирует HTTP-запрос к CppWorker конкретного бэкенда.
// path — путь относительно CppWorker (например "/api/hf/download").
// Возвращает ответ CppWorker клиенту (с прозрачной передачей status, body, headers).
//
// Прокидывает заголовок X-HF-Token (для HuggingFace API) и X-Real-IP.
func (s *Server) proxyToCppWorker(w http.ResponseWriter, r *http.Request, backendID, path string) {
	s.proxyToWorker(w, r, backendID, path, s.resolveCppWorkerURL, s.cppWorkerAPIToken(backendID), "CppWorker")
}

// proxyToImageWorker — то же для image-воркера (sd-server): другой резолвер
// (EffectiveImagePort, обязательный image_cpp) и другой источник токена.
func (s *Server) proxyToImageWorker(w http.ResponseWriter, r *http.Request, backendID, path string) {
	s.proxyToWorker(w, r, backendID, path, s.resolveImageWorkerURL, s.imageWorkerAPIToken(backendID), "ImageWorker")
}

// proxyToWorker — общая реализация сервер-серверного прокси WebUI → воркер.
//
// R-Image (2026-09-27): вынесено из proxyToCppWorker, чтобы image-пути
// переиспользовали ВСЁ поведение прокси (SSE-стриминг, retry на connection-level
// ошибках, перезапись токена, X-Forwarded-*, проброс Authorization на /api/hf/*),
// отличаясь только адресом воркера, токеном и именем диагностического заголовка.
func (s *Server) proxyToWorker(
	w http.ResponseWriter,
	r *http.Request,
	backendID, path string,
	resolve func(string) (string, int, string, error),
	token, workerLabel string,
) {
	log := logger.Get()
	host, port, baseURL, err := resolve(backendID)
	if err != nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{
			"error":   "backend not found",
			"message": err.Error(),
		})
		return
	}

	// Строим target URL
	target := baseURL + path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}

	// Читаем тело входящего запроса (для POST)
	var bodyBytes []byte
	if r.Body != nil {
		var readErr error
		bodyBytes, readErr = io.ReadAll(r.Body)
		if readErr != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "failed to read request body",
				"message": readErr.Error(),
			})
			return
		}
		_ = r.Body.Close()
	}

	// R872-шаг 2 (2026-12-11): ПРОИСХОЖДЕНИЕ ОКНА при загрузке/перезагрузке.
	//
	// ЖИВОЙ ВОПРОС, на который лог отвечает: клиенты просили 131 072, а в
	// /load уходили 200 944 и 237 771. В архиве diag-a1af3c1e не было ни одной
	// строки о том, КТО и с какими числами попросил загрузку: тело запроса
	// проксировалось молча, и источник окна приходилось угадывать.
	// Здесь фиксируем факт: клиент (WebUI/оператор), бэкенд, путь, модель и
	// запрошенные окна. Решение не меняется — только наблюдаемость.
	if r.Method == http.MethodPost && len(bodyBytes) > 0 &&
		(strings.Contains(path, "/load") || strings.Contains(path, "/reload")) {
		var w struct {
			Name    string `json:"name"`
			Model   string `json:"model"`
			Ctx     int    `json:"context_size"`
			CtxCam  int    `json:"contextSize"`
			NumCtx  int    `json:"num_ctx"`
			NCtxCam int    `json:"numCtx"`
			PerSeq  int    `json:"context_per_seq"`
			PerCam  int    `json:"contextPerSeq"`
		}
		if json.Unmarshal(bodyBytes, &w) == nil {
			requested := w.Ctx
			if requested == 0 {
				requested = w.CtxCam
			}
			if requested == 0 {
				requested = w.NumCtx
			}
			if requested == 0 {
				requested = w.NCtxCam
			}
			perSeq := w.PerSeq
			if perSeq == 0 {
				perSeq = w.PerCam
			}
			model := w.Name
			if model == "" {
				model = w.Model
			}
			if logger.Get() != nil {
				logger.Get().Infow("R872: проксирование загрузки — окно из запроса клиента",
					"client", r.RemoteAddr,
					"real_ip", r.Header.Get("X-Real-IP"),
					"backend", backendID,
					"path", path,
					"model", model,
					"requested_ctx", requested,
					"requested_ctx_per_seq", perSeq,
					"body_bytes", len(bodyBytes))
			}
		}
	}

	// Контекст с таймаутом (R83/v67: 0 = без капа, см. cppWorkerProxyTimeout)
	proxyTimeout := cppWorkerProxyTimeout()
	ctx, cancel := proxyContext(r.Context(), proxyTimeout)
	defer cancel()

	// Создаём прокси-запрос
	req, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(bodyBytes))
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error":   "failed to build proxy request",
			"message": err.Error(),
		})
		return
	}

	// Копируем важные заголовки от клиента
	copyProxyHeaders(req.Header, r.Header)

	// Дополнительно проставляем X-Forwarded-* (полезно для CppWorker, если он логирует реальный IP клиента)
	if realIP := r.Header.Get("X-Real-IP"); realIP != "" {
		req.Header.Set("X-Real-IP", realIP)
	} else {
		req.Header.Set("X-Real-IP", r.RemoteAddr)
	}
	req.Header.Set("X-Forwarded-For", r.Header.Get("X-Forwarded-For"))
	req.Header.Set("X-Forwarded-Proto", schemeFromRequest(r))

	// R65d (2026-09-20): авторизация к воркеру — ТОЛЬКО серверным токеном.
	//
	// copyProxyHeaders выше копирует заголовки клиента как есть, включая
	// X-API-Token. До R65d это означало, что клиентский токен БАЛАНСЕРА
	// уходил в cppworker как его токен: при разных значениях CPPWORKER_API_TOKEN
	// и LB_API_TOKEN запросы падали с 401, а при совпадении — работали «случайно».
	// Кроме того, клиент мог подставить произвольный токен.
	//
	// Теперь всегда перезаписываем значение на токен из конфигурации бэкенда
	// (Backend.CppWorkerApiToken, а для image — imageWorkerAPIToken). Если токен
	// не задан — удаляем заголовок, чтобы не отправлять чужой секрет.
	if token != "" {
		req.Header.Set(types.HeaderXAPIToken, token)
	} else {
		req.Header.Del(types.HeaderXAPIToken)
		// Некоторые развёртывания используют Authorization: Bearer — тоже чистим,
		// если он пришёл от клиента, а не задан конфигом воркера.
		//
		// R66c (2026-09-22): НЕ чистим Authorization на HuggingFace-путях.
		// Там клиент присылает свой HF-токен (`Authorization: Bearer hf_...`),
		// и воркер обязан передать его в huggingface.co — иначе скачивание
		// приватных/лимитированных моделей падает с 401, хотя WebUI форму
		// токена показывает и пользователь его заполнил.
		//
		// Смысл чистки (R65d) — не пустить клиентский токен БАЛАНСЕРА в
		// воркер как его собственный; HF-токен к авторизации воркера
		// отношения не имеет.
		if !strings.HasPrefix(path, "/api/hf/") {
			req.Header.Del(types.HeaderAuthorization)
		}
	}

	log.Debugw("proxyToCppWorker",
		"backend", backendID,
		"method", r.Method,
		"path", path,
		"target", target,
		"host", host,
		"port", port,
	)

	// Делаем запрос
	httpClient := &http.Client{
		Timeout: proxyTimeout,
	}
	resp, err := httpClient.Do(req)
	// Round 8 (2026-07-10): connection-level error retry with exponential backoff.
	// Используется для устойчивости к docker recreate / network blip:
	//   - "connection refused" (cppworker port ещё не listening)
	//   - "connection reset" (контейнер закрыл keep-alive)
	//   - "no such host" (DNS не резолвится — редко)
	//
	// Не применяем к context canceled / deadline (caller ушёл) и EOF/timeout
	// (имеют свои handlers).
	if err != nil && balancer.IsConnectionLevelError(err) {
		maxConnectionRetries := 3
		connectionBackoffs := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}
		for retryIdx := 0; retryIdx < maxConnectionRetries; retryIdx++ {
			backoff := connectionBackoffs[retryIdx]
			log.Warnw("cppworker proxy: connection-level error, backing off before retry",
				"backend", backendID,
				"path", path,
				"target", target,
				"retry_idx", retryIdx+1,
				"max_retries", maxConnectionRetries,
				"backoff_ms", backoff.Milliseconds(),
				"error", err.Error())
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				log.Warnw("cppworker proxy: cancelled during backoff",
					"backend", backendID, "path", path)
				s.writeJSON(w, http.StatusBadGateway, map[string]string{
					"error":   "cppworker unreachable",
					"message": fmt.Sprintf("cancelled during backoff: %v", err),
					"backend": backendID,
					"target":  fmt.Sprintf("%s:%d", host, port),
				})
				return
			}
			// Recreate req with fresh context (old ctx may have expired)
			ctx2, cancel2 := proxyContext(r.Context(), proxyTimeout)
			req2, reqErr := http.NewRequestWithContext(ctx2, r.Method, target, bytes.NewReader(bodyBytes))
			if reqErr != nil {
				cancel2()
				break
			}
			// Copy headers from original
			req2.Header = req.Header
			resp, err = httpClient.Do(req2)
			cancel2()
			if err == nil {
				ctx = ctx2
				break // success
			}
			if !balancer.IsConnectionLevelError(err) {
				break // error type changed, exit retry loop
			}
		}
	}
	if err != nil {
		log.Warnw("cppworker proxy request failed",
			"backend", backendID, "path", path, "target", target, "error", err.Error())
		statusCode := http.StatusBadGateway
		msg := err.Error()
		// Понятные сообщения для типовых сетевых ошибок
		if strings.Contains(msg, "context deadline exceeded") || strings.Contains(msg, "timeout") {
			statusCode = http.StatusGatewayTimeout
			msg = fmt.Sprintf("CppWorker at %s:%d is not responding (timeout %s)", host, port, proxyTimeout)
		} else if strings.Contains(msg, "connection refused") {
			statusCode = http.StatusBadGateway
			msg = fmt.Sprintf("CppWorker at %s:%d is unreachable (connection refused)", host, port)
		} else if strings.Contains(msg, "no such host") {
			statusCode = http.StatusBadGateway
			msg = fmt.Sprintf("CppWorker host %s:%d cannot be resolved from the balancer", host, port)
		}
		s.writeJSON(w, statusCode, map[string]string{
			"error":   "cppworker unreachable",
			"message": msg,
			"backend": backendID,
			"target":  fmt.Sprintf("%s:%d", host, port),
		})
		return
	}
	defer resp.Body.Close()

	// Копируем response headers (фильтруем hop-by-hop)
	for key, values := range resp.Header {
		if isHopByHopHeader(key) {
			continue
		}
		for _, v := range values {
			w.Header().Add(key, v)
		}
	}
	w.Header().Set("X-Proxied-From-"+workerLabel, fmt.Sprintf("%s:%d", host, port))

	// Round 25: SSE / streaming responses (Content-Type: text/event-stream)
	// должны стримиться напрямую, без буферизации. Иначе EventSource
	// на клиенте не получит push-обновления (получит только финальный
	// chunk после закрытия upstream-соединения, что для SSE бесполезно).
	// Дополнительно сбрасываем Content-Length (т.к. длина неизвестна заранее)
	// и X-Accel-Buffering=no для nginx (запрет буферизации на proxy).
	if isSSEResponse(resp.Header) {
		// R60.7 (2026-09-07): снимаем WriteDeadline per-handler. SSE stream
		// от cppworker (load progress, gguf-load-progress) может идти 60-120s,
		// а WriteTimeout=60s на apiHTTPServer убил бы stream на 60s. Подробно
		// см. handleEvents в handlers_events.go.
		rc := http.NewResponseController(w)
		if err := rc.SetWriteDeadline(time.Time{}); err != nil {
			log.Warnw("cppworker proxy: SetWriteDeadline failed for SSE",
				"error", err, "backend", backendID, "path", path)
		}
		w.Header().Set("Content-Length", "")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)
		flusher, _ := w.(http.Flusher)
		if err := streamCopy(w, resp.Body, flusher, r.Context()); err != nil {
			log.Debugw("cppworker proxy: SSE stream ended",
				"backend", backendID, "path", path, "error", err.Error())
		}
		return
	}

	// Читаем тело ответа в буфер — нужно для возможной подмены ответа
	// (страховка от старого CppWorker, который возвращает 500 «already in progress»).
	respBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		log.Warnw("cppworker proxy: failed to read response body",
			"backend", backendID, "path", path, "error", readErr.Error())
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	// Специальная обработка: если CppWorker вернул 500 с «already in progress»
	// (старая версия бинаря), переписываем в 200 + «already_in_progress» JSON.
	// UI переключается на вкладку Downloads и показывает прогресс.
	if isDuplicateDownloadResponse(r, path, resp.StatusCode, respBody) {
		log.Infow("cppworker proxy: rewriting 500 «already in progress» to 200",
			"backend", backendID, "path", path,
			"original_body", string(respBody))
		// Content-Length надо сбросить, т.к. тело будет другим
		w.Header().Set("Content-Length", "")
		w.Header().Set("Content-Type", "application/json")
		writeDuplicateDownloadJSON(w)
		return
	}

	// Статус и тело
	w.WriteHeader(resp.StatusCode)
	if _, writeErr := w.Write(respBody); writeErr != nil {
		log.Warnw("cppworker proxy: failed to write response body",
			"backend", backendID, "path", path, "error", writeErr.Error())
	}
}

// isDuplicateDownloadResponse определяет, является ли ответ CppWorker
// «уже идёт загрузка». На уровне прокси у нас нет состояния активных загрузок
// (оно живёт в CppWorker-процессе), поэтому единственный надёжный сигнал —
// текст ошибки. Это страховка для случая, когда CppWorker работает со СТАРОЙ
// версией бинаря, которая возвращает 500 «download already in progress»,
// в то время как фронтенд уже обновлён и ожидает 200 (согласно пункту 1.5 плана).
func isDuplicateDownloadResponse(r *http.Request, path string, statusCode int, body []byte) bool {
	if statusCode != http.StatusInternalServerError && statusCode != http.StatusConflict {
		return false
	}
	// Проверяем только для POST /api/hf/download
	if r == nil || r.Method != http.MethodPost || path != "/api/hf/download" {
		return false
	}
	bodyStr := string(body)
	return strings.Contains(bodyStr, "already in progress") ||
		strings.Contains(bodyStr, "download already in progress")
}

// writeDuplicateDownloadJSON формирует JSON-ответ «уже идёт», который UI
// интерпретирует как нормальный успех и переключается на вкладку Downloads.
func writeDuplicateDownloadJSON(w http.ResponseWriter) {
	progress := map[string]interface{}{
		"status":      "downloading",
		"progressPct": 0.0,
	}
	resp := map[string]interface{}{
		"status":   "already_in_progress",
		"message":  "Download already in progress (rewritten from CppWorker 500)",
		"progress": progress,
	}
	enc := json.NewEncoder(w)
	_ = enc.Encode(resp)
}

// copyProxyHeaders — копирует headers от клиента к прокси-запросу, исключая hop-by-hop.
func copyProxyHeaders(dst, src http.Header) {
	for key, values := range src {
		if isHopByHopHeader(key) {
			continue
		}
		// Content-Length пересчитывается автоматически
		if strings.EqualFold(key, "Content-Length") {
			continue
		}
		// Host задаётся автоматически http.NewRequest
		if strings.EqualFold(key, "Host") {
			continue
		}
		for _, v := range values {
			dst.Add(key, v)
		}
	}
}

// isSSEResponse — true если upstream отвечает Server-Sent Events stream.
// Round 25: WebUI подписывается на /api/models/load/progress/stream чтобы
// получать real-time push-обновления (а не polling каждые 1.5s). Proxy
// должен стримить ответ, не буферизировать — иначе EventSource получает
// только финальный chunk после закрытия upstream-соединения.
//
// Детектим по Content-Type: text/event-stream (стандарт SSE).
func isSSEResponse(h http.Header) bool {
	ct := h.Get("Content-Type")
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "text/event-stream")
}

// streamCopy копирует body в w с периодическим Flush (для SSE).
// Использует 4KB буфер и flush после каждой записи —
// баланс между latency (быстро видим chunks) и syscall overhead.
//
// Возвращает:
//   - nil если стрим завершился нормально (EOF на body или ctx.Done()).
//   - ctx.Err() если клиент отвалился (r.Context().Done()).
//   - другую ошибку io при network failure.
func streamCopy(w http.ResponseWriter, body io.Reader, flusher http.Flusher, ctx context.Context) error {
	if flusher == nil {
		// Fallback: copy без flush (SSE работать не будет, но не упадём).
		_, err := io.Copy(w, body)
		return err
	}
	buf := make([]byte, 4096)
	for {
		// Проверяем client disconnect (нажал Stop, закрыл вкладку, network blip).
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		n, readErr := body.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return writeErr
			}
			flusher.Flush() // SSE: push chunk to client immediately
		}
		if readErr != nil {
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
	}
}

// isHopByHopHeader — true для заголовков, которые не должны передаваться прокси.
// (RFC 7230, раздел 6.1)
func isHopByHopHeader(name string) bool {
	switch strings.ToLower(name) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

// schemeFromRequest — определяет http/https из r.TLS / заголовка X-Forwarded-Proto.
func schemeFromRequest(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		return proto
	}
	return "http"
}
