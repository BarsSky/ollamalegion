package balancer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// SaveState - сохранение текущего состояния backends в state.json
func (p *Proxy) SaveState() error {
	p.mu.RLock()
	backends := make([]types.Backend, 0, len(p.backends))
	// R493 (2026-11-13): копию записи берём под ЕЁ замком.
	//
	// ЖИВОЙ ФАКТ (поймал -race в CI на коммите с golden-контрактом): фоновая
	// запись состояния читала `*state.Backend` без state.mu, а поллер в это же
	// время обновлял идентичность воркера (12i) — DATA RACE на полях бэкенда,
	// которые обновляются и обработчиками статуса. Гонка была и раньше (любой
	// Path обновления статуса её давал), просто до появления постоянного
	// фонового писателя окно не попадалось.
	//
	// Порядок замков тот же, что везде в балансере: сначала p.mu, потом state.mu.
	for _, state := range p.backends {
		if state == nil || state.Backend == nil {
			continue
		}
		state.mu.Lock()
		backends = append(backends, *state.Backend)
		state.mu.Unlock()
	}
	p.mu.RUnlock()

	state := types.StateFile{
		Version:  types.StateVersion,
		Updated:  time.Now().UTC(),
		Backends: backends,
	}

	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal state: %w", err)
	}

	dir := filepath.Dir(p.statePath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create state directory: %w", err)
		}
	}

	if err := os.WriteFile(p.statePath, data, 0644); err != nil {
		return fmt.Errorf("failed to write state file: %w", err)
	}

	logger.Get().Infow("state saved", "path", p.statePath, "backends", len(backends))
	return nil
}

