// Package api — handlers для per-model profiles (Шаг 5 cppworker-preflight-nctx-session).
//
// CRUD endpoints для per-model profile, который определяет n_ctx (и другие
// параметры cppworker) по умолчанию для конкретной модели. Применяется в
// 3-tier resolver'е (Шаг 2) между per-request body и per-backend default.
//
// API:
//
//	GET    /api/v1/cppworker/model-profiles                       — список всех профилей
//	GET    /api/v1/cppworker/model-profiles/{name}                — профиль для одной модели
//	PUT    /api/v1/cppworker/model-profiles/{name}                — upsert профиль + save
//	DELETE /api/v1/cppworker/model-profiles/{name}                — удалить профиль
//	POST   /api/v1/cppworker/model-profiles/{name}/apply         — save + reload на всех бэкендах
//
// PUT и POST persist через s.configSaver() (config.json на диск).
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/slotplan"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/redact"
	"ollama-loadbalancer/pkg/types"
)

// modelProfileResponse — DTO для ответа (выделяем из config.LlamaCppModelProfiles).
type modelProfileResponse struct {
	Models map[string]types.LlamaCppModelProfile `json:"models"`
	Total  int                                   `json:"total"`
	// Effective — R267: для каждой модели «что реально применится к окну и
	// почему». Ключ — то же имя, что в Models. Отдельной картой, а не полями
	// внутри профиля: контракт Models остаётся прежним (его читает WebUI и
	// config-export), а причина ограничения добавляется рядом.
	Effective map[string]profileEffectiveWindow `json:"effectiveContext,omitempty"`
	// NCtxCeiling — R319: КЛАСТЕРНЫЙ потолок авто-роста окна, без привязки к
	// профилю. effectiveContext строится только по существующим профилям, поэтому
	// у модели без профиля причины ограничения не было видно вовсе — а оператор
	// спрашивает именно про неё: «обучение 131072, VRAM 131072, почему 32768?».
	NCtxCeiling nctxCeilingResponse `json:"nctxCeiling"`
}

// nctxCeilingResponse — R319: действующий потолок авто-роста и его причина.
//
// EnvCeiling == 0 = потолок не задан (окно режет только физика VRAM/GGUF).
type nctxCeilingResponse struct {
	EnvCeiling int    `json:"envCeiling"`
	LimitedBy  string `json:"limitedBy,omitempty"` // env | ""
	Reason     string `json:"reason,omitempty"`
}

// nctxCeilingFor — R319: обёртка над балансером (nil-safe, как effectiveWindowFor).
func nctxCeilingFor(p *balancer.Proxy) nctxCeilingResponse {
	if p == nil {
		return nctxCeilingResponse{}
	}
	envCeiling, limitedBy, reason := p.ClusterNCtxCeiling()
	return nctxCeilingResponse{EnvCeiling: envCeiling, LimitedBy: limitedBy, Reason: reason}
}

// profileEffectiveWindow — R267: вычисленное окно и причина ограничения.
type profileEffectiveWindow struct {
	// EffectiveContextLength — потолок авто-роста для этой модели (0 = без
	// ограничения). Это НЕ загруженное окно: физический предел (VRAM/GGUF)
	// проверяется на загрузке.
	EffectiveContextLength int    `json:"effectiveContextLength"`
	LimitedBy              string `json:"limitedBy,omitempty"` // env | profile | physical
	LimitReason            string `json:"limitReason,omitempty"`
	EnvCeiling             int    `json:"envCeiling,omitempty"`
}

// effectiveWindowFor — R267: обёртка над единственным расчётом в балансере.
//
// Nil-safe: если proxy нет или метод не отвечает, возвращаем нулевые поля, а не
// падаем — карточка модели не должна ломаться из-за диагностического поля.
func effectiveWindowFor(p *balancer.Proxy, modelName string) profileEffectiveWindow {
	if p == nil || modelName == "" {
		return profileEffectiveWindow{}
	}
	effective, limitedBy, reason, envCeil := p.ProfileEffectiveWindow(modelName)
	return profileEffectiveWindow{
		EffectiveContextLength: effective,
		LimitedBy:              limitedBy,
		LimitReason:            reason,
		EnvCeiling:             envCeil,
	}
}

// modelProfileApplyResponse — результат apply (reload на бэкендах).
type modelProfileApplyResponse struct {
	Model    string                           `json:"model"`
	Profile  types.LlamaCppModelProfile       `json:"profile"`
	Backends []modelProfileApplyBackendResult `json:"backends"`
}

// modelProfileApplyBackendResult — результат reload на одном бэкенде.
type modelProfileApplyBackendResult struct {
	BackendID string `json:"backendId"`
	Status    string `json:"status"`            // "reloaded" | "skipped" | "error"
	Message   string `json:"message,omitempty"` // детали ошибки или причина skip
}

// handleListModelProfiles — GET /api/v1/cppworker/model-profiles.
//
// Возвращает все профили в отсортированном виде (по имени модели).
func (s *Server) handleListModelProfiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	// R423: снимок карты профилей — админка и балансер работают с ней из разных
	// горутин (см. model_profiles.go).
	models := s.modelProfilesSnapshotR423()
	if models == nil {
		models = make(map[string]types.LlamaCppModelProfile)
	}

	effective := make(map[string]profileEffectiveWindow, len(models))
	for name := range models {
		effective[name] = effectiveWindowFor(s.proxy, name)
	}

	s.writeJSON(w, http.StatusOK, modelProfileResponse{
		Models:      models,
		Total:       len(models),
		Effective:   effective,
		NCtxCeiling: nctxCeilingFor(s.proxy),
	})
}

// handleModelProfile — диспетчер для /api/v1/cppworker/model-profiles/{name}.
//
// Поддерживает:
//   - GET    /api/v1/cppworker/model-profiles/{name}                → getModelProfile
//   - PUT    /api/v1/cppworker/model-profiles/{name}                → upsertModelProfile
//   - DELETE /api/v1/cppworker/model-profiles/{name}                → deleteModelProfile
//   - POST   /api/v1/cppworker/model-profiles/{name}/apply         → applyModelProfile
func (s *Server) handleModelProfile(w http.ResponseWriter, r *http.Request) {
	// Извлечение имени модели и подпути из URL.
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/v1/cppworker/model-profiles/")
	if trimmed == "" || trimmed == r.URL.Path {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model name required"})
		return
	}

	parts := strings.SplitN(trimmed, "/", 2)
	modelName := parts[0]
	// R212 (2026-10-21): ИМЯ ПРОФИЛЯ НОРМАЛИЗУЕТСЯ ОТ .gguf.
	//
	// ЖИВОЙ ДЕФЕКТ (WebUI, вкладка GGUF → «применить и перезагрузить»): фронт присылал
	// имя файла `Qwen3.8-27B-UD-Q4_K_M.gguf`, профили же ключуются именем модели БЕЗ
	// расширения. PUT считал это НОВЫМ профилем и требовал contextLength →
	// 400 «invalid profile», перезагрузка не запускалась вообще.
	//
	// Чистим суффикс здесь, чтобы исправление работало для любого клиента (WebUI,
	// скрипты, curl), а не только для текущей версии фронта.
	modelName = strings.TrimSuffix(strings.TrimSuffix(modelName, ".gguf"), ".GGUF")
	// R138 (2026-10-16): ИМЯ МОДЕЛИ НОРМАЛИЗУЕМ НА ГРАНИЦЕ API.
	//
	// ЖИВОЙ ДЕФЕКТ (найден сквозным тестом из WebUI и логом балансера). Карточка
	// модели НА ДИСКЕ называет модель именем файла (`gemma-4-…gguf`), а реестр
	// воркера и путь загрузки знают её без расширения. Из-за этого:
	//   * профиль сохранялся под другим ключом (R136 закрыл хранилище);
	//   * применение профиля отправляло в воркер POST /api/models/reload с именем
	//     файла → 404 «model not currently loaded», а API рапортовал «applied»:
	//     applyModelProfile: reload failed on backend
	//       error: cppworker reload returned 404: model gemma-4-…gguf not found
	// Нормализация здесь закрывает ВСЕ подпути сразу (get/upsert/delete/apply и
	// прогресс), потому что имя приходит из URL одной точкой.
	modelName = balancer.NormalizeModelProfileKey(strings.TrimSpace(modelName))
	if modelName == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model name required"})
		return
	}
	// sub может быть пустым, "apply" и т.п.
	sub := ""
	if len(parts) > 1 {
		sub = parts[1]
	}

	switch {
	case sub == "" && r.Method == http.MethodGet:
		s.getModelProfile(w, r, modelName)
	case sub == "" && r.Method == http.MethodPut:
		s.upsertModelProfile(w, r, modelName)
	case sub == "" && r.Method == http.MethodDelete:
		s.deleteModelProfile(w, r, modelName)
	case sub == "apply" && r.Method == http.MethodPost:
		s.applyModelProfile(w, r, modelName)
	case strings.HasPrefix(sub, "apply/") && r.Method == http.MethodGet:
		// Round 26 v0.5.13: async apply progress + status.
		// sub = "apply/progress?applyId=..."  или  "apply/status/{applyId}"
		// Trim query string first (Go's SplitN не отрезает ?query)
		subPath := sub
		if qIdx := strings.Index(subPath, "?"); qIdx >= 0 {
			subPath = subPath[:qIdx]
		}
		subParts := strings.SplitN(strings.TrimPrefix(subPath, "apply/"), "/", 2)
		if len(subParts) >= 1 && subParts[0] == "progress" {
			s.handleApplyProfileProgress(w, r, modelName)
		} else if len(subParts) >= 2 && subParts[0] == "status" {
			s.handleApplyProfileStatus(w, r, modelName, subParts[1])
		} else {
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "unknown sub-path"})
		}
	default:
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// getModelProfile — возвращает профиль для одной модели.
// 404 если профиля нет.
func (s *Server) getModelProfile(w http.ResponseWriter, _ *http.Request, modelName string) {
	profile, ok := s.proxy.GetModelProfile(modelName)
	if !ok {
		s.writeJSON(w, http.StatusNotFound, map[string]string{
			"error":   "profile not found",
			"message": fmt.Sprintf("no profile configured for model %q", modelName),
			"model":   modelName,
		})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"model":   modelName,
		"profile": profile,
		// R267 (2026-10-29): «заявлено X, ограничено Y, причина Z» прямо в
		// ответе API. Без этих полей оператор видел только своё значение и не
		// понимал, почему модель загрузилась с меньшим окном (живая жалоба:
		// 256000 в карточке против 32768 после загрузки из-за env-потолка).
		// Вложенный объект — та же форма, что в списке профилей (effectiveContext).
		"effective": effectiveWindowFor(s.proxy, modelName),
		// R319 (2026-10-30): кластерный потолок авто-роста рядом с профилем —
		// чтобы карточка объясняла ВСЕ три числа (профиль, потолок, физика), а не
		// заставляла искать env в compose-файле.
		"nctxCeiling": nctxCeilingFor(s.proxy),
	})
}

