//go:build llama_stub

// nctx_reload_wait_serve_r771_test.go — R771 (2026-11-26): «не 503, а дождаться
// перезагрузки окна и обслужить тот же запрос».
//
// ЗАЧЕМ. Живая жалоба владельца проекта: «балансер выдал 503 с просьбой
// повторить через 50 секунд, так как перевыделяет окно; лучше держать сессию».
// Разбор стенда показал три отдельные причины и все три закрыты здесь:
//
//  1. ожидание: перезагрузка 9B занимала 1.1 с, а клиенту предлагали 30-50 с;
//  2. повтор ровно один (иначе цикл reload → 413 → reload);
//  3. кэш окна обязан брать ФАКТ из ответа воркера (было: воркер 8192,
//     балансер 4096 → 503 на запрос, который помещался).
package balancer

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestR771_WaitTimeoutParsing — бюджет ожидания из LB_NCTX_RELOAD_WAIT_SEC.
func TestR771_WaitTimeoutParsing(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want time.Duration
	}{
		{"не задано — ждём 120 с", "", 120 * time.Second},
		{"0 — прежнее поведение (сразу 503)", "0", 0},
		{"30 — тридцать секунд", "30", 30 * time.Second},
		{"мусор — умолчание (опечатка не ослабляет политику)", "abc", 120 * time.Second},
		{"отрицательное — умолчание", "-5", 120 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env == "" {
				t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "")
			} else {
				t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", tc.env)
			}
			if got := nctxReloadWaitTimeoutR771(); got != tc.want {
				t.Fatalf("nctxReloadWaitTimeoutR771() = %v, ожидалось %v", got, tc.want)
			}
		})
	}
}

// TestR771_ReloadActualNCtx — факт из ответа воркера на POST /api/models/load.
func TestR771_ReloadActualNCtx(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{
			"model.contextSize — основной конверт воркера",
			`{"status":"already_loaded","model":{"name":"m","contextSize":8192}}`,
			8192,
		},
		{
			"верхнеуровневый contextSize",
			`{"status":"loaded","contextSize":16384}`,
			16384,
		},
		{
			"snake_case (совместимость)",
			`{"model":{"context_size":4096}}`,
			4096,
		},
		{
			"n_ctx (совместимость)",
			`{"model":{"n_ctx":32768}}`,
			32768,
		},
		{"нет окна — 0 (не выдумываем)", `{"status":"loaded"}`, 0},
		{"не JSON — 0", `not json at all`, 0},
		{"пусто — 0", ``, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reloadActualNCtxR771([]byte(tc.body)); got != tc.want {
				t.Fatalf("reloadActualNCtxR771(%q) = %d, ожидалось %d", tc.body, got, tc.want)
			}
		})
	}
}

// newR771TestProxy — прокси с координатором перезагрузки (без сети и метрик).
func newR771TestProxy(t *testing.T) (*Proxy, *NCtxReloadCoordinator) {
	t.Helper()
	coord := NewNCtxReloadCoordinator(DefaultNCtxReloadConfig())
	return &Proxy{nctxReload: coord}, coord
}

// TestR771_WaitReturnsTrueWhenReloadFinishes — задержка запроса вместо 503.
func TestR771_WaitReturnsTrueWhenReloadFinishes(t *testing.T) {
	t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "5")
	p, coord := newR771TestProxy(t)
	release := make(chan struct{})
	started := make(chan struct{})
	if !coord.StartModelReloadIfNotPending("bk-1", "m", func(_ *reloadEntry) {
		close(started)
		<-release
	}) {
		t.Fatal("reload не запущен")
	}
	<-started
	if !coord.IsReloadPending("bk-1", "m") {
		t.Fatal("reload должен считаться идущим")
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		// Так же, как DoReload (nctx_reload_do.go): сначала фиксируется
		// ФАКТИЧЕСКОЕ окно на слот, потом запись reload снимается. Без этого
		// доказательства повтор не выполняется.
		coord.SetLastKnownNCtx("bk-1", 8192)
		close(release)
	}()
	begin := time.Now()
	ok := p.waitReloadThenServeR771(context.Background(), "bk-1", "m", 8037)
	waited := time.Since(begin)
	if !ok {
		t.Fatal("перезагрузка завершилась с достаточным окном — ожидание обязано сообщить true")
	}
	if waited < 300*time.Millisecond {
		t.Fatalf("вернулись раньше завершения перезагрузки: %v", waited)
	}
	if coord.IsReloadPending("bk-1", "m") {
		t.Fatal("после ожидания перезагрузка не должна считаться идущей")
	}
}

