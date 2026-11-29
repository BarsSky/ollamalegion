// cmd/trainer/main.go — тренер: очередь прогонов, прогресс, отмена и артефакты.
//
// ДВА ДВИЖКА, ОДИН КОНТРАКТ. Точка входа и поверхность (/api/train/*, очередь,
// отмена, артефакты, VRAM-гейт) не зависят от того, кто считает:
//
//	mock  — синтетика: шаги + run.json. Проверяет контракт без GPU, без весов и
//	        без python (фаза A0; этим живёт лёгкий образ и e2e-смоук).
//	qlora — настоящий прогон в torch-образе: python-скрипт
//	        (transformers+peft+bitsandbytes, QLoRA 4-bit) запускается из
//	        internal/trainrun, печатает PROGRESS, сохраняет адаптер и run.json
//	        (фаза A1).
//
// Выбор — TRAINER_ENGINE (флаг -engine перекрывает env). По умолчанию mock:
// «включить настоящий прогон» должно быть осознанным действием оператора, а не
// сюрпризом на машине без карты.
//
//	trainer --port 18097 --runs-dir ./data/train --engine qlora
//	trainer -healthcheck          # one-shot probe для HEALTHCHECK в Dockerfile
//
// VRAM-ГЕЙТ (R-Train 2026-11-27). Перед постановкой прогона воркер проверяет,
// хватит ли свободной VRAM (`internal/traingate` + `types.DecideTrainVRAM`).
// Без nvidia-smi и без заданной потребности гейт МЯГКИЙ: ничего не запрещает —
// поэтому костяк работает на ноутбуке без карты. Настоящий стенд задаёт
// TRAINER_VRAM_REQUIRED_MB по фактическому пику, и отказ приходит ДО старта
// (503 + числа), а не через час OOM посреди прогона.
//
// ВАЖНО ПРО СОСУЩЕСТВОВАНИЕ. Тренер по умолчанию считается эксклюзивным
// владельцем GPU (balancing.train, фаза A4). На стенде его поднимают только
// профилем compose `train`, а текстовый воркер останавливают или переносят на
// другую карту — иначе 9B-прогон и инференс делят VRAM и оба падают по OOM.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/traingate"
	"ollama-loadbalancer/internal/trainrun"
	"ollama-loadbalancer/internal/workersrv"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/version"
)

const (
	// EngineMock — синтетический прогон (контракт без GPU).
	EngineMock = "mock"
	// EngineQLora — настоящий прогон в torch-образе (python + transformers).
	EngineQLora = "qlora"
)

