// Package traingate — VRAM-гейт тренера: проверка «хватит ли карты» ДО того, как
// прогон поставлен в очередь.
//
// ЗАЧЕМ ОН ВООБЩЕ. Тренер — эксклюзивный владелец GPU (план §2.9). На 8 ГБ
// попытка запустить SFT 9B рядом с живым текстовым воркером заканчивается OOM
// через 10–60 минут работы: torch успевает аллоцировать, а падает на пике
// активаций. Отказ ДО старта стоит один HTTP-запрос, отказ ПОСЛЕ — час GPU и
// разбитый прогон, который надо начинать сначала.
//
// ОТКУДА ЧИСЛА:
//   - потребность прогона — оператор (TRAINER_VRAM_REQUIRED_MB): её знает только
//     он, потому что она зависит от базы, метода, батча и контекста;
//   - свободная VRAM — nvidia-smi (в torch-образе он есть: CUDA runtime-образ
//     плюс nvidia-контейнерный рантайм). Кэш 5 с: спрашивать на каждый POST
//     дешевле, но nvidia-smi — это fork/exec, а не чтение файла;
//   - TRAINER_FREE_VRAM_MB — явный подмен числа. Нужен ровно для проверок без
//     GPU и для стенда, где nvidia-smi недоступен: иначе сквозной тест гейта
//     требовал бы карты.
//
// ЧЕГО ГЕЙТ НЕ ДЕЛАЕТ: не резервирует карту и не держит лок. Резерв на всё время
// асинхронного прогона — отдельная фаза (§2.9: состояние draining у бэкенда,
// исключение из выбора, запись в /api/v1/metrics); сейчас параллелизм ограничен
// TRAINER_MAX_JOBS, а гейт отвечает на вопрос «хватит ли памяти в принципе».
package traingate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// probeTTL — сколько живёт измерение свободной VRAM.
const probeTTL = 5 * time.Second

// Settings — политика гейта из окружения.
type Settings struct {
	Enabled      bool
	Strict       bool
	RequiredMB   int
	HeadroomMB   int
	FreeMB       int // -1 = подмены нет (меряем nvidia-smi)
	FreeMBSet    bool
	SmiBinary    string
	SmiArgs      []string
	ProbeTimeout time.Duration
}

// FromEnv — настройки из переменных окружения процесса.
//
// Умолчания выбраны так, чтобы гейт был ВКЛЮЧЁН, но МЯГКИЙ: без nvidia-smi и без
// явной потребности он ничего не запрещает (костяк на ноутбуке работает как
// раньше), а на настоящей карте с заданными числами — отказывает заранее.
func FromEnv(getenv func(string) string) Settings {
	s := Settings{
		Enabled:      true,
		Strict:       false,
		RequiredMB:   0,
		HeadroomMB:   types.TrainDefaultHeadroomMB,
		FreeMB:       -1,
		SmiBinary:    "nvidia-smi",
		SmiArgs:      []string{"--query-gpu=memory.free", "--format=csv,noheader,nounits"},
		ProbeTimeout: 3 * time.Second,
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if v := strings.TrimSpace(getenv("TRAINER_VRAM_GATE")); v != "" {
		s.Enabled = !isFalse(v)
	}
	if v := strings.TrimSpace(getenv("TRAINER_VRAM_STRICT")); v != "" {
		s.Strict = !isFalse(v)
	}
	if v := strings.TrimSpace(getenv("TRAINER_VRAM_REQUIRED_MB")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			s.RequiredMB = n
		}
	}
	if v := strings.TrimSpace(getenv("TRAINER_VRAM_HEADROOM_MB")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			s.HeadroomMB = n
		}
	}
	if v := strings.TrimSpace(getenv("TRAINER_FREE_VRAM_MB")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			s.FreeMB = n
			s.FreeMBSet = true
		}
	}
	if v := strings.TrimSpace(getenv("TRAINER_NVIDIA_SMI")); v != "" {
		s.SmiBinary = v
	}
	return s
}

// isFalse — «выключено» в формах, которые реально пишут в .env.
func isFalse(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "off", "no", "disabled":
		return true
	}
	return false
}

// Probe — измерение свободной VRAM: (МБ, источник, ошибка).
type Probe func(ctx context.Context) (int, string, error)

// Gate — гейт с кэшем измерения.
type Gate struct {
	settings Settings
	probe    Probe

	mu       sync.Mutex
	cached   int
	source   string
	cachedAt time.Time
	lastErr  error
	runs     int64
}

// New — гейт с настройками и способом измерения. probe == nil означает
// nvidia-smi (или подмену из настроек).
func New(settings Settings, probe Probe) *Gate {
	g := &Gate{settings: settings, probe: probe}
	if g.probe == nil {
		g.probe = g.defaultProbe
	}
	return g
}

// Settings — действующие настройки (для capabilities).
func (g *Gate) Settings() Settings { return g.settings }

// Verdict — решение по текущему состоянию карты.
func (g *Gate) Verdict(ctx context.Context) types.TrainVRAMVerdict {
	free, source, known, err := g.freeVRAM(ctx)
	if !known && err != nil {
		source = "unknown"
	}
	return types.DecideTrainVRAM(
		!g.settings.Enabled, g.settings.Strict,
		g.settings.RequiredMB, g.settings.HeadroomMB,
		known, free, source,
	)
}