// TestR771_NoEvidenceNoReplay — reload снялся, но окно так и не выросло
// (перезагрузку отложили из-за чужого стрима или она упала): повторять нельзя,
// клиент должен получить прежний отказ с числами.
func TestR771_NoEvidenceNoReplay(t *testing.T) {
	t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "5")
	p, coord := newR771TestProxy(t)
	coord.SetLastKnownNCtx("bk-0", 2048)
	release := make(chan struct{})
	started := make(chan struct{})
	if !coord.StartModelReloadIfNotPending("bk-0", "m", func(_ *reloadEntry) {
		close(started)
		<-release
	}) {
		t.Fatal("reload не запущен")
	}
	<-started
	go func() {
		time.Sleep(150 * time.Millisecond)
		close(release) // окно НЕ обновилось
	}()
	if p.waitReloadThenServeR771(context.Background(), "bk-0", "m", 8037) {
		t.Fatal("без доказанного окна повтор запрещён: вернулась бы та же ошибка")
	}
}

// TestR771_NoRequiredWindowNoWait — требуемое окно неизвестно → не ждём вовсе
// (лучше отказ с числами, чем минута тишины и тот же 413).
func TestR771_NoRequiredWindowNoWait(t *testing.T) {
	t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "30")
	p, coord := newR771TestProxy(t)
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	coord.StartModelReloadIfNotPending("bk-6", "m", func(_ *reloadEntry) {
		close(started)
		<-release
	})
	<-started
	begin := time.Now()
	if p.waitReloadThenServeR771(context.Background(), "bk-6", "m", 0) {
		t.Fatal("при нулевом требуемом окне ожидание обязано вернуть false")
	}
	if elapsed := time.Since(begin); elapsed > 100*time.Millisecond {
		t.Fatalf("ждать без доказательства незачем: %v", elapsed)
	}
}

// TestR771_WaitReturnsFalseOnBudget — бюджет исчерпан → прежний 503.
func TestR771_WaitReturnsFalseOnBudget(t *testing.T) {
	t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "1")
	p, coord := newR771TestProxy(t)
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	if !coord.StartModelReloadIfNotPending("bk-2", "m", func(_ *reloadEntry) {
		close(started)
		<-release
	}) {
		t.Fatal("reload не запущен")
	}
	<-started
	begin := time.Now()
	ok := p.waitReloadThenServeR771(context.Background(), "bk-2", "m", 8037)
	if ok {
		t.Fatal("по истечении бюджета ожидание обязано вернуть false")
	}
	if elapsed := time.Since(begin); elapsed < 900*time.Millisecond {
		t.Fatalf("бюджет не соблюдён: вернулись через %v при 1 с", elapsed)
	}
}

// TestR771_NoWaitWhenDisabled — LB_NCTX_RELOAD_WAIT_SEC=0 возвращает прежнее
// поведение: не ждём вовсе (даже если перезагрузка идёт).
func TestR771_NoWaitWhenDisabled(t *testing.T) {
	t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "0")
	p, coord := newR771TestProxy(t)
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	if !coord.StartModelReloadIfNotPending("bk-3", "m", func(_ *reloadEntry) {
		close(started)
		<-release
	}) {
		t.Fatal("reload не запущен")
	}
	<-started
	begin := time.Now()
	if p.waitReloadThenServeR771(context.Background(), "bk-3", "m", 4096) {
		t.Fatal("при выключенном ожидании функция обязана вернуть false")
	}
	if elapsed := time.Since(begin); elapsed > 100*time.Millisecond {
		t.Fatalf("при LB_NCTX_RELOAD_WAIT_SEC=0 ожидания быть не должно: %v", elapsed)
	}
}

// TestR771_ClientGoneStopsWaiting — клиент ушёл, ждать нечего.
func TestR771_ClientGoneStopsWaiting(t *testing.T) {
	t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "30")
	p, coord := newR771TestProxy(t)
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	if !coord.StartModelReloadIfNotPending("bk-4", "m", func(_ *reloadEntry) {
		close(started)
		<-release
	}) {
		t.Fatal("reload не запущен")
	}
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if p.waitReloadThenServeR771(ctx, "bk-4", "m", 4096) {
		t.Fatal("отменённый клиент не должен получать повтор")
	}
}