// upsertModelProfile — PUT /api/v1/cppworker/model-profiles/{name}.
//
// Принимает JSON с полями profile, валидирует и сохраняет в config.
// Body: {"contextLength": N, "batchSize": N, "numGpuLayers": N, ...}
func (s *Server) upsertModelProfile(w http.ResponseWriter, r *http.Request, modelName string) {
	log := logger.Get()

	if modelName == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model name required"})
		return
	}

	// Ограничим размер body чтобы не класть большие файлы
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	// R67a: читаем тело один раз и декодируем ДВАЖДЫ —
	//   * в types.LlamaCppModelProfile (обычные поля; DisallowUnknownFields),
	//   * в profilePresence (указатели для auto/max/disabled), чтобы различать
	//     «поле не передано» и «передано false/0».
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "failed to read request body",
			"message": err.Error(),
		})
		return
	}
	var upd types.LlamaCppModelProfile
	dec := json.NewDecoder(bytes.NewReader(bodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&upd); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid JSON body",
			"message": err.Error(),
		})
		return
	}
	var presence profilePresence
	_ = json.Unmarshal(bodyBytes, &presence)

	// R67a: МЕРЖ С СУЩЕСТВУЮЩИМ ПРОФИЛЕМ, а не замена.
	//
	// Раньше здесь профиль заменялся телом запроса, поэтому сохранение из WebUI
	// (форма отправляет только contextLength/batchSize/numGpuLayers/notes) молча
	// обнуляло contextLengthAuto, contextLengthMax, kvCacheType, flashAttn, numa,
	// useMmap, parallel и per-model таймауты. Без contextLengthAuto профиль
	// становится жёстким потолком n_ctx → «ограничение жёстко 32768 при свободной
	// VRAM»; сброшенный kvCacheType завышал KV-cache и занижал feasible n_ctx.
	existing, hasExisting := s.proxy.GetModelProfile(modelName)
	incoming := mergeProfileUpdate(existing, upd, presence)
	if err := normalizeModelProfileSlotPlanR1101(&incoming, presence); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid profile",
			"message": err.Error(),
		})
		return
	}

	// R212 (2026-10-21): НОВЫЙ ПРОФИЛЬ БЕЗ contextLength — БЕРЁМ ФАКТ ИЗ РАНТАЙМА.
	//
	// Живой дефект (WebUI GGUF → «применить и перезагрузить»): для модели, у которой
	// профиля ещё НЕ БЫЛО, форма отправляет неполный набор полей, сервер отвечал
	// 400 «contextLength is required for a new profile», и перезагрузка не
	// запускалась вообще — со стороны UI это выглядело как «не перезагружается».
	//
	// Правильно: если модель уже загружена на каком-то бэкенде, её фактический n_ctx
	// и есть разумный contextLength для нового профиля (явное значение в теле запроса
	// всегда приоритетнее). Если факта нет — прежнее поведение (400 с причиной).
	if !hasExisting && incoming.ContextLength == 0 {
		if factsCtx := s.proxy.LoadedContextForModel(modelName); factsCtx > 0 {
			incoming.ContextLength = factsCtx
			log.Infow(i18n.T("api.cppworker_profiles.context_from_loaded"),
				"model", modelName, "context_length", factsCtx)
		}
	}

	// R213 (2026-10-21): НОВЫЙ ПРОФИЛЬ ДЛЯ НЕЗАГРУЖЕННОЙ МОДЕЛИ — не 400.
	//
	// R212 подставил n_ctx загруженного инстанса, но модель может быть НЕ
	// загружена (оператор только выставил настройки). Тогда оставался 400
	// «contextLength is required for a new profile», и кнопка «применить и
	// перезагрузить» в карточке GGUF не сохраняла ни одного параметра — со
	// стороны оператора это выглядит как «WebUI игнорирует мои настройки».
	//
	// Теперь берём то окно, с которым модель загрузилась бы БЕЗ профиля:
	// default-профиль балансера, иначе env cppworker (defaultCtxSize). Явное
	// значение из тела запроса всегда приоритетнее. Это не выдумка: значение
	// записывается в профиль и одновременно называется в ответе (profileSaved /
	// contextLengthSource), чтобы UI не выдавал его за выбор оператора.
	profileDefaulted := ""
	if !hasExisting && incoming.ContextLength == 0 {
		// Порядок тот же, что в GET /api/v1/cppworker/load-defaults:
		// default-профиль балансера, затем env cppworker.
		if defCtx, src := s.defaultContextLengthForNewProfile(); defCtx > 0 {
			incoming.ContextLength = defCtx
			profileDefaulted = src
			log.Infow(i18n.T("api.cppworker_profiles.context_from_defaults"),
				"model", modelName, "context_length", defCtx, "source", src)
		}
	}

	// Валидация смерженного профиля (балансировщик и cppworker имеют одинаковые
	// границы). Для НОВОГО профиля contextLength обязателен — сообщаем явно.
	if err := validateModelProfile(incoming); err != nil {
		msg := err.Error()
		if !hasExisting && incoming.ContextLength == 0 {
			msg = "contextLength is required for a new profile (нет существующего профиля, который можно дomerge'ить)"
		}
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid profile",
			"message": msg,
		})
		return
	}

	// R116: ПРОВЕРКА ПАМЯТИ НА КОНФИГУРАЦИЮ ПОЛЬЗОВАТЕЛЯ.
	//
	// Профиль — источник истины: именно его contextLength/kvCacheType уйдут в
	// загрузку. Если они не влезают в суммарную память (VRAM карты + память узлов
	// раскладки + RAM), сохранять профиль молча нельзя: оператор узнает об этом
	// только при загрузке — отказом или падением, а причина останется в профиле.
	//
	// Вердикт спрашиваем у cppworker тем же расчётом (memfit), что и загрузка
	// (profile_memory_check.go). Недоступность cppworker — не повод
	// запрещать настройку: тогда сохраняем как раньше (fail-open).
	if mv, asked := s.checkProfileMemory(modelName, incoming.ContextLength, incoming.KVCacheType); asked {
		if !mv.Feasible {
			s.writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"error":   "profile_does_not_fit_memory",
				"message": mv.Message,
				"model":   modelName,
				"memory":  mv.Memory,
			})
			return
		}
		if mv.Degraded {
			// Предупреждение оператору: профиль сохраняем (это его право), но
			// говорим прямо, что модель пойдёт частично на CPU.
			log.Warnw(i18n.T("api.cppworker_profiles.upsert_ram_only"),
				"model", modelName, "ctx", incoming.ContextLength,
				"kv_cache_type", incoming.KVCacheType, "message", mv.Message)
		}
	}

	// Upsert в config (in-memory)
	s.proxy.SetModelProfile(modelName, incoming)

	// Persist на диск
	// Round 31 (2026-08-09): configSaver() может fail в bundled compose (config.json RO mount).
	// Fallback: SaveProfilesToFile() пишет в /app/data/profiles.json (writable).
	// Profiles переживают рестарт даже если config.json read-only.
	persistOK := false
	if s.configSaver != nil {
		if err := s.configSaver(); err != nil {
			log.Warnw("upsertModelProfile: configSaver failed, trying profiles fallback",
				"model", modelName, "error", err)
		} else {
			persistOK = true
		}
	}
	if !persistOK {
		// Fallback: profiles.json (всегда writable если dataDir смонтирован)
		if err := s.proxy.SaveProfilesToFile(); err != nil {
			log.Errorw("upsertModelProfile: profiles fallback also failed",
				"model", modelName, "error", err)
			// Не откатываем in-memory изменение — но сообщаем warning
			s.writeJSON(w, http.StatusOK, map[string]interface{}{
				"status":  "ok",
				"model":   modelName,
				"profile": incoming,
				"warning": "profile saved in memory, but config.json AND profiles.json write failed: " + err.Error(),
			})
			return
		}
		log.Infow("upsertModelProfile: profile saved to /app/data/profiles.json fallback",
			"model", modelName)
	}

	log.Infow("model profile upserted", "model", modelName, "contextLength", incoming.ContextLength)

	resp := map[string]interface{}{
		"status":  "ok",
		"model":   modelName,
		"profile": incoming,
	}
	// R213: если contextLength пришёл не из тела запроса, а из умолчаний (модель
	// не загружена) — говорим это явно, чтобы UI не выдавал значение за выбор
	// оператора.
	if profileDefaulted != "" {
		resp["contextLengthSource"] = profileDefaulted
		resp["message"] = i18n.T("api.cppworker_profiles.saved_with_defaults", profileDefaulted)
	}
	// R493 (2026-11-17): противоречие окна называется ПРИ СОХРАНЕНИИ, а не только
	// при загрузке.
	//
	// ЖИВОЙ ФАКТ (второй стенд, архив 2026-11-16): в профиле лежало
	// contextLength=194296 при contextLengthMax=131072. R400 осознанно отдаёт
	// приоритет заявленному окну и пишет WARN в лог загрузки — то есть это не
	// «ошибка», но и не повод молчать: узлы с меньшим потолком GGUF поднялись с
	// РАЗНЫМИ окнами для одной модели (194304 и 131072), и запрос, помещавшийся
	// на одном, на другом получал отказ/перезагрузку. Профиль сохраняем (это
	// право оператора), но говорим прямо в ответе: числа противоречат друг
	// другу, выровняйте их.
	if conflict := contextWindowConflictMessage(incoming.ContextLength, incoming.ContextLengthMax); conflict != "" {
		log.Warnw("model profile: contextLength exceeds contextLengthMax",
			"model", modelName,
			"context_length", incoming.ContextLength,
			"context_length_max", incoming.ContextLengthMax,
			"impact", "заявленное окно выигрывает (R400), но узлы с меньшим потолком GGUF "+
				"поднимутся с другими окнами: одинаковый запрос будет обслуживаться по-разному")
		resp["warnings"] = []map[string]string{{
			"code":    "context_length_exceeds_max",
			"message": conflict,
		}}
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// contextWindowConflictMessage — текст противоречия «заявленное окно больше
// потолка» ("" = противоречия нет).
//
// Вынесено в функцию, чтобы правило было ОДНО и проверялось тестом без HTTP:
// R400 в балансере отдаёт приоритет заявленному окну, а здесь это лишь
// называется вслух. Ноль в любом из полей означает «не задан» — тогда
// сравнивать нечего.
func contextWindowConflictMessage(contextLength, contextLengthMax int) string {
	if contextLength <= 0 || contextLengthMax <= 0 || contextLength <= contextLengthMax {
		return ""
	}
	return fmt.Sprintf("contextLength=%d больше contextLengthMax=%d: балансер обслужит заявленное окно (R400), "+
		"но узел с меньшим потолком GGUF поднимется с другим окном — выставьте оба значения равными (например, %d и %d)",
		contextLength, contextLengthMax, contextLengthMax, contextLengthMax)
}

// defaultContextLengthForNewProfile — какое окно подставить НОВОМУ профилю,
// когда оператор не задал contextLength, а модель не загружена (R213).
//
// Источник ровно тот, с которым модель грузилась бы БЕЗ профиля:
//   - default-профиль балансера (defaultProfile), иначе
//   - env/config cppworker (defaultCtxSize).
//
// Возвращает (0, "") если ни один источник недоступен — тогда сохраняется
// прежнее поведение (400 с внятной причиной): выдумывать число нельзя.
func (s *Server) defaultContextLengthForNewProfile() (int, string) {
	if s.proxy == nil {
		return 0, ""
	}
	if def, ok := s.proxy.GetDefaultModelProfile(); ok && def.ContextLength > 0 {
		return def.ContextLength, "defaultProfile"
	}
	cw := s.fetchCppWorkerSnapshot()
	if v, ok := cw.intValue("defaultCtxSize"); ok && v > 0 {
		return v, "cppworker-env"
	}
	return 0, ""
}

// deleteModelProfile — DELETE /api/v1/cppworker/model-profiles/{name}.
func (s *Server) deleteModelProfile(w http.ResponseWriter, r *http.Request, modelName string) {
	log := logger.Get()

	if modelName == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model name required"})
		return
	}

	existed := s.proxy.DeleteModelProfile(modelName)
	if !existed {
		s.writeJSON(w, http.StatusNotFound, map[string]string{
			"error":   "profile not found",
			"message": fmt.Sprintf("no profile configured for model %q", modelName),
			"model":   modelName,
		})
		return
	}

	// Round 31: same fallback to profiles.json as upsertModelProfile.
	persistOK := false
	if s.configSaver != nil {
		if err := s.configSaver(); err != nil {
			log.Warnw("deleteModelProfile: configSaver failed, trying profiles fallback",
				"model", modelName, "error", err)
		} else {
			persistOK = true
		}
	}
	if !persistOK {
		if err := s.proxy.SaveProfilesToFile(); err != nil {
			log.Errorw("deleteModelProfile: profiles fallback also failed",
				"model", modelName, "error", err)
			s.writeJSON(w, http.StatusOK, map[string]interface{}{
				"status":  "ok",
				"model":   modelName,
				"warning": "profile deleted in memory, but config.json AND profiles.json write failed: " + err.Error(),
			})
			return
		}
	} else {
		log.Warnw("deleteModelProfile: configSaver is nil — profile will NOT be persisted to disk",
			"model", modelName)
	}

	log.Infow("model profile deleted", "model", modelName)

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "ok",
		"model":  modelName,
	})
}

