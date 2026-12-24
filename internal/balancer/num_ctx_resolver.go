// Package balancer — 3-tier resolver для n_ctx override (Шаг 2).
//
// Приоритет (от высшего к низшему):
//  1. Per-request (body: options.num_ctx для Ollama, num_ctx для OpenAI)
//  2. Per-model profile (config.LlamaCppModelProfiles[modelName])
//  3. Per-backend default (state.Backend.CppWorkerConfig.ContextLength)
//
// Header X-Cpp-Ctx (от cppworker / балансировщика) применяется ТОЛЬКО если body
// не задал num_ctx, т.к. header — это политика балансировщика, body — явный
// per-request запрос клиента. Body всегда побеждает.
package balancer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"ollama-loadbalancer/pkg/strutil"
	"sort"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/slotplan"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// NumCtxSource — откуда взят n_ctx.
type NumCtxSource string

const (
	NumCtxSourceRequest     NumCtxSource = "request"      // из body (options.num_ctx или top-level num_ctx)
	NumCtxSourceProfile     NumCtxSource = "profile"      // из per-model profile в config
	NumCtxSourceBackend     NumCtxSource = "backend"      // из per-backend default CppWorkerConfig.ContextLength
	NumCtxSourceLoadedModel NumCtxSource = "loaded_model" // из реально загруженной модели на бэкенде (metrics)
	NumCtxSourceNone        NumCtxSource = "none"         // ничего не найдено (cppworker использует свой defaultCtxSize)
)

// ResolvedNumCtx — результат resolver'а.
type ResolvedNumCtx struct {
	Value  int          // 0 = ничего не найдено, cppworker возьмёт default
	Source NumCtxSource // откуда взято (для логов и debug)
}

// ExtractNumCtxFromBody — извлекает num_ctx из request body.
// Поддерживает оба формата:
//   - Ollama: {"options": {"num_ctx": N}}
//   - OpenAI / generic: {"num_ctx": N}
//
// Возвращает 0 если не задано.
func ExtractNumCtxFromBody(body []byte) int {
	if len(body) == 0 {
		return 0
	}
	var req map[string]interface{}
	if err := json.Unmarshal(body, &req); err != nil {
		return 0
	}

	// 1) Ollama: options.num_ctx
	if opts, ok := req["options"].(map[string]interface{}); ok {
		if nctxRaw, exists := opts["num_ctx"]; exists {
			if nctx, ok := asInt(nctxRaw); ok && nctx > 0 {
				return nctx
			}
		}
	}

	// 2) OpenAI / generic: top-level num_ctx
	if nctxRaw, exists := req["num_ctx"]; exists {
		if nctx, ok := asInt(nctxRaw); ok && nctx > 0 {
			return nctx
		}
	}

	return 0
}

// asInt — пытается привести interface{} (из JSON-парсинга) к int.
// JSON числа декодируются как float64; поддерживаем также прямой int.
func asInt(v interface{}) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int32:
		return int(x), true
	case int64:
		return int(x), true
	case float32:
		return int(x), true
	case float64:
		return int(x), true
	default:
		return 0, false
	}
}

// GetModelProfileNumCtx — достаёт contextLength из per-model profile в config.
// Возвращает 0 если профиля нет или contextLength не задан.
//
// Сравнение имени — case-insensitive substring match (как в containsFold),
// чтобы profile "gemma-4" матчил модель "gemma-4-E4B-it-Q4_K_M".
// Если найдено несколько совпадений — возвращается первое.
func (p *Proxy) GetModelProfileNumCtx(modelName string) int {
	// R423: читаем СНИМОК карты профилей, а не config.LlamaCppModelProfiles
	// напрямую — админка может писать профиль прямо сейчас (см.
	// model_profiles_guard.go).
	profiles := p.profilesSnapshotR423()
	if len(profiles) == 0 {
		return 0
	}
	// Точное совпадение (fast-path)
	if profile, ok := profiles[modelName]; ok {
		if profile.ContextLength > 0 {
			return profile.ContextLength
		}
	}
	// Case-insensitive substring match (для профиля "gemma-4" → модель "gemma-4-E4B-it-Q4_K_M")
	for name, profile := range profiles {
		if profile.ContextLength == 0 {
			continue
		}
		if containsFold(name, modelName) || containsFold(modelName, name) {
			return profile.ContextLength
		}
	}
	return 0
}

// GetPinnedModelProfileNumCtx — R901: contextLength только закреплённого
// профиля. Шаблон (Pinned=false) не диктует окно автозагрузке.
func (p *Proxy) GetPinnedModelProfileNumCtx(modelName string) int {
	prof, ok := p.GetPinnedModelProfile(modelName)
	if !ok {
		return 0
	}
	return prof.ContextLength
}

// GetPinnedModelProfile — R901: профиль для применения к загрузке/запросу.
// Шаблоны читаются UI/API через GetModelProfile, но не участвуют в решениях
// планировщика и не подменяют параметры клиента.
func (p *Proxy) GetPinnedModelProfile(modelName string) (types.LlamaCppModelProfile, bool) {
	prof, ok := p.GetModelProfile(modelName)
	if !ok || !prof.Pinned {
		return types.LlamaCppModelProfile{}, false
	}
	return prof, true
}

// NormalizeModelProfileKey — привести имя модели к КЛЮЧУ ПРОФИЛЯ (R136, 2026-10-16).
//
// ЖИВОЙ ДЕФЕКТ (воспроизведён сквозным тестом от лица WebUI). Карточка модели НА
// ДИСКЕ называет модель именем файла — `gemma-4-E4B-it-Q4_K_M.gguf`, — а путь
// загрузки ищет профиль по имени модели БЕЗ расширения
// (`gemma-4-E4B-it-Q4_K_M`). Профили сохранялись ПОД РАЗНЫМИ КЛЮЧАМИ, и оператор
// получал ровно то, на что жаловался: выставил параметры в карточке, нажал
// «Применить и перезагрузить», увидел «сохранено», а модель поднялась с ДРУГИМИ
// (профильными или дефолтными) значениями. Живой замер на стенде — в хранилище
// лежали одновременно:
//
//	gemma-4-E4B-it-Q4_K_M.gguf  -> {parallel:2, enableReasoning:true}   (карточка диска)
//	gemma-4-E4B-it-Q4_K_M       -> {parallel:1, enableReasoning:false}  (читает загрузка)
//
// Ключ нормализуется в ОДНОМ месте (здесь), поэтому обе карточки — «Модели» на
// диске и «Загружено» — пишут и читают одну и ту же запись профиля. Это и есть
// требование оператора: «параметры должны быть одинаковы как для моделей на диске,
// так и для загруженных».
func NormalizeModelProfileKey(modelName string) string {
	name := strings.TrimSpace(modelName)
	if name == "" {
		return ""
	}
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if len(name) > 5 && strings.EqualFold(name[len(name)-5:], ".gguf") {
		name = name[:len(name)-5]
	}
	return strings.TrimSpace(name)
}

