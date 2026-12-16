// Package genartifact — писатели артефактов генеративных воркеров: WAV, GLB,
// JSON-отчёт. Одна реализация на три потребителя (синтетический прогон медиа,
// тренера и фейковый движок для проверок), потому что «валидный WAV» — это
// контракт, а не деталь конкретного воркера.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ПАКЕТ. Артефакт пишется не ради содержимого, а ради
// доказуемого факта: файл именно того формата, который обещан в карточке
// задания (магия RIFF/glTF, размер, Range-ответ). Две копии этой логики
// расходятся молча — ровно как разошлись бы две копии очереди (см. genjob).
//
// ЧЕГО ЗДЕСЬ НЕТ. Настоящих генераторов: сигнатура для музыки и 3D — дело
// движка (ACE-Step, Hunyuan3D), а не воркера. Здесь только контейнеры файлов,
// которыми проверяется контракт без GPU и без весов.
package genartifact

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"

	"ollama-loadbalancer/internal/genjob"
)

// WriteWAV — валидный WAV: 44-байтная шапка + секунда тишины (mono, 16 бит,
// 44.1 кГц). Нужен не звук, а доказуемый факт «артефакт — настоящий файл
// нужного формата»: smoke-скрипты проверяют магию RIFF и размер.
func WriteWAV(dir, name string) (genjob.Artifact, error) {
	const (
		sampleRate = 44100
		seconds    = 1
	)
	samples := sampleRate * seconds
	dataSize := samples * 2 // mono, 16-bit
	buf := make([]byte, 44+dataSize)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], 1) // mono
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], sampleRate*2)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		return genjob.Artifact{}, err
	}
	return genjob.Artifact{Name: name, Format: "wav", Size: int64(len(buf)), Path: path}, nil
}

// WriteGLB — минимальный валидный GLB (magic "glTF", версия 2, один JSON-чанк).
// Полноценный меш здесь не нужен: проверяется контейнер и путь артефакта.
func WriteGLB(dir, name string) (genjob.Artifact, error) {
	js := []byte(`{"asset":{"version":"2.0"},"scene":0,"scenes":[{"nodes":[]}],"nodes":[]}`)
	if pad := (4 - len(js)%4) % 4; pad > 0 {
		js = append(js, bytes.Repeat([]byte(" "), pad)...)
	}
	total := 12 + 8 + len(js)
	out := make([]byte, 0, total)
	hdr := make([]byte, 12)
	binary.LittleEndian.PutUint32(hdr[0:4], 0x46546C67) // glTF
	binary.LittleEndian.PutUint32(hdr[4:8], 2)
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(total))
	out = append(out, hdr...)
	chunk := make([]byte, 8)
	binary.LittleEndian.PutUint32(chunk[0:4], uint32(len(js)))
	binary.LittleEndian.PutUint32(chunk[4:8], 0x4E4F534A) // JSON
	out = append(out, chunk...)
	out = append(out, js...)

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return genjob.Artifact{}, err
	}
	return genjob.Artifact{Name: name, Format: "glb", Size: int64(len(out)), Path: path}, nil
}

// WritePNG — валидный PNG-превью (R903). Содержимое — простой градиент:
// клиент проверяет магию/размер/показ, а не картинку. Используется
// синтетикой unimate и mock-движком, когда реального рендера нет.
func WritePNG(dir, name string) (genjob.Artifact, error) {
	const w, h = 320, 180
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// Тёмно-синий → бирюзовый градиент: превью заметно в UI.
			r := uint8(17 + x*40/w)
			g := uint8(42 + y*110/h)
			b := uint8(90 + x*80/w)
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return genjob.Artifact{}, err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return genjob.Artifact{}, err
	}
	return genjob.Artifact{Name: name, Format: "png", Size: int64(buf.Len()), Path: path}, nil
}

// WriteFBX — минимальный ASCII FBX для синтетики/мока (R903). Настоящий
// UniMate-экспорт пишет полноценный бинарный/ASCII FBX; здесь проверяется
// только наличие файла и разумная шапка, поэтому заголовок совместим с
// типичными просмотрщиками, а содержимое — пустая сцена.
func WriteFBX(dir, name string) (genjob.Artifact, error) {
	body := fmt.Sprintf(`; FBX 7.4.0 project file
FBXHeaderExtension:  {
    FBXHeaderVersion: 1003
    FBXVersion: 7400
    Creator: "OllamaLegion synthetic unimate artifact"
}
GlobalSettings:  {
    Version: 1000
    Properties70:  {
        P: "UpAxis", "int", "Integer", "",1
        P: "UpAxisSign", "int", "Integer", "",1
        P: "FrontAxis", "int", "Integer", "",2
        P: "FrontAxisSign", "int", "Integer", "",1
        P: "CoordAxis", "int", "Integer", "",0
        P: "CoordAxisSign", "int", "Integer", "",1
        P: "UnitScaleFactor", "double", "Number", "",1
    }
}
Objects:  {
}
Connections:  {
}
`)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return genjob.Artifact{}, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return genjob.Artifact{}, err
	}
	return genjob.Artifact{Name: name, Format: "fbx", Size: st.Size(), Path: path}, nil
}

// WriteNPY — numpy .npy v1.0 с float32 1×1 (R903). Настоящий cond.npy пишет
// rig_preprocess (словарь с топологией); синтетике нужен валидный контейнер,
// который numpy прочитает, а воркер не путает с отсутствующим файлом.
func WriteNPY(dir, name string) (genjob.Artifact, error) {
	const headerDict = "{'descr': '<f4', 'fortran_order': False, 'shape': (1, 1), }"
	headerLen := len(headerDict) + 1 // обязательный \n
	preamble := 10                   // magic(6) + version(2) + header_len(2)
	if rem := (preamble + headerLen) % 64; rem != 0 {
		headerLen += 64 - rem
	}
	header := headerDict
	if pad := headerLen - len(header) - 1; pad > 0 {
		header += string(bytes.Repeat([]byte(" "), pad))
	}
	header += "\n"

	var buf bytes.Buffer
	buf.Write([]byte{0x93, 'N', 'U', 'M', 'P', 'Y', 1, 0})
	_ = binary.Write(&buf, binary.LittleEndian, uint16(headerLen))
	buf.WriteString(header)
	// 1 × 1 float32 = 0.0
	buf.Write(make([]byte, 4))
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return genjob.Artifact{}, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return genjob.Artifact{}, err
	}
	return genjob.Artifact{Name: name, Format: "npy", Size: st.Size(), Path: path}, nil
}

// WriteJSON — отчёт о прогоне (run.json тренера, отчёт движка). Формат
// артефакта — "json", а не "wav": клиент различает артефакты по расширению.
func WriteJSON(dir, name string, payload any) (genjob.Artifact, error) {
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return genjob.Artifact{}, err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, append(body, '\n'), 0o644); err != nil {
		return genjob.Artifact{}, err
	}
	return genjob.Artifact{Name: name, Format: "json", Size: int64(len(body) + 1), Path: path}, nil
}
