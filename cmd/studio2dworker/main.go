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
	"path/filepath"
	"time"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/studio2d"
	"ollama-loadbalancer/internal/workersrv"
	"ollama-loadbalancer/pkg/version"
)

func main() {
	port := flag.Int("port", workersrv.EnvInt("STUDIO2D_PORT", 18110), "HTTP API port (default 18110)")
	dataDir := flag.String("data-dir", workersrv.EnvStr("STUDIO2D_DATA_DIR", "./data/studio2d"), "Data directory for projects and artifacts")
	maxProjectMB := flag.Int("max-project-mb", workersrv.EnvInt("STUDIO2D_MAX_PROJECT_MB", 64), "Maximum project size, MiB")
	maxProjects := flag.Int("max-projects", workersrv.EnvInt("STUDIO2D_MAX_PROJECTS", studio2d.DefaultMaxProjects), "Maximum number of projects")
	maxActive := flag.Int("max-active", workersrv.EnvInt("STUDIO2D_MAX_JOBS", 4), "Maximum active export jobs")
	healthCheck := flag.Bool("healthcheck", false, "One-shot /health check and exit")
	verbose := flag.Bool("verbose", false, "Verbose logging")
	flag.Parse()

	if *healthCheck {
		workersrv.HealthCheck(*port)
		return
	}
	version.MustVerifyR486("studio2dworker")

	token := workersrv.EnvStr("STUDIO2D_API_TOKEN", "")
	if token == "" {
		fmt.Fprintln(os.Stderr, "WARN: STUDIO2D_API_TOKEN is empty — API without auth (loopback/dev only)")
	}

	store, err := studio2d.NewStore(*dataDir, studio2d.Options{
		MaxProjectBytes: *maxProjectMB << 20,
		MaxProjects:     *maxProjects,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: studio2d store not opened: %v\n", err)
		os.Exit(1)
	}

	jobStore := genjob.NewStore(*maxActive)
	if err := jobStore.AttachPersistence(filepath.Join(*dataDir, "jobs.json")); err != nil {
		fmt.Fprintf(os.Stderr, "WARN: studio2d job history not loaded: %v\n", err)
	}
	projectsHandler := studio2d.NewHandler(store, token)
	jobHandler := genapi.NewHandler(genapi.Config{
		Prefix: "/api/v1/studio2d",
		Kind:   "studio2d-export",
		Token:  token,
		Store:  jobStore,
		Capabilities: func() map[string]any {
			return map[string]any{
				"surface":         "/api/v1/studio2d",
				"kind":            "studio2d",
				"projects":        true,
				"exports":         []string{"spritesheet"},
				"engines":         []string{"generic", "godot", "unity", "flutter"},
				"maxProjectBytes": store.MaxProjectBytes(),
				"maxProjects":     store.MaxProjects(),
				"maxActive":       *maxActive,
			}
		},
		Factory:         studio2d.NewExportFactory(store, studio2d.ExportArtifactsDir(*dataDir)),
		QueueFullStatus: http.StatusConflict,
	})
	mux := http.NewServeMux()
	mux.Handle("/api/v1/studio2d/projects", projectsHandler)
	mux.Handle("/api/v1/studio2d/projects/", projectsHandler)
	mux.Handle("/api/v1/studio2d/health", projectsHandler)
	mux.Handle("/", jobHandler)

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if *verbose {
		fmt.Printf("studio2dworker: port=%d data=%s max_project_mb=%d max_projects=%d max_active=%d\n",
			*port, store.Dir(), *maxProjectMB, *maxProjects, *maxActive)
	}
	workersrv.Serve(srv, *verbose)
}
