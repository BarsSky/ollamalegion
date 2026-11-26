// store.go — R774 (2026-11-26): профили обдува в записываемом томе.
//
// Зачем файл, а не config.json: в bundled-развёртывании config.json смонтирован
// только для чтения, а профиль — операторская настройка (как роли бэкендов и
// решения «не использовать»). Путь по умолчанию data/fan-profiles.json (том
// balancer_data), переопределяется LB_FAN_PROFILES_PATH.
package fanctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Store — файл профилей. Активный профиль один: кривая «температура → обороты»
// общая для всех каналов стенда; отдельные кривые на канал — следующий шаг.
type Store struct {
	Path string
}

// NewStore — хранилище с путём по умолчанию.
func NewStore(path string) *Store {
	if path == "" {
		path = "data/fan-profiles.json"
	}
	return &Store{Path: path}
}

// Load — прочитать активный профиль. Пустой/отсутствующий файл даёт профиль по
// умолчанию, а не ошибку: первый запуск не должен требовать файла.
func (s *Store) Load() (Profile, error) {
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultProfile(), nil
		}
		return DefaultProfile(), fmt.Errorf("fanctl: read %s: %w", s.Path, err)
	}
	var p Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		return DefaultProfile(), fmt.Errorf("fanctl: parse %s: %w", s.Path, err)
	}
	if err := Validate(p); err != nil {
		return DefaultProfile(), fmt.Errorf("fanctl: invalid profile in %s: %w", s.Path, err)
	}
	return p, nil
}

// Save — проверить и атомарно записать профиль.
//
// Атомарность (временный файл + переименование) нужна потому, что профиль
// читается фоновым контроллером: половина JSON в момент чтения дала бы
// «profile_invalid» и остановку управления.
func (s *Store) Save(p Profile) error {
	if err := Validate(p); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
		return fmt.Errorf("fanctl: create %s: %w", filepath.Dir(s.Path), err)
	}
	body, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, append(body, '\n'), 0o644); err != nil {
		return fmt.Errorf("fanctl: write %s: %w", tmp, err)
	}
	return os.Rename(tmp, s.Path)
}
