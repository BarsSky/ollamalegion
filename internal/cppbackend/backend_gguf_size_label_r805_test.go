// backend_gguf_size_label_r805_test.go — R805 (2026-11-29): подпись числа
// параметров берётся из GGUF (general.size_label), а не из формулы 12·L·d².
//
// ЖИВОЙ ФАКТ. В WebUI (страница моделей) у `food-1.5b-v4-f16` показывалось
// «Параметры: 0.8B»: оценка 12×28×1536² = 0.79B не учитывает крупный словарь и
// MLP (ffn=8960), а у v2 в тот же список попадала строка «unknown», потому что
// модель не была загружена. Конвертер llama.cpp пишет в файл честную подпись —
// её и надо показывать.
package cppbackend

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// writeGGUFWithSizeLabel — минимальный GGUF: два строковых KV (архитектура и
// подпись параметров).
func writeGGUFWithSizeLabel(t *testing.T, sizeLabel string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "size_label_test.gguf")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := binary.LittleEndian
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	writeString := func(s string) {
		must(binary.Write(f, w, uint64(len(s))))
		_, err := f.Write([]byte(s))
		must(err)
	}
	must(binary.Write(f, w, []byte("GGUF")))
	must(binary.Write(f, w, uint32(3)))
	must(binary.Write(f, w, uint64(0))) // tensorCount
	must(binary.Write(f, w, uint64(2))) // metadataKvCount

	writeString("general.architecture")
	must(binary.Write(f, w, uint32(8))) // string
	writeString("qwen2")

	writeString("general.size_label")
	must(binary.Write(f, w, uint32(8))) // string
	writeString(sizeLabel)
	return path
}

// TestR805_GGUFHeaderReadsSizeLabel — подпись параметров читается из заголовка.
func TestR805_GGUFHeaderReadsSizeLabel(t *testing.T) {
	info, err := ReadGGUFHeader(writeGGUFWithSizeLabel(t, "1.5B"))
	if err != nil {
		t.Fatalf("ReadGGUFHeader: %v", err)
	}
	if info.Architecture != "qwen2" {
		t.Fatalf("архитектура = %q, ожидалось qwen2", info.Architecture)
	}
	if info.SizeLabel != "1.5B" {
		t.Fatalf("SizeLabel = %q, ожидалось 1.5B: без него WebUI показывает оценку 0.8B", info.SizeLabel)
	}
}

// TestR805_GGUFHeaderSizeLabelAbsentIsEmpty — файла без подписи это не ломает:
// остаётся пустое значение, вызывающий код падает на прежнюю оценку.
func TestR805_GGUFHeaderSizeLabelAbsentIsEmpty(t *testing.T) {
	info, err := ReadGGUFHeader(writeGGUFWithSizeLabel(t, ""))
	if err != nil {
		t.Fatalf("ReadGGUFHeader: %v", err)
	}
	if info.Architecture != "qwen2" {
		t.Fatalf("архитектура = %q", info.Architecture)
	}
	if info.SizeLabel != "" {
		t.Fatalf("SizeLabel = %q, ожидалось пусто", info.SizeLabel)
	}
}
