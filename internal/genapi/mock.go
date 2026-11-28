// mock.go — синтетические генераторы для контрактных тестов и костяка:
// настоящие движки (ACE-Step, Hunyuan3D, Unsloth) подключаются отдельными
// процессами, а контракт, очередь и артефакты проверяются без GPU и без
// гигабайтов весов.
//
// ГДЕ ЭТО ИСПОЛЬЗУЕТСЯ. genapi намеренно ничего не знает про движки: здесь
// проверяется HTTP-контракт заданий (202/400/409/429, прогресс, отмена,
// артефакты). В медиа-воркере задания идут через internal/mediaengine, а
// MediaFactory остаётся фикстурой тестов этого пакета и тренера.
package genapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"ollama-loadbalancer/internal/genartifact"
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
							return genartifact.WriteGLB(dir, "output.glb")
						}
						return genartifact.WriteWAV(dir, "output.wav")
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
						return genartifact.WriteJSON(dir, "run.json", map[string]any{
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
