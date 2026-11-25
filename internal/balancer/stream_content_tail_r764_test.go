// stream_content_tail_r764_test.go — сторож «придержанный контент не теряется».
//
// Класс дефекта: translateContentFrame копит в contentBuffer хвост, похожий на
// начало JSON-вызова. Если генерация кончилась, а вызова не было, эти байты
// раньше НЕ уходили клиенту вообще: ответ обрезан, в логах чисто, в статистике
// байт меньше, чем было в выводе модели. Такую потерю нельзя увидеть ни в одном
// отказе — только по жалобе «ответ короче, чем должен быть».
package balancer

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestR764_HeldContentTailFramePerSurface — кадр собирается под поверхность
// клиента: SSE для OpenAI, NDJSON для нативных путей, nil для неизвестной.
func TestR764_HeldContentTailFramePerSurface(t *testing.T) {
	sse := heldContentTailFrameR764("/v1/chat/completions", "m", "хвост ответа")
	if len(sse) == 0 || !strings.HasPrefix(string(sse), "data: ") {
		t.Fatalf("для OpenAI нужен SSE-кадр, получено %q", sse)
	}
	if !strings.Contains(string(sse), `"content":"хвост ответа"`) {
		t.Errorf("в кадре нет контента: %s", sse)
	}

	nd := heldContentTailFrameR764("/api/chat", "m", "хвост ответа")
	if len(nd) == 0 || strings.HasPrefix(string(nd), "data: ") {
		t.Fatalf("для /api/chat нужен NDJSON-кадр, получено %q", nd)
	}
	var chunk map[string]interface{}
	if err := json.Unmarshal(nd, &chunk); err != nil {
		t.Fatalf("NDJSON не разбирается: %v (%s)", err, nd)
	}
	if chunk["done"] != false {
		t.Errorf("held tail обязан идти с done:false (иначе клиент увидит второй ответ): %v", chunk["done"])
	}

	if got := heldContentTailFrameR764("/api/embeddings", "m", "x"); got != nil {
		t.Errorf("для неизвестной поверхности кадра быть не должно: %q", got)
	}
	if got := heldContentTailFrameR764("/v1/chat/completions", "m", ""); got != nil {
		t.Errorf("пустой хвост не порождает кадра: %q", got)
	}
}

// TestR764_FinalizeFlushesHeldContent — конец стрима отдаёт придержанное.
func TestR764_FinalizeFlushesHeldContent(t *testing.T) {
	rec := httptest.NewRecorder()
	model := "m"
	st := &llamaCppStreamState{
		w:             rec,
		originalPath:  "/v1/chat/completions",
		backendID:     "b1",
		modelFromCtx:  &model,
		contentBuffer: "хвост, похожий на JSON вызова",
	}
	if !st.flushHeldContentTailR764() {
		t.Fatal("придержанный контент не отдан — конец ответа потерян молча")
	}
	body := rec.Body.String()
	if !strings.Contains(body, "хвост, похожий на JSON вызова") {
		t.Fatalf("в поток не попал придержанный текст: %q", body)
	}
	if st.contentBuffer != "" {
		t.Error("буфер не очищен — второй вызов отдал бы тот же текст дважды")
	}
	if !strings.Contains(st.accumulatedPlainContent, "хвост") {
		t.Error("отданный хвост не попал в накопленный контент — статистика занизила ответ (класс R279)")
	}
	// Идемпотентность: повторный вызов ничего не пишет.
	if st.flushHeldContentTailR764() {
		t.Error("повторный flush отдал кадр второй раз")
	}
}

// TestR764_DetectedToolCallsNotFlushedAsContent — распознанный вызов НЕ отдаётся
// текстом: его место в tool_calls (иначе инструмент не вызовется).
func TestR764_DetectedToolCallsNotFlushedAsContent(t *testing.T) {
	rec := httptest.NewRecorder()
	model := "m"
	st := &llamaCppStreamState{
		w:                         rec,
		originalPath:              "/api/chat",
		backendID:                 "b1",
		modelFromCtx:              &model,
		contentBuffer:             `{"name":"editor","arguments":{}}`,
		contentToolCallsProcessed: true,
	}
	if st.flushHeldContentTailR764() {
		t.Fatal("распознанный вызов ушёл клиенту как текст ответа")
	}
	if rec.Body.Len() != 0 {
		t.Errorf("в поток попали байты: %q", rec.Body.String())
	}
}
