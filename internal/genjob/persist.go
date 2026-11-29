package genjob

// persist.go — R805 (2026-11-29): история заданий переживает перезапуск воркера.
//
// ЖИВОЙ ФАКТ. Прогон v4 шёл 2.5 часа; машина зависла, Docker перезапустился — и
// страница «Обучение» в WebUI показала пустой список: задание отдавало 404, хотя
// адаптер, лог и progress.jsonl лежали на томе. Оператор не мог ни увидеть, что
// было, ни забрать артефакт.
//
// ЧТО ДЕЛАЕМ. Хранилище по желанию персистится в ОДИН файл (у тренера —
// <runs>/jobs.json). Пишем на переходах состояния (создание, старт, финиш,
// отмена, чистка), а не на каждом шаге прогресса: у прогона 7592 шага, и файл на
// каждый шаг — это тысячи записей на диск ради числа, которое и так
// восстанавливается из progress.jsonl.
//
// ПОЧЕМУ ОТДЕЛЬНЫЙ ФОРМАТ. У Artifact поле Path помечено `json:"-"` — путь на
// хосте не должен уезжать клиенту (утечка в клиентские логи). Поэтому артефакты
// в файле хранятся парой «публичные поля + карта путей»: клиент по-прежнему
// видит только имя/формат/размер, а после перезапуска ссылки на артефакты
// остаются рабочими.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// persistedJob — задание в файле истории: публичные поля + пути артефактов.
type persistedJob struct {
	Job
	ArtifactPaths map[string]string `json:"artifactPaths,omitempty"`
}

// persistedStore — формат файла: порядок важен (свежие первыми).
type persistedStore struct {
	Version int            `json:"version"`
	Jobs    []persistedJob `json:"jobs"`
}

// AttachPersistence — включить историю на файле path и загрузить то, что было.
//
// Уже запущенные задания после рестарта НЕ продолжаются (прогон живёт в процессе
// python): они помечаются failed с честным текстом причины — иначе задание
// навсегда осталось бы в состоянии running и не давало принять новое
// (limit считает активные).
func (s *Store) AttachPersistence(path string) error {
	if s == nil || path == "" {
		return nil
	}
	s.mu.Lock()
	s.persistPath = path
	loaded, err := loadPersisted(path)
	if err == nil {
		now := time.Now()
		for _, pj := range loaded.Jobs {
			j := pj.Job
			if j.State == StateQueued || j.State == StateRunning {
				j.State = StateFailed
				j.Stage = "failed"
				j.Error = "воркер был перезапущен во время прогона — задание не завершено (R805)"
				j.FinishedAt = &now
			}
			if len(pj.ArtifactPaths) > 0 {
				for i := range j.Artifacts {
					if p, ok := pj.ArtifactPaths[j.Artifacts[i].Name]; ok {
						j.Artifacts[i].Path = p
					}
				}
			}
			if _, exists := s.jobs[j.ID]; exists {
				continue
			}
			cp := j
			s.jobs[cp.ID] = &cp
			s.order = append(s.order, cp.ID)
		}
	}
	s.persistLocked()
	s.mu.Unlock()
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// loadPersisted — прочитать файл истории. Отсутствие файла — не ошибка.
func loadPersisted(path string) (persistedStore, error) {
	var out persistedStore
	raw, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	if len(raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return persistedStore{}, err
	}
	return out, nil
}

// persistLocked — записать состояние истории. Вызывается с уже взятым s.mu.
//
// Ошибка записи НЕ валит задание: очередь важнее истории, поэтому только warn.
// Пишем через временный файл и переименование — иначе обрыв посреди записи
// оставит битый JSON, и история потеряется целиком.
func (s *Store) persistLocked() {
	if s.persistPath == "" {
		return
	}
	snap := persistedStore{Version: 1, Jobs: make([]persistedJob, 0, len(s.order))}
	// Свежие первыми — тот же порядок, что отдаёт List().
	for i := len(s.order) - 1; i >= 0; i-- {
		j, ok := s.jobs[s.order[i]]
		if !ok {
			continue
		}
		pj := persistedJob{Job: j.clone()}
		if len(j.Artifacts) > 0 {
			paths := make(map[string]string, len(j.Artifacts))
			for _, a := range j.Artifacts {
				if a.Path != "" {
					paths[a.Name] = a.Path
				}
			}
			if len(paths) > 0 {
				pj.ArtifactPaths = paths
			}
		}
		snap.Jobs = append(snap.Jobs, pj)
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		logger.Get().Warnw("genjob: история заданий не сериализуется", "error", err.Error())
		return
	}
	tmp := s.persistPath + ".tmp"
	if err := os.MkdirAll(filepath.Dir(s.persistPath), 0o755); err != nil {
		logger.Get().Warnw("genjob: каталог истории не создан", "path", s.persistPath, "error", err.Error())
		return
	}
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		logger.Get().Warnw("genjob: история заданий не записана", "path", tmp, "error", err.Error())
		return
	}
	if err := os.Rename(tmp, s.persistPath); err != nil {
		logger.Get().Warnw("genjob: история заданий не заменена", "path", s.persistPath, "error", err.Error())
	}
}