// applyModelProfile — POST /api/v1/cppworker/model-profiles/{name}/apply.
//
// Семантика:
//  1. Upsert профиля в config (если body содержит поля — мержим).
//  2. Reload (unload + load) модели на всех llama_cpp бэкендах, где она
//     загружена. Это критично, потому что n_ctx immutable после загрузки.
//
// Body (опционально): {"contextLength": N, "batchSize": N, ...} —
// можно комбинировать с существующим профилем. Если body отсутствует —
// используется текущий сохранённый профиль.
//
// Reload делается через cppworker endpoint POST /api/models/reload.
// Если модель не загружена ни на одном бэкенде — это не ошибка, просто
// в ответе будет "skipped" с reason "not loaded".
// matchesBackendFilter — попадает ли бэкенд под ?backend=<id> (R228).
//
// ЖИВОЙ ДЕФЕКТ. «Применить и перезагрузить» из карточки модели одного бэкенда
// уходило на ВСЕ llama.cpp-бэкенды, где модель загружена, включая недоступного
// донора (connect refused), а локальный бэкенд всё равно перезагружался.
// Пустой фильтр сохраняет прежнее поведение (применить везде).
func matchesBackendFilter(backendID, filter string) bool {
	filter = strings.TrimSpace(filter)
	return filter == "" || backendID == filter
}

