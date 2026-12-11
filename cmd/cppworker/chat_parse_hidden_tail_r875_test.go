package main

// chat_parse_hidden_tail_r875_test.go — R875 (2026-12-11): ответ не обрывается,
// когда структурный парсер подавил часть content.
//
// ЖИВОЙ ДЕФЕКТ (запрос req12780a42): model выдала 908 байт, из них 174 ушли
// дельтой, дальше парсер увидел разметку в content и включил подавление, а
// финальный кадр остался пустым (final_content_len=0) при done_reason=stop —
// Cline показал обрыв после возобновления.

import "testing"

func TestR875_FinalContentCarriesHiddenTail(t *testing.T) {
	const full = "видимый-префикс-и-скрытый-хвост"
	streamed := len("видимый-префикс-")
	hidden := len(full) - streamed

	got := finalContentForStructuredR867(full, true, true, streamed, hidden, "", 0)
	if got != full[streamed:] {
		t.Fatalf("final content = %q, want хвост %q (клиент не видел его)", got, full[streamed:])
	}
	if got := finalContentR867(full, true, true, streamed, hidden); got != full[streamed:] {
		t.Fatalf("finalContentR867 = %q, want хвост", got)
	}
	// Без подавления поведение прежнее: дубля уже отданного текста нет.
	if got := finalContentR867(full, true, true, streamed, 0); got != "" {
		t.Fatalf("без подавления финал = %q, want пусто (текст уже ушёл дельтами)", got)
	}
	// Весь текст уже отдан — хвоста нет.
	if got := finalContentR867(full, true, true, len(full), 0); got != "" {
		t.Fatalf("весь текст отдан, финал = %q, want пусто", got)
	}
}
