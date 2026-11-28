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