// TestR771_RememberActualNCtx — кэш окна обновляется ФАКТОМ, а не целью.
func TestR771_RememberActualNCtx(t *testing.T) {
	p, coord := newR771TestProxy(t)
	coord.SetLastKnownNCtx("bk-5", 4096)
	p.rememberReloadActualNCtxR771("bk-5", "m", 4096, 8192)
	if got := coord.LastKnownNCtxForModel("bk-5", "m"); got != 8192 {
		t.Fatalf("LastKnownNCtx = %d, ожидалось 8192 (воркер поднял больше, чем просили)", got)
	}
	// Меньшее/равное значение НЕ понижает кэш: источник такого числа —
	// ответ старого воркера, и понижение вызвало бы лавину перезагрузок.
	p.rememberReloadActualNCtxR771("bk-5", "m", 8192, 4096)
	if got := coord.LastKnownNCtxForModel("bk-5", "m"); got != 8192 {
		t.Fatalf("LastKnownNCtx понизился до %d — кэш не должен уменьшаться от ответа reload", got)
	}
}

// TestR771_ServeAttemptContext — счётчик повторов живёт в контексте запроса.
func TestR771_ServeAttemptContext(t *testing.T) {
	ctx := context.Background()
	if got := nctxServeAttemptR771(ctx); got != 0 {
		t.Fatalf("первая попытка = %d, ожидалось 0", got)
	}
	ctx = withNctxServeAttemptR771(ctx, 1)
	if got := nctxServeAttemptR771(ctx); got != 1 {
		t.Fatalf("после пометки = %d, ожидалось 1", got)
	}
	if got := nctxServeAttemptR771(nil); got != 0 {
		t.Fatalf("nil-контекст = %d, ожидалось 0", got)
	}
}

// TestR771_ReplayGuardIsWired — повтор помечается и второй раз не перезагружает.
//
// Проверяем исходник: важна не реализация, а НАЛИЧИЕ охраны на двух уровнях —
// handleNCtxReload (DecisionReload при attempt>0 уходит в отказ) и
// handleNCtxReloadActualAsync (ожидание только на первой попытке). Без этого
// «дождаться и обслужить» превращается в бесконечный цикл.
func TestR771_ReplayGuardIsWired(t *testing.T) {
	src := readBalancerSourceR771(t, "nctx_reload_handlers.go")
	for _, want := range []string{
		"nctxServeAttemptR771(ctx) > 0",
		"nctxServeAttemptR771(r.Context()) == 0 && nctxReloadWaitTimeoutR771() > 0",
		"replayAfterNCtxReloadR771(",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("в nctx_reload_handlers.go нет охраны повтора: %q", want)
		}
	}
	wait := readBalancerSourceR771(t, "nctx_reload_wait_serve.go")
	if !strings.Contains(wait, "removeNumCtxFromBody(bodyBuf)") {
		t.Error("повтор обязан вырезать num_ctx из тела — иначе воркер снова ответит 413")
	}
}

// readBalancerSourceR771 — прочитать файл пакета balancer из теста.
func readBalancerSourceR771(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("не читается %s: %v", name, err)
	}
	return string(raw)
}

// TestR864_WindowCoversTargetIsServedNot503 — R864: пропущенная перезагрузка это
// ДОКАЗАТЕЛЬСТВО покрытия, а не отказ.
//
// Живой архив A10: воркер сообщал loaded_n_ctx=131072 при required=131072,
// reload пропускался («окно не изменилось бы»), координатор не получал факт
// (known_n_ctx=0) — и клиент получал 503+Retry-After на обслуживаемый ход.
// Повтор хода давал «тот же ответ» = логический повтор.
//
// Здесь фиксируем контракт: как только фактическое окно записано координатором
// (это делает ветка пропуска в DoReload), ожидание обязано вернуть true —
// запрос переигрывается.
func TestR864_WindowCoversTargetIsServedNot503(t *testing.T) {
	t.Setenv("LB_NCTX_RELOAD_WAIT_SEC", "5")
	p, coord := newR771TestProxy(t)
	// Явной перезагрузки нет, но факт окна известен — это результат пропуска.
	coord.SetLastKnownNCtx("bk-covers", 131072)
	if !p.waitReloadThenServeR771(context.Background(), "bk-covers", "m", 131072) {
		t.Fatal("окно покрывает требуемое — запрос обязан обслуживаться, а не получать 503")
	}
	// Требуется больше, чем есть: честный отказ (доказательства покрытия нет).
	if p.waitReloadThenServeR771(context.Background(), "bk-covers", "m", 262144) {
		t.Fatal("окно меньше требуемого — повторять запрос нельзя")
	}
}
