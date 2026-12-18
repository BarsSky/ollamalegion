// model_ownership_persistence.go — R910: персистентность владения моделью.
//
// Записи владения жили только в памяти процесса и терялись при рестарте
// балансера, хотя ChatKey чата — устойчивый идентификатор. Теперь снимок
// хранится рядом с state.json (model-owners.json), загружается на старте и
// пишется атомарно при изменении владельца/reasoning/shape; lease-обновления
// сохраняются с ограничением частоты и на graceful shutdown.
//
// Файл — не второй источник правил: после загрузки запись попадает в тот же
// modelOwners и дальше живёт по обычной логике. Ошибка записи не ломает
// ownership в памяти; она только логируется (как profiles.json на read-only
// томе). При пустом statePath персистенция выключена — это важно для unit-тестов
// и урезанных прокси.
package balancer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"ollama-loadbalancer/internal/fsutil"
	"ollama-loadbalancer/pkg/logger"
)

const (
	modelOwnersFileVersion      = 1
	modelOwnersFileName         = "model-owners.json"
	modelOwnersSaveIntervalR910 = time.Minute
)

// modelOwnersFileFormat — формат /app/data/model-owners.json.
type modelOwnersFileFormat struct {
	Version int                  `json:"version"`
	Owners  []modelOwnershipR910 `json:"owners"`
}

// modelOwnersFileMu сериализует запись файла (claim/touch/shape могут идти
// из нескольких запросов одновременно).
var modelOwnersFileMu sync.Mutex

// modelOwnersFilePath — путь рядом с state.json. Пустой statePath означает
// «персистенция выключена» (unit-тесты/урезанный прокси).
func modelOwnersFilePath(statePath string) string {
	if statePath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(statePath), modelOwnersFileName)
}

// LoadModelOwnershipsFromFile — загрузить сохранённых владельцев. Уже
// существующая в памяти запись приоритетнее файла: это свежие данные текущего
// процесса. Отсутствие файла — не ошибка. Возвращает число добавленных записей.
func (p *Proxy) LoadModelOwnershipsFromFile() (int, error) {
	if p == nil {
		return 0, nil
	}
	path := modelOwnersFilePath(p.statePath)
	if path == "" {
		return 0, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("read model owners file: %w", err)
	}
	var file modelOwnersFileFormat
	if err := json.Unmarshal(data, &file); err != nil {
		return 0, fmt.Errorf("unmarshal model owners file: %w", err)
	}
	if file.Version != modelOwnersFileVersion {
		if logger.Get() != nil {
			logger.Get().Warnw("LoadModelOwnershipsFromFile: unknown version, skipping",
				"path", path, "version", file.Version, "expected", modelOwnersFileVersion)
		}
		return 0, nil
	}

	loaded := 0
	p.modelOwnersMu.Lock()
	if p.modelOwners == nil {
		p.modelOwners = make(map[string]modelOwnershipR910, len(file.Owners))
	}
	for _, rec := range file.Owners {
		if rec.BackendID == "" || rec.Model == "" || rec.ChatKey == "" {
			continue
		}
		key := modelOwnershipKeyR910(rec.BackendID, rec.Model)
		if _, exists := p.modelOwners[key]; exists {
			continue
		}
		p.modelOwners[key] = rec
		loaded++
	}
	p.modelOwnersMu.Unlock()
	if loaded > 0 && logger.Get() != nil {
		logger.Get().Infow("LoadModelOwnershipsFromFile: loaded model owners from disk",
			"path", path, "count", loaded)
	}
	return loaded, nil
}

// SaveModelOwnershipsToFile — атомарно сохранить снимок владения. Пустой
// statePath или пустой прокси — no-op (nil error).
func (p *Proxy) SaveModelOwnershipsToFile() error {
	if p == nil {
		return nil
	}
	path := modelOwnersFilePath(p.statePath)
	if path == "" {
		return nil
	}

	p.modelOwnersMu.RLock()
	owners := make([]modelOwnershipR910, 0, len(p.modelOwners))
	for _, rec := range p.modelOwners {
		owners = append(owners, rec)
	}
	p.modelOwnersMu.RUnlock()
	sort.Slice(owners, func(i, j int) bool {
		if owners[i].BackendID == owners[j].BackendID {
			return owners[i].Model < owners[j].Model
		}
		return owners[i].BackendID < owners[j].BackendID
	})

	file := modelOwnersFileFormat{Version: modelOwnersFileVersion, Owners: owners}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal model owners: %w", err)
	}

	modelOwnersFileMu.Lock()
	defer modelOwnersFileMu.Unlock()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		return fmt.Errorf("write tmp %s: %w", tmpPath, err)
	}
	if err := fsutil.RenameReplace(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, path, err)
	}
	return nil
}

// markModelOwnersChangedR910 — записать снимок после изменения владения.
// force=true — структурное изменение (claim/release/reasoning/shape); false —
// продление lease на обычных запросах, не чаще раза в минуту. Ошибка записи
// логируется и не влияет на in-memory ownership.
func (p *Proxy) markModelOwnersChangedR910(force bool) {
	if p == nil || p.statePath == "" {
		return
	}
	now := time.Now()
	p.modelOwnersPersistMu.Lock()
	if !force && !p.modelOwnersLastPersist.IsZero() &&
		now.Sub(p.modelOwnersLastPersist) < modelOwnersSaveIntervalR910 {
		p.modelOwnersPersistMu.Unlock()
		return
	}
	p.modelOwnersLastPersist = now
	p.modelOwnersPersistMu.Unlock()

	if err := p.SaveModelOwnershipsToFile(); err != nil {
		if logger.Get() != nil {
			logger.Get().Warnw("R910: failed to persist model ownerships",
				"path", modelOwnersFilePath(p.statePath), "error", err)
		}
	}
}