// LoadState - загрузка состояния из state.json (merge поверх текущих backends)
func (p *Proxy) LoadState() error {
	data, err := os.ReadFile(p.statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("state file does not exist")
		}
		return fmt.Errorf("failed to read state file: %w", err)
	}

	var state types.StateFile
	if err := json.Unmarshal(data, &state); err != nil {
		return fmt.Errorf("failed to parse state file: %w", err)
	}

	if state.Version != types.StateVersion {
		logger.Get().Warnw("state version mismatch", "got", state.Version, "expected", types.StateVersion)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	stateBackendMap := make(map[string]types.Backend)
	for _, b := range state.Backends {
		stateBackendMap[b.ID] = b
	}

	for i := range p.config.Backends {
		if saved, ok := stateBackendMap[p.config.Backends[i].ID]; ok {
			p.config.Backends[i].Status = saved.Status
			p.config.Backends[i].LastHealthCheck = saved.LastHealthCheck
			p.config.Backends[i].ConsecutiveFailures = saved.ConsecutiveFailures
			p.config.Backends[i].ActiveRequests = saved.ActiveRequests
			p.config.Backends[i].HasAgent = saved.HasAgent
			p.config.Backends[i].LastAgentContact = saved.LastAgentContact
			// R91 (2026-10-09): якорь «запись молчит без агента» переживает
			// рестарт — иначе уборка призрачных записей начинала бы отсчёт
			// заново после каждого перезапуска балансера (см.
			// ghost_backend_reaper.go).
			p.config.Backends[i].AgentSilentSince = cloneTimePtr(saved.AgentSilentSince)
			p.config.Backends[i].RuntimeRequestTimeout = saved.RuntimeRequestTimeout
			// R71 (2026-09-24): восстанавливаем runtime-лимиты и признак
			// «вместимость от ноды». До этого LoadState переносил из state.json
			// только статус/метрики, а runtimeMaxConcurrentRequests и
			// RuntimeCapacityFromNode терялись: после перезапуска балансера
			// операторский лимит исчезал, признак сбрасывался, и «эхо» агента
			// снова перекрывало реальный n_parallel узла.
			p.config.Backends[i].RuntimeMaxModels = saved.RuntimeMaxModels
			p.config.Backends[i].RuntimeMaxConcurrentRequests = saved.RuntimeMaxConcurrentRequests
			p.config.Backends[i].RuntimeCapacityFromNode = saved.RuntimeCapacityFromNode
			// R121 (2026-10-15): заявка УЗЛА о вместимости переживает перезапуск.
			//
			// Без этой строки живой дефект: агент заявил 1, но значение жило в
			// MaxConcurrentReqs — поле КОНФИГА, которое при следующем старте снова
			// читается из config.json (там 2). Агент заново не регистрируется (он
			// регистрируется только при своём старте), поэтому /api/v1/backends
			// отдавал 2, и heartbeat нёс узлу 2 — admission-очередь пускала два
			// запроса на узел, который сериализует llama_decode.
			p.config.Backends[i].NodeClaimedCapacity = saved.NodeClaimedCapacity
			// R501 / аудит C-1: возраст заявки узла переживает перезапуск. Без
			// этой строки после рестарта отметка терялась бы, и заявка снова
			// считалась бы свежей бесконечно.
			p.config.Backends[i].NodeClaimedAt = cloneTimePtr(saved.NodeClaimedAt)
			// Round 13 (2026-07-10): restore AgentID — нужен для dedup migration
			// (canonical = hasAgent && agentId!=""). Без этого LoadState
			// восстанавливал hasAgent=true, но терял agentId → миграция
			// не находила canonical и оставляла оба бэкенда.
			p.config.Backends[i].AgentID = saved.AgentID
			// R-MultiHost (2026-10-07): узел-владелец записи тоже переживает
			// перезапуск балансера — иначе после рестарта защита от захвата
			// записи второй машиной исчезает, и её метрики снова начинают
			// подменять метрики первой (наблюдалось на живой паре).
			// Пустое значение из файла НЕ затирает уже известный узел: запись
			// могла быть создана сборкой без этого поля.
			if saved.NodeAddr != "" {
				p.config.Backends[i].NodeAddr = saved.NodeAddr
			}

			// R351 (2026-10-31): АДРЕС, ПОРТЫ и ИМЯ — операторские правки, и они
			// обязаны переживать рестарт балансера.
			//
			// ЖИВОЙ ДЕФЕКТ (двухузловой стенд). Оператор исправил host донора через
			// PUT /api/v1/backends/{id} (192.168.13.34 → 100.64.0.7). В памяти запись
			// обновилась и попала в state.json, но config.json (в bundled-развёртывании
			// read-only, со старым адресом) при старте остаётся источником истины, а
			// LoadState переносит поля ПО СПИСКУ — host и портов в нём не было. После
			// пересоздания контейнера балансер поднял мёртвый адрес: health дал провал,
			// раскладка ушла в пустоту, загрузка молча шла локально. Снаружи это
			// «донор доступен, а раскладка не поднимается».
			//
			// Переносим ровно то, что оператор задаёт руками и что НЕ приходит от узла
			// при heartbeat: имя, адрес, порты. Пустое/нулевое значение в state.json не
			// затирает config (запись могла быть создана старой сборкой без этих полей).
			if v := strings.TrimSpace(saved.Name); v != "" {
				p.config.Backends[i].Name = v
			}
			if v := strings.TrimSpace(saved.Host); v != "" {
				p.config.Backends[i].Host = v
			}
			if saved.OllamaPort > 0 {
				p.config.Backends[i].OllamaPort = saved.OllamaPort
			}
			if saved.CppWorkerPort > 0 {
				p.config.Backends[i].CppWorkerPort = saved.CppWorkerPort
			}
			if saved.AgentPort > 0 {
				p.config.Backends[i].AgentPort = saved.AgentPort
			}
			if saved.ImagePort > 0 {
				p.config.Backends[i].ImagePort = saved.ImagePort
			}
			// R-Media/R853: собственные порты воркеров — такие же операторские
			// правки. Без этих строк «нестандартный порт» (например, второй
			// mediaworker на 19096 или тренажёр на 19097) терялся при рестарте
			// балансера и запись начинала звать дефолтный порт чужого сервиса.
			if saved.MediaPort > 0 {
				p.config.Backends[i].MediaPort = saved.MediaPort
			}
			if saved.TrainerPort > 0 {
				p.config.Backends[i].TrainerPort = saved.TrainerPort
			}
			// R903: unimatePort — такая же операторская правка.
			if saved.UnimatePort > 0 {
				p.config.Backends[i].UnimatePort = saved.UnimatePort
			}

			// R250 (2026-10-28): флаг «не использовать бэкенд» — решение оператора.
			// LoadState переносит поля ПО СПИСКУ, поэтому без этих строк флаг
			// терялся бы при каждом рестарте балансера (config.json в bundled-
			// развёртывании read-only и флага не содержит). Причина и момент — часть
			// решения: в панели должно остаться «выключен тогда-то, потому что…».
			p.config.Backends[i].Disabled = saved.Disabled
			p.config.Backends[i].DisabledReason = saved.DisabledReason
			p.config.Backends[i].DisabledAt = cloneTimePtr(saved.DisabledAt)

			if bs, exists := p.backends[p.config.Backends[i].ID]; exists {
				bs.Backend = &p.config.Backends[i]
			}
		}
	}

	for _, saved := range state.Backends {
		if _, exists := p.backends[saved.ID]; !exists {
			backend := saved
			p.backends[backend.ID] = &BackendState{
				Backend:         &backend,
				ActiveReqs:      0,
				LastUsed:        time.Time{},
				WarmingUpModels: make(map[string]*types.WarmupState),
			}
			p.config.Backends = append(p.config.Backends, backend)
		}
	}

	// Round 13 (2026-07-10): migration — drop orphan legacy "agent-only" backends
	// (created by old /agents/register when cppworker had its own backend).
	// Canonical = backend with hasAgent=true AND agentId!="" (set via AttachAgentToBackend).
	// Legacy = backend with hasAgent=true BUT agentId=="" (created by old agent handler).
	// If both exist for same (host, cppWorkerPort) → drop legacy, keep canonical.
	type bmKey struct {
		host string
		port int
	}
	canonicalByKey := make(map[bmKey]string)
	legacyIDs := make([]string, 0)
	for id, state := range p.backends {
		b := state.Backend
		if b.Type != types.BackendTypeLlamaCpp || b.CppWorkerPort == 0 {
			continue
		}
		k := bmKey{host: b.Host, port: b.CppWorkerPort}
		if b.AgentID != "" {
			// Real attach — this is canonical
			canonicalByKey[k] = id
		}
	}
	for id, state := range p.backends {
		b := state.Backend
		if b.Type != types.BackendTypeLlamaCpp || b.CppWorkerPort == 0 {
			continue
		}
		k := bmKey{host: b.Host, port: b.CppWorkerPort}
		if b.AgentID == "" && canonicalByKey[k] != "" && canonicalByKey[k] != id {
			legacyIDs = append(legacyIDs, id)
		}
	}
	if len(legacyIDs) > 0 {
		logger.Get().Infow("LoadState: dropping legacy orphan backends (Round 13 migration)",
			"count", len(legacyIDs), "ids", legacyIDs)
		for _, id := range legacyIDs {
			delete(p.backends, id)
			// Также удаляем из p.config.Backends
			for i, b := range p.config.Backends {
				if b.ID == id {
					p.config.Backends = append(p.config.Backends[:i], p.config.Backends[i+1:]...)
					break
				}
			}
		}
		// Сохраняем state.json сразу чтобы миграция применилась при следующем рестарте
		go func() {
			time.Sleep(1 * time.Second)
			if err := p.SaveState(); err != nil {
				logger.Get().Warnw("LoadState: failed to save migrated state", "error", err)
			}
		}()
	}

	logger.Get().Infow("state loaded", "path", p.statePath, "backends", len(state.Backends))

	// R71 (2026-09-24): самоисцеление вместимости.
	//
	// Признак «вместимость от ноды» появился в R70 и до R71 не сериализовался,
	// поэтому state.json мог содержать «эхо» агента: у cppworker с n_parallel=1
	// (MaxConcurrentReqs=1) стояло runtimeMaxConcurrentRequests=4, из-за чего
	// admission-очередь пускала 4 запроса на узел, обслуживающий 1.
	// Для llama_cpp runtime-значение больше n_parallel смысла не имеет —
	// приводим его к вместимости ноды и помечаем владельца. Значение МЕНЬШЕ
	// n_parallel не трогаем: это осознанный лимит оператора (троттлинг).
	//
	// R501 / аудит C-1: здесь же — «пометка возраста» заявки узла. Время записи
	// state.json (state.Updated) — момент, когда заявка была известна точно:
	// она лежала в файле на тот момент. Возраст отсчитывается от него, поэтому
	// заявка из старого файла не живёт «вечно свежей».
	claimConfirmedAt := state.Updated.UTC()
	if claimConfirmedAt.IsZero() {
		claimConfirmedAt = time.Now().UTC()
	}
	for _, bs := range p.backends {
		if bs == nil || bs.Backend == nil {
			continue
		}
		if bs.Backend.NodeClaimedCapacity > 0 &&
			(bs.Backend.NodeClaimedAt == nil || bs.Backend.NodeClaimedAt.Before(claimConfirmedAt)) {
			t := claimConfirmedAt
			bs.Backend.NodeClaimedAt = &t
		}
		reconcileNodeCapacity(bs.Backend)
	}

	// R91 (2026-10-09): якорь «молчания» для уборки призрачных записей
	// (ghost_backend_reaper.go). У записи, чей агент ни разу не выходил на связь
	// (lastAgentContact = 0001-01-01), нет собственной отметки времени, поэтому
	// началом молчания считаем момент записи state.json: каждая запись в файле
	// существовала на тот момент, значит молчит не меньше. Якорь сразу уезжает в
	// саму запись (и в следующий state.json), поэтому дальнейшие рестарты его не
	// сбрасывают — в отличие от времени записи файла, которое graceful shutdown
	// обновляет на каждом перезапуске.
	seedAt := state.Updated
	if seedAt.IsZero() {
		seedAt = time.Now().UTC()
	}
	seedAt = seedAt.UTC()
	// Заполняем всем записям без контакта с агентом: поле безвредно для записей
	// оператора (они не кандидаты на уборку — нет метки auto-registered), зато
	// фильтровать здесь не нужно. Пишем в runtime-запись (p.backends): именно её
	// сериализует SaveState, и её читает уборщик.
	for _, bs := range p.backends {
		if bs == nil || bs.Backend == nil {
			continue
		}
		bs.mu.Lock()
		if bs.Backend.LastAgentContact.IsZero() && bs.Backend.AgentSilentSince == nil {
			t := seedAt
			bs.Backend.AgentSilentSince = &t
		}
		bs.mu.Unlock()
	}

	return nil
}

