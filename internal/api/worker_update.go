// worker_update_r900.go — R900: обновление образа cppworker из WebUI.
//
// ЗАЧЕМ. Оператор без SSH/Docker на хосте (офлайн-стенд) всё равно должен
// уметь обновить worker: WebUI → balancer → docker CLI. Это opt-in: по
// умолчанию выключено (LB_WORKER_UPDATE_ENABLED=false), потому что требует
// доступа к docker.sock и хостовому compose-каталогу. Включается отдельным
// override-файлом и документацией (deployments/docker-compose.worker-update.yml).
//
// БЕЗОПАСНОСТЬ. Мы не исполняем произвольный shell: фиксированные аргументы,
// тег проверяется regex, image repo/сервис/пути берутся только из env
// администратора. Маршрут проходит AuthMiddleware (POST — только admin+CSRF).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	workerUpdateDefaultRepo    = "ollama-legion/cppworker"
	workerUpdateDefaultPrefix  = "gpu-"
	workerUpdateDefaultService = "cppworker-gpu"
	// R900: full больше не содержит worker; worker-хост использует profile worker,
	// all-in-one — full+worker. Для пересоздания одного cppworker-gpu достаточно worker.
	workerUpdateDefaultProfile = "worker"
	workerUpdateOutputMax      = 64 << 10
)

var workerUpdateTagReR900 = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type workerUpdateConfigR900 struct {
	Enabled    bool
	ImageRepo  string
	Prefix     string
	Service    string
	Profile    string
	ProjectDir string
	Compose    string
	EnvFile    string
	DockerBin  string
	Timeout    time.Duration
}

type workerUpdateJobR900 struct {
	ID         string `json:"id"`
	Status     string `json:"status"` // running | done | failed
	Tag        string `json:"tag"`
	Image      string `json:"image"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt,omitempty"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
}

var workerUpdateStateR900 = struct {
	mu  sync.Mutex
	job *workerUpdateJobR900
}{}

func envBoolR900(name string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func loadWorkerUpdateConfigR900() workerUpdateConfigR900 {
	project := strings.TrimSpace(os.Getenv("LB_WORKER_UPDATE_PROJECT_DIR"))
	if project == "" {
		project = "/app/update/project"
	}
	compose := strings.TrimSpace(os.Getenv("LB_WORKER_UPDATE_COMPOSE_FILE"))
	if compose == "" {
		compose = filepath.Join(project, "deployments", "docker-compose.stack.yml")
	}
	envFile := strings.TrimSpace(os.Getenv("LB_WORKER_UPDATE_ENV_FILE"))
	if envFile == "" {
		envFile = filepath.Join(project, "deployments", ".env")
	}
	timeoutSec := 900
	if raw := strings.TrimSpace(os.Getenv("LB_WORKER_UPDATE_TIMEOUT_SEC")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			timeoutSec = n
		}
	}
	return workerUpdateConfigR900{
		Enabled:    envBoolR900("LB_WORKER_UPDATE_ENABLED"),
		ImageRepo:  envOrR900("LB_WORKER_UPDATE_IMAGE_REPO", workerUpdateDefaultRepo),
		Prefix:     envOrR900("LB_WORKER_UPDATE_IMAGE_PREFIX", workerUpdateDefaultPrefix),
		Service:    envOrR900("LB_WORKER_UPDATE_SERVICE", workerUpdateDefaultService),
		Profile:    envOrR900("LB_WORKER_UPDATE_PROFILE", workerUpdateDefaultProfile),
		ProjectDir: project,
		Compose:    compose,
		EnvFile:    envFile,
		DockerBin:  envOrR900("LB_WORKER_UPDATE_DOCKER_BIN", "docker"),
		Timeout:    time.Duration(timeoutSec) * time.Second,
	}
}

func envOrR900(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func normalizeWorkerUpdateTagR900(tag string) (string, bool) {
	tag = strings.TrimSpace(tag)
	if strings.HasPrefix(tag, "gpu-") {
		tag = strings.TrimPrefix(tag, "gpu-")
	}
	if !workerUpdateTagReR900.MatchString(tag) {
		return "", false
	}
	return tag, true
}

func workerUpdateImageR900(cfg workerUpdateConfigR900, tag string) string {
	return cfg.ImageRepo + ":" + cfg.Prefix + tag
}

func workerUpdateComposeBaseArgsR900(cfg workerUpdateConfigR900) []string {
	args := []string{"compose", "-f", cfg.Compose, "--env-file", cfg.EnvFile}
	for _, p := range strings.Split(cfg.Profile, ",") {
		if p = strings.TrimSpace(p); p != "" {
			args = append(args, "--profile", p)
		}
	}
	return args
}

func workerUpdateComposeArgsR900(cfg workerUpdateConfigR900) []string {
	args := workerUpdateComposeBaseArgsR900(cfg)
	return append(args, "up", "-d", "--no-deps", "--no-build",
		"--force-recreate", cfg.Service)
}

func appendWorkerUpdateOutputR900(job *workerUpdateJobR900, b []byte) {
	if len(b) == 0 {
		return
	}
	cur := job.Output + string(b)
	if len(cur) > workerUpdateOutputMax {
		cur = cur[len(cur)-workerUpdateOutputMax:]
	}
	job.Output = cur
}

func (s *Server) handleWorkerUpdateR900(w http.ResponseWriter, r *http.Request) {
	cfg := loadWorkerUpdateConfigR900()
	switch r.Method {
	case http.MethodGet:
		_, err := exec.LookPath(cfg.DockerBin)
		available := err == nil
		workerUpdateStateR900.mu.Lock()
		job := workerUpdateStateR900.job
		workerUpdateStateR900.mu.Unlock()
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"enabled": cfg.Enabled, "docker_available": available,
			"image_repo": cfg.ImageRepo, "image_prefix": cfg.Prefix,
			"service": cfg.Service, "profile": cfg.Profile,
			"project_dir": cfg.ProjectDir,
			"hint":        "Включите LB_WORKER_UPDATE_ENABLED и смонтируйте docker.sock + проект по тому же пути (см. deployments/docker-compose.worker-update.yml)",
			"job":         job,
		})
		return
	case http.MethodPost:
		if !cfg.Enabled {
			s.writeJSON(w, http.StatusConflict, map[string]interface{}{
				"error": "worker update is disabled",
				"hint":  "Включите LB_WORKER_UPDATE_ENABLED=true и смонтируйте docker.sock (docker-compose.worker-update.yml)",
			})
			return
		}
		if _, err := exec.LookPath(cfg.DockerBin); err != nil {
			s.writeJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
				"error": "docker CLI is not available in the balancer container",
				"hint":  "Используйте образ balancer с docker-cli и смонтируйте /var/run/docker.sock",
			})
			return
		}
		var req struct {
			Tag string `json:"tag"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		tag, ok := normalizeWorkerUpdateTagR900(req.Tag)
		if !ok {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tag must match [A-Za-z0-9][A-Za-z0-9._-]{0,127}"})
			return
		}

		workerUpdateStateR900.mu.Lock()
		if workerUpdateStateR900.job != nil && workerUpdateStateR900.job.Status == "running" {
			workerUpdateStateR900.mu.Unlock()
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "worker update already running"})
			return
		}
		job := &workerUpdateJobR900{
			ID:        fmt.Sprintf("worker-update-%d", time.Now().UnixNano()),
			Status:    "running",
			Tag:       tag,
			Image:     workerUpdateImageR900(cfg, tag),
			StartedAt: time.Now().UTC().Format(time.RFC3339),
		}
		workerUpdateStateR900.job = job
		workerUpdateStateR900.mu.Unlock()

		go runWorkerUpdateR900(cfg, job)
		s.writeJSON(w, http.StatusAccepted, map[string]interface{}{"job": job})
		return
	default:
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or POST"})
	}
}

