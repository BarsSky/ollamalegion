// Package trainrun — настоящий прогон SFT поверх того же контракта, что и
// синтетика: Go-бинарь остаётся точкой входа (/api/train/jobs, очередь,
// прогресс, отмена, артефакты), а считает python-скрипт в torch-образе
// (transformers + peft + bitsandbytes, QLoRA 4-bit).
//
// ПОЧЕМУ ОТДЕЛЬНЫЙ ПАКЕТ, А НЕ КОД В cmd/trainer. Всё, что здесь есть, можно
// проверить без GPU и без torch: разбор строк прогресса, проверку тела запроса,
// выбор датасета, сборку argv и сбор артефактов. В cmd/trainer остаётся проводка
// (env → настройки → фабрика), а не логика, которую нельзя протестировать.
//
// ГРАНИЦА ПРАВДЫ. Прогон настоящий: адаптер получает градиенты, оптимизатор
// делает шаг, веса сохраняются на диск. Но это НЕ «модель стала умнее»: на
// демонстрационном наборе из 40 примеров измеряется механика и арифметика
// памяти, а не качество (docs/operations/trainer.ru.md §9).
package trainrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// Settings — всё, что хост знает о настоящем тренере. Приходит из env
// (SettingsFromEnv), поэтому ни один путь не зашит в код: образ можно
// пересобрать с другими томами, не меняя бинарь.
type Settings struct {
	// Python — интерпретатор в образе (python3).
	Python string
	// Script — путь к sft_qlora.py внутри образа.
	Script string
	// DatasetsDir — каталог с датасетами (.jsonl) внутри контейнера.
	DatasetsDir string
	// RunsDir — том прогонов: адаптеры, run.json, лог.
	RunsDir string
	// BaseModel — база по умолчанию (локальный каталог 4-bit чекпойнта или
	// HF-репозиторий). Пусто — прогон требует поле base в теле запроса.
	BaseModel string
	// Steps, SeqLen, LR, Seed — значения по умолчанию для прогона.
	Steps  int
	SeqLen int
	LR     float64
	Seed   int
	// SaveEvery — шаг промежуточного сохранения адаптера (R803). 0 — только на
	// финише. Нужен, потому что прогон длится часы: авария на 94% раньше
	// означала «адаптера нет вообще» (см. docker/trainer/sft_qlora.py).
	SaveEvery int
	// Timeout — предохранитель на весь прогон (0 = без ограничения: отмена
	// приходит через ctx).
	Timeout time.Duration
	// ModelsDir — корень базовых моделей (R846). Своему движку разрешены только
	// пути внутри него: манифест пишет человек, и «абсолютный путь куда угодно»
	// был бы обходом правила «данные — не команда файловой системе».
	ModelsDir string
	// EnginesDir — каталог своих движков (R846): <dir>/<id>/engine.json.
	EnginesDir string
}

// Границы, за которыми прогон либо бессмыслен, либо опасен: seq 32768 на 8 ГБ —
// гарантированный OOM вместо замера, а 100 000 шагов — не эксперимент, а сутки
// работы карты.
const (
	MinSeqLen = 64
	MaxSeqLen = 4096
	MaxSteps  = 20000
	MaxBatch  = 16
)

// TrainLog — имя файла лога прогона в каталоге задания. Stdout и stderr пишутся
// в один файл: разделять их незачем, а хвост этого файла уходит в текст ошибки.
const TrainLog = "train.log"

