package mediaengine

import (
	"context"
	"fmt"
	"time"

	"ollama-loadbalancer/internal/genartifact"
	"ollama-loadbalancer/internal/genjob"
)

// mockEngine — встроенная синтетика: настоящий WAV/GLB за положенное время.
//
// ЗАЧЕМ ОНА НУЖНА И ПОСЛЕ ПОЯВЛЕНИЯ ДВИЖКОВ. Контракт задания, очередь, отмена и
// артефакты проверяются без GPU, без весов и без Docker — иначе каждый прогон
// тестов требовал бы карты, а smoke-скрипты стали бы недоступны на ноутбуке.
// Синтетика не притворяется движком: она объявляет cancelGenerating=true,
// отвергает неизвестный формат и пишет ровно тот контейнер, который обещала.
type mockEngine struct {
	spec  EngineSpec
	steps int
	delay time.Duration
}

func newMockEngine(spec EngineSpec, opts Options) *mockEngine {
	return &mockEngine{spec: spec, steps: opts.MockSteps, delay: opts.MockDelay}
}

func (m *mockEngine) ID() string             { return m.spec.ID }
func (m *mockEngine) Kind() string           { return m.spec.Kind }
func (m *mockEngine) Protocol() string       { return m.spec.Protocol }
func (m *mockEngine) Spec() EngineSpec       { return m.spec }
func (m *mockEngine) Models() []ModelSpec    { return m.spec.Models }
func (m *mockEngine) CancelGenerating() bool { return true }

func (m *mockEngine) DefaultModel() (ModelSpec, bool) {
	return defaultModel(m.spec.Models)
}

func (m *mockEngine) Model(id string) (ModelSpec, bool) {
	return findModel(m.spec.Models, id)
}

func (m *mockEngine) Health(ctx context.Context) error { return nil }

// Load/Unload — синтетике грузить нечего. Возвращается ErrLifecycleUnsupported,
// а не nil: «успешно загружено» в ответе на ручку было бы обманом.
func (m *mockEngine) Load(ctx context.Context, model string) error   { return ErrLifecycleUnsupported }
func (m *mockEngine) Unload(ctx context.Context, model string) error { return ErrLifecycleUnsupported }

func (m *mockEngine) Generate(ctx context.Context, req Request, onProgress func(percent int, stage string)) ([]genjob.Artifact, error) {
	steps := req.Steps
	if steps <= 0 {
		steps = m.steps
	}
	stages := stagesFor(m.spec.Kind)
	for i := 1; i <= steps; i++ {
		select {
		case <-ctx.Done():
			// Задание отменено: движок возвращает ошибку контекста, а
			// genjob.Run по ней ставит состояние canceled. Возвращать
			// «частичный успех» нельзя — клиент считал бы файл готовым.
			return nil, ctx.Err()
		case <-time.After(m.delay):
		}
		stage := stages[0]
		if i == steps {
			stage = stages[len(stages)-1]
		}
		onProgress(i*100/steps, stage)
	}

	switch req.Format {
	case "wav":
		return single(genartifact.WriteWAV(req.OutputDir, "output.wav"))
	case "glb":
		return single(genartifact.WriteGLB(req.OutputDir, "output.glb"))
	default:
		return nil, fmt.Errorf("синтетический движок %s не пишет формат %q (wav|glb)", m.spec.ID, req.Format)
	}
}

func single(art genjob.Artifact, err error) ([]genjob.Artifact, error) {
	if err != nil {
		return nil, err
	}
	return []genjob.Artifact{art}, nil
}

// stagesFor — человекочитаемые стадии. У 3D они честно разные (геометрия и
// текстура — разные проходы, см. план §4.1), и клиенту это видно в job.stage.
func stagesFor(kind string) []string {
	if kind == KindMesh {
		return []string{"shaping", "texturing", "finalizing"}
	}
	return []string{"rendering", "finalizing"}
}

func defaultModel(models []ModelSpec) (ModelSpec, bool) {
	for _, m := range models {
		if m.Default {
			return m, true
		}
	}
	if len(models) == 0 {
		return ModelSpec{}, false
	}
	return models[0], true
}

func findModel(models []ModelSpec, id string) (ModelSpec, bool) {
	for _, m := range models {
		if m.ID == id {
			return m, true
		}
	}
	return ModelSpec{}, false
}
