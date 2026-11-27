// handlers_model.go — жизненный цикл image-моделей (load/unload/reload/progress).
//
// КОНТРАКТ (совместим с cppworker, чтобы балансер и WebUI читали одинаково):
//
//	GET  /api/image/capabilities            → движок + модели + лимиты
//	GET  /api/image/models                  → список моделей со state (snake_case)
//	POST /api/image/models/load   {name}    → 202 + снимок прогресса
//	POST /api/image/models/unload           → 200 (kill субпроцесса)
//	POST /api/image/models/reload {name}    → 202 (kill + spawn)
//	GET  /api/image/models/load/progress    → снимок прогресса
//	GET  /api/image/models/load/progress/stream → SSE
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/sdbackend"
	"ollama-loadbalancer/pkg/logger"
)

// ============================================================
// Прогресс загрузки
// ============================================================
//
// ЗАЧЕМ СВОЙ ТРЕКЕР, ЕСЛИ ЕСТЬ СОСТОЯНИЕ СУПЕРВИЗОРА: load = spawn процесса +
// загрузка 2–12 GB весов, это десятки секунд. Клиенту (WebUI, оператор) нужен
// не только state, но и «сколько уже ждём» + история шагов, иначе интерфейс
// выглядит зависшим. Плюс снимок нужен ТОЛЬКО на время загрузки — держим его
// маленьким и с явным TTL.