// GetModelProfile — полный профиль (для API endpoints).
// Возвращает (profile, true) если найден, иначе (zero, false).
func (p *Proxy) GetModelProfile(modelName string) (types.LlamaCppModelProfile, bool) {
	// R423: снимок под RLock — см. model_profiles_guard.go.
	profiles := p.profilesSnapshotR423()
	if len(profiles) == 0 {
		return types.LlamaCppModelProfile{}, false
	}
	key := NormalizeModelProfileKey(modelName)
	if profile, ok := profiles[key]; ok {
		return profile, true
	}
	// Совместимость: запись могла остаться под старым ключом с расширением
	// (до R136). Читаем её, чтобы настройки оператора не потерялись; миграция
	// ключей при загрузке убирает такие записи (profiles_persistence.go).
	for _, legacy := range []string{key + ".gguf", strings.TrimSpace(modelName)} {
		if legacy == "" || legacy == key {
			continue
		}
		if profile, ok := profiles[legacy]; ok {
			return profile, true
		}
	}
	// R397 (2026-11-04): ДЕТЕРМИНИРОВАННЫЙ substring-match, как в
	// GetModelProfileNumCtx/profileForModel.
	//
	// ЖИВОЙ СЛУЧАЙ. Профиль оператора называется `Qwen3.8-27B`, а модель —
	// `Qwen3.8-27B-UD-Q4_K_M`. Точного ключа нет, и здесь возвращалось «профиля
	// нет»; при этом загрузка (profileForModel) профиль НАХОДИЛА. Итог: загрузка
	// брала contextLength=32768 из профиля, а потолок авто-роста
	// (declaredWindowTotal → GetModelProfile) профиля не видел и упирался в
	// LB_NCTX_RELOAD_MAX_N_CTX=32768 — запрос с num_ctx=131072 отвергался с 413
	// «operator limit», хотя оператор заявил contextLengthMax=131072.
	//
	// Две разные точки «есть ли профиль у модели» — источник расхождений; здесь
	// та же семантика, что у остальных читателей. Порядок детерминированный
	// (сортировка ключей), чтобы при нескольких совпадениях выбор не зависел от
	// порядка map.
	if len(profiles) > 0 {
		keys := make([]string, 0, len(profiles))
		for k := range profiles {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if containsFold(k, key) || containsFold(key, k) {
				return profiles[k], true
			}
		}
	}
	return types.LlamaCppModelProfile{}, false
}

// SetModelProfile — upsert профиля (для API endpoints).
// ВАЖНО: эта функция только обновляет in-memory config. Сохранение на диск —
// ответственность вызывающей стороны (через config.Save()).
//
// R136: ключ нормализуется, старый ключ с расширением .gguf убирается — иначе
// рядом оставалась бы мёртвая запись, которую оператор видит в списке профилей,
// а загрузка не читает.
func (p *Proxy) SetModelProfile(modelName string, profile types.LlamaCppModelProfile) {
	if p == nil || p.config == nil {
		return
	}
	key := NormalizeModelProfileKey(modelName)
	raw := strings.TrimSpace(modelName)
	// R423: запись под тем же замком, под которым читатели берут снимок.
	p.profilesMu.Lock()
	if p.config.LlamaCppModelProfiles == nil {
		p.config.LlamaCppModelProfiles = make(map[string]types.LlamaCppModelProfile)
	}
	if raw != "" && raw != key {
		delete(p.config.LlamaCppModelProfiles, raw)
	}
	p.config.LlamaCppModelProfiles[key] = profile
	p.profilesMu.Unlock()
	if raw != "" && raw != key {
		if logger.Get() != nil {
			logger.Get().Infow(i18n.T("balancer.num_ctx_resolver.profile_saved_normalized_key_info"),
				"input", raw, "key", key,
				"hint", i18n.T("balancer.num_ctx_resolver.profile_saved_normalized_key_hint"))
		}
	}
}

// DeleteModelProfile — удаляет профиль.
// Возвращает true если профиль был, false если его не было.
func (p *Proxy) DeleteModelProfile(modelName string) bool {
	if p == nil || p.config == nil {
		return false
	}
	// R136: удаляем и нормализованный ключ, и старый с расширением .gguf —
	// иначе «снять профиль» из карточки диска оставлял бы мёртвую запись.
	raw := strings.TrimSpace(modelName)
	key := NormalizeModelProfileKey(modelName)
	// R423: проверка и удаление — под одним замком (иначе между ними админка
	// успела бы создать профиль, и мы удалили бы не то, что проверили).
	p.profilesMu.Lock()
	defer p.profilesMu.Unlock()
	if p.config.LlamaCppModelProfiles == nil {
		return false
	}
	_, hadKey := p.config.LlamaCppModelProfiles[key]
	_, hadRaw := p.config.LlamaCppModelProfiles[raw]
	if !hadKey && !hadRaw {
		return false
	}
	delete(p.config.LlamaCppModelProfiles, key)
	if raw != "" {
		delete(p.config.LlamaCppModelProfiles, raw)
	}
	return true
}

// CountModelProfiles — сколько per-model профилей назначено (для WebUI:
// «сколько моделей уже настроено отдельно»).
func (p *Proxy) CountModelProfiles() (int, error) {
	return len(p.profilesSnapshotR423()), nil
}

// GetDefaultModelProfile — R83 (2026-09-30): настройки по умолчанию для моделей,
// у которых нет своего профиля. Это тот самый «конфиг инициализации», который
// оператор редактирует из WebUI: значения применяются при загрузке новой модели.
func (p *Proxy) GetDefaultModelProfile() (types.LlamaCppModelProfile, bool) {
	if p == nil || p.config == nil || p.config.DefaultModelProfile == nil {
		return types.LlamaCppModelProfile{}, false
	}
	return *p.config.DefaultModelProfile, true
}

// SetDefaultModelProfile — upsert дефолтного профиля (in-memory; сохранение на
// диск — ответственность вызывающего, см. SaveProfilesToFile / configSaver).
func (p *Proxy) SetDefaultModelProfile(profile types.LlamaCppModelProfile) {
	if p == nil || p.config == nil {
		return
	}
	cp := profile
	p.config.DefaultModelProfile = &cp
}

// GetDefaultModelProfileNumCtx — достаёт contextLength из config.DefaultModelProfile.
// Используется как fallback-потолок при clamping per-request num_ctx (Phase D.3-fix),
// когда для модели нет записи в LlamaCppModelProfiles.
//
// Возвращает 0 если defaultProfile не задан или contextLength == 0.
func (p *Proxy) GetDefaultModelProfileNumCtx() int {
	if p == nil || p.config == nil || p.config.DefaultModelProfile == nil {
		return 0
	}
	return p.config.DefaultModelProfile.ContextLength
}

// GetBackendDefaultNumCtx — достаёт contextLength из per-backend CppWorkerConfig.
// Используется как fallback в 3-tier resolver.
// Возвращает 0 если backend не llama_cpp или contextLength не задан.
func (p *Proxy) GetBackendDefaultNumCtx(backendID string) int {
	if p == nil || p.config == nil {
		return 0
	}
	for i := range p.config.Backends {
		if p.config.Backends[i].ID == backendID {
			b := &p.config.Backends[i]
			if b.Type != types.BackendTypeLlamaCpp {
				return 0
			}
			if b.CppWorkerConfig == nil {
				return 0
			}
			return b.CppWorkerConfig.ContextLength
		}
	}
	return 0
}

// profileHintCtx — contextLength профиля модели (HINT первичной загрузки):
// точное совпадение, затем case-insensitive substring (профиль "gemma-4" для
// модели "gemma-4-E4B-it-Q4_K_M"). ok=false — профиля нет.
func (p *Proxy) profileHintCtx(modelName string) (int, bool) {
	if p == nil || p.config == nil {
		return 0, false
	}
	if mp, ok := p.config.LlamaCppModelProfiles[modelName]; ok && mp.ContextLength > 0 {
		return mp.ContextLength, true
	}
	for name, mp := range p.config.LlamaCppModelProfiles {
		if (containsFold(name, modelName) || containsFold(modelName, name)) && mp.ContextLength > 0 {
			return mp.ContextLength, true
		}
	}
	return 0, false
}