// Snapshot — для capabilities: потребность/запас/строгость и последнее измерение
// (без нового вызова nvidia-smi: capabilities опрашивают чаще, чем меняется
// состояние карты).
func (g *Gate) Snapshot() map[string]any {
	g.mu.Lock()
	free, source, at, err := g.cached, g.source, g.cachedAt, g.lastErr
	g.mu.Unlock()
	out := map[string]any{
		"enabled":    g.settings.Enabled,
		"strict":     g.settings.Strict,
		"requiredMb": g.settings.RequiredMB,
		"headroomMb": g.settings.HeadroomMB,
	}
	if g.settings.FreeMBSet {
		out["freeMb"] = g.settings.FreeMB
		out["freeSource"] = "override"
		return out
	}
	if !at.IsZero() {
		out["freeMb"] = free
		out["freeSource"] = source
		out["measuredAt"] = at.UTC().Format(time.RFC3339)
	}
	if err != nil {
		out["probeError"] = err.Error()
	}
	return out
}

// freeVRAM — измерение с кэшем TTL.
func (g *Gate) freeVRAM(ctx context.Context) (int, string, bool, error) {
	if g.settings.FreeMBSet {
		// Явная подмена: ни exec, ни кэша — оператор сказал число сам.
		return g.settings.FreeMB, "override", g.settings.FreeMB > 0, nil
	}
	g.mu.Lock()
	if !g.cachedAt.IsZero() && time.Since(g.cachedAt) < probeTTL {
		free, source, err := g.cached, g.source, g.lastErr
		g.mu.Unlock()
		return free, source, err == nil, err
	}
	g.mu.Unlock()

	free, source, err := g.probe(ctx)

	g.mu.Lock()
	g.cached, g.source, g.cachedAt, g.lastErr = free, source, time.Now(), err
	g.runs++
	g.mu.Unlock()
	return free, source, err == nil, err
}

// defaultProbe — nvidia-smi. Свободная VRAM берётся как МИНИМУМ по картам:
// тренер по умолчанию занимает первую карту, и «на второй свободно 20 ГБ» не
// повод разрешать прогон на занятой первой.
func (g *Gate) defaultProbe(ctx context.Context) (int, string, error) {
	timeout := g.settings.ProbeTimeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	bin := g.settings.SmiBinary
	if bin == "" {
		bin = "nvidia-smi"
	}
	cmd := exec.CommandContext(ctx, bin, g.settings.SmiArgs...)
	out, err := cmd.Output()
	if err != nil {
		// «nvidia-smi нет» — нормальное состояние стенда без GPU, а не поломка
		// воркера: возвращаем понятную причину, гейт останется мягким.
		var execErr *exec.Error
		if errors.As(err, &execErr) {
			return 0, "nvidia_smi_missing", fmt.Errorf("nvidia-smi недоступен: %w", err)
		}
		return 0, "nvidia_smi_failed", fmt.Errorf("nvidia-smi: %w", err)
	}
	free, perr := parseSmiFreeMB(string(out))
	if perr != nil {
		return 0, "nvidia_smi_parse", perr
	}
	return free, "nvidia_smi", nil
}

// parseSmiFreeMB — разбор вывода
// `nvidia-smi --query-gpu=memory.free --format=csv,noheader,nounits`:
// одна строка на карту, значение в МиБ. Пустой вывод — ошибка, а не «0 МБ»:
// ноль означал бы «карта занята целиком» и запретил бы всё.
func parseSmiFreeMB(out string) (int, error) {
	best := -1
	lines := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		n, err := strconv.Atoi(line)
		if err != nil {
			return 0, fmt.Errorf("неожидаемый вывод nvidia-smi %q: %w", line, err)
		}
		lines++
		if best < 0 || n < best {
			best = n
		}
	}
	if lines == 0 || best < 0 {
		return 0, errors.New("nvidia-smi вернул пустой список карт")
	}
	return best, nil
}

// Refusal — отказ гейта в форме, которую понимает genapi: статус, код, текст,
// hint и Retry-After. Так worker-side гейт отдаёт клиенту ту же форму ошибки,
// что и серверный медиа-гейт («код + числа + что делать»), а не голый текст.
type Refusal struct {
	Status     int
	Code       string
	Message    string
	Hint       string
	RetryAfter int
	Fields     map[string]any
}

// Admit — допуск нового прогона. nil означает «можно».
func (g *Gate) Admit(ctx context.Context) *Refusal {
	if g == nil || !g.settings.Enabled {
		return nil
	}
	v := g.Verdict(ctx)
	if v.Allowed {
		return nil
	}
	fields := map[string]any{}
	if v.RequiredMB > 0 {
		fields["required_mb"] = v.RequiredMB
		fields["headroom_mb"] = v.HeadroomMB
	}
	if v.Source != "" && v.Source != "unknown" {
		fields["free_mb"] = v.FreeMB
		fields["free_source"] = v.Source
	}
	return &Refusal{
		Status:     503,
		Code:       string(v.ReasonCode),
		Message:    v.Message,
		Hint:       v.Hint,
		RetryAfter: 60,
		Fields:     fields,
	}
}
