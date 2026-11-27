// mock.go — синтетические генераторы для костяка: настоящие движки (ACE-Step,
// Hunyuan3D, Unsloth) подключаются на следующей фазе, а контракт, очередь и
// артефакты проверяются уже сейчас — без GPU и без гигабайтов весов.
package genapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"ollama-loadbalancer/internal/genjob"
)

// MediaFactory — фабрика медиа-заданий. Формат артефакта выбирается полем
// format ("wav" по умолчанию, "glb" для 3D): один воркер обслуживает и музыку,
// и меши, различие — в адаптере движка, а не в контракте.
func MediaFactory(artifactDir string, steps int, delay time.Duration) Factory {
	return func(body map[string]any) (Spec, error) {
		format, err := formatOf(body["format"])
		if err != nil {
			return Spec{}, err
		}
		steps := intOr(body, "steps", steps)
		if steps <= 0 {
			steps = 4
		}
		return Spec{
			Kind: "media",
			Work: func(job *genjob.Job) Work {
				return func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error) {
					return runMock(ctx, p, artifactDir, steps, delay, func(dir string) (genjob.Artifact, error) {
						if format == "glb" {
							return writeGLB(dir, "output.glb")
						}
						return writeWAV(dir, "output.wav")
					})
				}
			},
		}, nil
	}
}

// TrainFactory — фабрика тренировочных заданий. Прогон синтетический: шаги,
// прогресс и артефакт run.json. Настоящий тренер (Unsloth) даёт те же события,
// поэтому контракт не придётся переделывать.
func TrainFactory(artifactDir string, steps int, delay time.Duration) Factory {
	return func(body map[string]any) (Spec, error) {
		steps := intOr(body, "steps", steps)
		if steps <= 0 {
			steps = 10
		}
		dataset := stringOr(body, "dataset", "demo")
		base := stringOr(body, "base", "Qwen/Qwen3.5-9B")
		return Spec{
			Kind: "train",
			Work: func(job *genjob.Job) Work {
				return func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error) {
					return runMock(ctx, p, artifactDir, steps, delay, func(dir string) (genjob.Artifact, error) {
						return writeRunJSON(dir, map[string]any{
							"job":     job.ID,
							"base":    base,
							"dataset": dataset,
							"steps":   steps,
							"mock":    true,
						})
					})
				}
			},
		}, nil
	}
}

// runMock — общий цикл: прогресс по шагам с уважением к отмене, затем артефакт.
// Артефакт пишется в отдельный каталог задания, чтобы Purge мог удалить всё
// разом и чтобы два задания не перетирали файлы друг друга.
func runMock(
	ctx context.Context,
	p *genjob.Progress,
	artifactDir string,
	steps int,
	delay time.Duration,
	write func(dir string) (genjob.Artifact, error),
) ([]genjob.Artifact, error) {
	for i := 1; i <= steps; i++ {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		p.Set(i*100/steps, stageFor(i, steps))
	}
	dir := filepath.Join(artifactDir, p.ID())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("каталог артефактов: %w", err)
	}
	art, err := write(dir)
	if err != nil {
		return nil, err
	}
	return []genjob.Artifact{art}, nil
}

func stageFor(i, steps int) string {
	switch {
	case i*100/steps < 100:
		return "rendering"
	default:
		return "finalizing"
	}
}

func formatOf(v any) (string, error) {
	s, _ := v.(string)
	switch s {
	case "", "wav", "audio":
		return "wav", nil
	case "glb", "mesh", "3d":
		return "glb", nil
	default:
		return "", fmt.Errorf("format %q не поддержан (wav|glb)", s)
	}
}

func stringOr(body map[string]any, key, def string) string {
	if s, ok := body[key].(string); ok && s != "" {
		return s
	}
	return def
}

// intOr — число из тела запроса. http-декодер в genapi включает UseNumber,
// поэтому штатный тип — json.Number; float64/int поддержаны для прямых вызовов
// фабрик из тестов.
func intOr(body map[string]any, key string, def int) int {
	switch v := body[key].(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

// writeWAV — валидный WAV: 44-байтная шапка + тишина. Нужен не звук, а
// доказуемый факт «артефакт — настоящий файл нужного формата» (smoke-скрипт
// проверяет магию RIFF и размер).
func writeWAV(dir, name string) (genjob.Artifact, error) {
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

// writeGLB — минимальный валидный GLB (magic "glTF", версия 2, один JSON-чанк).
// Полноценный меш здесь не нужен: проверяется контейнер и путь артефакта.
func writeGLB(dir, name string) (genjob.Artifact, error) {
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

func writeRunJSON(dir string, payload map[string]any) (genjob.Artifact, error) {
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return genjob.Artifact{}, err
	}
	path := filepath.Join(dir, "run.json")
	if err := os.WriteFile(path, append(body, '\n'), 0o644); err != nil {
		return genjob.Artifact{}, err
	}
	return genjob.Artifact{Name: "run.json", Format: "json", Size: int64(len(body) + 1), Path: path}, nil
}