// SettingsFromEnv читает настройки из окружения. get — инъекция чтения env,
// чтобы тесты не зависели от процесса.
func SettingsFromEnv(get func(string) string) Settings {
	s := Settings{
		Python:      strings.TrimSpace(get("TRAINER_PYTHON")),
		Script:      strings.TrimSpace(get("TRAINER_SCRIPT")),
		DatasetsDir: strings.TrimSpace(get("TRAINER_DATASETS_DIR")),
		RunsDir:     strings.TrimSpace(get("TRAINER_RUNS_DIR")),
		BaseModel:   strings.TrimSpace(get("TRAINER_BASE_MODEL")),
		Steps:       atoiOr(get("TRAINER_STEPS"), 50),
		SeqLen:      atoiOr(get("TRAINER_SEQ_LEN"), 512),
		LR:          atofOr(get("TRAINER_LR"), 2e-4),
		Seed:        atoiOr(get("TRAINER_SEED"), 42),
		SaveEvery:   atoiOr(get("TRAINER_SAVE_EVERY"), 500),
		ModelsDir:   strings.TrimSpace(get("TRAINER_MODELS_DIR")),
		EnginesDir:  strings.TrimSpace(get("TRAINER_ENGINES_DIR")),
	}
	if s.Python == "" {
		s.Python = "python3"
	}
	if s.Script == "" {
		s.Script = "/app/train/sft_qlora.py"
	}
	if s.DatasetsDir == "" {
		s.DatasetsDir = "/app/datasets"
	}
	if s.RunsDir == "" {
		s.RunsDir = "/app/data/train"
	}
	if s.ModelsDir == "" {
		s.ModelsDir = "/app/models"
	}
	if s.EnginesDir == "" {
		s.EnginesDir = filepath.Join(s.RunsDir, "engines")
	}
	return s
}

// --- тело запроса ----------------------------------------------------------

// Options — разобранный запрос прогона.
type Options struct {
	DatasetPath string
	DatasetName string
	Base        string
	Method      string
	Steps       int
	SeqLen      int
	LR          float64
	Batch       int
	// R806: продолжение с чекпоинта предыдущего прогона.
	//
	// ResumeAdapter — каталог adapter/ того задания (пусто = обычный прогон с
	// нуля), StartStep — сколько шагов уже пройдено. Нужно, потому что прогон
	// длится часы: авария на 94% (R803) теперь оставляет адаптер, но без этих
	// полей его можно было только слить в базу, а не докрутить расписание.
	ResumeAdapter string
	StartStep     int
}

// Factory — фабрика настоящих прогонов для genapi. Ошибки разбора тела
// становятся 400 с текстом причины: «датасет не найден» должен доходить до
// клиента сразу, а не через час прогона в виде failed.
func Factory(s Settings) genapi.Factory {
	return func(body map[string]any) (genapi.Spec, error) {
		opts, err := parseBody(s, body)
		if err != nil {
			return genapi.Spec{}, err
		}
		return genapi.Spec{
			Kind: "train",
			Work: func(job *genjob.Job) genapi.Work {
				return func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error) {
					return Run(ctx, s, opts, p.ID(), p, ExecRunner)
				}
			},
		}, nil
	}
}

func parseBody(s Settings, body map[string]any) (Options, error) {
	method := strings.ToLower(strings.TrimSpace(strOr(body, "method")))
	if method == "" {
		method = "sft"
	}
	if method != "sft" {
		return Options{}, errors.New(i18n.T("trainrun.trainrun.method_unsupported", method))
	}

	datasetName := strings.TrimSpace(strOr(body, "dataset"))
	if datasetName == "" {
		return Options{}, errors.New(i18n.T("trainrun.trainrun.dataset_required"))
	}
	path, name, err := resolveDataset(s.DatasetsDir, datasetName)
	if err != nil {
		return Options{}, err
	}

	base := strings.TrimSpace(strOr(body, "base"))
	if base == "" {
		base = s.BaseModel
	}
	if base == "" {
		return Options{}, errors.New(i18n.T("trainrun.trainrun.base_required"))
	}

	steps := clampInt(intOr(body, "steps", s.Steps), 1, MaxSteps)
	seq := clampInt(intOr(body, "seq", s.SeqLen), MinSeqLen, MaxSeqLen)
	batch := clampInt(intOr(body, "batch", 1), 1, MaxBatch)
	lr := floatOr(body, "lr", s.LR)
	if lr <= 0 || lr > 1 {
		return Options{}, errors.New(i18n.T("trainrun.trainrun.lr_out_of_range", lr))
	}

	// R806: продолжение с чекпоинта предыдущего задания (resumeFrom=<job-id>).
	resumeAdapter, startStep, err := resolveResume(s, strOr(body, "resumeFrom"), steps)
	if err != nil {
		return Options{}, err
	}

	return Options{
		DatasetPath:   path,
		DatasetName:   name,
		Base:          base,
		Method:        method,
		Steps:         steps,
		SeqLen:        seq,
		LR:            lr,
		Batch:         batch,
		ResumeAdapter: resumeAdapter,
		StartStep:     startStep,
	}, nil
}

