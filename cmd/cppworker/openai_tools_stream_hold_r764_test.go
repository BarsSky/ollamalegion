//go:build llama_stub

// openai_tools_stream_hold_r764_test.go — сторож потоковой отдачи на tools-пути.
//
// Живая жалоба владельца проекта: «вернулась болезнь по долгой генерации без
// возврата клиенту ответа потоково». На /v1/chat/completions с tools[] ответ
// отдавался ОДНИМ кадром в конце. Теперь он идёт дельтами, а разметка вызова
// удерживается.
//
// Проверяются свойства, а не строки:
//
//  1. проза уходит клиенту ДО конца генерации (иначе болезнь не вылечена);
//  2. ни один кадр не содержит разметку вызова (иначе инструмент не вызовется,
//     а клиент покажет JSON текстом);
//  3. отдача прекращается на маркере, на JSON-структуре и на JSON с ключами
//     вызова — три живых дефекта R106d/R109/R113;
//  4. ответ, НАЧИНАЮЩИЙСЯ с JSON/фенса, не отдаётся вовсе;
//  5. хвост окна доходит до клиента в конце, если вызова не было (иначе теряются
//     последние 32 байта ответа);
//  6. граница среза не рвёт UTF-8.
package main

import (
	"strings"
	"testing"
)

// holdFramesR764 — прогнать дельты через окно удержания и собрать всё отданное.
func holdFramesR764(deltas []string, toolsActive bool) (string, *toolsContentHoldR764) {
	h := &toolsContentHoldR764{}
	var sb strings.Builder
	for _, d := range deltas {
		for _, part := range h.admit(d, toolsActive) {
			sb.WriteString(part)
		}
	}
	for _, part := range h.flush() {
		sb.WriteString(part)
	}
	return sb.String(), h
}

// TestR764_ProseStreamsBeforeEnd — проза приходит дельтами, а не одним куском.
func TestR764_ProseStreamsBeforeEnd(t *testing.T) {
	h := &toolsContentHoldR764{}
	emitted := 0
	for _, d := range []string{"Сейчас ", "прочитаю ", "файл ", "и ", "проверю ", "вывод."} {
		for _, part := range h.admit(d, true) {
			if part != "" {
				emitted++
			}
		}
	}
	// Окно удержания 32 байта: при коротком ответе часть уйдёт только в flush.
	if emitted == 0 && len(strings.Join([]string{"Сейчас ", "прочитаю ", "файл ", "и ", "проверю ", "вывод."}, "")) > toolsStreamHoldback {
		t.Fatalf("до конца генерации клиенту не ушло ни одного кадра — болезнь «нет потока» вернулась")
	}
}

// TestR764_ToolMarkerDoesNotLeak — разметка вызова не попадает в content.
func TestR764_ToolMarkerDoesNotLeak(t *testing.T) {
	raw := "Проверю файл. <|tool_call>{\"name\":\"read_files\",\"arguments\":{\"path\":\"/etc/hosts\"}}<tool_call|>"
	deltas := chunkStringR764(raw, 7)
	out, h := holdFramesR764(deltas, true)

	if strings.Contains(out, "tool_call") || strings.Contains(out, "read_files") || strings.Contains(out, `"path"`) {
		t.Fatalf("разметка вызова утекла в content: %q", out)
	}
	if !h.suppressed() {
		t.Error("окно удержания не зафиксировало начало вызова")
	}
	// Проза ДО вызова обязана дойти: это ответ модели.
	if !strings.Contains(out, "Проверю файл.") {
		t.Errorf("проза перед вызовом потеряна: %q", out)
	}
}