// loadProgress — снимок прогресса.
type loadProgress struct {
	State     string    `json:"state"`
	Model     string    `json:"model,omitempty"`
	Stage     string    `json:"stage,omitempty"`
	ElapsedMS int64     `json:"elapsed_ms"`
	Error     string    `json:"error,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	Events    []string  `json:"events,omitempty"`
}

// progressTracker хранит последний прогресс загрузки.
type progressTracker struct {
	mu   sync.Mutex
	cur  loadProgress
	subs map[chan loadProgress]struct{}
	// startedAt — начало текущей загрузки. Нулевое значение = загрузка не идёт.
	//
	// ПОЧЕМУ НЕ ТАЙМЕР: ElapsedMS считается от startedAt в момент set(), а не
	// обновляется по тикеру. Иначе пришлось бы держать горутину на каждую
	// загрузку только ради «сколько уже ждём», а снимок всё равно отдаётся
	// только по событию (SSE) или по запросу (GET /load/progress).
	startedAt time.Time
}

func newProgressTracker() *progressTracker {
	return &progressTracker{subs: map[chan loadProgress]struct{}{}}
}

func (p *progressTracker) lock()   { p.mu.Lock() }
func (p *progressTracker) unlock() { p.mu.Unlock() }

// set — обновление снимка и рассылка подписчикам (SSE).
//
// ElapsedMS (R-Image Phase 9): раньше поле всегда оставалось нулём, и UI честно
// рисовал пустое время («Загрузка sd15-q4: ready ()») — при том что загрузка
// весов идёт десятки секунд и именно время здесь и есть основной фидбек. Отсчёт
// начинается на первой стадии загрузки и замирает на её конце: у «unloaded»
// время сбрасывается, потому что длительность выгрузки оператору не нужна.
func (p *progressTracker) set(stage, state, model, errText string) {
	now := time.Now().UTC()
	p.lock()
	switch {
	case state == sdbackend.StateLoading:
		if p.startedAt.IsZero() {
			p.startedAt = now
		}
		p.cur.ElapsedMS = now.Sub(p.startedAt).Milliseconds()
	case state == sdbackend.StateLoaded || state == sdbackend.StateError:
		// Итог загрузки: фиксируем полное время и закрываем отсчёт, чтобы
		// повторный set (reload/выгрузка) не продолжил старый.
		if !p.startedAt.IsZero() {
			p.cur.ElapsedMS = now.Sub(p.startedAt).Milliseconds()
			p.startedAt = time.Time{}
		}
	default:
		// not_loaded и прочие состояния: время загрузки не имеет смысла.
		p.startedAt = time.Time{}
		p.cur.ElapsedMS = 0
	}
	p.cur.State = state
	p.cur.Model = model
	p.cur.Stage = stage
	p.cur.Error = errText
	p.cur.UpdatedAt = now
	if stage != "" {
		line := stage
		if errText != "" {
			line += ": " + errText
		}
		p.cur.Events = append(p.cur.Events, fmt.Sprintf("%s %s", now.Format("15:04:05"), line))
		if len(p.cur.Events) > 20 {
			p.cur.Events = p.cur.Events[len(p.cur.Events)-20:]
		}
	}
	snap := p.cur
	subs := make([]chan loadProgress, 0, len(p.subs))
	for ch := range p.subs {
		subs = append(subs, ch)
	}
	p.unlock()
	for _, ch := range subs {
		select {
		case ch <- snap:
		default: // подписчик не успевает — не блокируем загрузку
		}
	}
}

// snapshot — текущий снимок.
func (p *progressTracker) snapshot() loadProgress {
	p.lock()
	defer p.unlock()
	return p.cur
}

// subscribe/unsubscribe — SSE-подписка.
func (p *progressTracker) subscribe() chan loadProgress {
	ch := make(chan loadProgress, 4)
	p.lock()
	p.subs[ch] = struct{}{}
	p.unlock()
	return ch
}

func (p *progressTracker) unsubscribe(ch chan loadProgress) {
	p.lock()
	delete(p.subs, ch)
	p.unlock()
	close(ch)
}

// ============================================================
// Хендлеры
// ============================================================

// handleCapabilities — GET /api/image/capabilities.
func (a *App) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	caps := a.svc.Capabilities()
	// 200 даже когда модель не загружена: это ДЕСКРИПТОР возможностей, а не
	// health-чек. Поле ready показывает, можно ли генерировать прямо сейчас.
	writeJSON(w, http.StatusOK, caps)
}

// handleListModels — GET /api/image/models.
//
// САМОВОССТАНОВЛЕНИЕ РЕЕСТРА (живой случай 2026-10-06): модель, скачанная
// одиночной загрузкой файла через HF, не появлялась в списке до перезапуска
// контейнера — реестр строится один раз при старте, а его перечитывал только
// bundle-путь. Теперь перед ответом проверяем «отпечаток» каталога моделей и
// перечитываем реестр, если на диске что-то изменилось. Проверка дешёвая
// (ReadDir + Stat), полный скан — только при реальном изменении.
func (a *App) handleListModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	// НЕ перечитываем реестр во время активной загрузки: каталог bundle уже создан,
	// а profile.json ещё нет — скан синтезировал бы «пустую» модель и показал её
	// оператору как готовую (живой дефект 2026-10-06). Свою загрузку реестр
	// обновляет сам после записи манифеста.
	if !a.svc.HF.HasActiveDownloads() && a.svc.Registry.RefreshIfChanged() {
		logger.Get().Infow("image models registry refreshed (models dir changed)")
	}
	// R800 (2026-11-27): в список моделей добавлены СНИМОК ПРОГРЕССА и ошибка
	// движка. Иначе страница «Image-модели» после обновления (F5) видела только
	// state=loading в строке и не могла сказать, идёт загрузка или воркер уже
	// упал: ошибка жила лишь в прогрессе, который UI начинал опрашивать ТОЛЬКО
	// после нажатия «Загрузить» в этой сессии. Теперь «идёт/упала/чем» видно по
	// каждому запросу списка, независимо от того, кто запустил загрузку.
	writeJSON(w, http.StatusOK, map[string]any{
		"models":          a.svc.Models(),
		"state":           a.svc.Sup.State(),
		"current_model":   a.svc.Sup.CurrentModel(),
		"warnings":        a.svc.Registry.Warnings(),
		"pinned_revision": sdbackend.PinnedRevision(),
		"load_progress":   a.progress.snapshot(),
		"load_error":      a.svc.Sup.LastError(),
	})
}

// handleRescanModels — POST /api/image/models/scan: ПЕРЕЧИТАТЬ реестр моделей с
// диска, не дожидаясь изменения набора каталогов.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ЭНДПОИНТ (Фаза 4 плана ре-экспорта). GET /api/image/models
// перечитывает каталог только если изменился НАБОР подкаталогов
// (sdbackend.RefreshIfChanged): запись profile.json в УЖЕ существующий каталог
// отпечаток не меняет. Внешний писатель — сервис gguf-reexport (цель
// image_bundle) — собирает bundle и в новом каталоге, и в существующем; во
// втором случае GET показывал СТАРЫЙ вердикт (профиль, синтезированный до нашей
// записи), то есть только что собранный набор выглядел неполным. Здесь реестр
// перечитывается принудительно — это и есть «пересканирование моделей image» из
// §4.3 плана, а не догадка «GET вроде перечитывает».
func (a *App) handleRescanModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	// Во время активной загрузки bundle каталог уже создан, а profile.json ещё
	// нет: перечитывание синтезировало бы «пустую» модель — тот же живой дефект,
	// из-за которого handleListModels не перечитывает реестр при активных
	// загрузках. Отказываем явно, а не молча сканируем.
	if a.svc.HF.HasActiveDownloads() {
		writeJSONError(w, http.StatusConflict, "downloads_in_progress",
			"пересканирование недоступно во время загрузки bundle")
		return
	}
	if err := a.svc.Registry.Load(); err != nil {
		writeError(w, http.StatusInternalServerError, "registry_rescan_failed: "+err.Error())
		return
	}
	logger.Get().Infow("image models registry rescanned on demand",
		"models", len(a.svc.Registry.Names()))
	writeJSON(w, http.StatusOK, map[string]any{
		"models":        a.svc.Models(),
		"state":         a.svc.Sup.State(),
		"current_model": a.svc.Sup.CurrentModel(),
		"warnings":      a.svc.Registry.Warnings(),
		"rescanned":     true,
	})
}

// loadRequest — тело POST /api/image/models/load.
type loadRequest struct {
	Name string `json:"name"`
	// TimeoutSec — переопределение таймаута readiness (оператор знает, что
	// 12-GB FLUX на медленном диске грузится дольше дефолта).
	TimeoutSec int `json:"timeoutSec,omitempty"`
	// Wait=true — блокирующий вызов (диагностика/скрипты); по умолчанию 202.
	Wait bool `json:"wait,omitempty"`
	// Force=true — загрузить, несмотря на вердикт совместимости «не сможет»
	// (R696). Аварийный клапан: правило обязательных ролей — наше знание о
	// движке, а не его приговор, поэтому оператор вправе попробовать сам.
	Force bool `json:"force,omitempty"`
}

// handleLoadModel — POST /api/image/models/load.
//
// АСИНХРОННО по умолчанию (202): загрузка 2–12 GB — десятки секунд, а
// HTTP-клиент балансера/WebUI не должен держать соединение. Прогресс —
// /api/image/models/load/progress (и /stream).
func (a *App) handleLoadModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req loadRequest
	if body := strings.TrimSpace(r.Header.Get("Content-Type")); strings.Contains(body, "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		// Пустое имя = «загрузи модель по умолчанию» (единственную в реестре
		// либо предзагруженную конфигом). Это удобно healthcheck-скриптам.
		if a.svc.Config.PreloadModel != "" {
			name = a.svc.Config.PreloadModel
		} else if names := a.svc.Registry.Names(); len(names) == 1 {
			name = names[0]
		}
	}
	if name == "" {
		writeError(w, http.StatusBadRequest, "name is required (known models: "+strings.Join(a.svc.Registry.Names(), ", ")+")")
		return
	}
	if _, ok := a.svc.Registry.Profile(name); !ok {
		// R88: не плоская ошибка, а код + подсказка — клиент/оператор должен
		// видеть, что делать (список моделей, где скачать), а не только текст.
		writeJSONError(w, http.StatusNotFound, "model_not_found",
			fmt.Sprintf("%s: %q", sdbackend.ErrModelNotFound, name))
		return
	}
	// Уже загружена и это не force-reload → идемпотентный 200.
	if a.svc.Sup.State() == sdbackend.StateLoaded && a.svc.Sup.CurrentModel() == name {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "already_loaded", "model": name, "progress": a.progress.snapshot(),
		})
		return
	}
	if a.progress.snapshot().State == sdbackend.StateLoading {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "loading is already in progress", "model": a.progress.snapshot().Model,
			"progress": a.progress.snapshot(),
		})
		return
	}

	// R696: вердикт «сможет ли движок поднять этот набор» — ДО запуска.
	//
	// ЖИВОЙ ДЕФЕКТ (локальный стенд, 2026-11-23): оператор скачал с HF один файл,
	// который оказался текстовым энкодером Qwen3-VL; воркер синтезировал профиль
	// по имени (роль diffusion, family=other), поднял sd-server как all-in-one, и
	// через полторы минуты в панель пришло только «модель не загрузилась». Причина
	// («get sd version from file failed», в наборе нет diffusion) лежала в логе
	// движка. Теперь она возвращается сразу и с конкретикой, а движок не
	// запускается: unsupported — это отказ по СОДЕРЖИМОМУ файлов, а не догадка.
	//
	// incomplete (не хватает VAE/TE) НЕ блокируем: набор может подняться с
	// дополнительными флагами, и запрещать его — значит спорить с движком. Такие
	// наборы видны в /api/image/models (compat.verdict=incomplete) и в WebUI.
	if compat := a.svc.Registry.Compat(name); compat != nil &&
		compat.Verdict == sdbackend.CompatUnsupported && len(compat.Files) > 0 && !req.Force {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":  sdbackend.LoadBlockedMessage(compat),
			"code":   "bundle_unsupported",
			"hint":   sdbackend.LoadBlockedHint(),
			"model":  name,
			"compat": compat,
			"force":  "повторите запрос с force=true, если уверены в профиле модели",
		})
		return
	}

	opts := sdbackend.LoadOptions{}
	if req.TimeoutSec > 0 {
		opts.ReadinessTimeout = time.Duration(req.TimeoutSec) * time.Second
	}
	if req.Wait {
		// R88: без взведённого капа контекст живёт до терминального состояния.
		ctx, cancel := sdbackend.WithOptionalTimeout(r.Context(), a.loadTimeout(opts))
		defer cancel()
		if _, err := a.svc.Sup.Load(ctx, name, opts); err != nil {
			status, code := statusForError(err)
			body := map[string]any{
				"error": err.Error(), "code": code, "status_code": status,
				"progress": a.progress.snapshot(),
			}
			if h := hintForCode(code); h != "" {
				body["hint"] = h
			}
			writeJSON(w, http.StatusServiceUnavailable, body)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "loaded", "model": name, "progress": a.progress.snapshot()})
		return
	}

	// Фоновый spawn + трекинг прогресса. a.loadCtx живёт дольше запроса:
	// клиент может отвалиться, а загрузка обязана доиграть (иначе на диске
	// останется «наполовину запущенный» процесс).
	//
	// R800: «loading» фиксируем ДО ответа. Живой прогон: 202 на загрузку
	// flux-schnell нёс снимок ПРОШЛОЙ загрузки (`state:not_loaded, model:sd15-q4-0`)
	// — клиент, читающий тело ответа (а не только поле status), видел чужую
	// модель и «загрузка не идёт». Теперь ответ сразу говорит правду.
	a.progress.set("spawn", sdbackend.StateLoading, name, "")
	go a.loadInBackground(name, opts)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status": "loading", "model": name, "progress": a.progress.snapshot(),
	})
}

// loadTimeout — сколько ждать readiness (с запасом к конфигу).
//
// R88 (2026-10-08): 0 = БЕЗ капа. Доктрина та же, что у текстового бэкенда:
// работу не обрываем по времени, ждём терминального состояния — ready либо
// смерть процесса sd-server (её ловит waitReady и отдаёт внятную ошибку).
// Кап взводится явно: req.TimeoutSec в запросе либо SDWORKER_STARTUP_TIMEOUT_SEC.
func (a *App) loadTimeout(opts sdbackend.LoadOptions) time.Duration {
	if opts.ReadinessTimeout > 0 {
		return opts.ReadinessTimeout + 30*time.Second
	}
	if t := time.Duration(a.svc.Config.StartupTimeoutSec) * time.Second; t > 0 {
		return t + 30*time.Second
	}
	return 0
}

// loadInBackground — загрузка с публикацией прогресса.
func (a *App) loadInBackground(name string, opts sdbackend.LoadOptions) {
	a.progress.set("spawn", sdbackend.StateLoading, name, "")
	// R88: 0 кап = контекст до терминального состояния (ready/ошибка/смерть процесса).
	ctx, cancel := sdbackend.WithOptionalTimeout(a.loadCtx, a.loadTimeout(opts))
	defer cancel()
	_, err := a.svc.Sup.Load(ctx, name, opts)
	if err != nil {
		a.progress.set("failed", sdbackend.StateError, name, err.Error())
		appLog().Errorw("background model load failed", "model", name, "error", err)
		return
	}
	a.progress.set("ready", sdbackend.StateLoaded, name, "")
}

// handleUnloadModel — POST /api/image/models/unload.
func (a *App) handleUnloadModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	if a.svc.Sup.InFlight() > 0 {
		// Выгрузка во время генерации убила бы клиента без ответа и не
		// освободила VRAM мгновенно. Честный 409 лучше «тихой» потери запроса.
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":          "generation in progress; retry after it finishes",
			"active_queries": a.svc.Sup.InFlight(),
		})
		return
	}
	model := a.svc.Sup.CurrentModel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.svc.Sup.Unload(ctx); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.progress.set("unloaded", sdbackend.StateNotLoaded, model, "")
	writeJSON(w, http.StatusOK, map[string]any{"status": "unloaded", "model": model})
}

// handleReloadModel — POST /api/image/models/reload (kill + spawn).
func (a *App) handleReloadModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req loadRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = a.svc.Sup.CurrentModel()
	}
	if name == "" {
		writeError(w, http.StatusBadRequest, "name is required (no model is loaded)")
		return
	}
	if _, ok := a.svc.Registry.Profile(name); !ok {
		// R88: не плоская ошибка, а код + подсказка — клиент/оператор должен
		// видеть, что делать (список моделей, где скачать), а не только текст.
		writeJSONError(w, http.StatusNotFound, "model_not_found",
			fmt.Sprintf("%s: %q", sdbackend.ErrModelNotFound, name))
		return
	}
	go func() {
		a.progress.set("reload:unload", sdbackend.StateLoading, name, "")
		if err := a.svc.Sup.Unload(a.loadCtx); err != nil {
			appLog().Warnw("reload: unload failed, spawn anyway", "model", name, "error", err)
		}
		a.loadInBackground(name, sdbackend.LoadOptions{Force: true})
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "reloading", "model": name})
}

// handleLoadProgress — GET /api/image/models/load/progress.
func (a *App) handleLoadProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	snap := a.progress.snapshot()
	// Если трекер ничего не знает (воркер только стартовал), отдаём состояние
	// супервизора — контракт ответа одинаков.
	if snap.State == "" {
		snap.State = a.svc.Sup.State()
		snap.Model = a.svc.Sup.CurrentModel()
		snap.Error = a.svc.Sup.LastError()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"progress": snap,
		"state":    a.svc.Sup.State(),
		"model":    a.svc.Sup.CurrentModel(),
		"pid":      a.svc.Sup.PID(),
	})
}

// handleLoadProgressStream — GET /api/image/models/load/progress/stream (SSE).
//
// Формат — как у cppworker (handlers_model_sse.go): строки `data: {json}\n\n`,
// плюс периодический heartbeat, чтобы прокси/браузер не закрыли соединение.
func (a *App) handleLoadProgressStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ch := a.progress.subscribe()
	defer a.progress.unsubscribe(ch)

	send := func(p loadProgress) {
		data, err := json.Marshal(p)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
	}
	// Начальный снимок — клиент сразу видит состояние.
	send(a.progress.snapshot())

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case p, ok := <-ch:
			if !ok {
				return
			}
			send(p)
		case <-heartbeat.C:
			fmt.Fprint(w, ": heartbeat\n\n")
			flusher.Flush()
		}
	}
}

// ============================================================
// POST /api/image/models/delete
// ============================================================

// deleteRequest — тело POST /api/image/models/delete.
type deleteRequest struct {
	// Name — ИМЯ bundle'а (каталог внутри ModelsDir), не путь.
	Name string `json:"name"`
}

// validateBundleName — имя bundle'а обязано быть ОДНИМ сегментом пути.
//
// ЗАЧЕМ ТАК СТРОГО: ручка удаляет каталог с диска. Разделители пути, ".." и
// пустое имя означали бы, что оператор (или подделанный запрос) может удалить
// что угодно за пределами каталога моделей — в контейнере это /app/models и
// смонтированный с хоста том.
func validateBundleName(name string) error {
	if name == "" {
		return fmt.Errorf("name is required")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("invalid bundle name %q", name)
	}
	if strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
		return fmt.Errorf("invalid bundle name %q: path separators are not allowed", name)
	}
	return nil
}

// dirSizeBytes — размер каталога для отчёта «освобождено».
//
// Ошибки обхода игнорируем: это диагностика для UI, а не условие удаления —
// падать из-за одного нечитаемого файла было бы хуже, чем показать неточность.
func dirSizeBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// handleDeleteModel — POST /api/image/models/delete: удалить КАТАЛОГ bundle'а с
// диска (аналог cppworker-ручки POST /api/models/delete).
//
// ЗАЧЕМ: без этой ручки оператор не мог освободить диск из WebUI — bundle'ы на
// 1.5–12 GB копились навсегда, а чистить их приходилось руками. Страница
// «Image-модели» получает кнопку «Удалить с диска» так же, как страница
// «GGUF модели» (у неё ручка была с самого начала — отсюда и ощущение
// «в image всё вслепую»).
//
// ГРАНИЦЫ (почему именно так):
//   - имя — один сегмент пути (см. validateBundleName), плюс defense in depth:
//     удаляем только то, что лежит ВНУТРИ ModelsDir;
//   - загруженный (или загружающийся) bundle удалить нельзя → 409 с подсказкой:
//     движок держит веса открытыми, а супервизор считает модель рабочей;
//   - после удаления реестр ПЕРЕЧИТЫВАЕТСЯ, иначе удалённая модель осталась бы
//     «фантомом» в /api/image/models до рестарта воркера.
func (a *App) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req deleteRequest
	if body := strings.TrimSpace(r.Header.Get("Content-Type")); strings.Contains(body, "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	name := strings.TrimSpace(req.Name)
	if err := validateBundleName(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if a.svc == nil || a.svc.Config == nil {
		writeError(w, http.StatusServiceUnavailable, "service not initialized")
		return
	}
	if a.svc.Sup != nil {
		state := a.svc.Sup.State()
		if cur := a.svc.Sup.CurrentModel(); cur == name &&
			(state == sdbackend.StateLoaded || state == sdbackend.StateLoading) {
			writeError(w, http.StatusConflict,
				fmt.Sprintf("bundle %q is loaded (state=%s): unload it first via POST /api/image/models/unload", name, state))
			return
		}
	}

	modelsDir, err := a.svc.Config.ModelsDirAbs()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "resolve models dir: "+err.Error())
		return
	}
	bundleDir := filepath.Join(modelsDir, name)
	if rel, relErr := filepath.Rel(modelsDir, bundleDir); relErr != nil ||
		rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		writeError(w, http.StatusBadRequest, "bundle path escapes models dir")
		return
	}
	fi, err := os.Stat(bundleDir)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, fmt.Sprintf("bundle %q not found", name))
			return
		}
		writeError(w, http.StatusInternalServerError, "stat bundle: "+err.Error())
		return
	}
	if !fi.IsDir() {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%q is not a bundle directory", name))
		return
	}

	freed := dirSizeBytes(bundleDir)
	if err := os.RemoveAll(bundleDir); err != nil {
		writeError(w, http.StatusInternalServerError, "delete bundle: "+err.Error())
		return
	}

	resp := map[string]any{
		"status": "ok", "name": name, "freed_bytes": freed, "path": bundleDir,
	}
	// Реестр перечитываем ПОСЛЕ удаления: без этого список моделей продолжил бы
	// отдавать удалённый bundle (у него уже нет файлов, но запись жила бы в памяти).
	if err := a.svc.ReloadRegistry(); err != nil {
		resp["warning"] = "bundle deleted, but registry reload failed: " + err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}