func main() {
	port := flag.Int("port", workersrv.EnvInt("TRAINER_PORT", 18097), "HTTP API port (default 18097)")
	runsDir := flag.String("runs-dir", workersrv.EnvStr("TRAINER_RUNS_DIR", "./data/train"), "Каталог прогонов (адаптеры, логи, артефакты)")
	steps := flag.Int("mock-steps", workersrv.EnvInt("TRAINER_MOCK_STEPS", 10), "Синтетический прогон: число шагов")
	delayMs := flag.Int("mock-delay-ms", workersrv.EnvInt("TRAINER_MOCK_DELAY_MS", 60), "Синтетический прогон: задержка шага, мс")
	maxActive := flag.Int("max-active", workersrv.EnvInt("TRAINER_MAX_JOBS", 1), "Максимум активных прогонов (обучение — эксклюзивно)")
	requiredMB := flag.Int("vram-required-mb", workersrv.EnvInt("TRAINER_VRAM_REQUIRED_MB", 0), "Потребность прогона в VRAM, МБ (0 = не проверять)")
	engine := flag.String("engine", workersrv.EnvStr("TRAINER_ENGINE", EngineMock), "Движок прогона: mock (синтетика) | qlora (настоящий, python+torch)")
	healthCheck := flag.Bool("healthcheck", false, "One-shot проверка /health и выход")
	verbose := flag.Bool("verbose", false, "Подробный лог")
	flag.Parse()

	if *healthCheck {
		workersrv.HealthCheck(*port)
		return
	}

	// R486: вне образа — no-op, в образе — сверка штампа бинаря с identity.json.
	version.MustVerifyR486("trainer")

	token := workersrv.EnvStr("TRAINER_API_TOKEN", "")
	if token == "" {
		fmt.Fprintln(os.Stderr, "WARN: TRAINER_API_TOKEN пуст — API без авторизации (только loopback/dev)")
	}

	// Настройки гейта: env, затем флаг (флаг перекрывает env — как у остальных
	// параметров воркера).
	gateSettings := traingate.FromEnv(func(name string) string { return workersrv.EnvStr(name, "") })
	if *requiredMB > 0 {
		gateSettings.RequiredMB = *requiredMB
	}
	gate := traingate.New(gateSettings, nil)

	engineName := normalizeEngine(*engine)
	realSettings := trainrun.SettingsFromEnv(func(name string) string { return workersrv.EnvStr(name, "") })
	realSettings.RunsDir = *runsDir

	factory := genapi.TrainFactory(*runsDir, *steps, time.Duration(*delayMs)*time.Millisecond)
	if engineName == EngineQLora {
		factory = trainrun.Factory(realSettings)
	}

	engines := []map[string]any{engineDescriptor(engineName, realSettings)}

	// R805: история заданий на томе прогонов. Без этого после перезапуска
	// воркера WebUI показывал пустой список, а вчерашнее задание отдавало 404 —
	// хотя адаптер и run.json лежали рядом.
	jobStore := genjob.NewStore(*maxActive)
	if err := jobStore.AttachPersistence(filepath.Join(*runsDir, "jobs.json")); err != nil {
		logger.Get().Warnw("trainer: история заданий не загружена", "error", err.Error())
	}

	handler := genapi.NewHandler(genapi.Config{
		Prefix: "/api/train",
		Kind:   "train",
		Token:  token,
		Store:  jobStore,
		Capabilities: func() map[string]any {
			caps := map[string]any{
				"surface": "/api/train",
				"version": version.Get().String(),
				"engines": engines,
				"limits": map[string]any{
					"maxActive": *maxActive,
					// Настоящий прогон реализует SFT; dpo — фаза A5 плана.
					"methods": methodsFor(engineName),
					// Потребность прогона в VRAM — её читает гейт и (позже)
					// страница обучения, чтобы оператор видел, по какому числу
					// отказывают. Не переименовывать: имя обещано в
					// docs/operations/trainer.ru.md.
					"vramRequiredMb": gateSettings.RequiredMB,
					// Предел шагов, который принимает движок: прогон с большим
					// числом молча обрезался до него (v3: просили 6598, получили
					// 5000). Оператор должен видеть потолок заранее, а не узнавать
					// из run.json уже после двух часов обучения.
					"maxSteps": trainrun.MaxSteps,
				},
				// Состояние VRAM-гейта: включён, строгий ли, что измерено.
				// Без этого «503 insufficient_vram» выглядит как поломка.
				"vramGate": gate.Snapshot(),
				// Тренер не сосуществует с инференсом на одной карте: это
				// политика, а не эвристика (balancing.train, фаза A4).
				"gpu":    "exclusive",
				"cancel": "queued+running",
			}
			if engineName == EngineQLora {
				// Оператору нужно видеть, чем прогон реально считает: список
				// датасетов в образе и базу по умолчанию. Иначе «датасет не
				// найден» выясняется по 400 вместо capabilities.
				caps["datasets"] = trainrun.AvailableDatasets(realSettings.DatasetsDir)
				caps["baseModel"] = realSettings.BaseModel
				caps["datasetsDir"] = realSettings.DatasetsDir
				caps["seqLen"] = realSettings.SeqLen
				caps["steps"] = realSettings.Steps
			}
			return caps
		},
		Factory: factory,
		Admit: func() *genapi.Refusal {
			r := gate.Admit(context.Background())
			if r == nil {
				return nil
			}
			return &genapi.Refusal{
				Status:     r.Status,
				Code:       r.Code,
				Message:    r.Message,
				Hint:       r.Hint,
				RetryAfter: r.RetryAfter,
				Fields:     r.Fields,
			}
		},
	})

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if *verbose || gateSettings.Enabled || engineName != EngineMock {
		fmt.Printf("trainer: port=%d runs=%s engine=%s max_active=%d vram_gate=enabled required=%dMb strict=%v headroom=%dMb\n",
			*port, *runsDir, engineName, *maxActive, gateSettings.RequiredMB, gateSettings.Strict, gateSettings.HeadroomMB)
	}
	if engineName == EngineQLora {
		fmt.Printf("trainer: qlora python=%s script=%s datasets=%s base=%q seq=%d steps=%d\n",
			realSettings.Python, realSettings.Script, realSettings.DatasetsDir, realSettings.BaseModel,
			realSettings.SeqLen, realSettings.Steps)
	}
	workersrv.Serve(srv, *verbose)
}

// normalizeEngine принимает только известные имена: опечатка в env не должна
// молча оставить синтетику (тогда «настоящий прогон» вернул бы mock-артефакт, и
// это выглядело бы как успех).
func normalizeEngine(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case EngineQLora, "real", "sft":
		return EngineQLora
	case "", EngineMock:
		return EngineMock
	default:
		fmt.Fprintf(os.Stderr, "WARN: неизвестный TRAINER_ENGINE=%q — используется %s (допустимо: %s|%s)\n", v, EngineMock, EngineMock, EngineQLora)
		return EngineMock
	}
}

func methodsFor(engine string) []string {
	if engine == EngineQLora {
		return []string{"sft"}
	}
	return []string{"sft", "dpo"}
}

// engineDescriptor — что именно считает прогон. status отражает не «жив ли
// сервис», а «готова ли обвязка»: для qlora это наличие скрипта в образе.
func engineDescriptor(engine string, s trainrun.Settings) map[string]any {
	if engine != EngineQLora {
		return map[string]any{
			"name":    EngineMock,
			"kind":    "train",
			"status":  "ready",
			"methods": methodsFor(engine),
			"note":    "костяк: прогон синтетический (шаги + run.json), GPU не нужен",
		}
	}
	status := "ready"
	note := "настоящий прогон: python + transformers + peft + bitsandbytes (QLoRA 4-bit)"
	if _, err := os.Stat(s.Script); err != nil {
		status = "missing_script"
		note = "скрипт прогона не найден в образе: " + err.Error()
	}
	return map[string]any{
		"name":    EngineQLora,
		"kind":    "train",
		"status":  status,
		"methods": methodsFor(engine),
		"note":    note,
	}
}