// ResumableRuns — задания, с которых можно продолжить (R807).
//
// Страница «Обучение» показывает их списком вместо того, чтобы заставлять
// оператора помнить id. Критерий ровно тот же, что у resolveResume: чекпоинт с
// шагом И adapter/adapter_config.json на месте — иначе «продолжить» вернёт 400.
//
// Стоимость: несколько stat на задание. Вызывается из capabilities (раз в 15 с
// со страницы), а не на каждый запрос.
func ResumableRuns(runsDir string, limit int) []map[string]any {
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return nil
	}
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "job-") {
			continue
		}
		dir := filepath.Join(runsDir, e.Name())
		step := readCheckpointStep(dir)
		if step <= 0 {
			continue
		}
		if _, statErr := os.Stat(filepath.Join(dir, "adapter", "adapter_config.json")); statErr != nil {
			continue
		}
		item := map[string]any{"id": e.Name(), "step": step}
		if raw, readErr := os.ReadFile(filepath.Join(dir, "run.json")); readErr == nil {
			var rj struct {
				Model string `json:"model"`
			}
			if json.Unmarshal(raw, &rj) == nil && rj.Model != "" {
				item["model"] = rj.Model
			}
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["step"].(int) > out[j]["step"].(int)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// resolveResume — проверить и разрешить продолжение с чекпоинта (R806).
//
// Проверки — до старта прогона, а не через час: «продолжать нечем» должно
// приходить как 400 с путём, а не как failed прогона.
func resolveResume(s Settings, from string, steps int) (adapter string, startStep int, err error) {
	from = strings.TrimSpace(from)
	if from == "" {
		return "", 0, nil
	}
	// Имя задания приходит из HTTP: ни слэшей, ни «..» — только id из этого же
	// каталога токенов.
	if strings.ContainsAny(from, "/\\") || from == "." || from == ".." {
		return "", 0, errors.New(i18n.T("trainrun.trainrun.resume_from_not_id", from))
	}
	dir := filepath.Join(s.RunsDir, from)
	adapter = filepath.Join(dir, "adapter")
	if _, statErr := os.Stat(filepath.Join(adapter, "adapter_config.json")); statErr != nil {
		return "", 0, errors.New(i18n.T("trainrun.trainrun.resume_adapter_missing", from, dir))
	}
	startStep = readCheckpointStep(dir)
	if startStep <= 0 {
		return "", 0, errors.New(i18n.T("trainrun.trainrun.resume_checkpoint_missing", from, dir))
	}
	if startStep >= steps {
		return "", 0, errors.New(i18n.T("trainrun.trainrun.resume_finished", from, startStep, steps))
	}
	return adapter, startStep, nil
}

// readCheckpointStep — шаг последнего сохранённого чекпоинта.
//
// Источники по порядку: checkpoint.json (его пишет save_adapter в sft_qlora.py
// с R803) и, если его нет, последняя строка progress.jsonl — журнал пишется по
// каждому шагу и переживает аварию. 0 = шаг неизвестен.
func readCheckpointStep(dir string) int {
	var ck struct {
		Step int `json:"step"`
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "checkpoint.json")); err == nil {
		if json.Unmarshal(raw, &ck) == nil && ck.Step > 0 {
			return ck.Step
		}
	}
	f, err := os.Open(filepath.Join(dir, "progress.jsonl"))
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	last := 0
	for scanner.Scan() {
		var ev struct {
			Step int `json:"step"`
		}
		if json.Unmarshal(scanner.Bytes(), &ev) == nil && ev.Step > last {
			last = ev.Step
		}
	}
	return last
}

