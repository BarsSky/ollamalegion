// cmd/studio2dworker — серверный воркер 2D-студии.
//
// R1015 (2026-12-20): первый серверный срез. Хранит клиентские проекты
// .studio2d.json на диске (projects/<id>.json + meta/<id>.json) и отдаёт
// админ-API /api/v1/studio2d/projects. Это модульный сервис, а не тип бэкенда:
// клиентской поверхности /v1/* у него нет, imageworker не затрагивается.
//
//	studio2dworker --port 18110 --data-dir ./data/studio2d
//	studio2dworker -healthcheck
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"ollama-loadbalancer/internal/studio2d"
	"ollama-loadbalancer/internal/workersrv"
	"ollama-loadbalancer/pkg/version"
)

func main() {
	port := flag.Int("port", workersrv.EnvInt("STUDIO2D_PORT", 18110), "HTTP API port (default 18110)")
	dataDir := flag.String("data-dir", workersrv.EnvStr("STUDIO2D_DATA_DIR", "./data/studio2d"), "Каталог проектов и артефактов")
	maxProjectMB := flag.Int("max-project-mb", workersrv.EnvInt("STUDIO2D_MAX_PROJECT_MB", 64), "Лимит одного проекта, МиБ")
	maxProjects := flag.Int("max-projects", workersrv.EnvInt("STUDIO2D_MAX_PROJECTS", studio2d.DefaultMaxProjects), "Максимум проектов")
	healthCheck := flag.Bool("healthcheck", false, "One-shot проверка /health и выход")
	verbose := flag.Bool("verbose", false, "Подробный лог")
	flag.Parse()

	if *healthCheck {
		workersrv.HealthCheck(*port)
		return
	}
	version.MustVerifyR486("studio2dworker")

	token := workersrv.EnvStr("STUDIO2D_API_TOKEN", "")
	if token == "" {
		fmt.Fprintln(os.Stderr, "WARN: STUDIO2D_API_TOKEN пуст — API без авторизации (только loopback/dev)")
	}

	store, err := studio2d.NewStore(*dataDir, studio2d.Options{
		MaxProjectBytes: *maxProjectMB << 20,
		MaxProjects:     *maxProjects,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: хранилище studio2d не открыто: %v\n", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           studio2d.NewHandler(store, token),
		ReadHeaderTimeout: 10 * time.Second,
	}
	if *verbose {
		fmt.Printf("studio2dworker: port=%d data=%s max_project_mb=%d max_projects=%d\n",
			*port, store.Dir(), *maxProjectMB, *maxProjects)
	}
	workersrv.Serve(srv, *verbose)
}
