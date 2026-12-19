// backend_bindings_journal.go — R928: append-only журнал применений связок
// «мастер ↔ доноры».
//
// Формат — JSONL по строке на применение; файл лежит рядом с
// backend-bindings.json. DryRun и отклонённые запросы сюда не пишутся: журнал
// отвечает на вопрос «что и когда действительно применили», а не «что
// проверяли».
package runtimeoverrides

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

var errJournalMultiline = errors.New("backend bindings journal entry must be one JSON line")

const (
	// BackendBindingsJournalFileName — JSONL-журнал применений связок.
	BackendBindingsJournalFileName = "backend-bindings-journal.jsonl"
)

func (s *Store) backendBindingsJournalPath() string {
	return filepath.Join(s.dataDir, DirName, BackendBindingsJournalFileName)
}

// AppendBackendBindingsJournal — дописать одну строку журнала.
// Строка обязана быть компактным JSON без переводов строки: иначе JSONL
// перестанет читаться построчно.
func (s *Store) AppendBackendBindingsJournal(line []byte) error {
	if s == nil || !s.IsEnabled() {
		return nil
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil
	}
	if bytes.ContainsAny(line, "\r\n") {
		return errJournalMultiline
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Join(s.dataDir, DirName), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(s.backendBindingsJournalPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// LoadBackendBindingsJournal — последние limit валидных JSON-записей.
// limit <= 0 — без ограничения. Частичная последняя строка после аварийной
// остановки пропускается: это ожидаемый обрыв append-only файла, а не повод
// ломать всю историю.
func (s *Store) LoadBackendBindingsJournal(limit int) ([]json.RawMessage, error) {
	if s == nil || !s.IsEnabled() {
		return []json.RawMessage{}, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	data, err := os.ReadFile(s.backendBindingsJournalPath())
	if err != nil {
		if os.IsNotExist(err) {
			return []json.RawMessage{}, nil
		}
		return nil, err
	}
	entries := make([]json.RawMessage, 0)
	for _, raw := range bytes.Split(data, []byte("\n")) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 || !json.Valid(line) {
			continue
		}
		entries = append(entries, append(json.RawMessage(nil), line...))
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}