// resolveDataset — имя файла в каталоге датасетов либо путь внутри этого
// каталога. Наружу выпускать нельзя: задание приходит по HTTP, и
// «dataset=../../etc/passwd» не должен превращаться в чтение файла.
func resolveDataset(dir, value string) (path, name string, err error) {
	candidate := value
	if !strings.ContainsAny(value, `/\`) && !strings.HasSuffix(strings.ToLower(value), ".jsonl") {
		candidate = filepath.Join(dir, value+".jsonl")
	} else if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(dir, candidate)
	}
	candidate = filepath.Clean(candidate)

	root := filepath.Clean(dir)
	rel, relErr := filepath.Rel(root, candidate)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", errors.New(i18n.T("trainrun.trainrun.dataset_outside", value, root))
	}
	info, statErr := os.Stat(candidate)
	if statErr != nil || info.IsDir() {
		available := AvailableDatasets(root)
		hint := i18n.T("trainrun.trainrun.dataset_hint_dir_empty")
		if len(available) > 0 {
			hint = i18n.T("trainrun.trainrun.dataset_hint_available", strings.Join(available, ", "))
		}
		return "", "", errors.New(i18n.T("trainrun.trainrun.dataset_not_found", value, root, hint))
	}
	return candidate, rel, nil
}

// AvailableDatasets — имена .jsonl в каталоге датасетов (без расширения), по
// алфавиту. Используется в подсказке 400 и в capabilities.
func AvailableDatasets(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Ext(e.Name()), ".jsonl") {
			out = append(out, strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
		}
	}
	sort.Strings(out)
	return out
}

// --- прогресс --------------------------------------------------------------

// Event — одна строка прогресса от python-скрипта.
type Event struct {
	Step       int
	Total      int
	Loss       float64
	LR         float64
	TokPerSec  float64
	HasLoss    bool
	HasTokRate bool
}

// ParseProgress разбирает `PROGRESS step=3/50 loss=1.2345 lr=0.0002 tok_s=812.5`.
// Скрипт печатает только числа и никогда — текст примеров: строка попадает в
// карточку задания, а данные обучения в карточку попадать не должны (R761:
// клиентский текст не в логи и не в метрики).
func ParseProgress(line string) (Event, bool) {
	const prefix = "PROGRESS "
	if !strings.HasPrefix(line, prefix) {
		return Event{}, false
	}
	ev := Event{}
	for _, field := range strings.Fields(strings.TrimPrefix(line, prefix)) {
		key, val, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch key {
		case "step":
			step, total, okStep := strings.Cut(val, "/")
			if !okStep {
				continue
			}
			if s, err := strconv.Atoi(step); err == nil {
				ev.Step = s
			}
			if t, err := strconv.Atoi(total); err == nil {
				ev.Total = t
			}
		case "loss":
			if f, err := strconv.ParseFloat(val, 64); err == nil {
				ev.Loss, ev.HasLoss = f, true
			}
		case "lr":
			if f, err := strconv.ParseFloat(val, 64); err == nil {
				ev.LR = f
			}
		case "tok_s":
			if f, err := strconv.ParseFloat(val, 64); err == nil {
				ev.TokPerSec, ev.HasTokRate = f, true
			}
		}
	}
	return ev, ev.Step > 0 && ev.Total > 0
}

// Percent — прогресс события в процентах (1..99: 100 ставит сам store).
func Percent(ev Event) int {
	if ev.Total <= 0 {
		return 0
	}
	p := ev.Step * 100 / ev.Total
	if p > 99 {
		p = 99
	}
	if p < 1 {
		p = 1
	}
	return p
}

// --- запуск ----------------------------------------------------------------

// Runner — запуск внешнего процесса. Инъекция нужна тестам: разбор прогресса,
// тексты ошибок и сбор артефактов проверяются без python и без GPU.
type Runner func(ctx context.Context, argv []string, stdout, stderr io.Writer) error

// ExecRunner — боевой запуск: процесс, argv[0] — интерпретатор.
func ExecRunner(ctx context.Context, argv []string, stdout, stderr io.Writer) error {
	if len(argv) == 0 {
		return errors.New(i18n.T("trainrun.trainrun.empty_argv"))
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// Отмена задания доезжает до python сразу: CommandContext убивает процесс.
	// Частичный чекпоинт при отмене не пишется намеренно — недописанный
	// safetensors хуже отсутствующего.
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Argv — аргументы python-скрипта. Отдельной функцией, чтобы тест проверял
// ровно ту строку, которая уходит в exec.
func Argv(s Settings, opts Options, outDir string) []string {
	return []string{
		s.Python, s.Script,
		"--dataset", opts.DatasetPath,
		"--base", opts.Base,
		"--out", outDir,
		"--steps", strconv.Itoa(opts.Steps),
		"--seq", strconv.Itoa(opts.SeqLen),
		"--lr", strconv.FormatFloat(opts.LR, 'g', -1, 64),
		"--batch", strconv.Itoa(opts.Batch),
		"--seed", strconv.Itoa(s.Seed),
		// R803: промежуточные чекпоинты адаптера (0 — только на финише).
		"--save-every", strconv.Itoa(s.SaveEvery),
		// R806: продолжение с чекпоинта (пусто/0 — обычный прогон с нуля).
		"--resume-adapter", opts.ResumeAdapter,
		"--start-step", strconv.Itoa(opts.StartStep),
	}
}

// Run — прогон SFT-QLoRA по разобранным Options (совместимость с прежним API).
// Внутри приводит запуск к общему плану: второй движок не должен заводить
// вторую копию «лог + прогресс + артефакты».
func Run(ctx context.Context, s Settings, opts Options, jobID string, p *genjob.Progress, runner Runner) ([]genjob.Artifact, error) {
	outDir := filepath.Join(s.RunsDir, jobID)
	plan := EnginePlan{
		Engine:      DefaultEngineID,
		Argv:        Argv(s, opts, outDir),
		OutDir:      outDir,
		Artifacts:   qloraEngine{}.Descriptor().Artifacts,
		DatasetPath: opts.DatasetPath,
		Base:        opts.Base,
		Steps:       opts.Steps,
	}
	return RunPlan(ctx, s, plan, jobID, p, runner)
}

// runPlan — исполнение плана движка: каталог, процесс, прогресс, артефакты.
//
// ЕДИНСТВЕННОЕ МЕСТО, где запускается процесс. Всё, что зависит от движка,
// приходит в плане (argv и список артефактов); всё, что от него не зависит
// (лог, progress.jsonl, разбор PROGRESS/STAGE, хвост ошибки), живёт здесь —
// иначе у второго движка появился бы второй лог с другим форматом.
func runPlan(ctx context.Context, s Settings, plan EnginePlan, jobID string, p *genjob.Progress, runner Runner) ([]genjob.Artifact, error) {
	if runner == nil {
		runner = ExecRunner
	}
	outDir := plan.OutDir
	if outDir == "" {
		outDir = filepath.Join(s.RunsDir, jobID)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("trainrun.trainrun.run_dir_failed"), err)
	}

	// R846: копия манифеста своего движка — ДО процесса. Прогон должен быть
	// воспроизводим, даже если манифест на диске потом поменяли или удалили.
	if len(plan.ManifestJSON) > 0 {
		manifestCopy := filepath.Join(outDir, "engine-manifest.json")
		if err := os.WriteFile(manifestCopy, plan.ManifestJSON, 0o644); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T("trainrun.trainrun.manifest_copy_failed"), err)
		}
	}

	logPath := filepath.Join(outDir, TrainLog)
	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("trainrun.trainrun.run_log_failed"), err)
	}
	defer func() { _ = logFile.Close() }()

	// Прогресс в МАШИНОЧИТАЕМОМ виде рядом с логом: карточка задания хранит только
	// текущий процент, а после прогона нужно видеть траекторию (loss/lr/ток-с по
	// шагам) без разбора stdout python. Файл пишется по каждому событию PROGRESS;
	// ошибка записи журнал прогон не валит.
	progressPath := filepath.Join(outDir, "progress.jsonl")
	progressFile, err := os.Create(progressPath)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("trainrun.trainrun.progress_file_failed"), err)
	}
	defer func() { _ = progressFile.Close() }()

	runCtx := ctx
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}

	pr, pw := io.Pipe()
	// Один поток: stdout и stderr процесса идут в лог и в разбор прогресса.
	out := io.MultiWriter(pw, logFile)

	lastPct := 1
	lastLoggedPct := -1
	if p != nil {
		p.Set(lastPct, "loading")
	}

	done := make(chan struct{})
	var scanErr error
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for scanner.Scan() {
			line := scanner.Text()
			if p == nil {
				continue
			}
			if stage, ok := parseStage(line); ok {
				p.Set(lastPct, stage)
				continue
			}
			if ev, ok := ParseProgress(line); ok {
				lastPct = Percent(ev)
				p.Set(lastPct, "training")
				// Строка прогресса — в журнал тренера (видно в `docker logs`), но
				// только при смене процента: на 6000 шагов иначе получаем 6000 строк
				// INFO, в которых тонет остальное. В progress.jsonl пишем КАЖДЫЙ шаг.
				if lastPct != lastLoggedPct {
					lastLoggedPct = lastPct
					logger.Get().Infow("train progress", "job", jobID, "step", ev.Step, "total", ev.Total,
						"percent", lastPct, "loss", ev.Loss, "lr", ev.LR, "tok_s", ev.TokPerSec)
				}
				_, _ = fmt.Fprintf(progressFile,
					"{\"step\":%d,\"total\":%d,\"percent\":%d,\"loss\":%g,\"lr\":%g,\"tok_s\":%g,\"at\":\"%s\"}\n",
					ev.Step, ev.Total, lastPct, ev.Loss, ev.LR, ev.TokPerSec,
					time.Now().UTC().Format(time.RFC3339))
			}
		}
		if err := scanner.Err(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			scanErr = err
		}
	}()

	runErr := runner(runCtx, plan.Argv, out, out)
	_ = pw.Close()
	<-done

	if scanErr != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("trainrun.trainrun.run_output_read_failed"), scanErr)
	}
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			return nil, runErr
		}
		return nil, errors.New(i18n.T("trainrun.trainrun.run_failed_with_tail", runErr, TrainLog, tailOf(logPath, 2000)))
	}

	if p != nil {
		p.Set(99, "saving")
	}
	return collectArtifacts(outDir, plan.Artifacts)
}

// Artifacts — что прогон оставил на диске. run.json обязателен: без него
// карточка «completed» не доказала бы, что считать. Адаптер появляется у любого
// прогона с шагами; при steps=0 (проверка загрузки) артефакт только run.json.
func Artifacts(outDir string) ([]genjob.Artifact, error) {
	runJSON := filepath.Join(outDir, "run.json")
	if _, err := os.Stat(runJSON); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("trainrun.trainrun.run_json_missing", outDir), err)
	}
	var out []genjob.Artifact
	add := func(name, format string) {
		full := filepath.Join(outDir, name)
		info, statErr := os.Stat(full)
		if statErr != nil {
			return
		}
		out = append(out, genjob.Artifact{Name: name, Format: format, Size: info.Size(), Path: full})
	}
	add("run.json", "json")
	add("adapter_model.safetensors", "safetensors")
	add("adapter_config.json", "json")
	return out, nil
}

func tailOf(path string, limit int64) string {
	f, err := os.Open(path)
	if err != nil {
		return i18n.T("trainrun.trainrun.log_tail_unavailable", err.Error())
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return i18n.T("trainrun.trainrun.log_tail_unavailable", err.Error())
	}
	offset := info.Size() - limit
	if offset < 0 {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return i18n.T("trainrun.trainrun.log_tail_unavailable", err.Error())
	}
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return i18n.T("trainrun.trainrun.log_tail_unavailable", err.Error())
	}
	return strings.TrimSpace(string(data))
}

func parseStage(line string) (string, bool) {
	if !strings.HasPrefix(line, "STAGE ") {
		return "", false
	}
	stage := strings.TrimSpace(strings.TrimPrefix(line, "STAGE "))
	return stage, stage != ""
}

// --- мелкие помощники ------------------------------------------------------

func strOr(body map[string]any, key string) string {
	s, _ := body[key].(string)
	return s
}

func intOr(body map[string]any, key string, def int) int {
	switch v := body[key].(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

func floatOr(body map[string]any, key string, def float64) float64 {
	switch v := body[key].(type) {
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return f
		}
	case float64:
		return v
	case int:
		return float64(v)
	}
	return def
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func atoiOr(s string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	return def
}

func atofOr(s string, def float64) float64 {
	if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
		return f
	}
	return def
}
