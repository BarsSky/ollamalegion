package main

import "testing"

// R1124: зарезервированные <SPECIAL_n> вне активного шаблона не должны
// попадать в видимый текст; объявленные шаблоном маркеры остаются.
func TestSpecialMarkerFilterRemovesOnlyUnreferenced(t *testing.T) {
	f := newSpecialMarkerFilter("{{ '<SPECIAL_10>' }}")
	got := f.Feed("<SPECIAL_10>ok<SPECIAL_30>!") + f.Flush()
	if got != "<SPECIAL_10>ok!" {
		t.Fatalf("got %q, want %q", got, "<SPECIAL_10>ok!")
	}
}

// Маркер может быть разрезан hold-back буфером bridge на несколько callback-
// чанков. Фильтр обязан удержать префикс и не пропустить маркер по частям.
func TestSpecialMarkerFilterHandlesSplitChunks(t *testing.T) {
	f := newSpecialMarkerFilter("template without markers")
	var got string
	for _, chunk := range []string{"before <SPEC", "IAL_30", "> after"} {
		got += f.Feed(chunk)
	}
	got += f.Flush()
	if got != "before  after" {
		t.Fatalf("got %q, want %q", got, "before  after")
	}
}

func TestSpecialMarkerFilterAllowsTemplateMarkerSplitChunks(t *testing.T) {
	f := newSpecialMarkerFilter("<SPECIAL_10>")
	var got string
	for _, chunk := range []string{"<SPECIAL_", "10>ok"} {
		got += f.Feed(chunk)
	}
	got += f.Flush()
	if got != "<SPECIAL_10>ok" {
		t.Fatalf("got %q, want %q", got, "<SPECIAL_10>ok")
	}
}

// Частичный хвост, который так и не стал маркером, возвращается Flush'ем, а не
// теряется. Это важно для ответов, кончающихся на '<' или '<S'.
func TestSpecialMarkerFilterFlushesOrdinaryTail(t *testing.T) {
	f := newSpecialMarkerFilter("template")
	if got := f.Feed("done <"); got != "done " {
		t.Fatalf("Feed = %q, want %q", got, "done ")
	}
	if got := f.Flush(); got != "<" {
		t.Fatalf("Flush = %q, want %q", got, "<")
	}
}

func TestSpecialMarkerFilterLeavesOrdinaryMarkup(t *testing.T) {
	f := newSpecialMarkerFilter("template")
	got := f.Feed("<b>bold</b> <SPECIAL_x> <SPECIAL_7>") + f.Flush()
	if got != "<b>bold</b> <SPECIAL_x> " {
		t.Fatalf("got %q", got)
	}
}