func (s *Server) applyModelProfile(w http.ResponseWriter, r *http.Request, modelName string) {
	// R228: скоуп применения — только выбранный бэкенд (если он передан).
	targetFilter := strings.TrimSpace(r.URL.Query().Get("backend"))
	// R66d: apply делает unload+load на бэкендах — это минуты для крупных
	// моделей, а серверный WriteTimeout=60s (cmd/balancer/main.go:383) обрывает
	// ответ (клиент видит HTTP 000 и «Apply failed»). Снимаем deadline.
	extendWriteDeadline(w)
	log := logger.Get()

	if modelName == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model name required"})
		return
	}

	// Шаг 1: прочитать body (опционально) и смержить с текущим профилем.
	// R67a: тело декодируется дважды — в types.LlamaCppModelProfile (значения) и
	// в profilePresence (признак передачи auto/max/disabled), чтобы можно было
	// явно включить contextLengthAuto и задать/снять contextLengthMax.
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var bodyUpdate types.LlamaCppModelProfile
	var presence profilePresence
	hasBody := false
	if r.ContentLength != 0 {
		bodyBytes, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "failed to read request body",
				"message": readErr.Error(),
			})
			return
		}
		dec := json.NewDecoder(bytes.NewReader(bodyBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&bodyUpdate); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "invalid JSON body",
				"message": err.Error(),
			})
			return
		}
		_ = json.Unmarshal(bodyBytes, &presence)
		hasBody = true
	}

	// Получаем текущий профиль (если есть)
	currentProfile, hasCurrent := s.proxy.GetModelProfile(modelName)
	merged := currentProfile
	if hasBody {
		merged = mergeProfileUpdate(currentProfile, bodyUpdate, presence)
	}
	if err := normalizeModelProfileSlotPlanR1101(&merged, presence); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid profile",
			"message": err.Error(),
		})
		return
	}

	if !hasCurrent && !hasBody {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "no profile to apply",
			"message": "profile does not exist and no body provided to create one",
			"model":   modelName,
		})
		return
	}

	if err := validateModelProfile(merged); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid profile",
			"message": err.Error(),
		})
		return
	}

	// R901: ручной apply — транзакция. Пока загрузка не подтверждена,
	// профиль НЕ pinned: иначе новый/старый шаблон начнёт автоматически
	// применяться к клиентским загрузкам даже при провале apply.
	merged.Pinned = false
	// Шаг 2: сохранить merged профиль в config + profiles.json fallback
	s.proxy.SetModelProfile(modelName, merged)
	persistOK := false
	if s.configSaver != nil {
		if err := s.configSaver(); err != nil {
			log.Warnw("applyModelProfile: configSaver failed, trying profiles fallback",
				"model", modelName, "error", err)
		} else {
			persistOK = true
		}
	}
	if !persistOK {
		if err := s.proxy.SaveProfilesToFile(); err != nil {
			log.Errorw("applyModelProfile: profiles fallback also failed",
				"model", modelName, "error", err)
		}
	}

	// Шаг 3: reload на всех llama_cpp бэкендах.
	// ВАЖНО: используем live backends из proxy (GetAllBackends), а не static config.
	// В bundled-режиме config.Backends пуст — cppworker регистрируется через
	// auto-registration, и его backend появляется только в runtime state proxy.
	// Если итерировать по s.config.Backends — apply всегда возвращает "skipped".
	results := make([]modelProfileApplyBackendResult, 0)
	appliedOK := false

	// Round 26 v0.5.13 (Bug #1+#2): проверяем busy state каждого бэкенда.
	// Если модель генерирует ответ, cppworker handleReloadModel сделает
	// inflight.WaitZero(req.Name, 0) и зависнет на 30-60+ секунд. WebUI
	// в это время не может ни посмотреть, ни изменить настройки ("blocked").
	//
	// Решение: детектим busy state ДО reload, и если хотя бы один бэкенд
	// занят — возвращаем 202 Accepted + Location с SSE-эндпоинтом прогресса.
	// WebUI показывает modal "Model is busy (3 active), applying in background…"
	// и продолжает polling /api/v1/cppworker/model-profiles/{name}/apply/progress.
	// R398 (2026-11-04): ОДИН снимок состава на весь apply.
	//
	// getAllBackends собирается из map, порядок между двумя вызовами разный;
	// прежний reload-цикл проверял фильтр по `GetAllBackends()[i]`, а грузил
	// `GetAllBackends()[i]` из ВТОРОГО вызова — то есть индекс мог указывать на
	// ДРУГОЙ узел. Живой симптом: «применить и перезагрузить» либо не трогает
	// выбранный бэкенд, либо перезагружает чужой/устаревший (в ответе был
	// cppworker-donor, хотя выбран cppworker-gpu-bundled-agent).
	allBackends := s.proxy.GetAllBackends()
	busyBackends := make([]string, 0)
	for _, backend := range allBackends {
		if !matchesBackendFilter(backend.ID, targetFilter) {
			continue
		}
		if backend.Type != types.BackendTypeLlamaCpp {
			log.Debugw("applyModelProfile: skipping non-llama_cpp backend",
				"backend", backend.ID, "type", backend.Type)
			continue
		}
		if !s.proxy.IsLlamaCppModelLoaded(backend.ID, modelName) {
			log.Debugw("applyModelProfile: backend doesn't have model loaded",
				"backend", backend.ID, "model", modelName)
			continue
		}
		count, err := s.GetActiveQueriesForModel(backend.ID, modelName)
		if err != nil {
			// soft-fail: если cppworker недоступен для busy check,
			// делаем sync apply (старое поведение — может зависнуть,
			// но юзер увидит это по таймауту браузера)
			log.Warnw("applyModelProfile: active-queries check failed, falling back to sync",
				"backend", backend.ID, "model", modelName, "error", err)
			continue
		}
		log.Infow("applyModelProfile: busy check result",
			"backend", backend.ID, "model", modelName, "active", count)
		if count > 0 {
			busyBackends = append(busyBackends, backend.ID)
			log.Infow("applyModelProfile: backend busy, will use async path",
				"backend", backend.ID, "model", modelName, "active", count)
		}
	}

	// Если есть занятые бэкенды — async path.
	if len(busyBackends) > 0 {
		s.handleAsyncApply(w, r, modelName, merged, busyBackends)
		return
	}

	for _, backend := range allBackends {
		if !matchesBackendFilter(backend.ID, targetFilter) {
			continue
		}
		backendID := backend.ID
		// R210 (2026-10-21): в результате — ТОЛЬКО llama.cpp-бэкенды.
		//
		// Живая жалоба (скриншот диалога «Применение профиля…»): в списке мелькали
		// ollama-хосты и imageworker с текстами «not a llama_cpp backend» и
		// «model not currently loaded on this backend» — это не ошибки применения,
		// а шум: к текстовым моделям llama.cpp они отношения не имеют.
		if backend.Type != types.BackendTypeLlamaCpp {
			continue
		}

		// R398: заведомо офлайн-узел не дёргаем — иначе в диалоге
		// «Применение профиля…» появлялись красные кресты на устаревших записях
		// (cppworker-donor/fake-donor в конфиге стенда): dial tcp ... connection
		// refused. Это не ошибка применения профиля.
		if backend.Status == types.StatusOffline {
			log.Debugw("applyModelProfile: backend offline, reload skipped",
				"backend", backendID, "model", modelName)
			results = append(results, modelProfileApplyBackendResult{
				BackendID: backendID,
				Status:    "skipped",
				Message:   i18n.T("api.cppworker_profiles.backend_offline_skipped"),
			})
			continue
		}

		// R210: НЕ пропускаем бэкенд по устаревшим метрикам.
		//
		// Было: `if !IsLlamaCppModelLoaded(...) { skipped }` — и живой стенд показал
		// «model not currently loaded» ДЛЯ ЗАГРУЖЕННОЙ модели (метрики плеера отстают
		// после рестартов/перезагрузок), из-за чего применение профиля не перезагружало
		// модель вообще. Теперь пробуем перезагрузку, а факт «модели нет» берём из
		// ответа воркера (404/not loaded) — это авторитетный источник.

		// R901: если модель не загружена на этом узле, освободить idle
		// незакреплённые копии под её VRAM (ручной apply идёт мимо
		// auto-load ensureModelLoadedOnBackend).
		if s.proxy != nil {
			s.proxy.ReclaimIdleModelsForLoadR901(backendID, modelName)
		}
		// Reload через cppworker
		status, err := s.reloadModelOnCppWorker(backend, modelName, merged)
		if err != nil {
			// R210: «модели нет на этом бэкенде» — это НЕ ошибка применения профиля:
			// на других бэкендах модель может быть загружена и перезагрузится. Такие
			// ответы воркера (404 / not currently loaded) помечаем skipped, а не error,
			// иначе оператор видит красный крест там, где всё в порядке.
			low := strings.ToLower(err.Error())
			if strings.Contains(low, "not currently loaded") || strings.Contains(low, "404") ||
				strings.Contains(low, "not found") {
				log.Infow(i18n.T("api.cppworker_profiles.apply_model_absent"),
					"backend", backendID, "model", modelName, "error", err)
				results = append(results, modelProfileApplyBackendResult{
					BackendID: backendID,
					Status:    "skipped",
					Message:   i18n.T("api.cppworker_profiles.not_loaded_on_backend"),
				})
				continue
			}
			log.Warnw("applyModelProfile: reload failed on backend",
				"backend", backendID, "model", modelName, "error", err)
			results = append(results, modelProfileApplyBackendResult{
				BackendID: backendID,
				Status:    "error",
				Message:   err.Error(),
			})
			continue
		}
		// R66d: сообщаем реальный итог cppworker'а. Раньше всегда писалось
		// "reloaded", даже когда cppworker отвечал already_loaded и НЕ менял
		// параметры — UI показывал успех, а n_ctx оставался прежним.
		if status == "already_loaded" {
			appliedOK = true
			results = append(results, modelProfileApplyBackendResult{
				BackendID: backendID,
				Status:    "skipped",
				Message: "cppworker reported already_loaded: " +
					i18n.T("api.cppworker_profiles.already_loaded"),
			})
			continue
		}
		appliedOK = true
		results = append(results, modelProfileApplyBackendResult{
			BackendID: backendID,
			Status:    "reloaded",
			Message:   status,
		})
	}

	// R901: pin только после фактического успеха хотя бы одного apply.
	// Полный провал оставляет профиль шаблоном (Pinned=false), чтобы stale
	// настройки не применялись к следующему клиентскому auto-load.
	if appliedOK {
		merged.Pinned = true
		s.proxy.SetModelProfile(modelName, merged)
		if s.configSaver != nil {
			if err := s.configSaver(); err != nil {
				log.Warnw("applyModelProfile: pin persist failed, trying profiles fallback",
					"model", modelName, "error", err)
				if err := s.proxy.SaveProfilesToFile(); err != nil {
					log.Errorw("applyModelProfile: pin persist fallback failed",
						"model", modelName, "error", err)
				}
			}
		} else if err := s.proxy.SaveProfilesToFile(); err != nil {
			log.Errorw("applyModelProfile: pin persist fallback failed",
				"model", modelName, "error", err)
		}
	}

	// Сортируем результаты по backendID для детерминированного ответа
	sort.Slice(results, func(i, j int) bool {
		return results[i].BackendID < results[j].BackendID
	})

	log.Infow("model profile applied",
		"model", modelName,
		"contextLength", merged.ContextLength,
		"pinned", merged.Pinned,
		"backends", len(results))

	s.writeJSON(w, http.StatusOK, modelProfileApplyResponse{
		Model:    modelName,
		Profile:  merged,
		Backends: results,
	})
}

