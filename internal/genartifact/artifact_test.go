package genartifact

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWriteWAV — контейнер обязан быть настоящим WAV: по магии RIFF и по
// размеру его проверяют smoke-скрипты и клиенты, поэтому тест смотрит на байты,
// а не на возвращённую структуру.
func TestWriteWAV(t *testing.T) {
	dir := t.TempDir()
	art, err := WriteWAV(dir, "output.wav")
	if err != nil {
		t.Fatalf("запись WAV: %v", err)
	}
	if art.Name != "output.wav" || art.Format != "wav" {
		t.Errorf("артефакт %+v", art)
	}
	body, err := os.ReadFile(filepath.Join(dir, "output.wav"))
	if err != nil {
		t.Fatalf("чтение WAV: %v", err)
	}
	if len(body) != int(art.Size) {
		t.Errorf("Size=%d, файл %d байт", art.Size, len(body))
	}
	if string(body[0:4]) != "RIFF" || string(body[8:12]) != "WAVE" {
		t.Errorf("не WAV: %q %q", body[0:4], body[8:12])
	}
	if got := binary.LittleEndian.Uint32(body[4:8]); int(got) != len(body)-8 {
		t.Errorf("RIFF size=%d, ожидалось %d", got, len(body)-8)
	}
	dataSize := binary.LittleEndian.Uint32(body[40:44])
	if int(dataSize) != len(body)-44 {
		t.Errorf("data size=%d, ожидалось %d", dataSize, len(body)-44)
	}
}

// TestWriteGLB — magic "glTF", версия 2 и длина контейнера = длине файла:
// именно это проверяет потребитель, а не наличие меша.
func TestWriteGLB(t *testing.T) {
	dir := t.TempDir()
	art, err := WriteGLB(dir, "output.glb")
	if err != nil {
		t.Fatalf("запись GLB: %v", err)
	}
	if art.Format != "glb" {
		t.Errorf("формат %q", art.Format)
	}
	body, err := os.ReadFile(filepath.Join(dir, "output.glb"))
	if err != nil {
		t.Fatalf("чтение GLB: %v", err)
	}
	if string(body[0:4]) != "glTF" {
		t.Errorf("не GLB: %q", body[0:4])
	}
	if v := binary.LittleEndian.Uint32(body[4:8]); v != 2 {
		t.Errorf("версия %d, ожидалось 2", v)
	}
	if total := binary.LittleEndian.Uint32(body[8:12]); int(total) != len(body) {
		t.Errorf("длина в заголовке %d, файл %d байт", total, len(body))
	}
	// JSON-чанк должен быть выровнен по 4 байта — иначе GLB-парсеры ругаются.
	chunkLen := binary.LittleEndian.Uint32(body[12:16])
	if chunkLen%4 != 0 {
		t.Errorf("длина JSON-чанка %d не кратна 4", chunkLen)
	}
}

func TestWriteJSON(t *testing.T) {
	dir := t.TempDir()
	art, err := WriteJSON(dir, "run.json", map[string]any{"mock": true, "steps": 3})
	if err != nil {
		t.Fatalf("запись JSON: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatalf("чтение JSON: %v", err)
	}
	if !strings.HasSuffix(string(body), "\n") {
		t.Error("файл без завершающего перевода строки — так его правят инструменты")
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("невалидный JSON: %v", err)
	}
	if parsed["mock"] != true {
		t.Errorf("поле mock потерялось: %v", parsed)
	}
	if int(art.Size) != len(body) {
		t.Errorf("Size=%d, файл %d байт", art.Size, len(body))
	}
}
