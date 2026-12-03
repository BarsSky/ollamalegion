// cmd/mediaworker — медиа-воркер: музыка и 3D за одним контрактом.
//
// ЧТО ЗДЕСЬ ЕСТЬ. Очередь, прогресс, отмена и артефакты (genjob/genapi) плюс
// слой движков (mediaengine): встроенная синтетика для проверок без GPU и
// внешние движки (ACE-Step, Hunyuan3D) по HTTP-протоколу. Воркер не линкуется
// ни с torch, ни с CUDA — движки живут отдельными образами и подключаются
// каталогом JSON (config/media-engine-catalog.json, MEDIA_ENGINE_CATALOG).
//
// ГРАНИЦА ОТВЕТСТВЕННОСТИ. Воркер отвечает за состояние задания и за то, что
// артефакт действительно лежит в каталоге задания нужного формата. Что и как
// считает движок — не его дело; поэтому добавление второго движка не меняет ни
// этот main, ни genapi (docs/features/media-engines.ru.md).
//
//	mediaworker --port 18096 --artifacts-dir ./data/media
//	mediaworker --catalog ./config/media-engine-catalog.json
//	mediaworker -healthcheck          # one-shot probe для HEALTHCHECK в Dockerfile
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
	"ollama-loadbalancer/internal/mediaengine"
	"ollama-loadbalancer/internal/mediahf"
	"ollama-loadbalancer/internal/workersrv"
	"ollama-loadbalancer/pkg/version"
)

// defaultCatalogPath — каталог движков, который кладётся в образ рядом с
// бинарником (docker/mediaworker/Dockerfile). Отсутствие файла — не ошибка:
// воркер поднимется на встроенной синтетике, и это будет видно в capabilities
// (source: builtin).
const defaultCatalogPath = "config/media-engine-catalog.json"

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
	catalogPath := flag.String("catalog", workersrv.EnvStr("MEDIA_ENGINE_CATALOG", ""), "Каталог движков JSON (пусто — встроенная синтетика)")
	// Источники весов: том воркера, лимиты и имя токена хаба. Токен читается
	// из HF_TOKEN (стандарт HuggingFace) или MEDIA_HF_TOKEN (когда на одном
	// хосте несколько воркеров с разными правами).
	hfRoot := flag.String("hf-root", workersrv.EnvStr("MEDIA_HF_ROOT", "./data/media-hf"), "Корень установки весов (HuggingFace)")
	hfMaxFileMB := flag.Int64("hf-max-file-mb", int64(workersrv.EnvInt("MEDIA_HF_MAX_FILE_MB", 65536)), "Лимит одного файла весов, МиБ")
	hfMaxTotalMB := flag.Int64("hf-max-total-mb", int64(workersrv.EnvInt("MEDIA_HF_MAX_TOTAL_MB", 262144)), "Лимит источника весов целиком, МиБ")
	hfConcurrency := flag.Int("hf-concurrency", workersrv.EnvInt("MEDIA_HF_CONCURRENCY", 2), "Параллельных загрузок файлов")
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

	// Движки: каталог (если он есть) или встроенная синтетика. Невалидный
	// каталог — ошибка старта, а не «молча синтетика»: иначе на стенд приехал
	// бы воркер, который генерирует тишину и считает себя исправным.
	//
	// Хранилище весов строится ДО реестра: оно же служит гейтом «весов нет на
	// диске» (Options.ModelStatus), поэтому иначе пришлось бы поднимать реестр
	// дважды.
	hfStore := newHFStore(*hfRoot, *hfMaxFileMB, *hfMaxTotalMB, *hfConcurrency)
	registry, err := mediaengine.LoadRegistry(resolveCatalogPath(*catalogPath), mediaengine.Options{
		ArtifactsDir: *artifacts,
		MockSteps:    *steps,
		MockDelay:    time.Duration(*delayMs) * time.Millisecond,
		ModelStatus: func(engineID string, m mediaengine.ModelSpec) mediaengine.InstallState {
			return mediahf.InstallStateOf(hfStore, engineID, m)
		},
		Warnf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "mediaworker: "+format+"\n", args...)
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: движки медиа не собраны: %v\n", err)
		os.Exit(1)
	}

	store := genjob.NewStore(*maxActive)
	core := genapi.NewHandler(genapi.Config{
		Prefix: "/api/media",
		Kind:   "media",
		Token:  token,
		Store:  store,
		Capabilities: func() map[string]any {
			caps := registry.Capabilities()
			caps["surface"] = "/api/media"
			caps["version"] = version.Get().String()
			caps["cancel"] = "queued+running"
			caps["limits"] = map[string]any{
				"maxActive": *maxActive,
				"formats":   allFormats(registry),
				// Оценка VRAM для гейта балансера (balancing.media): максимум
				// по включённым движкам. Балансер читает ровно это поле
				// (internal/balancer/media_gate.go) — не переименовывать.
				"vramEstimateMb": registry.MaxVRAMEstimateMB(),
			}
			return caps
		},
		Factory: registry.Factory(),
	})

	// Служебная поверхность движков — рядом с контрактом заданий: у воркера
	// одна поверхность (/api/media), а не две (docs/features/media-generation.ru.md §1).
	engines := mediaengine.NewAdmin(registry, token)
	// Источники весов (R842/R843) — третья поверхность того же префикса:
	// наполнение тома не является заданием и не является загрузкой модели.
	hf := mediahf.New(mediahf.Config{
		Registry: registry,
		Store:    hfStore,
		Token:    token,
		Limits:   mediahf.Limits{MaxFileMB: *hfMaxFileMB, MaxTotalMB: *hfMaxTotalMB, Concurrency: *hfConcurrency},
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "mediaworker: "+format+"\n", args...)
		},
	})
	mux := http.NewServeMux()
	mux.Handle("/api/media/engines", engines)
	mux.Handle("/api/media/engines/", engines)
	mux.Handle("/api/media/hf", hf)
	mux.Handle("/api/media/hf/", hf)
	mux.Handle("/", core)

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if *verbose {
		fmt.Printf("mediaworker: port=%d artifacts=%s max_active=%d engines=%s hf_root=%s\n",
			*port, *artifacts, *maxActive, describeEngines(registry), *hfRoot)
	}
	workersrv.Serve(srv, *verbose)
}

