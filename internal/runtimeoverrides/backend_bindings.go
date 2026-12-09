// backend_bindings.go — R862 (2026-12-07): персист ЯВНОЙ связки
// «мастер → доноры» (решение оператора из WebUI).
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ФАЙЛ, А НЕ ПОЛЕ В backend-roles.json. Роли — плоская карта
// «бэкенд → роль», её читают и пишут несколько путей (смена роли, пакетное
// применение, возврат роли в записи). Связка — другая сущность: мастер →
// список доноров, и менять её точечно (одного мастера) проще отдельным файлом,
// не переписывая роли целиком. Плюс так проще откатить эксперимент: удалил
// backend-bindings.json — вернулось прежнее поведение «состав из ролей».
//
// Формат: {"<masterBackendID>": ["<donorBackendID>", ...]}.
// Пустой список у мастера — осознанное «доноров нет», и это отличается от
// отсутствия ключа (см. правила в internal/balancer/rpc_bindings.go).
package runtimeoverrides

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// BackendBindingsFileName — файл связок мастер↔донор.
	BackendBindingsFileName = "backend-bindings.json"
)

// backendBindingsPath — полный путь к файлу связок.
func (s *Store) backendBindingsPath() string {
	return filepath.Join(s.dataDir, DirName, BackendBindingsFileName)
}

// LoadBackendBindings — связки из sidecar-файла.
//
// Контракт как у LoadBackendRoles:
//   - (bindings, true, nil)  — файл есть и разобран (возможно, пустая карта);
//   - (nil, false, nil)      — файла нет (связки не задавались);
//   - (nil, false, err)      — ошибка ввода-вывода / парсинга.
//
// Значения нормализуются при чтении: файл мог быть отредактирован руками, и
// «пустой ID» или дубль донора не должны доезжать до раскладки.
func (s *Store) LoadBackendBindings() (map[string][]string, bool, error) {
	if s == nil || !s.IsEnabled() {
		return nil, false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	data, err := os.ReadFile(s.backendBindingsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	raw := map[string][]string{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, err
	}
	return normalizeBindingsR862(raw), true, nil
}

// SaveBackendBindings — записать связки (атомарно: tmp + rename).
func (s *Store) SaveBackendBindings(bindings map[string][]string) error {
	if s == nil || !s.IsEnabled() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(filepath.Join(s.dataDir, DirName), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(normalizeBindingsR862(bindings), "", "  ")
	if err != nil {
		return err
	}
	path := s.backendBindingsPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// normalizeBindingsR862 — trim, удаление пустых/дублей/самопривязки, сортировка.
func normalizeBindingsR862(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for master, donors := range in {
		m := strings.TrimSpace(master)
		if m == "" {
			continue
		}
		seen := map[string]bool{}
		list := make([]string, 0, len(donors))
		for _, d := range donors {
			id := strings.TrimSpace(d)
			if id == "" || id == m || seen[id] {
				continue
			}
			seen[id] = true
			list = append(list, id)
		}
		sort.Strings(list)
		out[m] = list
	}
	return out
}
