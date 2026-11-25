// stream_content_tail_r764.go — R764: придержанный буфер контента ОБЯЗАН уйти
// клиенту в конце стрима.
//
// ЗАЧЕМ. translateContentFrame копит в `contentBuffer` подозрительный хвост
// (возможный JSON вызова инструмента, пришедший по частям). Буфер сбрасывается в
// двух случаях: вызов распознан (тогда он уходит tool_calls) или сработал
// предохранитель R292 по времени/размеру. Если генерация ЗАКОНЧИЛАСЬ, пока в
// буфере лежал обычный текст, похожий на начало JSON, эти байты не уходили
// клиенту НИКОГДА: ни в кадре, ни в статистике — тихая потеря конца ответа.
//
// ПРАВИЛО. В конце стрима буфер отдаётся клиенту как обычный контент, если вызов
// инструмента из него так и не был распознан (`contentToolCallsProcessed`).
// Порядок «контент → done» сохраняется: кадр помечен done:false / finish_reason
// отсутствует, терминальный кадр пишет обычный код.
package balancer

import (
	"encoding/json"
	"net/http"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// heldContentTailFrameR764 — кадр с придержанным контентом для нужной поверхности.
//
// Поверхности те же, что у остального проксирования: OpenAI (/v1/chat/completions)
// — SSE `data: {...}`, нативные Ollama-пути — NDJSON (heldTailChunk). Для
// неизвестной поверхности кадра нет: выдумывать формат нельзя, клиент его не
// разберёт.
func heldContentTailFrameR764(originalPath, model, held string) []byte {
	if held == "" {
		return nil
	}
	if originalPath == "/api/chat" || originalPath == "/api/generate" {
		return heldTailChunk(originalPath, model, held)
	}
	switch originalPath {
	case "/v1/chat/completions", "/v1/completions":
	default:
		return nil
	}
	if model == "" {
		model = "unknown"
	}
	// Форма — как у cppworker (OpenAI streaming): choices[0].delta.content,
	// finish_reason null (терминальный кадр придёт отдельно).
	delta := map[string]interface{}{"content": held}
	if originalPath == "/v1/completions" {
		delta = map[string]interface{}{"text": held}
	}
	chunk := map[string]interface{}{
		"id":      "chatcmpl-balancer-tail",
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]interface{}{{
			"index":         0,
			"delta":         delta,
			"finish_reason": nil,
		}},
	}
	out, err := json.Marshal(chunk)
	if err != nil {
		logger.Get().Warnw("R764: held content tail marshal failed", "error", err)
		return nil
	}
	return append(append([]byte("data: "), out...), '\n', '\n')
}

// flushHeldContentTailR764 — отдать придержанный контент клиенту перед терминалом.
//
// Возвращает true, если кадр был записан. Ошибка записи попадает в общий учёт
// (firstForwardErr/lastForwardErr), как у остальных записей в поток.
func (st *llamaCppStreamState) flushHeldContentTailR764() bool {
	if st == nil || st.contentBuffer == "" || st.contentToolCallsProcessed {
		return false
	}
	held := st.contentBuffer
	st.contentBuffer = ""
	st.contentBufferSince = time.Time{}
	frame := heldContentTailFrameR764(st.originalPath, modelFromCtxOrEmpty(st), held)
	if frame == nil {
		// Поверхность без кадров: не теряем молча — фиксируем в логе, чтобы
		// «ответ обрезан» не пришлось выяснять по скриншоту клиента.
		logger.Get().Warnw("R764: придержанный контент не отдан — формат кадра неизвестен",
			"backend", st.backendID, "path", st.originalPath, "held_len", len(held))
		return false
	}
	if st.originalPath == "/v1/chat/completions" || st.originalPath == "/v1/completions" {
		n, err := st.w.Write(append(frame, '\n'))
		st.bytesForwarded.Add(int64(n))
		if err != nil {
			if st.firstForwardErr == nil {
				st.firstForwardErr = err
			}
			st.lastForwardErr = err
			return false
		}
	} else {
		n, err := st.w.Write(append(frame, '\n'))
		st.bytesForwarded.Add(int64(n))
		if err != nil {
			if st.firstForwardErr == nil {
				st.firstForwardErr = err
			}
			st.lastForwardErr = err
			return false
		}
	}
	if flusher, ok := st.w.(http.Flusher); ok {
		flusher.Flush()
	}
	// Статистика: придержанный хвост — часть отданного контента, иначе сводка хода
	// сообщала бы меньше, чем получил клиент (тот же класс, что R279).
	st.accumulatedPlainContent += held
	logger.Get().Infow("R764: придержанный контент отдан клиенту в конце стрима",
		"backend", st.backendID, "path", st.originalPath, "held_len", len(held))
	return true
}

// modelFromCtxOrEmpty — имя модели для кадра (nil-safe).
func modelFromCtxOrEmpty(st *llamaCppStreamState) string {
	if st == nil || st.modelFromCtx == nil {
		return ""
	}
	return *st.modelFromCtx
}
