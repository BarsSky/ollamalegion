// repeat_snapshot_r792_test.go — R792 (2026-11-27): повторы ходов в диагностике.
//
// ЗАЧЕМ ТЕСТ. Секция отвечает на жалобу «модель зацикливается». Ошибиться здесь
// легко и незаметно: посчитать повторами РАЗНЫЕ вопросы одной сессии (тогда
// «петля» будет всегда), потерять счётчик после протухания окна или уронить
// сводку на nil-прокси. Поэтому проверяем ровно числа: тот же ход → повторы,
// другой ход → нет, nil-прокси → безопасный пустой срез.
package balancer

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestR792_RepeatTrackingOnBothTransports_STEWARD — учёт повторов обязан быть на
// ОБОИХ транспортах llama.cpp.
//
// ЖИВОЙ ДЕФЕКТ, который этот сторож закрывает. R758 считал повторы только в
// стриминговом proxyRequestLlamaCpp. Проверка на стенде r806: два ОДИНАКОВЫХ
// запроса /api/chat с "stream":false → turns_tracked=0, то есть не-стриминговый
// путь (llamacpp_transport_nonstream.go) счётчик не трогал. Снаружи это выглядело
// бы как «секция повторов всегда пуста» ровно у того клиента, который зовёт
// /api/chat без стрима (OpenWebUI так умеет).
func TestR792_RepeatTrackingOnBothTransports_STEWARD(t *testing.T) {
	for _, file := range []string{"llamacpp_transport.go", "llamacpp_transport_nonstream.go"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("не читается %s: %v", file, err)
		}
		if !strings.Contains(string(b), "noteRequestRepeatR758(") {
			t.Errorf("%s: нет вызова noteRequestRepeatR758 — повторы на этом пути не считаются, "+
				"секция repeats в диагностике будет пустой", file)
		}
	}
}

// r792ProxyR792 — прокси-заглушка с СВОИМ трекером.
//
// Ключ трекера — указатель на прокси, поэтому каждый тест получает чистый
// счётчик и не зависит от соседей по пакету.
func r792Proxy(t *testing.T) *Proxy {
	t.Helper()
	p := &Proxy{}
	t.Cleanup(func() {
		if tr := p.proxyRepeatTrackerR758(); tr != nil {
			tr.mu.Lock()
			tr.m = map[string]*repeatEntryR758{}
			tr.seen = 0
			tr.mu.Unlock()
		}
	})
	return p
}

// TestR792_SameBodyCountsAsRepeat — тот же ход 3 раза = 1 повторяющийся ход,
// 2 лишние генерации, счётчик 3.
func TestR792_SameBodyCountsAsRepeat(t *testing.T) {
	p := r792Proxy(t)
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"сколько места на D?"}]}`)
	for i := 0; i < 3; i++ {
		p.noteRequestRepeatR758("sess-1", "m", "A10-126", "/api/chat", body, 200)
	}

	section := p.RepeatFieldsR792()
	if got := section["repeated_turns"]; got != 1 {
		t.Fatalf("repeated_turns = %v, want 1 (тот же ход, три раза)", got)
	}
	if got := section["extra_requests"]; got != 2 {
		t.Fatalf("extra_requests = %v, want 2 (три запроса = одна генерация + две лишние)", got)
	}

	raw, err := json.Marshal(section["top"])
	if err != nil {
		t.Fatalf("срез top не сериализуется: %v", err)
	}
	var top []RepeatEntryR792
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("срез top не разбирается обратно: %v", err)
	}
	if len(top) != 1 {
		t.Fatalf("top содержит %d записей, want 1", len(top))
	}
	if top[0].Count != 3 || top[0].Model != "m" || top[0].Path != "/api/chat" || top[0].BackendID != "A10-126" {
		t.Fatalf("top[0] = %+v, want count=3 model=m path=/api/chat backend=A10-126", top[0])
	}
}

// TestR792_DifferentBodiesAreNotRepeats — разные вопросы одной сессии не повторы.
//
// Живой риск: считать повтором «похожий» запрос значило бы объявить петлёй
// обычную работу агента, который задаёт разные вопросы.
func TestR792_DifferentBodiesAreNotRepeats(t *testing.T) {
	p := r792Proxy(t)
	for i := 0; i < 3; i++ {
		body := []byte(fmt.Sprintf(`{"model":"m","messages":[{"role":"user","content":"вопрос %d"}]}`, i))
		p.noteRequestRepeatR758("sess-1", "m", "A10-126", "/api/chat", body, 200)
	}

	section := p.RepeatFieldsR792()
	if got := section["repeated_turns"]; got != 0 {
		t.Fatalf("repeated_turns = %v, want 0: разные тела — не повтор одного хода", got)
	}
	if got := section["extra_requests"]; got != 0 {
		t.Fatalf("extra_requests = %v, want 0", got)
	}
	if got := section["turns_tracked"]; got != 3 {
		t.Fatalf("turns_tracked = %v, want 3 (все три хода видели)", got)
	}
}

// TestR792_NilProxyIsSafe — без прокси секция строится и пуста, а не паникует:
// сводка диагностики не должна падать из-за неинициализированного прокси.
func TestR792_NilProxyIsSafe(t *testing.T) {
	var p *Proxy
	section := p.RepeatFieldsR792()
	if section == nil {
		t.Fatal("секция repeats = nil, want пустой срез с счётчиками")
	}
	if got := section["repeated_turns"]; got != 0 {
		t.Fatalf("repeated_turns = %v, want 0", got)
	}
	if got := section["top"]; got == nil {
		t.Fatal("top = nil: WebUI ждёт массив и упадёт на отрисовке")
	}
	if note, _ := section["note"].(string); note == "" {
		t.Fatal("note пустая: оператор не поймёт, что значит пустая секция")
	}
}
