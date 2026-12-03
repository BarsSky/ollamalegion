package trainrun

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ollama-loadbalancer/internal/genjob"
)

func TestParseProgress(t *testing.T) {
	tests := []struct {
		name   string
		line   string
		ok     bool
		step   int
		total  int
		loss   float64
		tokSec float64
	}{
		{name: "полная строка", line: "PROGRESS step=3/50 loss=1.2345 lr=0.0002 tok_s=812.5", ok: true, step: 3, total: 50, loss: 1.2345, tokSec: 812.5},
		{name: "без tok_s", line: "PROGRESS step=1/10 loss=2.5", ok: true, step: 1, total: 10, loss: 2.5},
		{name: "нет total", line: "PROGRESS step=3 loss=1.0", ok: false},
		{name: "чужой префикс", line: "[smoke] шаг 3/50", ok: false},
		{name: "мусор в полях", line: "PROGRESS step=x/50 loss=abc", ok: false},
		{name: "пустая", line: "", ok: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev, ok := ParseProgress(tc.line)
			if ok != tc.ok {
				t.Fatalf("ok=%v, ждали %v (строка %q)", ok, tc.ok, tc.line)
			}
			if !tc.ok {
				return
			}
			if ev.Step != tc.step || ev.Total != tc.total {
				t.Fatalf("step=%d/%d, ждали %d/%d", ev.Step, ev.Total, tc.step, tc.total)
			}
			if ev.HasLoss && ev.Loss != tc.loss {
				t.Fatalf("loss=%v, ждали %v", ev.Loss, tc.loss)
			}
			if tc.tokSec != 0 && (!ev.HasTokRate || ev.TokPerSec != tc.tokSec) {
				t.Fatalf("tok_s=%v (есть=%v), ждали %v", ev.TokPerSec, ev.HasTokRate, tc.tokSec)
			}
		})
	}
}

func TestPercentBounds(t *testing.T) {
	if got := Percent(Event{Step: 50, Total: 50}); got != 99 {
		t.Fatalf("последний шаг: %d, ждали 99 (100 ставит store)", got)
	}
	if got := Percent(Event{Step: 1, Total: 1000}); got != 1 {
		t.Fatalf("первый шаг из 1000: %d, ждали 1", got)
	}
	if got := Percent(Event{}); got != 0 {
		t.Fatalf("пустое событие: %d, ждали 0", got)
	}
}

func testSettings(t *testing.T) Settings {
	t.Helper()
	dir := t.TempDir()
	datasets := filepath.Join(dir, "datasets")
	runs := filepath.Join(dir, "runs")
	for _, d := range []string{datasets, runs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(datasets, "demo.jsonl"), []byte(`{"prompt":"a","response":"b"}`+"\n"), 0o644); err != nil {
		t.Fatalf("dataset: %v", err)
	}
	return Settings{
		Python:      "python3",
		Script:      "/app/train/sft_qlora.py",
		DatasetsDir: datasets,
		RunsDir:     runs,
		BaseModel:   "/app/models/qwen35-4b-bnb4",
		Steps:       50,
		SeqLen:      512,
		LR:          2e-4,
		Seed:        42,
	}
}