// reloadModelOnCppWorker — POST /api/models/reload на конкретном бэкенде.
// Принимает modelName и profile. Применяет contextLength/batchSize/gpuLayers
// к cppworker при reload.
//
// Возвращает статус, который вернул cppworker ("reloaded" / "already_loaded" / …),
// чтобы вызывающий код мог честно отчитаться в UI: без этого любой 2xx
// превращался в «reloaded», даже когда cppworker пропустил reload.
func (s *Server) reloadModelOnCppWorker(backend types.Backend, modelName string, profile types.LlamaCppModelProfile) (string, error) {
	host := backend.Host
	port := backend.CppWorkerPort
	if port <= 0 {
		port = 18092
	}
	target := fmt.Sprintf("http://%s:%d/api/models/reload", host, port)

	body := map[string]interface{}{
		"name": modelName,
		// R757 (2026-11-25): contextSize/batchSize больше НЕ отправляются всегда —
		// только когда в профиле есть значение (> 0). Ноль в профиле означает
		// «не задано»: воркер сам решает по своим дефолтам.
		//
		// ЖИВОЙ ДЕФЕКТ (архив второго стенда, 06:17:50): после ответа модель
		// перезагружалась «по профилю», где BatchSize не был задан (0), и
		// балансер отправлял `batchSize: 0`. cppworker отвечал
		//
		//     400 {"error":"batchSize must be >= 1"}
		//
		// поэтому перезагрузка НЕ происходила вовсе: старый экземпляр оставался
		// занят (`unload refused: model has active requests active_queries=1`),
		// клиент получал 502, а модель уходила из памяти только полной
		// остановкой контейнера. Отправлять «не задано» как ноль нельзя: у этого
		// поля ноль — недопустимое значение, а «не задано» выражается отсутствием
		// ключа.
		// R66d (2026-09-23): ключ ДОЛЖЕН быть "gpuLayers", а не "numGpuLayers".
		//
		// cppworker декодирует reload-запрос в reloadModelRequest
		// (cmd/cppworker/types.go:138) с DisallowUnknownFields, где поле называется
		// `gpuLayers`. С "numGpuLayers" (так было) cppworker отвечал
		//   400 {"error":"invalid JSON: json: unknown field \"numGpuLayers\""}
		// и apply профиля из WebUI не срабатывал вообще:
		//   {"backends":[{"status":"error","message":"cppworker reload returned 400: ..."}]}
		// Та же ошибка была бы у любого профиля, потому что поле отправлялось всегда.
		"gpuLayers": profile.NumGPULayers,
		// R66d: force=true — «Применить профиль» это ЯВНОЕ действие пользователя,
		// поэтому cppworker не должен пропускать reload по эвристике
		// «current params already sufficient» (cmd/cppworker/handlers_model.go:1695).
		//
		// Живой случай: профиль gemma-4-E4B-it-Q4_K_M требует n_ctx=8192 (обход
		// upstream GGML_ASSERT), модель была загружена с 32768. Без force
		// cppworker отвечал 200 + status="already_loaded", НЕ меняя n_ctx, а
		// балансер всё равно писал "reloaded" → в UI «профиль применён», по факту
		// ничего не изменилось («не могу применить профиль из WebUI»).
		"force": true,
	}
	// R757: «не задано» = ключа нет. Отрицательное значение тоже не шлём: у
	// cppworker это не «авто», а ошибка валидации.
	if profile.ContextLength > 0 {
		body["contextSize"] = profile.ContextLength
	}
	if profile.BatchSize > 0 {
		body["batchSize"] = profile.BatchSize
	}
	if profile.FlashAttn != nil {
		// Round 25 (2026-08-06): cppworker's reloadModelRequest expects flashAttn as
		// *int (matches the C-bridge llama.cpp API: -1=auto, 0=off, 1=on).
		// The profile struct stores it as *bool for human-readable JSON.
		// Without this conversion the cppworker returns 400 with
		// "cannot unmarshal bool into Go struct field reloadModelRequest.flashAttn of type int"
		// and the apply path silently fails (returns 200 with status:"error" per backend).
		if *profile.FlashAttn {
			body["flashAttn"] = 1
		} else {
			body["flashAttn"] = 0
		}
	}
	if profile.NUMA != nil {
		body["numa"] = *profile.NUMA
	}
	if profile.UseMmap != nil {
		body["useMmap"] = *profile.UseMmap
	}
	// Session 16 (2026-06-27): прокидываем Parallel + KVCacheType в cppworker
	// reload endpoint. Cppworker принимает их в /api/models/reload body
	// (см. cmd/cppworker/handlers_model.go — handleLoadWithParams).
	// cppworker defaults применяются, если поля не переданы.
	if profile.Parallel > 0 {
		body["parallel"] = profile.Parallel
	}
	if profile.SlotPlan != nil {
		body["slotPlan"] = profile.SlotPlan.Clone()
	}
	if profile.KVCacheType != "" {
		body["kvCacheType"] = profile.KVCacheType
	}
	// R906.1: политика размещения — чтобы «Применить профиль» не терял
	// require_full_vram/allow_partial_offload и не откатывал их молча в auto.
	if policy := types.NormalizePlacementPolicy(profile.PlacementPolicy); policy != "" && profile.PlacementPolicy != "" {
		body["placementPolicy"] = profile.PlacementPolicy
	}
	// R119 (2026-10-15): contextPerSeq и enableReasoning — профиль их хранит,
	// cppworker их принимает (reloadModelRequest, cmd/cppworker/types.go), а
	// «Применить профиль» их НЕ отправлял.
	//
	// ЖИВОЙ ДЕФЕКТ (стенд): оператор выставлял «8192 на клиента» и галочку
	// «размышления», нажимал «Применить» — cppworker получал только
	// contextSize/parallel/kvCacheType, окно снова делилось между слотами, а
	// reasoning оставался выключенным. Параметры 5/5 «доезжали», а эти два —
	// нет, и отличить это по UI было нечем.
	//
	// ContextPerSeq — указатель + проверка > 0: 0 в профиле означает «не
	// задано» (окно считается от contextSize), и отправлять его нельзя.
	//
	// R174: СОГЛАСОВАННОСТЬ ОКНА РЕШАЕТСЯ ПРИ СЛИЯНИИ ПРОФИЛЯ, а не здесь.
	//
	// Устаревший contextPerSeq (профиль хранил 4096, оператор выставил «8192
	// суммарно, 1 слот») сбрасывается в mergeProfileUpdate, когда в запросе есть
	// contextLength/parallel без явного contextPerSeq. Пересчитывать его ЗДЕСЬ
	// нельзя: R119 разрешает задать окно на слот НАМЕРЕННО (например 8192 при 3
	// слотах = 24576 суммарно), и такая пара не обязана совпадать с делением.
	if profile.ContextPerSeq > 0 {
		body["contextPerSeq"] = profile.ContextPerSeq
	}
	// EnableReasoning — *bool: nil = «наследовать глобальную политику
	// cppworker», и в этом случае поля в теле быть не должно (cppworker сам
	// разберётся с cfg.DefaultEnableReasoning).
	if profile.EnableReasoning != nil {
		body["enableReasoning"] = *profile.EnableReasoning
	}
	// Round 7 (2026-07-09): прокидываем override-tensors в reload endpoint.
	// Применяется к MoE моделям для роутинга routed-expert тензоров на CPU
	// (освобождает VRAM для KV-cache). Параллельные массивы должны быть
	// согласованы по длине, иначе cppworker их игнорирует.
	if len(profile.OverrideTensors) > 0 && len(profile.OverrideTensors) == len(profile.OverrideTensorBufts) {
		body["overrideTensors"] = profile.OverrideTensors
		body["overrideTensorBufts"] = profile.OverrideTensorBufts
	}
	// R861 (2026-12-07): расширенные параметры llama.cpp из профиля. Без этой
	// строки «Применить профиль» перезагружал модель с прежними n_ubatch/
	// load_mode/rope/yarn, и оператор видел «применено», хотя настройка не
	// доехала.
	//
	// Пустой объект отправляется НАМЕРЕННО: «Применить профиль» = «привести
	// работающий инстанс к профилю». Если в профиле расширенных настроек нет,
	// cppworker обязан вернуть дефолты llama.cpp, а не унаследовать прежние
	// (см. advancedOrCurrent в cmd/cppworker/utils.go: {} = снять, отсутствие
	// ключа = наследовать).
	if profile.Advanced == nil || profile.Advanced.IsZero() {
		body["advanced"] = map[string]interface{}{}
	} else {
		body["advanced"] = profile.Advanced
	}
	bodyBytes, _ := json.Marshal(body)

	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return "", fmt.Errorf("build reload request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Real-IP", "balancer")
	// Round 7 (cppworker_api_token) + Round 24 (X-API-Token fix, 2026-08-05):
	// cppworker authMiddleware (cmd/cppworker/utils.go:64) принимает ОБА варианта:
	//   1. Authorization: Bearer <token> (canonical)
	//   2. X-API-Token: <token> (preferred, для консистентности с balancer→cppworker API)
	// Round 24 fix использовал X-API-Token в nctx_reload.go, но ЭТОТ handler не был обновлён —
	// в результате POST /api/v1/cppworker/model-profiles/{name}/apply возвращал 401.
	//
	// Round 27 (2026-08-06): шлём X-API-Token. Если cppworker старый и не знает этот header
	// (pre-Round 24), fallback на Authorization: Bearer — для backward compat.
	//
	// R66d (2026-09-23): FALLBACK на токен балансера, если в записи бэкенда
	// CppWorkerApiToken пуст.
	//
	// Живой баг (bundled-стек): POST .../model-profiles/{name}/apply возвращал
	//   200 {"backends":[{"status":"error","message":"cppworker reload returned
	//        401: {\"error\":\"invalid or missing API token\"}"}]}
	// потому что токен брался ТОЛЬКО из backend.CppWorkerApiToken. Поле приходит
	// от cppworker при auto-registration (balancer_register.go:201), но в
	// bundled-стеке тот же бэкенд регистрируют ещё shell-скрипт и sidecar-агент:
	// их запросы идут без токена, и после дедупликации по host:port в живой
	// записи поле пустое. Итог: «применить профиль из WebUI» невозможно —
	// cppworker отвечает 401 (authMiddleware защищает /api/models/reload).
	//
	// Стек использует ОДИН токен (deployments/.env → LB_API_TOKEN во всех
	// сервисах), поэтому токен балансера гарантированно подходит cppworker'у.
	// Тот же порядок поиска уже применяется в nctx_reload_handlers.go:1083-1089.
	applyCppWorkerAuth(req, backend)

	httpClient := &http.Client{}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("reload request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := string(respBody)
		if len(msg) > 2048 {
			msg = msg[:2048]
		}
		// R517 (§2.7 разбора): RELOAD → LOAD. Если воркер говорит «модель не
		// загружена» (404 "model not currently loaded"), перезагружать нечего —
		// надо ГРУЗИТЬ. Раньше это превращалось в skipped, и оператор видел
		// «применено», хотя модель так и не поднималась; живой сценарий — узел,
		// где файл модели лежит на диске (R516 теперь разрешает выбрать такой узел).
		// Прецедент того же правила: internal/balancer/nctx_reload.go:1379-1404.
		if resp.StatusCode == http.StatusNotFound && isModelNotLoadedMessage(msg) {
			// R761: тело ответа воркера — не текст клиента, но в 4xx он echo-ит
			// часть запроса. Длина+отпечаток достаточны, чтобы отличить ответы.
			logger.Get().Warnw("applyModelProfile: reload вернул «модель не загружена» — грузим через /api/models/load",
				"backend", backend.ID, "model", modelName,
				"body_len", len(msg), "body_digest", redact.Summary(msg),
				"body", redact.Preview(msg, 500))
			return s.loadModelOnCppWorker(backend, body)
		}
		return "", fmt.Errorf("cppworker reload returned %d: %s", resp.StatusCode, msg)
	}

	// R1109: 2xx reload — операторская смена конфигурации. Старый chat-owner
	// не должен переживать ручной apply/reload и оставаться «владельцем» в
	// мониторе/API. Для shared-копии владелец и так отсутствует.
	if s.proxy != nil {
		s.proxy.ReleaseModelOwnershipR910(backend.ID, modelName)
	}

	// R66d: cppworker отвечает {"status":"reloaded"} либо
	// {"status":"already_loaded"} (пропуск по эвристике «параметры уже
	// достаточны»). Возвращаем статус вызывающему, чтобы UI не показывал
	// «reloaded» там, где ничего не изменилось.
	var parsed struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(respBody, &parsed); err == nil && parsed.Status != "" {
		return parsed.Status, nil
	}
	// Тело не JSON или без status — считаем, что операция выполнена.
	return "reloaded", nil
}