// cloneTimePtr — копия *time.Time: запись бэкенда не должна делить указатель
// со снимком из state.json (иначе правка якоря «молчания» меняла бы и файл-снимок).
func cloneTimePtr(src *time.Time) *time.Time {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

// reconcileNodeCapacity — R71: привести runtime-вместимость к реальной
// вместимости узла, если она её превышает (см. вызов в LoadState).
//
// R501 / аудит C-6: признак «вместимость от ноды» больше НЕ ставится по одному
// равенству runtimeMax == статике. Раньше это объявляло операторский лимит
// (PUT /limits со значением, совпавшим со статикой) «значением ноды», после чего
// заявка узла его перетирала — то есть решение человека молча отменялось
// перерегистрацией агента. Теперь признак ставится только при доказательстве:
//   - значение уже было помечено как «от ноды» в state.json (R71: признак
//     переживает перезапуск балансера), либо
//   - мы только что САМИ привели к статике устаревшее «эхо» агента (значение
//     было выше статики — это не операторский лимит, а именно эхо), либо
//   - значение совпадает с сохранённой заявкой узла NodeClaimedCapacity.
func reconcileNodeCapacity(backend *types.Backend) {
	if backend == nil || backend.Type != types.BackendTypeLlamaCpp || backend.MaxConcurrentReqs <= 0 {
		return
	}
	clampedLegacyEcho := false
	if backend.RuntimeMaxConcurrentRequests > backend.MaxConcurrentReqs {
		logger.Get().Infow(i18n.T("balancer.state.runtime_capacity_clamped_info"),
			"backend", backend.ID,
			"runtime_max_concurrent_requests", backend.RuntimeMaxConcurrentRequests,
			"max_concurrent_requests", backend.MaxConcurrentReqs)
		backend.RuntimeMaxConcurrentRequests = backend.MaxConcurrentReqs
		clampedLegacyEcho = true
	}
	if clampedLegacyEcho || backend.RuntimeCapacityFromNode ||
		(backend.NodeClaimedCapacity > 0 && backend.RuntimeMaxConcurrentRequests == backend.NodeClaimedCapacity) {
		backend.RuntimeCapacityFromNode = true
	}
}

// scheduleSave - debounced autosave через 5 секунд
func (p *Proxy) scheduleSave() {
	p.saveMu.Lock()
	defer p.saveMu.Unlock()

	if p.saveTimer != nil {
		p.saveTimer.Stop()
	}

	p.saveTimer = time.AfterFunc(5*time.Second, func() {
		if err := p.SaveState(); err != nil {
			logger.Get().Errorw("autosave error", "error", err)
		}
	})
}

// FlushState - немедленное сохранение состояния (для graceful shutdown)
func (p *Proxy) FlushState() error {
	p.saveMu.Lock()
	if p.saveTimer != nil {
		p.saveTimer.Stop()
		p.saveTimer = nil
	}
	p.saveMu.Unlock()

	return p.SaveState()
}