func TestFactoryValidation(t *testing.T) {
	s := testSettings(t)

	if _, err := Factory(s)(map[string]any{}); err == nil || !strings.Contains(err.Error(), "dataset не задан") {
		t.Fatalf("пустой датасет: ждали понятную ошибку, получили %v", err)
	}
	if _, err := Factory(s)(map[string]any{"dataset": "missing"}); err == nil || !strings.Contains(err.Error(), "не найден") {
		t.Fatalf("отсутствующий датасет: получили %v", err)
	}
	if _, err := Factory(s)(map[string]any{"dataset": "demo", "method": "dpo"}); err == nil || !strings.Contains(err.Error(), "не поддержан") {
		t.Fatalf("dpo: получили %v", err)
	}
	if _, err := Factory(s)(map[string]any{"dataset": "demo", "lr": 5}); err == nil || !strings.Contains(err.Error(), "lr") {
		t.Fatalf("lr вне диапазона: получили %v", err)
	}
	if _, err := Factory(s)(map[string]any{"dataset": "../outside"}); err == nil || !strings.Contains(err.Error(), "вне каталога") {
		t.Fatalf("выход из каталога датасетов: получили %v", err)
	}

	// Базы нет ни в теле, ни в настройках — 400 с подсказкой про env.
	noBase := s
	noBase.BaseModel = ""
	if _, err := Factory(noBase)(map[string]any{"dataset": "demo"}); err == nil || !strings.Contains(err.Error(), "TRAINER_BASE_MODEL") {
		t.Fatalf("база не задана: получили %v", err)
	}

	spec, err := Factory(s)(map[string]any{
		"dataset": "demo",
		"steps":   json.Number("0"),
		"seq":     json.Number("10"),
		"batch":   json.Number("99"),
	})
	if err != nil {
		t.Fatalf("валидное тело: %v", err)
	}
	if spec.Kind != "train" || spec.Work == nil {
		t.Fatalf("spec: kind=%q work=%v", spec.Kind, spec.Work != nil)
	}

	opts, err := parseBody(s, map[string]any{"dataset": "demo", "steps": json.Number("0"), "seq": json.Number("10"), "batch": json.Number("99")})
	if err != nil {
		t.Fatalf("parseBody: %v", err)
	}
	if opts.Steps != 1 || opts.SeqLen != MinSeqLen || opts.Batch != MaxBatch {
		t.Fatalf("границы не применены: %+v", opts)
	}
}

func TestArgv(t *testing.T) {
	s := testSettings(t)
	opts := Options{DatasetPath: "/app/datasets/demo.jsonl", Base: "/app/models/q4b", Steps: 7, SeqLen: 256, LR: 0.0002, Batch: 1}
	argv := Argv(s, opts, "/app/data/train/job-1")
	joined := strings.Join(argv, " ")
	for _, want := range []string{"--dataset /app/datasets/demo.jsonl", "--base /app/models/q4b", "--out /app/data/train/job-1", "--steps 7", "--seq 256", "--batch 1", "--seed 42"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("в argv нет %q: %s", want, joined)
		}
	}
}

// fakeRunner печатает строки прогресса и оставляет артефакты так же, как это
// сделал бы python: тест проверяет проводку, а не torch.
// fakeRunner — поддельный python прогона: шаги PROGRESS, run.json, адаптер.
//
// pause — пауза между строками прогресса. Нужна там, где тест наблюдает
// ПРОМЕЖУТОЧНЫЙ прогресс снаружи (карточка задания): без паузы прогон
// заканчивается быстрее, чем опрашивающий успевает увидеть хоть один шаг, и
// тест падает «прогресс не передавался» случайным образом.
func fakeRunner(t *testing.T, steps int, pause ...time.Duration) Runner {
	t.Helper()
	stepPause := time.Duration(0)
	if len(pause) > 0 {
		stepPause = pause[0]
	}
	return func(_ context.Context, argv []string, stdout, stderr io.Writer) error {
		outDir := ""
		for i := 0; i+1 < len(argv); i++ {
			if argv[i] == "--out" {
				outDir = argv[i+1]
			}
		}
		if outDir == "" {
			t.Fatal("в argv нет --out")
		}
		must := func(v any) []byte {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("json: %v", err)
			}
			return b
		}
		for i := 1; i <= steps; i++ {
			if _, err := stdout.Write([]byte("PROGRESS step=" + strconv.Itoa(i) + "/" + strconv.Itoa(steps) + " loss=1.5 tok_s=100\n")); err != nil {
				return err
			}
			if stepPause > 0 {
				time.Sleep(stepPause)
			}
		}
		if _, err := stdout.Write([]byte("STAGE saving\n")); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(outDir, "run.json"), must(map[string]any{"steps": steps, "engine": "fake"}), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(outDir, "adapter_model.safetensors"), []byte("fake-weights"), 0o644); err != nil {
			return err
		}
		_ = stderr
		return nil
	}
}