// newHFStore — хранилище весов: том, лимиты, клиент хаба из окружения.
//
// ЛИМИТЫ ПРИХОДЯТ АРГУМЕНТАМИ, А НЕ ЧИТАЮТСЯ ЗДЕСЬ ПОВТОРНО: значения уже
// разобраны флагами (флаг + env — один источник), а второй чтение env дало бы
// воркер, у которого гейт считает по флагу, а поверхность /hf/status
// показывает число из окружения. Ровно этот класс расхождений уже был поводом
// для дефекта «литерал типа в политике».
//
// Токен НЕ попадает в каталог движков и в лог: он живёт только в окружении
// воркера и уходит лишь в запросы к хабу.
func newHFStore(root string, maxFileMB, maxTotalMB int64, concurrency int) *hfpull.Store {
	token := workersrv.EnvStr("HF_TOKEN", "")
	if token == "" {
		token = workersrv.EnvStr("MEDIA_HF_TOKEN", "")
	}
	// Абсолютный корень: путь попадает в отказы гейта и в статус («где искать
	// веса»), а относительный путь оператор читал бы от своего текущего каталога,
	// а не от рабочего каталога воркера.
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	// Каталог создаётся на старте: иначе «нет прав на том» выяснялось бы на
	// первой загрузке 10 ГБ, а не при подъёме контейнера.
	if err := os.MkdirAll(root, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "WARN: корень весов %s не создан: %v (загрузка моделей будет падать)\n", root, err)
	}
	client := hfpull.NewClient(hfpull.Config{
		Endpoint: workersrv.EnvStr("HF_ENDPOINT", ""),
		Token:    token,
	})
	return &hfpull.Store{
		Root:          root,
		Client:        client,
		MaxFileBytes:  maxFileMB << 20,
		MaxTotalBytes: maxTotalMB << 20,
		Concurrency:   concurrency,
		Retries:       3,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "mediaworker: "+format+"\n", args...)
		},
	}
}

// resolveCatalogPath — путь каталога движков: явный (флаг/env) или штатный
// файл рядом с бинарником. Пустая строка означает встроенную синтетику.
func resolveCatalogPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if st, err := os.Stat(defaultCatalogPath); err == nil && !st.IsDir() {
		return defaultCatalogPath
	}
	// Тот же каталог, но рядом с исполняемым файлом: в образе WORKDIR может
	// быть другим, а каталог лежит рядом с бинарником (/app/config/...).
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), defaultCatalogPath)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return ""
}

func describeEngines(reg *mediaengine.Registry) string {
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

// allFormats — форматы, которые реально умеют включённые движки. Список нужен
// клиенту: по нему он выбирает формат до запроса, а не узнаёт о несовместимости
// из 400.
func allFormats(reg *mediaengine.Registry) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 6)
	for _, e := range reg.Engines() {
		for _, m := range e.Models() {
			for _, f := range m.Formats {
				if !seen[f] {
					seen[f] = true
					out = append(out, f)
				}
			}
		}
	}
	return out
}
