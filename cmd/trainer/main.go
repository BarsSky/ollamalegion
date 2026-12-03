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

	// R853: саморегистрация в балансере как бэкенд типа trainer (если задан
	// TRAINER_BALANCER_URL). Без неё страница «Обучение» не может выбрать этот
	// тренажёр, а балансер не знает его адреса и порта.
	startTrainerRegistration(context.Background(), trainerRegisterConfigFromEnv(*port, token))

	// Настройки гейта: env, затем флаг (флаг перекрывает env — как у остальных
	// параметров воркера).
	gateSettings := traingate.FromEnv(func(name string) string { return workersrv.EnvStr(name, "") })
	if *requiredMB > 0 {
		gateSettings.RequiredMB = *requiredMB
	}
	gate := traingate.New(gateSettings, nil)

	realSettings := trainrun.SettingsFromEnv(func(name string) string { return workersrv.EnvStr(name, "") })
	realSettings.RunsDir = *runsDir
	// R845: реестр движков. Он строится ВСЕГДА, даже под mock: витрина обязана
	// показывать, что этот образ умеет, а чего в нём нет (статусы считаются по
	// наличию скриптов).
	registry := trainrun.NewRegistry(realSettings)
	engineName := normalizeEngine(*engine, registry)

	factory := genapi.TrainFactory(*runsDir, *steps, time.Duration(*delayMs)*time.Millisecond)
	if engineName != EngineMock {
		registry.SetActive(engineName)
		factory = registry.Factory()
	}

	engines := engineCards(engineName, registry, realSettings)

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
					// Методы активного движка: какие training-методы этот образ
					// реально считает (dpo появится вместе со своим движком).
					"methods": methodsFor(engineName, registry),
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
				// R845: какой движок активен и сколько доступно — без этого
				// «почему запустился не тот движок» выясняется по логам.
				"activeEngine": engineName,
				"enginesReady": countReady(registry),
			}
			// R807: на КАКОМ воркере идёт обучение и чем он себя считает. В
			// установке может быть несколько тренеров (разные хосты/образы), и
			// оператор обязан видеть, к какому именно он подключился: иначе
			// «почему у меня старая версия/другие лимиты» выясняется по логам.
			caps["identity"] = map[string]any{
				"service":   version.Get().Service,
				"version":   version.Get().Version,
				"imageTag":  version.Get().ImageTag,
				"commit":    version.Get().Commit,
				"buildDate": version.Get().BuildDate,
			}
			if host, herr := os.Hostname(); herr == nil {
				caps["host"] = host
			}
			caps["runsDir"] = *runsDir
			// R820: каталог датасетов виден ВСЕГДА, а не только у qlora: странице
			// нужен путь, чтобы сказать «положите файл сюда» даже когда движок mock
			// (или скрипт не найден). Список — из общего разбора (InspectDatasets),
			// чтобы страница не звала две ручки за одним и тем же.
			caps["datasetsDir"] = realSettings.DatasetsDir
			caps["datasets"] = trainrun.AvailableDatasets(realSettings.DatasetsDir)
			// Задания, которые можно продолжить: чекпоинт + адаптер на томе.
			caps["resumable"] = trainrun.ResumableRuns(*runsDir, 20)
			// Предупреждения, которые страница показывает ДО постановки задания:
			// «карты не хватит», «движок не готов», «датасетов нет».
			//
			// R807.1: сначала СПРАШИВАЕМ гейт (Verdict измеряет свободную VRAM), а не
			// читаем Snapshot. У свежесозданного контейнера кэш замера пуст, и
			// Snapshot не содержит freeMb — предупреждение «карты не хватит» не
			// показывалось ровно тогда, когда оно нужнее всего (сразу после
			// рестарта). Замер — один nvidia-smi, вызывается раз в 15 с страницей.
			verdict := gate.Verdict(context.Background())
			gateSnap := map[string]any{
				"enabled":    gateSettings.Enabled,
				"strict":     gateSettings.Strict,
				"requiredMb": gateSettings.RequiredMB,
				"headroomMb": gateSettings.HeadroomMB,
				"allowed":    verdict.Allowed,
			}
			if verdict.FreeMB > 0 {
				gateSnap["freeMb"] = verdict.FreeMB
				gateSnap["freeSource"] = verdict.Source
			}
			if verdict.ReasonCode != "" {
				gateSnap["reasonCode"] = string(verdict.ReasonCode)
				gateSnap["message"] = verdict.Message
				gateSnap["hint"] = verdict.Hint
			}
			caps["vramGate"] = gateSnap
			caps["warnings"] = trainerWarnings(gateSnap, engineName, realSettings)
			if !verdict.Allowed && verdict.Message != "" {
				// Тот же отказ, который будет 503 при постановке, — но заранее и с числами.
				caps["warnings"] = append(caps["warnings"].([]string), "гейт сейчас откажет: "+verdict.Message)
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
		// R807: где файлы прогона — страница «Обучение» показывает хвост лога и
		// историю шагов, не требуя docker exec.
		JobLog: func(id string) string { return filepath.Join(*runsDir, id, trainrun.TrainLog) },
		JobProgress: func(id string) string {
			return filepath.Join(*runsDir, id, "progress.jsonl")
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

	// R820/R821: ручки ДАННЫХ и ЖЕЛЕЗА монтируются перед контрактом заданий.
	// datasetRoutesR820 забирает себе точные пути (/api/train/datasets*, /api/train/hardware),
	// всё остальное — включая /health и проверку токена — уходит в genapi.
	rootHandler := datasetRoutesR820(handler, token, realSettings)
	// R845: витрина движков — перед контрактом заданий, как и ручки данных:
	// точные пути /api/train/engines* забирает она, остальное уходит дальше.
	rootHandler = trainrun.EngineRoutes(rootHandler, registry, func(r *http.Request) bool {
		return trainerAuthorizedR820(r, token)
	})

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           rootHandler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if *verbose || gateSettings.Enabled || engineName != EngineMock {
		fmt.Printf("trainer: port=%d runs=%s engine=%s max_active=%d vram_gate=enabled required=%dMb strict=%v headroom=%dMb\n",
			*port, *runsDir, engineName, *maxActive, gateSettings.RequiredMB, gateSettings.Strict, gateSettings.HeadroomMB)
	}
	if engineName != EngineMock {
		active, _ := registry.Get(engineName)
		fmt.Printf("trainer: engine=%s (%s) python=%s script=%s datasets=%s base=%q seq=%d steps=%d\n",
			active.ID, active.Status, realSettings.Python, realSettings.Script,
			realSettings.DatasetsDir, realSettings.BaseModel, realSettings.SeqLen, realSettings.Steps)
		fmt.Printf("trainer: engines ready=%d of %d\n", countReady(registry), len(registry.IDs()))
	}
	workersrv.Serve(srv, *verbose)
}

// normalizeEngine принимает только известные имена: опечатка в env не должна
// молча оставить синтетику (тогда «настоящий прогон» вернул бы mock-артефакт, и
// это выглядело бы как успех).
// trainerWarnings — предупреждения, которые страница показывает ДО постановки
// задания (R807).
//
// ЗАЧЕМ. Сейчас «карты не хватит» и «датасетов нет» выясняются ответом 400/503
// после заполнения формы. Оператор должен видеть это на странице, а не методом
// проб: причина отказа VRAM-гейта — число, а не догадка.
func trainerWarnings(gate map[string]any, engineName string, s trainrun.Settings) []string {
	out := []string{}
	if engineName == EngineQLora {
		if len(trainrun.AvailableDatasets(s.DatasetsDir)) == 0 {
			out = append(out, "в каталоге датасетов нет *.jsonl — положите файл в "+s.DatasetsDir)
		}
		if strings.TrimSpace(s.BaseModel) == "" {
			out = append(out, "база по умолчанию не задана (TRAINER_BASE_MODEL) — укажите поле base в задании")
		}
	}
	enabled, _ := gate["enabled"].(bool)
	if enabled {
		freeMb := intFromAny(gate["freeMb"])
		reqMb := intFromAny(gate["requiredMb"])
		headroom := intFromAny(gate["headroomMb"])
		if freeMb > 0 && reqMb > 0 && freeMb < reqMb+headroom {
			out = append(out, fmt.Sprintf(
				"VRAM-гейт откажет: свободно %d МБ, нужно %d МБ + запас %d МБ. Остановите текстовый воркер (docker compose stop cppworker-gpu) или уменьшите seq/базу",
				freeMb, reqMb, headroom))
		}
	}
	return out
}

func intFromAny(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

// normalizeEngine приводит значение env/флага к id движка реестра.
//
// R845: допустимы и старые имена (qlora/real/sft → sft-qlora), и id любого
// движка витрины. Неизвестное значение НЕ становится молча mock: это была бы
// подмена настоящего прогона синтетикой (см. прежний комментарий ниже).
func normalizeEngine(v string, reg *trainrun.Registry) string {
	value := strings.ToLower(strings.TrimSpace(v))
	switch value {
	case "", EngineMock:
		if reg != nil {
			// Витрина обязана говорить «активен mock»: иначе карточка sft-qlora
			// выглядит активной, хотя прогоны синтетические.
			reg.SetActiveID(EngineMock)
		}
		return EngineMock
	case EngineQLora, "real", "sft", "sft-qlora":
		value = trainrun.DefaultEngineID
	}
	if reg != nil {
		if reg.SetActive(value) {
			return value
		}
	}
	fmt.Fprintf(os.Stderr, "WARN: неизвестный TRAINER_ENGINE=%q — используется %s (движки: %s|%s)\n",
		v, EngineMock, EngineMock, strings.Join(regIDs(reg), "|"))
	return EngineMock
}

// regIDs — id движков для сообщения (nil-реестр не должен ронять старт).
func regIDs(reg *trainrun.Registry) []string {
	if reg == nil {
		return []string{trainrun.DefaultEngineID}
	}
	return reg.IDs()
}

// countReady — сколько движков реально доступно в этом образе.
func countReady(reg *trainrun.Registry) int {
	if reg == nil {
		return 0
	}
	ready := 0
	for _, e := range reg.List() {
		if e.Status == trainrun.EngineReady {
			ready++
		}
	}
	return ready
}

// methodsFor — training-методы активного движка. Для mock сохраняется прежнее
// поведение (sft+dpo): синтетика проверяет контракт обоих методов.
func methodsFor(engineName string, reg *trainrun.Registry) []string {
	if engineName == EngineMock {
		return []string{"sft", "dpo"}
	}
	if reg != nil {
		if desc, ok := reg.Get(engineName); ok {
			switch desc.ID {
			case "dpo":
				return []string{"dpo"}
			case "sft-qlora", "sft-full", "pretrain", "distill":
				return []string{"sft"}
			}
			if desc.Kind == "postprocess" {
				return []string{}
			}
		}
	}
	return []string{"sft"}
}

// engineCards — витрина для capabilities.
//
// Форма совместима со старой страницей: поле name (= id) она читает как раньше,
// новые поля (title/teaches/status/requires) добавляются рядом. Так обновление
// воркера не ломает страницу до её собственного обновления.
func engineCards(engineName string, reg *trainrun.Registry, s trainrun.Settings) []map[string]any {
	out := make([]map[string]any, 0, 8)
	if engineName == EngineMock {
		out = append(out, map[string]any{
			"id":      EngineMock,
			"name":    EngineMock,
			"kind":    "train",
			"status":  "ready",
			"active":  true,
			"teaches": "Синтетика: проверяет контракт (очередь, прогресс, отмену, артефакты) без GPU и без весов.",
			"note":    "костяк: прогон синтетический (шаги + run.json), GPU не нужен",
			"methods": methodsFor(EngineMock, reg),
		})
	}
	if reg == nil {
		return out
	}
	for _, desc := range reg.List() {
		out = append(out, map[string]any{
			"id":         desc.ID,
			"name":       desc.ID,
			"title":      desc.Title,
			"kind":       desc.Kind,
			"teaches":    desc.Teaches,
			"status":     desc.Status,
			"statusNote": desc.StatusNote,
			"active":     desc.Active,
			"custom":     desc.Custom,
			"methods":    methodsFor(desc.ID, reg),
			"dataset":    desc.Dataset,
			"params":     desc.Params,
			"requires":   desc.Requires,
			"artifacts":  desc.Artifacts,
			"docs":       desc.Docs,
			"command":    desc.Command,
		})
	}
	return out
}
