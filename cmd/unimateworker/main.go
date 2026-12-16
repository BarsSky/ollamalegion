// cmd/unimateworker — воркер генерации 3D-анимаций (UniMate) без GPU и cgo.
//
// ЧТО ЗДЕСЬ ЕСТЬ. Очередь/прогресс/отмена/артефакты (genapi + genjob), риги-
// активы с разметкой (internal/unimate/assets.go), каталог движков (синтетика
// + http_json к unimate-engine) и выбор модели под задание. Тяжёлый
// torch/bpy/веса живут в образе движка; воркер остаётся ~30 МБ бинарником.
//
//	unimateworker --port 18100 --artifacts-dir ./data/unimate \
//	               --assets-dir ./data/unimate-assets \
//	               --catalog ./config/unimate-catalog.json
//	unimateworker -healthcheck
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/hfpull"
	"ollama-loadbalancer/internal/unimate"
	"ollama-loadbalancer/internal/workersrv"
	"ollama-loadbalancer/pkg/version"
)

const defaultCatalogPath = "config/unimate-catalog.json"

func defaultBackendID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "unimateworker"
	}
	return "unimateworker-" + host
}

func main() {
	port := flag.Int("port", workersrv.EnvInt("UNIMATE_PORT", 18100), "HTTP API port (default 18100)")
	artifacts := flag.String("artifacts-dir", workersrv.EnvStr("UNIMATE_ARTIFACTS_DIR", "./data/unimate"), "Каталог заданий/артефактов")
	assetsDir := flag.String("assets-dir", workersrv.EnvStr("UNIMATE_ASSETS_DIR", "./data/unimate-assets"), "Каталог ригов-активов")
	steps := flag.Int("mock-steps", workersrv.EnvInt("UNIMATE_MOCK_STEPS", unimate.DefaultMockSteps), "Синтетика: число шагов")
	delayMs := flag.Int("mock-delay-ms", workersrv.EnvInt("UNIMATE_MOCK_DELAY_MS", 40), "Синтетика: задержка шага, мс")
	maxActive := flag.Int("max-active", workersrv.EnvInt("UNIMATE_MAX_JOBS", unimate.DefaultMaxActiveJobs), "Максимум активных заданий")
	catalogPath := flag.String("catalog", workersrv.EnvStr("UNIMATE_CATALOG", ""), "Каталог движков JSON (пусто — встроенная синтетика)")
	hfRoot := flag.String("hf-root", workersrv.EnvStr("UNIMATE_HF_ROOT", "./data/unimate-hf"), "Корень установленных весов (HuggingFace-раскладка hfpull)")
	assetMaxMB := flag.Int64("assets-max-mb", int64(workersrv.EnvInt("UNIMATE_ASSETS_MAX_MB", unimate.DefaultMaxAssetMB)), "Лимит одного файла рига, МБ")
	promptMax := flag.Int("prompt-max", workersrv.EnvInt("UNIMATE_PROMPT_MAX", unimate.DefaultMaxPromptChars), "Лимит длины промпта, символов")
	maxAssets := flag.Int("max-assets", workersrv.EnvInt("UNIMATE_MAX_ASSETS", unimate.DefaultAssetCountLimit), "Лимит числа ригов-активов")
	healthCheck := flag.Bool("healthcheck", false, "One-shot проверка /health и выход")
	verbose := flag.Bool("verbose", false, "Подробный лог")
	flag.Parse()

	if *healthCheck {
		workersrv.HealthCheck(*port)
		return
	}
	version.MustVerifyR486("unimateworker")

	token := workersrv.EnvStr("UNIMATE_API_TOKEN", "")
	if token == "" {
		fmt.Fprintln(os.Stderr, "WARN: UNIMATE_API_TOKEN пуст — API без авторизации (только loopback/dev)")
	}

	// Саморегистрация. UNIMATE_API_TOKEN исторически используется и как токен
	// воркера, и как токен балансера; явный UNIMATE_BALANCER_TOKEN приоритетнее.
	balancerToken := workersrv.EnvStr("UNIMATE_BALANCER_TOKEN", "")
	if balancerToken == "" {
		balancerToken = token
	}
	startRegistration(context.Background(), registerConfig{
		BalancerURL:   workersrv.EnvStr("UNIMATE_BALANCER_URL", ""),
		Token:         balancerToken,
		BackendID:     workersrv.EnvStr("UNIMATE_BACKEND_ID", defaultBackendID()),
		AdvertiseHost: workersrv.EnvStr("UNIMATE_ADVERTISE_HOST", ""),
		Port:          *port,
		Disable:       workersrv.EnvStr("UNIMATE_REGISTER_DISABLE", "false") == "true",
	})

	// Том весов: состояние читается с диска без сети.
	hfStore := newHFStore(*hfRoot)
	registry, err := unimate.LoadRegistry(resolveCatalogPath(*catalogPath), unimate.Options{
		ArtifactsDir: *artifacts,
		MockSteps:    *steps,
		MockDelay:    time.Duration(*delayMs) * time.Millisecond,
		ModelStatus: func(engineID string, m unimate.ModelSpec) unimate.InstallState {
			return unimate.InstallStateOf(hfStore, engineID, m)
		},
		Warnf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "unimateworker: "+format+"\n", args...)
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: движки анимации не собраны: %v\n", err)
		os.Exit(1)
	}

	assetStore, err := unimate.NewAssetStore(*assetsDir, unimate.AssetOptions{
		MaxBytes:  *assetMaxMB << 20,
		MaxAssets: *maxAssets,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: хранилище ригов не открыто: %v\n", err)
		os.Exit(1)
	}

	jobStore := genjob.NewStore(*maxActive)
	core := genapi.NewHandler(genapi.Config{
		Prefix: "/api/unimate",
		Kind:   "unimate",
		Token:  token,
		Store:  jobStore,
		Capabilities: func() map[string]any {
			caps := registry.Capabilities()
			caps["surface"] = "/api/unimate"
			caps["version"] = version.Get().String()
			caps["cancel"] = "queued+running"
			caps["limits"] = map[string]any{
				"maxActive":      *maxActive,
				"vramEstimateMb": registry.MaxVRAMEstimateMB(),
				"maxPromptChars": *promptMax,
				"maxAssetMb":     *assetMaxMB,
				"maxRepetitions": unimate.DefaultMaxRepetitions,
				"maxJointCount":  unimate.DefaultMaxJointCount,
			}
			return caps
		},
		Factory:         registry.Factory(assetStore, *promptMax),
		JobView:         unimate.JobView,
		JobFilter:       unimate.JobFilter,
		JobListLimit:    100,
		QueueFullStatus: http.StatusConflict,
	})

	assets := unimate.NewAssetsHandler(assetStore, registry, jobStore, token)
	admin := unimate.NewAdmin(registry, token)
	mux := http.NewServeMux()
	mux.Handle("/api/unimate/assets", assets)
	mux.Handle("/api/unimate/assets/", assets)
	mux.Handle("/api/unimate/engines", admin)
	mux.Handle("/api/unimate/engines/", admin)
	mux.Handle("/api/unimate/models", admin)
	mux.Handle("/", core)

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	// Загрузка рига до 150 МБ идёт потоком; ReadTimeout не ставим (иначе
	// медленный клиент рвал бы загрузку), ограничиваем тело MaxBytesReader в
	// AssetsHandler.
	if *verbose {
		fmt.Printf("unimateworker: port=%d artifacts=%s assets=%s max_active=%d prompt_max=%d asset_max_mb=%d hf_root=%s engines=%s\n",
			*port, *artifacts, *assetsDir, *maxActive, *promptMax, *assetMaxMB, *hfRoot, describeEngines(registry))
	}
	workersrv.Serve(srv, *verbose)
}

func newHFStore(root string) *hfpull.Store {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "WARN: корень весов %s не создан: %v\n", root, err)
	}
	return &hfpull.Store{Root: root}
}

// resolveCatalogPath — явный путь (флаг/env) → config/... в cwd → рядом с
// бинарником. Пустая строка означает встроенную синтетику.
func resolveCatalogPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if st, err := os.Stat(defaultCatalogPath); err == nil && !st.IsDir() {
		return defaultCatalogPath
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), defaultCatalogPath)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return ""
}

func describeEngines(reg *unimate.Registry) string {
	out := ""
	for _, e := range reg.Engines() {
		if out != "" {
			out += ","
		}
		out += e.ID() + "/" + e.Kind()
	}
	for _, spec := range reg.Disabled() {
		out += ",(" + spec.ID + "/" + spec.Kind + ":off)"
	}
	return out + " src=" + reg.Source()
}