func TestRunThroughStore(t *testing.T) {
	s := testSettings(t)
	store := genjob.NewStore(1)
	job, err := store.Create("train", "q4b", nil)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	var mu sync.Mutex
	maxProgress := 0
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
				if cur, ok := store.Get(job.ID); ok {
					mu.Lock()
					if cur.Progress > maxProgress {
						maxProgress = cur.Progress
					}
					mu.Unlock()
				}
			}
		}
	}()

	opts := Options{DatasetPath: filepath.Join(s.DatasetsDir, "demo.jsonl"), DatasetName: "demo", Base: s.BaseModel, Method: "sft", Steps: 4, SeqLen: 64, LR: 2e-4, Batch: 1}
	store.Run(context.Background(), job.ID, func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error) {
		// Пауза между шагами: тест читает ПРОМЕЖУТОЧНЫЙ прогресс из карточки.
		return Run(ctx, s, opts, p.ID(), p, fakeRunner(t, 4, 3*time.Millisecond))
	})
	close(stop)

	cur, ok := store.Get(job.ID)
	if !ok {
		t.Fatal("задание исчезло")
	}
	if cur.State != genjob.StateCompleted {
		t.Fatalf("состояние %q (%s), ждали completed", cur.State, cur.Error)
	}
	if len(cur.Artifacts) != 2 {
		t.Fatalf("артефакты: %+v, ждали run.json + adapter", cur.Artifacts)
	}
	mu.Lock()
	seen := maxProgress
	mu.Unlock()
	if seen <= 0 {
		t.Fatalf("прогресс не передавался (max=%d)", seen)
	}

	// progress.jsonl: траектория по шагам рядом с логом (нужна после прогона,
	// карточка задания хранит только текущий процент).
	progressPath := filepath.Join(s.RunsDir, job.ID, "progress.jsonl")
	raw, err := os.ReadFile(progressPath)
	if err != nil {
		t.Fatalf("progress.jsonl: %v", err)
	}
	lines := 0
	for _, ln := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		lines++
		var rec map[string]any
		if jerr := json.Unmarshal([]byte(ln), &rec); jerr != nil {
			t.Fatalf("progress.jsonl: строка не JSON: %v", jerr)
		}
		if _, ok := rec["loss"]; !ok {
			t.Fatalf("progress.jsonl: в записи нет loss: %s", ln)
		}
	}
	if lines != 4 {
		t.Fatalf("progress.jsonl: строк %d, ждали 4 (по шагам)", lines)
	}
}

func TestRunErrorTail(t *testing.T) {
	s := testSettings(t)
	opts := Options{DatasetPath: filepath.Join(s.DatasetsDir, "demo.jsonl"), Base: s.BaseModel, Steps: 1, SeqLen: 64, LR: 2e-4, Batch: 1}
	errRunner := func(_ context.Context, _ []string, stdout, stderr io.Writer) error {
		_, _ = stdout.Write([]byte("STAGE loading\n"))
		_, _ = stderr.Write([]byte("CUDA out of memory\n"))
		return os.ErrDeadlineExceeded
	}
	_, err := Run(context.Background(), s, opts, "job-x", nil, errRunner)
	if err == nil {
		t.Fatal("ждали ошибку")
	}
	if !strings.Contains(err.Error(), "CUDA out of memory") {
		t.Fatalf("в тексте ошибки нет хвоста лога: %v", err)
	}
}

func TestArtifactsRequireRunJSON(t *testing.T) {
	dir := t.TempDir()
	if _, err := Artifacts(dir); err == nil {
		t.Fatal("без run.json артефактов быть не должно")
	}
	if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("run.json: %v", err)
	}
	arts, err := Artifacts(dir)
	if err != nil {
		t.Fatalf("Artifacts: %v", err)
	}
	if len(arts) != 1 || arts[0].Name != "run.json" || arts[0].Format != "json" {
		t.Fatalf("артефакты: %+v", arts)
	}
}