// physicalNumCtxCeiling — R68: физический потолок n_ctx для КЛИЕНТСКИХ запросов:
// min(GGUF max из метаданных модели, operator cap). Operator cap —
// contextLengthMax модели из профиля, иначе глобальный LB_NCTX_RELOAD_MAX_N_CTX.
// 0 = неизвестен (clamping не производится).
//
// R265 (2026-10-28): формула и сборка входов больше НЕ дублируются — здесь
// только три источника (GGUF, cap профиля с терпимым сопоставлением имени,
// операторский потолок) и общий resolvePhysicalMaxContext. Прежний вариант
// подменял «profile cap пуст» на AutoReloadMaxNCtx вручную и передавал третьим
// аргументом 0 — resolvePhysicalMaxContext делает то же самое, поэтому
// поведение не изменилось (закреплено характеризационными тестами).
func (p *Proxy) physicalNumCtxCeiling(modelName, backendID string) int {
	if p == nil || backendID == "" {
		return 0
	}
	return resolvePhysicalMaxContext(
		p.ggufMaxContextForModel(backendID, modelName), // R545 (F9): GGUF ИМЕННО этой модели
		p.profileCapCtx(modelName, true),               // fold: «gemma-4» должен находить «gemma-4-E4B-…»
		preflightAutoReloadMaxNCtx(p),
	)
}

// ggufMaxContextForModel — R545 (F9): GGUF-потолок ИМЕННО запрошенной модели.
//
// ДО: и решатель, и сборщик состояния брали top-level `lm.GGUFMaxContext`, а это
// МАКСИМУМ по ЗАГРУЖЕННЫМ моделям узла (llamacpp_metrics_poller.go:615-616). На
// узле, где рядом живёт большая модель, потолок «маленькой» оказывался чужим, а
// для НЕзагруженной модели top-level вообще отсутствовал (0 = «неизвестно»),
// хотя по смыслу вопрос был «сколько держит ЭТА модель».
//
// СТАЛО: сначала запись по имени модели (`gguf_max_context` приходит от воркера
// в /api/models для каждой загруженной модели), и только если per-model данных
// нет вовсе (старый воркер) — прежний top-level. Если per-model данные есть, но
// запрошенной модели среди них нет, честно возвращаем 0 («неизвестно»), а не
// число соседней модели.
func (p *Proxy) ggufMaxContextForModel(backendID, modelName string) int {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return 0
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	if lm == nil {
		return 0
	}
	best := 0
	anyPerModel := false
	for _, m := range lm.LoadedModels {
		if m.GGUFMaxContext <= 0 {
			continue
		}
		anyPerModel = true
		if modelName != "" &&
			m.Name != modelName &&
			!containsFold(m.Name, modelName) &&
			!containsFold(modelName, m.Name) {
			continue
		}
		if m.GGUFMaxContext > best {
			best = m.GGUFMaxContext
		}
	}
	if best > 0 {
		return best
	}
	if !anyPerModel {
		// Старый воркер: per-model gguf_max_context не публикуется.
		return lm.GGUFMaxContext
	}
	return 0
}

// loadedWindowNCtx — R83-fix (2026-09-30): окно, с которым модель РЕАЛЬНО
// загружена, по обоим источникам балансера.
//
// ПОЧЕМУ ОБА. Метрики (metricsMgr.llamaMetrics) заполняет поллер раз в 30 c и
// cacheLoadedContextLength сразу после reload'а; координатор (nctxReload)
// знает значение сразу после reload'а, но НЕ знает про загрузку, сделанную
// мимо него (WebUI, auto-load, ручной /api/models/load-with-params). Каждый
// источник по отдельности давал «0 = не загружена» там, где модель работает:
//
//   - ResolveNumCtx (R60.37) спрашивал ТОЛЬКО координатора → не поднимал
//     клиентский num_ctx до загруженного окна, cppworker получал меньшее
//     значение и уходил в reload;
//   - preflight читал ТОЛЬКО метрики → при устаревшем кэше видел loaded=0 и
//     планировал reload на клиентское (меньшее) окно — так «подготовленная
//     модель с окном 131k выгружалась в пользу меньшего окна от клиента».
//
// Возвращает 0, если модель, по мнению балансера, не загружена.
func (p *Proxy) loadedWindowNCtx(backendID, modelName string) int {
	if p == nil || backendID == "" {
		return 0
	}
	fromMetrics := 0
	if p.metricsMgr != nil {
		p.metricsMgr.mu.RLock()
		if lm := p.metricsMgr.llamaMetrics[backendID]; lm != nil {
			for _, m := range lm.LoadedModels {
				if m.ContextLength <= 0 {
					continue
				}
				if modelName == "" || m.Name == modelName ||
					containsFold(m.Name, modelName) || containsFold(modelName, m.Name) {
					if m.ContextLength > fromMetrics {
						fromMetrics = m.ContextLength
					}
				}
			}
		}
		p.metricsMgr.mu.RUnlock()
	}
	fromCoordinator := 0
	if p.nctxReload != nil {
		fromCoordinator = p.nctxReload.LastKnownNCtxForModel(backendID, modelName)
	}
	if fromCoordinator > fromMetrics {
		return fromCoordinator
	}
	return fromMetrics
}

