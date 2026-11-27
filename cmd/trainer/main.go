// cmd/trainer — костяк тренера: очередь прогонов, прогресс, отмена и артефакты.
//
// ЭТА ФАЗА. Прогон синтетический (шаги + run.json): задача костяка — доказать
// контракт и способ доступа из WebUI, не занимая GPU. Настоящий тренер
// (Unsloth/LLaMA-Factory + torch) подключается на фазе A1 как адаптер, не меняя
// genapi: контракт у настоящего прогона тот же (queued → running → completed).
//
//	trainer --port 18097 --runs-dir ./data/train
//	trainer -healthcheck          # one-shot probe для HEALTHCHECK в Dockerfile
//
// ВАЖНО ПРО СОСУЩЕСТВОВАНИЕ. Тренер по умолчанию считается эксклюзивным
// владельцем GPU (balancing.train, фаза A4). На стенде его поднимают только
// профилем compose `train`, а текстовый воркер останавливают или переносят на
// другую карту — иначе 9B-прогон и инференс делят VRAM и оба падают по OOM.
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/workersrv"
	"ollama-loadbalancer/pkg/version"
)

func main() {
	port := flag.Int("port", workersrv.EnvInt("TRAINER_PORT", 18097), "HTTP API port (default 18097)")
	runsDir := flag.String("runs-dir", workersrv.EnvStr("TRAINER_RUNS_DIR", "./data/train"), "Каталог прогонов (адаптеры, логи, артефакты)")
	steps := flag.Int("mock-steps", workersrv.EnvInt("TRAINER_MOCK_STEPS", 10), "Синтетический прогон: число шагов")
	delayMs := flag.Int("mock-delay-ms", workersrv.EnvInt("TRAINER_MOCK_DELAY_MS", 60), "Синтетический прогон: задержка шага, мс")
	maxActive := flag.Int("max-active", workersrv.EnvInt("TRAINER_MAX_JOBS", 1), "Максимум активных прогонов (обучение — эксклюзивно)")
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

	store := genjob.NewStore(*maxActive)
	handler := genapi.NewHandler(genapi.Config{
		Prefix: "/api/train",
		Kind:   "train",
		Token:  token,
		Store:  store,
		Capabilities: func() map[string]any {
			return map[string]any{
				"surface": "/api/train",
				"version": version.Get().String(),
				"engines": []map[string]any{
					{"name": "mock", "kind": "train", "status": "ready", "methods": []string{"sft", "dpo"}},
				},
				"limits": map[string]any{
					"maxActive": *maxActive,
					"methods":   []string{"sft", "dpo"},
				},
				// Тренер не сосуществует с инференсом на одной карте: это
				// политика, а не эвристика (balancing.train, фаза A4).
				"gpu":    "exclusive",
				"cancel": "queued+running",
				"note":   "костяк: прогон синтетический; Unsloth/torch подключается на фазе A1",
			}
		},
		Factory: genapi.TrainFactory(*runsDir, *steps, time.Duration(*delayMs)*time.Millisecond),
	})

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if *verbose {
		fmt.Printf("trainer: port=%d runs=%s max_active=%d\n", *port, *runsDir, *maxActive)
	}
	workersrv.Serve(srv, *verbose)
}