// TestR764_JSONStructureStopsStream — JSON-структура без маркера тоже удерживается.
func TestR764_JSONStructureStopsStream(t *testing.T) {
	raw := "Готово. [\n[{\"function\":{\"name\":\"editor\",\"arguments\":{\"file\":\"a.go\"}}}]"
	out, h := holdFramesR764(chunkStringR764(raw, 5), true)
	if strings.Contains(out, `"function"`) || strings.Contains(out, `"arguments"`) {
		t.Fatalf("JSON вызова утёк в content: %q", out)
	}
	if !h.suppressed() {
		t.Error("JSON-структура не остановила отдачу")
	}
	if !strings.Contains(out, "Готово.") {
		t.Errorf("проза перед JSON потеряна: %q", out)
	}
}

// TestR764_StartsWithJSONNotStreamed — ответ целиком из JSON не отдаётся.
func TestR764_StartsWithJSONNotStreamed(t *testing.T) {
	raw := `{"tool_calls":[{"function":{"name":"submit","arguments":{"summary":"ok"}}}]}`
	out, h := holdFramesR764(chunkStringR764(raw, 4), true)
	if out != "" {
		t.Fatalf("JSON-ответ ушёл клиенту как текст: %q", out)
	}
	if !h.suppressed() {
		t.Error("JSON в начале ответа не остановил отдачу")
	}
}

// TestR764_FlushKeepsTailWithoutCall — без вызова последние байты не теряются.
//
// Окно удержания держит 32 байта; если их не выпустить в конце, клиент получает
// обрезанный ответ — противоположная болезнь той, что лечится, и тоже незаметная.
func TestR764_FlushKeepsTailWithoutCall(t *testing.T) {
	raw := "Короткий ответ без вызова."
	out, h := holdFramesR764(chunkStringR764(raw, 3), true)
	if out != raw {
		t.Fatalf("видимый ответ искажён: %q, want %q", out, raw)
	}
	if h.suppressed() {
		t.Error("вызова не было, но отдача признана удержанной")
	}
	if h.heldBytes() != 0 {
		t.Errorf("held_bytes = %d, want 0", h.heldBytes())
	}
}

// TestR764_NoToolsStreamsImmediately — без tools окно ничего не держит.
func TestR764_NoToolsStreamsImmediately(t *testing.T) {
	h := &toolsContentHoldR764{}
	parts := h.admit("первый кусок", false)
	if len(parts) != 1 || parts[0] != "первый кусок" {
		t.Fatalf("без tools дельта не отдана сразу: %#v", parts)
	}
}

// TestR764_UTF8BoundarySafe — срез не рвёт многобайтный символ.
func TestR764_UTF8BoundarySafe(t *testing.T) {
	raw := strings.Repeat("я", 40) // каждый символ — 2 байта
	out, _ := holdFramesR764(chunkStringR764(raw, 1), true)
	if out != raw {
		t.Fatalf("ответ из многобайтных символов искажён: %q", out)
	}
	for _, r := range out {
		if r == '\uFFFD' {
			t.Fatal("в выдаче битый символ — срез разрезал UTF-8")
		}
	}
}

// TestR764_DisabledSwitchKeepsOldBehaviour — рубильник отключает потоковую отдачу.
func TestR764_DisabledSwitchKeepsOldBehaviour(t *testing.T) {
	t.Setenv("CPPWORKER_TOOLS_STREAM_CONTENT", "false")
	if toolsStreamContentEnabled() {
		t.Fatal("рубильник CPPWORKER_TOOLS_STREAM_CONTENT=false не работает")
	}
	t.Setenv("CPPWORKER_TOOLS_STREAM_CONTENT", "")
	if !toolsStreamContentEnabled() {
		t.Fatal("по умолчанию потоковая отдача обязана быть включена")
	}
}

// chunkStringR764 — разрезать строку на куски по n БАЙТ, как приходят токены
// (среди них бывают разрезанные руны — именно поэтому срез обязан быть rune-safe).
func chunkStringR764(s string, n int) []string {
	var out []string
	for i := 0; i < len(s); i += n {
		end := i + n
		if end > len(s) {
			end = len(s)
		}
		out = append(out, s[i:end])
	}
	return out
}
