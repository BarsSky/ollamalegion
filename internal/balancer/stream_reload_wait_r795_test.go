// stream_reload_wait_r795_test.go — R795 (2026-11-27): запрос во время
// перезагрузки окна не должен превращаться в пустой ответ.
//
// Живой дефект: агент заявляет num_ctx больше загруженного, балансер обслуживает
// ход и запускает рост окна в фоне; следующий шаг агента приходит во время
// перезагрузки, воркер отвечает кадром n_ctx-ошибки, стрим закрывается БЕЗ
// терминатора — клиент видит пустой ответ и повторяет ход.
package balancer

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestR795_RequestModelNameBothSurfaces — имя модели берётся из общего поля.
func TestR795_RequestModelNameBothSurfaces(t *testing.T) {
	if got := requestModelNameR795([]byte(`{"model":"qwen3.8-9b","messages":[]}`)); got != "qwen3.8-9b" {
		t.Fatalf("/api/chat: model = %q", got)
	}
	if got := requestModelNameR795([]byte(`{"model":" qwen3.8-9b ","messages":[]}`)); got != "qwen3.8-9b" {
		t.Fatalf("пробелы не срезаны: %q", got)
	}
	if got := requestModelNameR795([]byte(`not json`)); got != "" {
		t.Fatalf("мусор дал модель %q", got)
	}
	if got := requestModelNameR795(nil); got != "" {
		t.Fatalf("пустое тело дало модель %q", got)
	}
}

// TestR795_NoPendingReloadKeepsBody — без координатора и без ожидающей
// перезагрузки тело не переписывается (никаких побочных эффектов на обычном пути).
func TestR795_NoPendingReloadKeepsBody(t *testing.T) {
	body := []byte(`{"model":"m","options":{"num_ctx":16384}}`)
	p := &Proxy{}
	if got := p.waitForPendingReloadR795("bk", body); string(got) != string(body) {
		t.Fatalf("тело изменилось без перезагрузки: %s", got)
	}
	var nilProxy *Proxy
	if got := nilProxy.waitForPendingReloadR795("bk", body); string(got) != string(body) {
		t.Fatalf("nil-прокси изменил тело: %s", got)
	}
}

// TestR795_ErrorFrameIsTerminal — кадр n_ctx-ошибки закрывает стрим: done=true,
// done_reason=error и текст причины. Без него клиент видит обрыв без терминатора.
func TestR795_ErrorFrameIsTerminal(t *testing.T) {
	model := "qwen3.8-9b"
	rec := httptest.NewRecorder()
	st := &llamaCppStreamState{
		w:              rec,
		originalPath:   "/api/chat",
		modelFromCtx:   &model,
	}
	st.emitNCtxErrorFrameR795("requested n_ctx=16384 exceeds the per-slot window=8192")

	out := strings.TrimSpace(rec.Body.String())
	if out == "" {
		t.Fatal("клиенту ничего не отправлено — стрим остался без терминатора")
	}
	var frame map[string]interface{}
	if err := json.Unmarshal([]byte(out), &frame); err != nil {
		t.Fatalf("кадр не JSON: %v (%q)", err, out)
	}
	if frame["done"] != true {
		t.Fatalf("done = %v, ожидалось true", frame["done"])
	}
	if frame["done_reason"] != "error" {
		t.Fatalf("done_reason = %v, ожидалось error", frame["done_reason"])
	}
	if msg, _ := frame["error"].(string); !strings.Contains(msg, "per-slot window") {
		t.Fatalf("текст причины потерян: %v", frame["error"])
	}
	if !st.doneEmitted {
		t.Fatal("doneEmitted не выставлен — финализатор добавит второй терминатор")
	}
	// Повторный вызов не должен писать второй кадр.
	before := rec.Body.Len()
	st.emitNCtxErrorFrameR795("ещё раз")
	if rec.Body.Len() != before {
		t.Fatal("второй терминатор: клиент получит дубль done")
	}
}