// loadedPerSeqNCtx — R83-fix (2026-09-30): окно, реально доступное ОДНОМУ
// запросу (слоту).
//
// Отличие от loadedWindowNCtx: там СУММАРНОЕ окно модели (нужно для закрепления
// настройки и определения «загружена ли модель»), здесь — окно одного слота.
// llama.cpp при kv_unified=false делит суммарное окно между слотами
// (n_ctx_seq = PAD(n_ctx / n_seq_max, 256)): модель с суммарным окном 32768 при
// parallel=2 обслуживает каждый запрос лишь 16384 токенами. Клиент с
// num_ctx=32768 проходил проверки (32768 ≤ 32768), хотя слот столько не вмещает.
//
// Источник — `context_per_seq` из /api/models (cppworker отдаёт n_ctx_seq). Если
// поле не пришло (старая сборка), считаем сами из суммарного окна и слотов.
func (p *Proxy) loadedPerSeqNCtx(backendID, modelName string) int {
	if p == nil || backendID == "" || p.metricsMgr == nil {
		return 0
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	if lm == nil {
		return 0
	}
	// Считаем ПО КАЖДОЙ записи отдельно и возвращаем первое осмысленное
	// значение: записи могут отличаться (например, поллер положил модель с
	// context_per_seq, а priming после reload'а обновил ContextLength).
	// Складывать «суммарное из одной записи» и «слоты из другой» нельзя.
	//
	// R696 (2026-11-23): окно НА СЛОТ читается ПЕРВЫМ, до требования
	// ContextLength > 0.
	//
	// ЖИВОЙ ДЕФЕКТ. Запись о загрузке, которую кладёт
	// warmupLlamaCppModel → updateLlamaCppRunningModelInMetrics, содержит ТОЛЬКО
	// ContextPerSeq (окно на клиента) и не содержит ContextLength (суммарного):
	// его в этом месте знать неоткуда. Старый порядок проверок отбрасывал такую
	// запись целиком («ContextLength <= 0 → continue»), функция отвечала 0, а
	// потребители (гейт R459/R480 «окно не меньше нужного») трактовали 0 как
	// «модели здесь нет» и отказывали СВОБОДНОЙ копии той же модели. То есть
	// копия, только что поднятая самим балансером, до следующего опроса поллера
	// (≤30 с) не могла принять живую сессию, и заявка ждала занятую.
	// Порядок «сначала per-seq, потом производные от суммарного» ничего не
	// ослабляет: ContextPerSeq — самое точное значение, если оно есть.
	for _, m := range lm.LoadedModels {
		if modelName != "" && m.Name != modelName &&
			!containsFold(m.Name, modelName) && !containsFold(modelName, m.Name) {
			continue
		}
		// R696-fix (2026-11-24): State="loading" — загрузка принята (202), модель
		// ещё не в памяти. Окно из такой записи (старое, от предыдущего reload)
		// не описывает то, что копия сможет обслужить СЕЙЧАС: гейт R459/R480
		// обязан видеть «не готово», а не «окно есть».
		if m.State == "loading" {
			continue
		}
		if m.ContextPerSeq > 0 {
			return m.ContextPerSeq
		}
		if m.ContextLength <= 0 {
			continue
		}
		if m.MaxSlots > 1 {
			return cppbackend.ContextPerSlot(m.ContextLength, m.MaxSlots)
		}
		if m.Parallel > 1 {
			return cppbackend.ContextPerSlot(m.ContextLength, m.Parallel)
		}
		// Один слот: окно слота равно суммарному (без деления и выравнивания —
		// суммарное уже пришло от cppworker и является фактическим).
		return m.ContextLength
	}
	return 0
}

// loadedSlotsNCtx — R83-fix (2026-09-30): сколько слотов заведено у загруженной
// модели (>= 1). Нужно, чтобы пересчитать клиентское окно («на клиента») в
// суммарное: llama.cpp делит суммарное окно между слотами.
func (p *Proxy) loadedSlotsNCtx(backendID, modelName string) int {
	if p == nil || backendID == "" || p.metricsMgr == nil {
		return 1
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	if lm == nil {
		return 1
	}
	for _, m := range lm.LoadedModels {
		if modelName != "" && m.Name != modelName &&
			!containsFold(m.Name, modelName) && !containsFold(modelName, m.Name) {
			continue
		}
		if m.MaxSlots > 1 {
			return m.MaxSlots
		}
		if m.Parallel > 1 {
			return m.Parallel
		}
		return 1
	}
	return 1
}

// refreshLoadedWindowNCtx — R83-fix (2026-09-30): принудительно обновить кэш
// метрик бэкенда и вернуть окно модели.
//
// ЗАЧЕМ. Поллер опрашивает /api/models раз в 30 c (2 c — только пока видит
// state=loading). Если загрузку сделали МИМО балансера (WebUI, прямой вызов
// cppworker, авто-загрузка на другом узле), в момент первого клиентского запроса
// кэш ещё пуст: `loaded_n_ctx=0`. Живое воспроизведение:
//
//	preflightNCtxReload: detected n_ctx mismatch, scheduling async reload
//	  loaded_n_ctx=0, requested_n_ctx=8192, loaded_n_ctx_is_zero=true
//	preflightNCtxReload(async): starting reload ... target_n_ctx=8192
//
// То есть балансер планировал перезагрузку УЖЕ ЗАГРУЖЕННОЙ модели (32768) на
// клиентское (меньшее) окно — ровно то, на что жаловался оператор
// («подготовленная модель выгружена в пользу меньшего окна от клиента»).
//
// Стоимость: один GET /api/models (после R83 он отвечает за миллисекунды —
// memfit-бюджет больше не зовёт CUDA в горячем пути) и только тогда, когда
// кэши говорят «не загружена», то есть на пути, который иначе принял бы
// неверное решение.
// refreshLoadedWindowNCtx — R83-fix (2026-09-30): принудительно обновить кэш
// метрик и вернуть окно модели (0 — если окно неизвестно).
//
// R118 (2026-10-14): решение «загружена/грузится/нет/неизвестно» переехало в
// resolveLoadedWindowNCtx (она же используется preflight'ом). Эта обёртка
// осталась для вызовов, которым нужно только ЧИСЛО окна.
func (p *Proxy) refreshLoadedWindowNCtx(backendID, modelName string) int {
	if p == nil || backendID == "" {
		return 0
	}
	if p.llamaCppMetricsPoller != nil {
		if b, ok := p.backendInfoForPoller(backendID); ok {
			p.llamaCppMetricsPoller.pollBackend(b)
		}
	}
	return p.loadedWindowNCtx(backendID, modelName)
}

// loadedWindowState — R118 (2026-10-14): ЧТО ИМЕННО известно о модели на бэкенде.
//
// ЗАЧЕМ РАЗЛИЧАТЬ. До R118 все эти случаи выглядели одинаково — `loaded_n_ctx=0`,
// — и preflight в КАЖДОМ из них планировал загрузку (перезагрузку). Живое
// воспроизведение на стенде (22:02:51, cppworker-лог):
//
//	оператор запустил загрузку gemma-4-E4B с ctx=32768 (state=loading)
//	клиент прислал num_ctx=8192, пока загрузка ещё шла:
//	  balancer: detected n_ctx mismatch, loaded_n_ctx=0, requested_n_ctx=8192
//	            → starting reload ... target_n_ctx=8192
//	  cppworker: loading model ctxSize=8192 gpuLayers=-2
//	             "reloading model because parameters changed"
//	             model unloaded            ← подготовленная модель ВЫГРУЖЕНА
//	             runAsyncLoad: background load failed: load cancelled:
//	             model load aborted by user (71 c работы впустую)
//	  клиент получил 503 «being reloaded to n_ctx=8192 (loaded=0); retry in 30s»
//
// То есть загрузка, которая вот-вот дала бы оператору окно 32768, была прервана
// ради клиентского (меньшего) окна. Причина ровно одна: «нет данных» и «модели
// нет» считались одним и тем же.
type loadedWindowState int

const (
	// loadedWindowUnknown — состояние бэкенда узнать НЕ удалось (запрос к
	// /api/models не прошёл). Разрушительные решения (выгрузка/перезагрузка)
	// по недостоверным данным запрещены.
	loadedWindowUnknown loadedWindowState = iota
	// loadedWindowAbsent — опрос прошёл и модели на бэкенде нет. Загрузка нужна.
	loadedWindowAbsent
	// loadedWindowLoading — модель есть, но она грузится прямо сейчас. Свою
	// загрузку НЕ запускаем (cppworker отменит текущую — «load aborted by user»),
	// а ждём её завершения.
	loadedWindowLoading
	// loadedWindowLoaded — модель загружена, окно известно (nCtx > 0).
	loadedWindowLoaded
)

// String — для логов и тестов.
func (s loadedWindowState) String() string {
	switch s {
	case loadedWindowAbsent:
		return "absent"
	case loadedWindowLoading:
		return "loading"
	case loadedWindowLoaded:
		return "loaded"
	default:
		return "unknown"
	}
}

// loadedWindowFromCache — что говорит кэш метрик о конкретной модели.
// Возвращает (0, loadedWindowUnknown), если записи о модели в кэше нет: сам по
// себе кэш не отличает «модели нет» от «опрос не проходил» — это решает
// resolveLoadedWindowNCtx.
func (p *Proxy) loadedWindowFromCache(backendID, modelName string) (int, loadedWindowState) {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return 0, loadedWindowUnknown
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	lm := p.metricsMgr.llamaMetrics[backendID]
	if lm == nil {
		return 0, loadedWindowUnknown
	}
	best := 0
	loadingState := false
	otherState := false
	found := false
	for _, m := range lm.LoadedModels {
		if modelName != "" && m.Name != modelName &&
			!containsFold(m.Name, modelName) && !containsFold(modelName, m.Name) {
			continue
		}
		found = true
		// R696: окно на слот — ТОЖЕ окно.
		//
		// ЖИВОЙ ДЕФЕКТ (второй стенд, r681): запись о загрузке приходит с
		// context_per_seq и БЕЗ суммарного context_size — именно так её пишет
		// warmupLlamaCppModel → updateLlamaCppRunningModelInMetrics (суммарного
		// окна в этом месте знать неоткуда, его считает воркер). Старый код
		// смотрел только на ContextLength, поэтому такая запись считалась
		// «окна нет», а строка ниже превращала это в loadedWindowAbsent —
		// то есть «МОДЕЛИ НЕТ» для копии, где модель только что поднята:
		// гейты R459/R480 отказывали свободной копии, R303 «перевешивал»
		// привязку, а preflight на этом узле отказывал 503 «модель не
		// загружена здесь, но жива на другом» после 180 с ожидания.
		w := m.ContextLength
		if m.ContextPerSeq > w {
			w = m.ContextPerSeq
		}
		if w > 0 {
			if w > best {
				best = w
			}
			continue
		}
		// Запись есть, окна нет: cppworker ещё не знает n_ctx. Это либо загрузка
		// (state=loading) — тогда вторую запускать НЕЛЬЗЯ, она отменит текущую,
		// — либо неудача/иное состояние (state=error) — тогда загрузка нужна.
		if m.State == "loading" {
			loadingState = true
		} else {
			otherState = true
		}
	}
	if best > 0 {
		return best, loadedWindowLoaded
	}
	if !found {
		// Кэш вообще ничего не знает об этой модели: отличить «модели нет» от
		// «опрос не проходил» здесь невозможно.
		return 0, loadedWindowUnknown
	}
	if loadingState && !otherState {
		return 0, loadedWindowLoading
	}
	// Запись без окна и не в состоянии загрузки (state=error/неизвестное):
	// загрузка нужна, иначе модель так и останется нерабочей.
	return 0, loadedWindowAbsent
}

// resolveLoadedWindowNCtx — R118 (2026-10-14): единая точка принятия решения
// «загружена ли модель и с каким окном», разделяющая «неизвестно», «нет»,
// «грузится» и «загружена».
//
// allowRefresh=true разрешает ОДИН запрос к /api/models, если кэш молчит: поллер
// опрашивает бэкенды раз в 30 c, а загрузку могли сделать мимо балансера. Именно
// этот refresh (R83-fix) спасает prepared-модель от перезагрузки на клиентское
// окно; отличие R118 в том, что неудачный refresh НЕ объявляется «модели нет»,
// а возвращает loadedWindowUnknown.
func (p *Proxy) resolveLoadedWindowNCtx(backendID, modelName string, allowRefresh bool) (int, loadedWindowState) {
	if p == nil || backendID == "" {
		return 0, loadedWindowUnknown
	}
	// Координатор reload'а знает окно сразу после успешной перезагрузки, а поллер
	// — только через ~30 c. Большее значение достоверно: модель могла быть
	// перезагружена с бОльшим окном. НО «модель грузится» он не перебивает:
	// LastKnownNCtx — значение по БЭКЕНДУ, а не по модели, и не должно выдавать
	// грузящуюся модель за готовую.
	withCoordinator := func(n int, st loadedWindowState) (int, loadedWindowState) {
		if st == loadedWindowLoaded && p.nctxReload != nil {
			if lk := p.nctxReload.LastKnownNCtxForModel(backendID, modelName); lk > n {
				return lk, loadedWindowLoaded
			}
		}
		return n, st
	}

	// 1. Кэш метрик.
	if n, st := p.loadedWindowFromCache(backendID, modelName); st != loadedWindowUnknown {
		return withCoordinator(n, st)
	}
	// Кэш молчит о модели, но координатор может знать окно: если модель только что
	// перезагружена балансером, /api/models обновится ещё не скоро.
	if p.nctxReload != nil {
		if lk := p.nctxReload.LastKnownNCtxForModel(backendID, modelName); lk > 0 {
			return lk, loadedWindowLoaded
		}
	}
	if !allowRefresh {
		return 0, loadedWindowUnknown
	}

	// 2. Спрашиваем cppworker ОДИН раз.
	b, ok := p.backendInfoForPoller(backendID)
	if !ok || p.llamaCppMetricsPoller == nil {
		logger.Get().Warnw(i18n.T("balancer.num_ctx_resolver.backend_addr_unknown_warn"),
			"backend", backendID, "model", modelName, "state", loadedWindowUnknown.String())
		return 0, loadedWindowUnknown
	}
	if !p.llamaCppMetricsPoller.pollBackend(b) {
		logger.Get().Warnw(i18n.T("balancer.num_ctx_resolver.poll_failed_state_unknown_warn"),
			"backend", backendID, "model", modelName, "state", loadedWindowUnknown.String(),
			"hint", i18n.T("balancer.num_ctx_resolver.poll_failed_state_unknown_hint"))
		return 0, loadedWindowUnknown
	}
	// Опрос прошёл: теперь кэш достоверен, и «нет записи» = «модели нет».
	if n, st := p.loadedWindowFromCache(backendID, modelName); st != loadedWindowUnknown {
		return withCoordinator(n, st)
	}
	return 0, loadedWindowAbsent
}

// backendInfoForPoller — (host, port) бэкенда в виде, который понимает поллер.
func (p *Proxy) backendInfoForPoller(backendID string) (backendInfo, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	bs, ok := p.backends[backendID]
	if !ok || bs == nil || bs.Backend == nil {
		return backendInfo{}, false
	}
	port := p.getBackendPort(bs.Backend)
	if port <= 0 || bs.Backend.Host == "" {
		return backendInfo{}, false
	}
	return backendInfo{id: backendID, host: bs.Backend.Host, port: port}, true
}

// maxNumCtxForModel — эффективный потолок для модели ДЛЯ CLAMPING (Round 43).
//
// Round 43 (2026-08-19) CONCEPTUAL FIX:
//
//	Pre-R43: возвращал profile.contextLength как hard cap. Cline с num_ctx=65536
//	на профиле contextLength=32768 → CLAMP до 32768 → cppworker reload с 32768
//	→ prompt overflow → 400. Это был hidden hardcode в resolver chain.
//
//	Post-R43: использует ту же resolveModelMaxContext v3 что и preflight.
//	contextLengthAuto=true → return 0 (NO clamp, let cppworker decide via
//	auto-tune). profile — HINT, не cap. Cline 65536 → проходит как есть →
//	cppworker auto-tunes gpu_layers → reload с feasible value.
//
// Приоритет (3-tier, identical to resolveModelMaxContext v3):
//  1. per-model profile (respecting contextLengthAuto + contextLengthMax)
//  2. fallback to config.DefaultModelProfile (Phase D.3-fix, backward compat)
//  3. fallback to GGUFMax (R43, was: loaded model contextSize from metrics)
//
// Возвращает 0 если ни один из источников не даёт значения — в этом случае
// clamping НЕ производится (cppworker сам решит, что делать с n_ctx из body).
//
// CRITICAL: This function MUST stay in sync with resolveModelMaxContext (in
// nctx_reload_handlers.go). The R43 fix unifies both call sites to use the
// same 3-tier logic. If you change one, change the other.
func (p *Proxy) maxNumCtxForModel(modelName string, backendID string) int {
	if p == nil || p.config == nil {
		return 0
	}

	// R68 (2026-09-23): профиль — HINT первичной загрузки, а НЕ предел запроса.
	//
	// Потолок для CLAMPING = физический: min(GGUF max из метаданных,
	// contextLengthMax профиля либо LB_NCTX_RELOAD_MAX_N_CTX).
	//
	// Раньше здесь возвращался profile.ContextLength (Tier 1 при auto=false):
	// Cline с num_ctx=65536 на профиле gemma (contextLength=8192) получал
	// X-Cpp-Ctx=8192 → cppworker клампил запрос до 8192 → 413 «prompt exceeds
	// n_ctx» → обработчик 413 запускал ВТОРОЙ reload (16384) → клиент видел
	// 503 «reload in progress» уже после того, как дождался 65536.
	if ceil := p.physicalNumCtxCeiling(modelName, backendID); ceil > 0 {
		if hint, ok := p.profileHintCtx(modelName); ok && hint > 0 && ceil > hint {
			logger.Get().Infow("maxNumCtxForModel: profile is a load hint, clamping to physical ceiling",
				"model", modelName, "backend", backendID,
				"profile_hint_n_ctx", hint, "physical_ceiling", ceil)
		}
		return ceil
	}

	// Tier 1: закреплённый per-model profile (шаблон не задаёт потолок запроса)
	if mp, ok := p.config.LlamaCppModelProfiles[modelName]; ok && mp.ContextLength > 0 && mp.Pinned {
		return p.resolveModelMaxContext(backendID, modelName, mp.ContextLength, mp.ContextLengthAuto, mp.ContextLengthMax, 0)
	}
	// Case-insensitive substring match (для профиля "gemma-4" → модель "gemma-4-E4B-it-Q4_K_M")
	for name, mp := range p.config.LlamaCppModelProfiles {
		if containsFold(name, modelName) || containsFold(modelName, name) {
			if mp.ContextLength > 0 && mp.Pinned {
				return p.resolveModelMaxContext(backendID, modelName, mp.ContextLength, mp.ContextLengthAuto, mp.ContextLengthMax, 0)
			}
		}
	}

	// Tier 2: default profile (Phase D.3-fix). R43: also auto-aware.
	if p.config.DefaultModelProfile != nil && p.config.DefaultModelProfile.ContextLength > 0 {
		dp := p.config.DefaultModelProfile
		return p.resolveModelMaxContext(backendID, modelName, dp.ContextLength, dp.ContextLengthAuto, dp.ContextLengthMax, 0)
	}

	// Tier 3: GGUFMax from metrics (R43 fix: was loaded model contextSize).
	// Loaded-model contextSize is current state (conservative if no auto-tune yet).
	// GGUFMax is the model's hard upper bound from training metadata.
	// R545 (F9): по ИМЕНИ модели, а не максимум по узлу.
	if backendID != "" {
		if v := p.ggufMaxContextForModel(backendID, modelName); v > 0 {
			return v
		}
		// Final fallback: loaded model contextSize from metrics.
		if v := p.getModelLoadedCtxFromMetrics(backendID, modelName); v > 0 {
			return v
		}
	}

	return 0
}

// getModelLoadedCtxFromMetrics — извлекает реальный n_ctx загруженной модели
// из метрик балансировщика (llamaMetrics[backendID].LoadedModels[].ContextLength).
//
// CppWorker опрашивается llamaCppMetricsPoller'ом каждые 30 секунд через
// GET /api/models, который возвращает contextSize для каждой загруженной модели.
// Это динамический источник, который отражает, с каким n_ctx модель реально
// загружена на бэкенде в данный момент.
//
// Сравнение имени — case-insensitive substring match (как в IsLlamaCppModelLoaded).
//
// Thread-safe: использует RLock на metricsMgr.mu.
// Возвращает 0 если модель не найдена или contextLength не задан.
func (p *Proxy) getModelLoadedCtxFromMetrics(backendID, modelName string) int {
	if p == nil || p.metricsMgr == nil || backendID == "" || modelName == "" {
		return 0
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()

	lm, ok := p.metricsMgr.llamaMetrics[backendID]
	if !ok || lm == nil {
		return 0
	}
	for _, m := range lm.LoadedModels {
		if m.Name == modelName || containsFold(m.Name, modelName) {
			if m.ContextLength > 0 {
				logger.Get().Debugw("maxNumCtxForModel: using loaded model context from metrics",
					"model", modelName, "backend", backendID, "context_length", m.ContextLength)
				return m.ContextLength
			}
		}
	}
	return 0
}

// ResolveNumCtx — основной 3-tier resolver.
//
// Приоритет: body > profile > backend default.
//
// modelName — имя модели из запроса (e.g. "gemma-4-E4B-it-Q4_K_M").
// body — сырое тело запроса (нужно для извлечения options.num_ctx / num_ctx).
// backendID — выбранный бэкенд (после selectBackend).
//
// Clamping: body-override клампится сверху потолком, заданным в profile
// (если задан). Это защищает от ситуации, когда клиент (например, OpenWebUI)
// присылает options.num_ctx=16384, а модель загружена с effective n_ctx=4096
// (лимит VRAM). Без клампинга cppworker вернёт
// "requested n_ctx=16384 exceeds model's effective n_ctx=4096".
//
// Потолок: сначала per-model profile, иначе config.DefaultModelProfile
// (Phase D.3-fix). Если оба 0 — clamping пропускается.
//
// Возвращает ResolvedNumCtx{Value, Source}. Value=0 означает, что ни один
// источник не дал override — cppworker использует свой defaultCtxSize.
func (p *Proxy) ResolveNumCtx(modelName string, body []byte, backendID string) ResolvedNumCtx {
	// Tier 1: из request body (наивысший приоритет)
	if n := ExtractNumCtxFromBody(body); n > 0 {
		// R60.37 (2026-09-10): если loaded n_ctx покрывает required
		// (prompt + n_predict), patch body num_ctx до loaded чтобы
		// cppworker не использовал меньшее значение. Без этого fix
		// OpenWebUI шлёт options.num_ctx=2048, balancer ставит
		// X-Cpp-Ctx: 2048 header, cppworker применяет 2048 при loaded=4096.
		// Если required (prompt + n_predict) > 2048, overflow → 400.
		//
		// Stickiness: используем max(body_n_ctx, loaded_n_ctx) — НЕ
		// downgrade к body n_ctx когда loaded уже >= required.
		//
		// R83-fix (2026-09-30): окно берём из ОБОИХ источников (метрики поллера
		// + координатор reload'а), иначе после обычной загрузки (мимо
		// координатора) loaded выглядел как 0 и апгрейд не срабатывал.
		//
		// Поднимаем до ОКНА СЛОТА, а не до суммарного: суммарное окно модель
		// делит между слотами, и «подъём до суммарного» отправлял в cppworker
		// значение, которого у слота нет (при 2 слотах: 131072 суммарно против
		// 65536 на клиента).
		perSeqLoaded := p.loadedPerSeqNCtx(backendID, modelName)
		if perSeqLoaded > 0 && perSeqLoaded > n {
			// R60.37: loaded > body — patch body к loaded.
			// Это предотвращает cppworker overflow (loaded=4096, body=2048, prompt overflow).
			// R493-12c (дефект 3): «upgrading» было неправдой для запроса.
			//
			// Что делает значение на самом деле: резолвер поднимает n до окна слота,
			// и это уходит в X-Cpp-Ctx. Но X-Cpp-Ctx в воркере — ВЕРХНИЙ ПРЕДЕЛ
			// (nctx_clamp.go:105-113): если клиент прислал num_ctx (обычный случай),
			// его значение остаётся, а подъём влияет только на автозагрузку. Живой
			// факт (архив второго стенда): 58 строк «upgrading body 131072 →
			// loaded 180224», при этом воркер видел n_ctx_override=131072 на обоих
			// узлах — эффективное окно запроса = min(клиент, загруженное).
			//
			// Поэтому в логе два числа и явная роль значения: иначе оператор
			// считает, что запрос пошёл на 180k, и ищет причину 503 не там.
			logger.Get().Infow("ResolveNumCtx: R60.37 — окно загружено больше клиентского, подъём для автозагрузки (X-Cpp-Ctx = верхний предел)",
				"model", modelName, "backend", backendID,
				"body_n_ctx", n, "loaded_per_seq_n_ctx", perSeqLoaded,
				"effective_request_n_ctx", n,
				"header_role", "upper_limit")
			n = perSeqLoaded
		}
		// Clamp к потолку из profile (если задан).
		// profile.ContextLength — это максимум, который поддерживает модель
		// после partial GPU offload (зависит от VRAM).
		// Fallback на config.DefaultModelProfile (Phase D.3-fix).
		//
		// R545 (F9, жалоба №9 плана 2026-11-19-webui-and-balancer-fixes): потолок
		// профиля/оператора — про ЗАГРУЖЕННУЮ модель и авто-reload, а не про
		// первичную загрузку.
		//
		// Живой дефект: клиент просит 200k, а на узле, где модели ЕЩЁ НЕТ, окно
		// молча понижалось до profile.contextLengthMax = 131072. Собственный
		// контракт балансера говорит обратное: «Профиль — хинт, а не потолок»
		// (docs/architecture/context-numbers.ru.md), R68 в этом же файле, и
		// потолок авто-роста НЕ ограничивает явную загрузку модели
		// (nctx_reload_handlers.go, R83). Хуже того, понижение здесь уезжало в
		// X-Cpp-Ctx, и авто-загрузка поднимала модель ровно на этом числе.
		//
		// Теперь при «не загружена на этом узле» потолок остаётся справочным
		// (Info-лог с обоими числами), а физику проверяют воркер (GGUF /
		// max_vram_n_ctx) и гейт окна R522 — там отказ/понижение приходит
		// С ЧИСЛАМИ (вес + KV + буферы), а не тихим 131k.
		_, clampState := p.loadedWindowFromCache(backendID, modelName)
		if maxCtx := p.maxNumCtxForModel(modelName, backendID); maxCtx > 0 && n > maxCtx {
			if clampState != loadedWindowLoaded {
				logger.Get().Infow("ResolveNumCtx: R545 — модель не загружена на узле, потолок профиля/оператора НЕ понижает клиентское окно",
					"model", modelName, "backend", backendID,
					"requested_n_ctx", n, "ceiling_not_applied", maxCtx,
					"loaded_state", clampState.String(),
					"why", "первичная загрузка: профиль — хинт, физику проверяют воркер и гейт окна R522",
					"source", NumCtxSourceRequest)
			} else {
				logger.Get().Warnw("ResolveNumCtx: clamping request num_ctx to profile max",
					"model", modelName, "requested", n, "clamped_to", maxCtx, "source", NumCtxSourceRequest)
				p.recordDesiredNCtx(backendID, modelName, maxCtx)
				return ResolvedNumCtx{Value: maxCtx, Source: NumCtxSourceRequest}
			}
		}
		// R83-fix (2026-09-30): НИКОГДА не просим больше, чем модель РЕАЛЬНО имеет.
		//
		// ДЕФЕКТ (воспроизведён на стенде). cppworker грузит модель с 32768, но
		// фактически у неё 31841 (её же AutoTune/feasibility), а llama.cpp после
		// выравнивания под слоты даёт 32256. Балансер же считает потолком
		// profile.contextLengthMax (32768) и отправляет n_ctx_override=32768 —
		// то есть БОЛЬШЕ, чем у модели есть. cppworker честно отвечает 400
		//   code=2 "requested n_ctx=32768 exceeds model's effective n_ctx=31841"
		// после чего балансер запускает auto-reload, упирается в операторский
		// потолок auto_reload_max_n_ctx=16384 и отдаёт клиенту 413
		//   "preflight: prompt + n_predict exceeds n_ctx for this backend"
		// — при том что клиент просил всего 8192, и он в модель помещается.
		//
		// Теперь: если модель загружена, отправляем ровно её окно (не больше).
		// ВАЖНО: резолвер НЕ ходит в сеть. Живое окно у cppworker спрашивает
		// preflight (preflightNCtxReloadIfNeeded) — он выполняется ПЕРЕД резолвером
		// и наполняет кэш метрик; резолвер читает только кэши. Так решение о
		// reload и значение X-Cpp-Ctx принимаются на одних данных, а юнит-тесты
		// резолвера остаются герметичными (без обращения к реальному бэкенду).
		// Ограничиваем ОКНОМ СЛОТА (а не суммарным): при parallel=2 суммарные
		// 32768 означают по 16384 на клиента, и запрос с num_ctx=32768 слоту
		// не по силам. Суммарное окно при этом НЕ меняется — оно закреплено.
		if perSeqLoaded > 0 && n > perSeqLoaded {
			logger.Get().Infow(i18n.T("balancer.num_ctx_resolver.clamp_to_per_seq_window_info"),
				"model", modelName, "backend", backendID,
				"requested_n_ctx", n, "context_per_seq", perSeqLoaded)
			// В «желаемое» пишем ИСХОДНУЮ просьбу клиента (а не урезанное
			// значение): иначе AutoTune сочтёт окно избыточным и понизит его.
			p.recordDesiredNCtx(backendID, modelName, n)
			return ResolvedNumCtx{Value: perSeqLoaded, Source: NumCtxSourceRequest}
		}
		if loadedNCtx := p.loadedWindowNCtx(backendID, modelName); loadedNCtx > 0 && n > loadedNCtx {
			logger.Get().Infow(i18n.T("balancer.num_ctx_resolver.clamp_to_loaded_window_info"),
				"model", modelName, "backend", backendID,
				"requested_n_ctx", n, "loaded_n_ctx", loadedNCtx)
			p.recordDesiredNCtx(backendID, modelName, loadedNCtx)
			return ResolvedNumCtx{Value: loadedNCtx, Source: NumCtxSourceRequest}
		}
		// R69: помним, что клиент просит такой n_ctx — AutoTune не должен
		// «оптимизировать» контекст вниз и запускать ping-pong reload.
		p.recordDesiredNCtx(backendID, modelName, n)
		return ResolvedNumCtx{Value: n, Source: NumCtxSourceRequest}
	}

	// Tier 2: профиль модели, когда клиент окно не задал. Закреплённый
	// профиль имеет приоритет, но и обычный профиль — это load hint.
	//
	// R901 запрещал шаблону перебивать ЯВНЫЙ запрос (Tier 1), и это правило
	// остаётся. Но при молчании клиента игнорировать и профиль нельзя: на
	// втором стенде Qwen4 (профиль 65356) после холодного запроса без num_ctx
	// получил backend_default=2048 и обрезал ответы, а Qwen3.8 через R383 —
	// CPPWORKER_CTX_SIZE=128000 вместо профильных 32768. Профиль заполняет
	// только отсутствие заявки и не спорит с ней.
	if prof, ok := p.GetPinnedModelProfile(modelName); ok {
		if n := modelProfileClientWindowR902(prof); n > 0 {
			return ResolvedNumCtx{Value: n, Source: NumCtxSourceProfile}
		}
	}
	if prof, ok := p.GetModelProfile(modelName); ok {
		if n := modelProfileClientWindowR902(prof); n > 0 {
			return ResolvedNumCtx{Value: n, Source: NumCtxSourceProfile}
		}
	}

	// Tier 3: из per-backend default
	if backendID != "" {
		if n := p.GetBackendDefaultNumCtx(backendID); n > 0 {
			// R60.47b (2026-09-11): если loaded_n_ctx > backend_default, используем
			// loaded. Иначе balancer поставит X-Cpp-Ctx=backend_default (< loaded),
			// cppworker увидит "request asked for n_ctx=X but model loaded with n_ctx=Y"
			// → 400 prompt_too_long → balancer async/sync reload → cascade/empty.
			//
			// Симметрично R60.37 (Tier 1): если body < loaded → upgrade до loaded.
			// Здесь: если backend_default < loaded → upgrade до loaded.
			//
			// Когда loaded=0 (cold start, balancer ещё не знает) → возвращаем
			// backend_default как есть. После auto-load (R60.33) loaded обновится.
			if p.nctxReload != nil {
				loadedNCtx := p.loadedWindowNCtx(backendID, modelName)
				if loadedNCtx > 0 && loadedNCtx > n {
					logger.Get().Infow("ResolveNumCtx: R60.47b — backend_default < loaded, upgrading",
						"model", backendID, "backend", backendID,
						"backend_default_n_ctx", n, "loaded_n_ctx", loadedNCtx)
					return ResolvedNumCtx{Value: loadedNCtx, Source: NumCtxSourceBackend}
				}
			}
			return ResolvedNumCtx{Value: n, Source: NumCtxSourceBackend}
		}
	}

	return ResolvedNumCtx{Value: 0, Source: NumCtxSourceNone}
}

// modelProfileClientWindowR902 — окно НА КЛИЕНТА из профиля. ContextPerSeq
// приоритетнее: ContextLength — суммарное окно модели, и при parallel=2 его
// нельзя выдавать каждому клиенту (иначе запрос на 131072 при двух слотах
// требует 262144). Если ContextPerSeq не задан, сохраняем совместимость:
// ContextLength используется как прежний load hint.
func modelProfileClientWindowR902(prof types.LlamaCppModelProfile) int {
	if prof.ContextPerSeq > 0 {
		return prof.ContextPerSeq
	}
	if prof.ContextLength > 0 {
		return prof.ContextLength
	}
	return 0
}

// recordDesiredNCtx — R69: запомнить клиентский n_ctx в координаторе reload'а
// (AutoTune не должен уменьшать контекст ниже него). nil-safe.
func (p *Proxy) recordDesiredNCtx(backendID, modelName string, nCtx int) {
	if p == nil || p.nctxReload == nil || nCtx <= 0 {
		return
	}
	p.nctxReload.RecordRequestedNCtx(backendID, modelName, nCtx)
}

// ApplyCppCtxHeader — резолвит num_ctx через 3-tier resolver и устанавливает
// header X-Cpp-Ctx в r.Header (если Value > 0). cppworker прочитает этот
// header через applyCppCtxHeader() и применит к params.NCtxOverride.
//
// Используется в handler'ах llama.cpp прокси-роутера (handleChat,
// handleGenerate, handleOpenAIChatCompletions) после выбора backend и
// ДО вызова proxyRequestLlamaCpp* (которые используют r.Header для
// прокидывания на upstream).
//
// Важно: этот helper мутирует r.Header, но НЕ модифицирует bodyBuf, чтобы
// при echo-back клиент получил точно свой запрос (num_ctx в body не меняется).
func (p *Proxy) ApplyCppCtxHeader(r *http.Request, modelName string, bodyBuf []byte, backendID string) ResolvedNumCtx {
	resolved := p.ResolveNumCtx(modelName, bodyBuf, backendID)
	if resolved.Value > 0 {
		if r.Header == nil {
			return resolved
		}
		r.Header.Set("X-Cpp-Ctx", strconv.Itoa(resolved.Value))
	}
	return resolved
}

// ValidateProfile — проверяет профиль на корректность перед сохранением.
// Возвращает error если какое-то поле вне допустимых границ.
func ValidateProfile(p types.LlamaCppModelProfile) error {
	if p.SlotPlan != nil {
		if err := slotplan.Validate(p.SlotPlan, slotplan.Limits{MaxSlots: slotplan.MaxEngineSlots}); err != nil {
			return fmt.Errorf("slotPlan: %w", err)
		}
		// R1101: при плане legacy-поля либо пусты, либо выводятся из него;
		// расхождение — явная ошибка, а не тихая подмена.
		if p.ContextLength != 0 && p.ContextLength != p.SlotPlan.TotalCtx {
			return fmt.Errorf("slotPlan: contextLength=%d conflicts with total_ctx=%d", p.ContextLength, p.SlotPlan.TotalCtx)
		}
		if p.Parallel != 0 && p.Parallel != p.SlotPlan.SlotCount() {
			return fmt.Errorf("slotPlan: parallel=%d conflicts with slot count=%d", p.Parallel, p.SlotPlan.SlotCount())
		}
		if p.ContextPerSeq != 0 && p.ContextPerSeq != p.SlotPlan.MaxCtx() {
			return fmt.Errorf("slotPlan: contextPerSeq=%d conflicts with max class ctx=%d", p.ContextPerSeq, p.SlotPlan.MaxCtx())
		}
		if p.Advanced != nil && p.Advanced.KVUnified != nil && !*p.Advanced.KVUnified {
			return fmt.Errorf("slotPlan requires advanced.kv_unified=true")
		}
	}
	if p.ContextLength != 0 {
		if p.ContextLength < 256 || (p.SlotPlan == nil && p.ContextLength > 262144) {
			return fmt.Errorf("contextLength must be in [256, 262144], got %d", p.ContextLength)
		}
	}
	if p.BatchSize != 0 && p.BatchSize < 1 {
		return fmt.Errorf("batchSize must be >= 1, got %d", p.BatchSize)
	}
	// R884: -2 = AUTO (число слоёв считает memfit по свободной памяти). Значение
	// уже обещано UI (поле принимает min=-2) и docs/operations/model-8gb, но
	// валидация его отвергала: оператор не мог выбрать AUTO в профиле и оставался
	// на статическом числе, которое не видит VRAM донора (живой дефект 30/64).
	if p.NumGPULayers < -2 {
		return fmt.Errorf("numGpuLayers must be >= -2 (-2 = auto, -1 = all layers), got %d", p.NumGPULayers)
	}
	// R861: расширенные параметры llama.cpp. Ошибка сохранения профиля лучше,
	// чем профиль, который молча не применится при следующей загрузке: значения
	// уходят в cppworker как есть, а там невалидное значение = отказ загрузки.
	if err := p.Advanced.Validate(); err != nil {
		return fmt.Errorf("advanced: %w", err)
	}
	if err := p.OperatorLoad.Validate(); err != nil {
		return err
	}
	if !types.IsValidPlacementPolicy(p.PlacementPolicy) {
		return fmt.Errorf("placementPolicy must be one of auto, require_full_vram, allow_partial_offload; got %q", p.PlacementPolicy)
	}
	if err := p.RecommendedSampling.Validate(); err != nil {
		return err
	}
	return nil
}

// IsLlamaCppModelLoaded — true если modelName загружена на backend'е (per metrics).
//
// Используется в API endpoint'е POST /api/v1/cppworker/model-profiles/{name}/apply
// для решения, нужно ли делать reload (если модель не загружена — reload не нужен,
// потому что следующий load уже подхватит новый n_ctx из профиля).
//
// Сравнение имени — case-insensitive substring match (как в findModelOnLlamaCppBackend),
// чтобы покрыть случаи "gemma-4-E4B-it-Q4_K_M" vs "gemma-4-e4b-it-q4_k_m.gguf".
//
// Thread-safe: использует RLock на metricsMgr.mu.
func (p *Proxy) IsLlamaCppModelLoaded(backendID, modelName string) bool {
	if p == nil || modelName == "" {
		return false
	}
	if p.metricsMgr == nil {
		return false
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()

	lm, ok := p.metricsMgr.llamaMetrics[backendID]
	if !ok || lm == nil {
		return false
	}
	for _, m := range lm.LoadedModels {
		// R66d: нормализация расширения .gguf/пути/регистра. Раньше было точное
		// сравнение + containsFold в одну сторону, поэтому запрос
		// "Qwen3-Instruct-2507-q4km.gguf" не находил загруженную
		// "Qwen3-Instruct-2507-q4km" (needle длиннее haystack) → apply профиля
		// отвечал «model not currently loaded» и reload пропускался.
		if modelNameMatches(m.Name, modelName) {
			return true
		}
	}
	return false
}

// containsFold — R507 (шаг R7): единственная реализация — pkg/strutil.ContainsFold.
//
// ВАЖНО про перенос: реализация там ПОбАЙТОВАЯ, с понижением регистра только для
// ASCII — ровно как было здесь. Замена на strings.ToLower сменила бы поведение на
// не-ASCII, а рефакторинг поведение не меняет.
var containsFold = strutil.ContainsFold

// LoadedContextForModel — фактический n_ctx загруженного инстанса модели на любом
// llama.cpp-бэкенде (0 = неизвестно/не загружена).
//
// R212: нужен API-слою, чтобы создавать профиль модели «по факту», когда клиент
// (WebUI) прислал неполный набор полей. Ищем по тому же правилу сравнения имён,
// что и IsLlamaCppModelLoaded — иначе .gguf/регистр снова разойдутся.
func (p *Proxy) LoadedContextForModel(modelName string) int {
	if p == nil || modelName == "" || p.metricsMgr == nil {
		return 0
	}
	p.metricsMgr.mu.RLock()
	defer p.metricsMgr.mu.RUnlock()
	for _, lm := range p.metricsMgr.llamaMetrics {
		if lm == nil {
			continue
		}
		for _, m := range lm.LoadedModels {
			if modelNameMatches(m.Name, modelName) && m.ContextLength > 0 {
				return int(m.ContextLength)
			}
		}
	}
	return 0
}
