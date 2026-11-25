// redact_test.go — правило «в журнал не попадает текст клиента» проверяется как
// свойство, а не как «функция вернула строку» (R761).
package redact

import (
	"strings"
	"testing"
)

// TestTextAllowed_DefaultIsNo — по умолчанию тексты запрещены, и только явное
// «да» их включает. Любое другое значение (пустое, мусор) — запрет: цена ошибки
// несимметрична (утечка в журнал необратима, скрытый текст — просто неудобство).
func TestTextAllowed_DefaultIsNo(t *testing.T) {
	cases := map[string]bool{
		"":      false,
		"0":     false,
		"false": false,
		"no":    false,
		"off":   false,
		"мусор": false,
		"1":     true,
		"true":  true,
		"TRUE":  true,
		"yes":   true,
		"on":    true,
		"  on ": true,
	}
	for value, want := range cases {
		t.Setenv(AllowTextEnv, value)
		if got := TextAllowed(); got != want {
			t.Errorf("TextAllowed() при %s=%q = %v, want %v", AllowTextEnv, value, got, want)
		}
	}
}

// TestSummary_HidesTextKeepsIdentity — отпечаток не содержит текста, но различает
// строки и повторяется для одной и той же строки (иначе корреляция в логе ломается).
func TestSummary_HidesText(t *testing.T) {
	secret := "клиент спрашивает: как починить сборочный скрипт?"
	got := Summary(secret)

	if strings.Contains(got, "клиент") || strings.Contains(got, "починить") {
		t.Fatalf("в отпечатке оказался текст: %q", got)
	}
	if !strings.HasPrefix(got, "91 B sha256=") {
		t.Errorf("форма отпечатка = %q, want \"91 B sha256=...\"", got)
	}
	if Summary(secret) != got {
		t.Error("отпечаток нестабилен: одна и та же строка даёт разные значения")
	}
	if Summary(secret+"!") == got {
		t.Error("разные строки дают одинаковый отпечаток")
	}
	if len(Hash(secret)) != 12 {
		t.Errorf("Hash = %q, want 12 hex-символов", Hash(secret))
	}
}

// TestSummaryEmptyAndBytes — пустое тело тоже описывается честно («0 B»), а
// SummaryBytes и Summary не расходятся: иначе один путь логирования врал бы.
func TestSummaryEmptyAndBytes(t *testing.T) {
	if got := Summary(""); got != "0 B sha256="+Hash("") {
		t.Errorf("Summary(\"\") = %q", got)
	}
	body := []byte(`{"prompt":"секрет"}`)
	if got, want := SummaryBytes(body), Summary(string(body)); got != want {
		t.Errorf("SummaryBytes = %q, Summary = %q — два пути дают разное", got, want)
	}
	if strings.Contains(SummaryBytes(body), "секрет") {
		t.Error("в отпечатке байтов оказался текст")
	}
}

// TestPreview_DefaultIsSummary — Preview не отдаёт текст без согласия: место
// вызова не должно помнить об условии.
func TestPreview_DefaultIsSummary(t *testing.T) {
	text := "первые байты промпта клиента"
	t.Setenv(AllowTextEnv, "")
	if got := Preview(text, 5); got != Summary(text) {
		t.Errorf("Preview без согласия = %q, want отпечаток %q", got, Summary(text))
	}
	if got := PreviewOrSummary(text, 5); got != Summary(text) {
		t.Errorf("PreviewOrSummary без согласия = %q", got)
	}

	t.Setenv(AllowTextEnv, "1")
	if got := Preview(text, 6); got != text[:6] {
		t.Errorf("Preview с согласием = %q, want %q", got, text[:6])
	}
	// n <= 0 — «сколько есть»: так вызывающий не считает длину сам.
	if got := Preview(text, 0); got != text {
		t.Errorf("Preview(n=0) = %q, want весь текст", got)
	}
	if got := Preview(text, 1000); got != text {
		t.Errorf("Preview(больше длины) = %q, want весь текст", got)
	}
}

// TestItoa — свой мини-формат числа не должен врать на границах.
func TestItoa(t *testing.T) {
	cases := map[int]string{0: "0", 1: "1", 9: "9", 10: "10", 1024: "1024", -7: "-7"}
	for in, want := range cases {
		if got := itoa(in); got != want {
			t.Errorf("itoa(%d) = %q, want %q", in, got, want)
		}
	}
}