func runWorkerUpdateR900(cfg workerUpdateConfigR900, job *workerUpdateJobR900) {
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()

	finish := func(err error) {
		job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		if err != nil {
			job.Status = "failed"
			job.Error = err.Error()
			return
		}
		job.Status = "done"
	}
	run := func(env []string, args ...string) error {
		cmd := exec.CommandContext(ctx, cfg.DockerBin, args...)
		cmd.Env = append(os.Environ(), env...)
		var buf bytes.Buffer
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		err := cmd.Run()
		appendWorkerUpdateOutputR900(job, buf.Bytes())
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("timeout after %s", cfg.Timeout)
		}
		return err
	}

	// Нельзя создавать worker там, где его не было: на control-хосте
	// WebUI=full, worker — на удалённой машине. Иначе кнопка «обновить»
	// подняла бы лишний локальный cppworker. Обновлять можно только уже
	// существующий на этом Docker-хосте контейнер (profile worker).
	psArgs := append(workerUpdateComposeBaseArgsR900(cfg), "ps", "-q", cfg.Service)
	ps := exec.CommandContext(ctx, cfg.DockerBin, psArgs...)
	ps.Env = os.Environ()
	psOut, psErr := ps.Output()
	if psErr != nil {
		finish(fmt.Errorf("docker compose ps %s: %w", cfg.Service, psErr))
		return
	}
	if strings.TrimSpace(string(psOut)) == "" {
		finish(fmt.Errorf("worker service %q is not running on this Docker host "+
			"(profile %s). Remote worker must be updated on its own host or via a local updater",
			cfg.Service, cfg.Profile))
		return
	}

	image := job.Image
	if err := run(nil, "pull", image); err != nil {
		finish(fmt.Errorf("docker pull %s: %w", image, err))
		return
	}
	// Compose смотрит env_file сам; shell env имеет приоритет и задаёт новый тег.
	args := workerUpdateComposeArgsR900(cfg)
	if err := run([]string{"CPPWORKER_GPU_TAG=" + job.Tag}, args...); err != nil {
		finish(fmt.Errorf("docker compose up: %w", err))
		return
	}
	finish(nil)
}
