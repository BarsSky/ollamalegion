// cmd/mediaworker — костяк медиа-воркера: музыка и 3D за одним контрактом.
//
// ЭТА ФАЗА. Движков ещё нет: работает синтетический генератор, который пишет
// настоящие WAV/GLB. Задача костяка — доказать контракт, очередь, артефакты и
// изоляцию от стенда (docs/plans/2026-11-25-finetune-and-media-backends.md).
// Настоящие движки (ACE-Step, Hunyuan3D) подключаются адаптерами на фазе B1/C1,
// не меняя ни этот main, ни genapi.
//
//	mediaworker --port 18096 --artifacts-dir ./data/media
//	mediaworker -healthcheck          # one-shot probe для HEALTHCHECK в Dockerfile
package main

import (
	"context"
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

// defaultBackendID — id бэкенда по умолчанию: mediaworker-<hostname>. Явный
// MEDIA_BACKEND_ID нужен, когда несколько воркеров живут на одном хосте.
func defaultBackendID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "mediaworker"
	}
	return "mediaworker-" + host
}

func main() {
	port := flag.Int("port", workersrv.EnvInt("MEDIA_PORT", 18096), "HTTP API port (default 18096)")
	artifacts := flag.String("artifacts-dir", workersrv.EnvStr("MEDIA_ARTIFACTS_DIR", "./data/media"), "Каталог артефактов (WAV/GLB)")
	steps := flag.Int("mock-steps", workersrv.EnvInt("MEDIA_MOCK_STEPS", 4), "Синтетический прогон: число шагов")
	delayMs := flag.Int("mock-delay-ms", workersrv.EnvInt("MEDIA_MOCK_DELAY_MS", 40), "Синтетический прогон: задержка шага, мс")
	maxActive := flag.Int("max-active", workersrv.EnvInt("MEDIA_MAX_JOBS", 8), "Максимум активных заданий")
	healthCheck := flag.Bool("healthcheck", false, "One-shot проверка /health и выход")
	verbose := flag.Bool("verbose", false, "Подробный лог")
	flag.Parse()

	if *healthCheck {
		workersrv.HealthCheck(*port)
		return
	}

	// R486: вне образа проверка ничего не делает (файла identity.json нет), в
	// образе — сверяет штамп бинаря с запечённым и не даёт стартовать при
	// расхождении. Вызов обязателен для каждого сервиса.
	version.MustVerifyR486("mediaworker")

	token := workersrv.EnvStr("MEDIA_API_TOKEN", "")
	if token == "" {
		fmt.Fprintln(os.Stderr, "WARN: MEDIA_API_TOKEN пуст — API без авторизации (только loopback/dev)")
	}

	// Саморегистрация в балансере (если задан MEDIA_BALANCER_URL). Один раз с
	// повторами: живость дальше проверяет health-check балансера по /health.
	backendID := workersrv.EnvStr("MEDIA_BACKEND_ID", defaultBackendID())
	startRegistration(context.Background(), registerConfig{
		BalancerURL:   workersrv.EnvStr("MEDIA_BALANCER_URL", ""),
		Token:         workersrv.EnvStr("MEDIA_BALANCER_TOKEN", token),
		BackendID:     backendID,
		AdvertiseHost: workersrv.EnvStr("MEDIA_ADVERTISE_HOST", ""),
		Port:          *port,
		Disable:       workersrv.EnvStr("MEDIA_REGISTER_DISABLE", "false") == "true",
	})

	store := genjob.NewStore(*maxActive)
	handler := genapi.NewHandler(genapi.Config{
		Prefix: "/api/media",
		Kind:   "media",
		Token:  token,
		Store:  store,
		Capabilities: func() map[string]any {
			return map[string]any{
				"surface": "/api/media",
				"version": version.Get().String(),
				"engines": []map[string]any{
					{"name": "mock", "kind": "media", "status": "ready", "formats": []string{"wav", "glb"}},
				},
				"limits": map[string]any{
					"maxActive": *maxActive,
					"formats":   []string{"wav", "glb"},
					// Оценка VRAM для гейта балансера (balancing.media).
					// У синтетического движка её нет; реальный адаптер сообщит
					// своё число из профиля модели.
					"vramEstimateMb": 4096,
				},
				"cancel": "queued+running",
				"note":   "костяк: движки подключаются адаптерами (фаза B1/C1)",
			}
		},
		Factory: genapi.MediaFactory(*artifacts, *steps, time.Duration(*delayMs)*time.Millisecond),
	})

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if *verbose {
		fmt.Printf("mediaworker: port=%d artifacts=%s max_active=%d\n", *port, *artifacts, *maxActive)
	}
	workersrv.Serve(srv, *verbose)
}
