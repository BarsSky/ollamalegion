// handlers_model_share_bundle_r776_test.go — R776 (2026-11-26): файл больше
// 8 ГиБ не ронял экспорт группы.
//
// ЖИВОЙ АРХИВ (`imageworker`, 2026-11-26 06:40:06):
//
//	ERROR bundle export: write header failed
//	  bundle=qwen-image-2.1 file=qwen3vl_8b_int8_convrot.safetensors
//	  error="archive/tar: cannot encode header: Format specifies USTAR;
//	         and USTAR cannot encode Size=9350798360"
//
// USTAR хранит размер в 12 восьмеричных байтах (максимум 8 ГиБ), поэтому экспорт
// обрывался на текстовом энкодере Qwen-Image (9.35 ГБ): приёмник получал
// НЕПОЛНЫЙ tar и отказывал импорту — это и есть «неполная передача группы».
package main

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"testing"
)

// qwenVLEffectiveSizeR776 — размер из живого лога (9 350 798 360 Б), > 8 ГиБ.
const qwenVLEffectiveSizeR776 = int64(9350798360)

// TestR776_USTARCannotEncodeQwenVL — сторож причины: USTAR физически не может
// закодировать размер этого файла. Если тест позеленеет «сам собой», значит
// предел перестал действовать и комментарий в bundleTarHeaderR776 устарел.
func TestR776_USTARCannotEncodeQwenVL(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	defer tw.Close()
	hdr := &tar.Header{
		Name:     "qwen3vl_8b_int8_convrot.safetensors",
		Mode:     0o644,
		Size:     qwenVLEffectiveSizeR776,
		Typeflag: tar.TypeReg,
		Format:   tar.FormatUSTAR,
	}
	if err := tw.WriteHeader(hdr); err == nil {
		t.Fatal("USTAR неожиданно закодировал запись >8 ГиБ — проверьте, нужен ли ещё PAX")
	}
}

// TestR776_PAXEncodesBigFile — заголовок экспорта больше не упирается в 8 ГиБ.
func TestR776_PAXEncodesBigFile(t *testing.T) {
	hdr := bundleTarHeaderR776("qwen3vl_8b_int8_convrot.safetensors", qwenVLEffectiveSizeR776)
	if hdr.Format != tar.FormatPAX {
		t.Fatalf("формат заголовка = %v, ожидался PAX (USTAR не кодирует >8 ГиБ)", hdr.Format)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("PAX-заголовок не закодирован: %v", err)
	}
	// Тело должно соответствовать объявленному размеру; в тесте пишем ноль
	// байт, но проверяем именно читаемость заголовка приёмником.
	// Закрываем tar без тела: writer ругнётся на недописанные байты, поэтому
	// вместо Close читаем заголовок из буфера отдельным reader-ом.
	raw := buf.Bytes()
	tr := tar.NewReader(bytes.NewReader(raw))
	got, err := tr.Next()
	if err != nil {
		t.Fatalf("приёмник не читает заголовок: %v", err)
	}
	if got.Name != hdr.Name {
		t.Fatalf("имя записи = %q, ожидалось %q", got.Name, hdr.Name)
	}
	if got.Size != qwenVLEffectiveSizeR776 {
		t.Fatalf("размер записи = %d, ожидалось %d", got.Size, qwenVLEffectiveSizeR776)
	}
}

// TestR776_ExportUsesPAXHeader — сторож исходника: экспорт обязан звать общий
// заголовок, а не собирать tar.Header руками (иначе формат снова «оптимизируют»).
func TestR776_ExportUsesPAXHeader(t *testing.T) {
	src := readSdworkerSourceR776(t, "handlers_model_share.go")
	if !bytes.Contains([]byte(src), []byte("bundleTarHeaderR776(f.Name, f.Size)")) {
		t.Fatal("экспорт группы не использует bundleTarHeaderR776")
	}
	if !bytes.Contains([]byte(src), []byte("Format:   tar.FormatPAX")) {
		t.Fatal("в заголовке экспорта нет FormatPAX — вернулся предел 8 ГиБ")
	}
}

// readSdworkerSourceR776 — прочитать файл пакета sdworker из теста.
func readSdworkerSourceR776(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("не читается %s: %v", name, err)
	}
	return string(raw)
}

// TestR776_PAXRoundTrip — имя+размер проходят туда и обратно для обычного
// большого файла (проверка, что PAX не ломает то, что работало).
func TestR776_PAXRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	payload := []byte("hello-bundle")
	hdr := bundleTarHeaderR776("vae/ae.safetensors", int64(len(payload)))
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("заголовок: %v", err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatalf("тело: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	tr := tar.NewReader(bytes.NewReader(buf.Bytes()))
	got, err := tr.Next()
	if err != nil {
		t.Fatalf("next: %v", err)
	}
	if got.Name != "vae/ae.safetensors" {
		t.Fatalf("имя записи = %q", got.Name)
	}
	body, err := io.ReadAll(tr)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(body) != string(payload) {
		t.Fatalf("тело = %q, ожидалось %q", body, payload)
	}
}