// applyCppWorkerAuth — заголовки доступа к воркеру (X-API-Token + Bearer).
//
// Вынесено в R517, потому что теперь два пути (reload и его fallback load)
// обязаны отправлять ОДИН И ТОТ ЖЕ набор заголовков. Раньше это было одно место,
// и fallback молча получил бы 401 на воркере с включённой аутентификацией.
func applyCppWorkerAuth(req *http.Request, backend types.Backend) {
	cppToken := backend.CppWorkerApiToken
	if cppToken == "" {
		cppToken = strings.TrimSpace(os.Getenv("CPPWORKER_API_TOKEN"))
	}
	if cppToken == "" {
		cppToken = strings.TrimSpace(os.Getenv("LB_API_TOKEN"))
	}
	if cppToken != "" {
		req.Header.Set("X-API-Token", cppToken)
		req.Header.Set("Authorization", "Bearer "+cppToken)
	}
}

// isModelNotLoadedMessage — ответ воркера «перезагружать нечего».
func isModelNotLoadedMessage(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "not currently loaded") ||
		strings.Contains(low, "not loaded") ||
		strings.Contains(low, "model not found")
}

// loadModelOnCppWorker — POST /api/models/load с ТЕМ ЖЕ телом, что у reload (R517).
//
// Отличия от reload: нет поля force (у /api/models/load его не существует, а
// строгий декодер воркера ответит 400 unknown field) и есть ожидание загрузки
// (?wait=true&waitTimeoutSec=300) — иначе apply вернул бы успех, не дождавшись
// модели. Тело переиспользуется целиком: второй сборки параметров не заводим,
// иначе reload и load разъехались бы по набору полей (так уже было с
// contextPerSeq/enableReasoning — R119).
func (s *Server) loadModelOnCppWorker(backend types.Backend, body map[string]interface{}) (string, error) {
	host := backend.Host
	port := backend.CppWorkerPort
	if port <= 0 {
		port = 18092
	}
	target := fmt.Sprintf("http://%s:%d/api/models/load?wait=true&waitTimeoutSec=300", host, port)
	payload := make(map[string]interface{}, len(body))
	for key, value := range body {
		if key == "force" {
			continue
		}
		payload[key] = value
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("build load request: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return "", fmt.Errorf("build load request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Real-IP", "balancer")
	applyCppWorkerAuth(req, backend)

	httpClient := &http.Client{}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("load request failed: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := string(respBody)
		if len(msg) > 2048 {
			msg = msg[:2048]
		}
		return "", fmt.Errorf("cppworker load returned %d: %s", resp.StatusCode, msg)
	}
	return "loaded", nil
}

// profilePresence — R67a (2026-09-23): какие поля тела запроса БЫЛИ переданы,
// для полей, у которых в types.LlamaCppModelProfile нет признака «не задано»
// (bool/int с omitempty). Нужно, чтобы различать «поле не передано» и
// «передано false/0».
//
// Отдельная маленькая структура (а не встраивание LlamaCppModelProfile с
// указателями — как было в первой версии фикса): встраивание давало
// fieldalignment-замечание govet (240 pointer bytes вместо 224) и роняло
// CI-джобу lint. Здесь только три указателя — раскладка оптимальна.
type profilePresence struct {
	ContextLength     *int  `json:"contextLength"`
	ContextLengthAuto *bool `json:"contextLengthAuto"`
	ContextLengthMax  *int  `json:"contextLengthMax"`
	// Disabled — указатель, чтобы можно было ЯВНО снять флаг disabled
	// (`"disabled": false`), а не только выставить: при мерж-семантике
	// отсутствующее поле сохраняет текущее значение.
	Disabled *bool `json:"disabled"`
	// Primary — R83 (2026-09-29): тот же принцип для «настройки зафиксированы
	// администратором». Без указателя снять флаг из UI было бы нельзя
	// (`"primary": false` неотличимо от «поле не прислали»).
	Primary *bool `json:"primary"`
	// Pinned — R901: шаблон vs закреплённые настройки. Явный false снимает pin.
	Pinned *bool `json:"pinned"`
	// IgnoreDefaults — R83: снятие «профиль не подставляет параметры» тоже
	// должно быть возможно явным false.
	IgnoreDefaults *bool `json:"ignoreDefaults"`
	// EnableReasoning — R83/v62 (2026-10-02): reasoning из WebUI. Поле есть в
	// types.LlamaCppModelProfile, но без presence-записи PUT его молча терял:
	// галочка оператора не сохранялась, и модель поднималась с
	// reasoning_enabled=false (живая проверка на стенде: PUT 200, в GET профиля
	// ключа нет, инстанс — reasoning_enabled=False).
	EnableReasoning *bool `json:"enableReasoning"`
	// NumGPULayers — R399 (2026-11-04): указатель, чтобы ЯВНЫЙ 0 доезжал.
	//
	// ЖИВОЙ ФАКТ (аудит настроек WebUI): в карточке модели выбор «0 — только CPU»
	// молча не сохранялся. mergeModelProfile трактует 0 как «поле не передано», а
	// для numGpuLayers 0 — валидное ЗНАЧЕНИЕ (CPU-only, как у cppworker:
	// -2=AUTO, -1=все слои, 0=CPU, N>0=N слоёв). PUT 200, в GET профиля
	// оставалось -1 — то есть настройка «не применялась».
	NumGPULayers *int `json:"numGpuLayers"`
	// Parallel — R119 (2026-10-15): указатель, чтобы число слотов можно было
	// СНЯТЬ (`"parallel": 0` = «наследовать CPPWORKER_N_PARALLEL»).
	//
	// ЗАЧЕМ. Мерж трактует 0 как «поле не передано» (PATCH-like), поэтому
	// оператор, один раз выставивший parallel=3, НЕ МОГ вернуться к дефолту
	// окружения: PUT с 0 молча сохранял 3, и «сбросить настройку» через WebUI
	// было невозможно. С pointer'ом 0 становится осмысленным значением.
	Parallel *int `json:"parallel"`
	// ContextPerSeq — R119: то же для окна НА КЛИЕНТА. Без указателя снять
	// per-slot окно (`"contextPerSeq": 0` = «считать от contextLength») было
	// нельзя — поле оставалось в профиле навсегда.
	ContextPerSeq *int `json:"contextPerSeq"`
	// RecommendedSampling — R1092: объект рекомендаций сэмплинга. RawMessage
	// позволяет отличить отсутствие поля (сохранить как было) от явного null
	// (сбросить рекомендации). Внутри объекта указатели различают 0 и «не задано».
	RecommendedSampling json.RawMessage `json:"recommendedSampling"`
	// SlotPlan — R1101: отсутствие = сохранить, null = снять план, объект =
	// заменить план целиком.
	SlotPlan json.RawMessage `json:"slotPlan"`
}

// mergeProfileUpdate — R67a: полный мерж обновления профиля.
//
// values — то, что декодировано в types.LlamaCppModelProfile (обычные поля),
// presence — признак передачи для auto/max/disabled.
//
// Закрывает два дефекта, воспроизведённых на живом стеке:
//
//  1. НЕЛЬЗЯ БЫЛО ВКЛЮЧИТЬ auto-режим и поднять/снять потолок n_ctx через
//     API/WebUI. Раньше PUT профиля просто ЗАМЕНЯЛ его телом запроса, а
//     WebUI-форма шлёт только contextLength/batchSize/numGpuLayers/notes. Итог:
//     сохранение профиля из UI молча обнуляло contextLengthAuto,
//     contextLengthMax, kvCacheType, flashAttn, numa, useMmap, parallel и
//     per-model таймауты. Без contextLengthAuto профиль снова становится ЖЁСТКИМ
//     потолком (resolveModelMaxContext tier 2) — отсюда жалоба «n_ctx жёстко
//     32768 при свободной VRAM» на мощном GPU; сброшенный kvCacheType
//     удваивал-учетверял KV-cache и занижал feasible n_ctx.
//
//  2. Частичное обновление (PATCH-like) отклонялось с 400 «contextLength is
//     required» — теперь валидируется уже смерженный профиль.
func mergeProfileUpdate(existing, values types.LlamaCppModelProfile, presence profilePresence) types.LlamaCppModelProfile {
	out := mergeModelProfile(existing, values)
	if presence.ContextLengthAuto != nil {
		out.ContextLengthAuto = *presence.ContextLengthAuto
	}
	if presence.ContextLengthMax != nil {
		out.ContextLengthMax = *presence.ContextLengthMax
	}
	if presence.Disabled != nil {
		out.Disabled = *presence.Disabled
	}
	if presence.Primary != nil {
		out.Primary = *presence.Primary
	}
	if presence.Pinned != nil {
		out.Pinned = *presence.Pinned
	}
	if presence.IgnoreDefaults != nil {
		out.IgnoreDefaults = *presence.IgnoreDefaults
	}
	// R83/v62 (2026-10-02): reasoning из профиля (галочка WebUI) — переносим в
	// сохранённый профиль. Без этой строки PUT принимал поле (HTTP 200), но оно
	// не сохранялось, и модель поднималась с reasoning_enabled=false, хотя в
	// WebUI галочка была активна (живая жалоба оператора).
	if presence.EnableReasoning != nil {
		out.EnableReasoning = presence.EnableReasoning
	}
	// R119 (2026-10-15): числовые настройки, которые нельзя было СНЯТЬ.
	//
	// mergeModelProfile трактует 0 как «не менять» (чтобы WebUI-форма, шлющая
	// только contextLength/batchSize/numGpuLayers, не обнуляла остальное), из-за
	// чего `"parallel": 0` и `"contextPerSeq": 0` молча игнорировались: оператор,
	// однажды выставивший parallel=3, не мог вернуться к дефолту окружения —
	// настройка оставалась в профиле навсегда.
	//
	// Явно переданный 0 теперь означает «снять» (наследовать значение cppworker).
	// Живое подтверждение необходимости: восстановление профиля после теста
	// потребовало DELETE + PUT — иначе contextPerSeq/parallel оставались в файле.
	if presence.NumGPULayers != nil {
		out.NumGPULayers = *presence.NumGPULayers
	}
	if presence.Parallel != nil {
		out.Parallel = *presence.Parallel
	}
	if presence.ContextPerSeq != nil {
		out.ContextPerSeq = *presence.ContextPerSeq
	}
	// R1101: slot plan is an optional object. Absent = keep; JSON null = clear;
	// an object replaces the plan as a whole. Derived legacy fields are filled
	// later by ApplyToProfileR1101 after validation.
	if raw := bytes.TrimSpace(presence.SlotPlan); len(raw) > 0 {
		if bytes.Equal(raw, []byte("null")) {
			out.SlotPlan = nil
		} else {
			var plan types.SlotPlan
			if err := json.Unmarshal(raw, &plan); err != nil {
				logger.Get().Warnw("model profile: slotPlan parse failed", "error", err)
			} else {
				out.SlotPlan = plan.Clone()
			}
		}
	}
	// R1092: sampling recommendations are an optional object. Absent = keep;
	// JSON null = clear; an object replaces the recommendation as a whole (each
	// inner pointer distinguishes explicit 0 from "not set").
	if raw := bytes.TrimSpace(presence.RecommendedSampling); len(raw) > 0 {
		if bytes.Equal(raw, []byte("null")) {
			out.RecommendedSampling = nil
		} else {
			var rec types.ModelSamplingRecommendation
			if err := json.Unmarshal(raw, &rec); err != nil {
				// The outer DisallowUnknownFields decode already validated the
				// shape; keep the existing value on an unexpected parse failure.
				logger.Get().Warnw("model profile: recommendedSampling parse failed",
					"error", err)
			} else if rec.Empty() {
				out.RecommendedSampling = nil
			} else {
				out.RecommendedSampling = &rec
			}
		}
	}
	// R174 (2026-10-18, найдено сценариями настроек): УСТАРЕВШЕЕ ОКНО НА СЛОТ
	// СБРАСЫВАЕТСЯ, когда оператор задал суммарное окно и/или число слотов.
	//
	// Живой дефект: профиль хранил contextPerSeq=4096; оператор выставил в
	// карточке «8192 суммарно» и «parallel=1», нажал «Применить» — WebUI шлёт
	// только изменённые поля, merge оставлял старый perSeq, и cppworker считал
	// слоты от perSeq (8192/4096 = 2) вместо явного parallel=1. Модель
	// поднималась как ctx=4096 / perSeq=2048 / 2 слота — не то, что заказали.
	//
	// Почему сброс, а не пересчёт: R119 разрешает задать окно на слот НАМЕРЕННО
	// (8192 при 3 слотах = 24576 суммарно), и такая пара не обязана совпадать с
	// делением. Явно присланный contextPerSeq (presence.ContextPerSeq != nil)
	// всегда побеждает — это и есть намерение оператора.
	if presence.ContextPerSeq == nil && presence.Parallel != nil {
		if out.ContextPerSeq != 0 {
			logger.Get().Infow(i18n.T("api.cppworker_profiles.per_slot_window_reset"),
				"was_contextPerSeq", out.ContextPerSeq,
				"contextLength", out.ContextLength, "parallel", out.Parallel)
		}
		out.ContextPerSeq = 0
	}
	return out
}

// mergeModelProfile — мерж body update поверх existing. Zero-value поля
// в update НЕ перезаписывают поля в existing (это позволяет PATCH-like
// частичные обновления). Для полей без признака «не задано» (auto/max/disabled)
// используйте mergeProfileUpdate + profilePresence.
func mergeModelProfile(existing, update types.LlamaCppModelProfile) types.LlamaCppModelProfile {
	out := existing
	if update.ContextLength != 0 {
		out.ContextLength = update.ContextLength
	}
	if update.BatchSize != 0 {
		out.BatchSize = update.BatchSize
	}
	if update.NumGPULayers != 0 {
		out.NumGPULayers = update.NumGPULayers
	}
	if update.FlashAttn != nil {
		v := *update.FlashAttn
		out.FlashAttn = &v
	}
	if update.NUMA != nil {
		v := *update.NUMA
		out.NUMA = &v
	}
	if update.UseMmap != nil {
		v := *update.UseMmap
		out.UseMmap = &v
	}
	if update.Notes != "" {
		out.Notes = update.Notes
	}
	// Session 16 (2026-06-27): Parallel + KVCacheType.
	// zero-value (Parallel=0 или KVCacheType="") означает "не менять",
	// аналогично NumGPULayers/Notes. Это позволяет PATCH-like частичные
	// обновления без сброса уже настроенного parallel/kv.
	if update.Parallel != 0 {
		out.Parallel = update.Parallel
	}
	if update.KVCacheType != "" {
		out.KVCacheType = update.KVCacheType
	}
	// R906.1: auto — валидное значение для явного снятия require_full_vram.
	if update.PlacementPolicy != "" {
		out.PlacementPolicy = update.PlacementPolicy
	}
	// R67a (2026-09-23): per-model таймауты, maxTokens, AutoTune, Disabled и
	// SizeBytes. Раньше mergeModelProfile их НЕ знал, а upsert теперь работает
	// через мерж — без этого создание/обновление профиля молча теряло таймауты
	// (живая проверка: profile с streamingTimeoutSec=1800 после PUT отдавал 0).
	// Семантика как у BatchSize/Parallel: 0/"" = «не менять», указатели — nil =
	// «не менять».
	if update.StreamingTimeoutSec != 0 {
		out.StreamingTimeoutSec = update.StreamingTimeoutSec
	}
	if update.StreamingIdleTimeoutSec != 0 {
		out.StreamingIdleTimeoutSec = update.StreamingIdleTimeoutSec
	}
	if update.RequestTimeoutSec != 0 {
		out.RequestTimeoutSec = update.RequestTimeoutSec
	}
	if update.FirstByteTimeoutSec != 0 {
		out.FirstByteTimeoutSec = update.FirstByteTimeoutSec
	}
	if update.MaxTokens != 0 {
		out.MaxTokens = update.MaxTokens
	}
	if update.AutoTune != nil {
		v := *update.AutoTune
		out.AutoTune = &v
	}
	// R901: bool без omitempty различаем через presence (mergeProfileUpdate);
	// здесь значение только для прямых вызовов mergeModelProfile.
	if update.Pinned {
		out.Pinned = true
	}
	if update.SizeBytes != 0 {
		out.SizeBytes = update.SizeBytes
	}
	// Round 7 (2026-07-09): override-tensors (parallel arrays).
	// nil в update означает "не менять"; [] в update (явно пустой массив)
	// означает "очистить". Непустой update перезаписывает целиком.
	// Должны быть согласованы по длине, иначе — игнорируем (warning в логе).
	if update.OverrideTensors != nil || update.OverrideTensorBufts != nil {
		if len(update.OverrideTensors) == len(update.OverrideTensorBufts) {
			out.OverrideTensors = update.OverrideTensors
			out.OverrideTensorBufts = update.OverrideTensorBufts
		} else {
			logger.Get().Warnw("mergeModelProfile: override-tensors length mismatch, keeping existing",
				"tensors", len(update.OverrideTensors),
				"bufts", len(update.OverrideTensorBufts))
		}
	}
	// R119 (2026-10-15): ContextPerSeq («окно НА КЛИЕНТА») сохранялся в профиль
	// ТОЛЬКО если его никто не трогал: мерж его не знал, и PUT с
	// contextPerSeq=8192 возвращал 200, а профиль оставался без поля.
	//
	// ЖИВОЙ ДЕФЕКТ (стенд): оператор задавал «16384 суммарно, 8192 на клиента,
	// parallel=3» — cppworker поднимал ctx=16896 / per_seq=5632, то есть окно
	// ДЕЛИЛОСЬ между слотами вместо того, чтобы быть на слот. Причина ровно
	// здесь: поле терялось при сохранении профиля, и на загрузку уходил только
	// contextLength.
	//
	// Семантика как у Parallel/BatchSize: 0 = «не менять» (PATCH-like частичное
	// обновление), >0 = задать окно на слот.
	if update.ContextPerSeq != 0 {
		out.ContextPerSeq = update.ContextPerSeq
	}
	// R861 (2026-12-07): расширенные параметры llama.cpp.
	//
	// Семантика: nil в update = «не менять» (PATCH-like, как у остальных полей),
	// {} = снять все расширенные настройки (вернуть дефолты cppworker),
	// непустой объект = заменить целиком (частичное слияние полей внутри
	// advanced не делаем: оператор присылает весь набор из формы).
	//
	// Почему замена, а не мерж по полям: иначе снять ОДНУ настройку (например
	// offload_kqv) через WebUI было бы нельзя — отсутствие ключа значило бы
	// «оставить прежнее», и значение залипало бы в профиле навсегда.
	if update.Advanced != nil {
		if update.Advanced.IsZero() {
			out.Advanced = nil
		} else {
			out.Advanced = update.Advanced.Clone()
		}
	}
	if update.SlotPlan != nil {
		out.SlotPlan = update.SlotPlan.Clone()
	}
	return out
}

// normalizeModelProfileSlotPlanR1101 — R1101: план слотов является источником
// n_ctx/parallel/contextPerSeq. Пустые legacy-поля выводятся; явно переданные
// несовпадающие значения отвергаются, а не подменяются молча.
func normalizeModelProfileSlotPlanR1101(p *types.LlamaCppModelProfile, presence profilePresence) error {
	if p == nil || p.SlotPlan == nil {
		return nil
	}
	plan := p.SlotPlan
	if err := slotplan.Validate(plan, slotplan.Limits{MaxSlots: slotplan.MaxEngineSlots}); err != nil {
		return err
	}
	if presence.ContextLength != nil && *presence.ContextLength != 0 && *presence.ContextLength != plan.TotalCtx {
		return fmt.Errorf("slotPlan: contextLength=%d conflicts with total_ctx=%d", *presence.ContextLength, plan.TotalCtx)
	}
	if presence.Parallel != nil && *presence.Parallel != 0 && *presence.Parallel != plan.SlotCount() {
		return fmt.Errorf("slotPlan: parallel=%d conflicts with slot count=%d", *presence.Parallel, plan.SlotCount())
	}
	if presence.ContextPerSeq != nil && *presence.ContextPerSeq != 0 && *presence.ContextPerSeq != plan.MaxCtx() {
		return fmt.Errorf("slotPlan: contextPerSeq=%d conflicts with max class ctx=%d", *presence.ContextPerSeq, plan.MaxCtx())
	}
	p.ContextLength = plan.TotalCtx
	p.Parallel = plan.SlotCount()
	p.ContextPerSeq = plan.MaxCtx()
	return slotplan.ApplyToProfileR1101(p, slotplan.Limits{MaxSlots: slotplan.MaxEngineSlots})
}

// validateModelProfile — валидация профиля перед сохранением.
// Делегирует balancer.ValidateProfile (single source of truth), но также
// проверяет что contextLength задан (иначе профиль бесполезен для n_ctx).
func validateModelProfile(p types.LlamaCppModelProfile) error {
	if p.SlotPlan != nil {
		if err := slotplan.Validate(p.SlotPlan, slotplan.Limits{MaxSlots: slotplan.MaxEngineSlots}); err != nil {
			return err
		}
	}
	if p.ContextLength <= 0 && p.SlotPlan == nil {
		return fmt.Errorf("contextLength is required and must be > 0")
	}
	if p.ContextLength < 256 || (p.SlotPlan == nil && p.ContextLength > 262144) {
		return fmt.Errorf("contextLength must be in [256, 262144], got %d", p.ContextLength)
	}
	if p.BatchSize != 0 && p.BatchSize < 1 {
		return fmt.Errorf("batchSize must be >= 1, got %d", p.BatchSize)
	}
	// Audit 2026-08-17 fix: было "> -1" — блокировало numGpuLayers=-2 (AUTO).
	// Cppworker `handlers_model.go:1117` принимает gpuLayers >= -2:
	//   -2 = AUTO (балансер решает, сколько влезет в VRAM с учётом KV-cache)
	//   -1 = all layers (full GPU)
	//    0 = CPU only
	//    N>0 = N слоёв на GPU
	// Config.bundled.json использует -2 для MoE моделей (Qwen3.6-35B-A3B-UD и др.),
	// и без этого fix нельзя применить profile из config через API.
	if p.NumGPULayers < -2 {
		return fmt.Errorf("numGpuLayers must be >= -2 (-2 = AUTO, -1 = all layers), got %d", p.NumGPULayers)
	}
	if p.NumGPULayers > 200 {
		return fmt.Errorf("numGpuLayers must be <= 200, got %d", p.NumGPULayers)
	}
	// Session 16 (2026-06-27): валидация Parallel и KVCacheType.
	// Parallel ∈ [0, 8] — cppworker не поддерживает > 8 параллельных слотов.
	// KVCacheType ∈ {"", "f16", "q8_0", "q4_0"} — только эти 4 значения валидны.
	if p.SlotPlan == nil {
		if p.Parallel < 0 || p.Parallel > 8 {
			return fmt.Errorf("parallel must be in [0, 8], got %d", p.Parallel)
		}
	} else if p.Parallel != p.SlotPlan.SlotCount() {
		return fmt.Errorf("parallel=%d conflicts with slot plan count=%d", p.Parallel, p.SlotPlan.SlotCount())
	}
	// R119 (2026-10-15): окно НА КЛИЕНТА. 0 = «не задано» (считать от
	// contextLength), поэтому нижняя граница именно 0, а не 256.
	if p.SlotPlan == nil {
		if p.ContextPerSeq < 0 || p.ContextPerSeq > 262144 {
			return fmt.Errorf("contextPerSeq must be in [0, 262144], got %d", p.ContextPerSeq)
		}
	} else if p.ContextPerSeq != p.SlotPlan.MaxCtx() {
		return fmt.Errorf("contextPerSeq=%d conflicts with slot plan max ctx=%d", p.ContextPerSeq, p.SlotPlan.MaxCtx())
	}
	switch p.KVCacheType {
	case "", "f16", "q8_0", "q4_0":
		// OK
	default:
		return fmt.Errorf("kvCacheType must be one of ['', 'f16', 'q8_0', 'q4_0'], got %q", p.KVCacheType)
	}
	if !types.IsValidPlacementPolicy(p.PlacementPolicy) {
		return fmt.Errorf("placementPolicy must be one of ['auto', 'require_full_vram', 'allow_partial_offload'], got %q", p.PlacementPolicy)
	}
	// Round 7 (2026-07-09): validate override-tensors.
	// Длины должны совпадать (parallel arrays). Каждый buft должен быть
	// одним из поддерживаемых значений (CPU / CUDA<N>).
	// Пустые массивы — допустимы (= inherit default, без override).
	if len(p.OverrideTensors) != len(p.OverrideTensorBufts) {
		return fmt.Errorf("overrideTensors and overrideTensorBufts length mismatch: %d vs %d",
			len(p.OverrideTensors), len(p.OverrideTensorBufts))
	}
	for i, buft := range p.OverrideTensorBufts {
		if buft != "CPU" && !strings.HasPrefix(buft, "CUDA") {
			return fmt.Errorf("overrideTensorBufts[%d]=%q is invalid (must be 'CPU' or 'CUDA<n>')", i, buft)
		}
	}
	if err := p.RecommendedSampling.Validate(); err != nil {
		return err
	}
	return nil
}
