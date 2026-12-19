package contextopt

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// FileName — файл конфигурации рядом со state.json (writable-том балансера).
// Пустой statePath означает «только память» (unit-тесты/лёгкие сборки).
const FileName = "context-optimizer.json"

const maxAuditEntries = 50

// AuditEntry — запись аудита изменения параметров. Текст переписки не
// записывается: только имя поля и старые/новые значения настроек.
type AuditEntry struct {
	Time    time.Time     `json:"time"`
	Actor   string        `json:"actor"`
	Action  string        `json:"action"` // update | reset
	Changes []FieldChange `json:"changes,omitempty"`
}

// Snapshot — ответ API/диагностики. Не содержит содержимого запросов.
type Snapshot struct {
	Config    Config       `json:"config"`
	Defaults  Config       `json:"defaults"`
	Mode      Mode         `json:"mode"`
	Active    bool         `json:"active"`
	Stage     string       `json:"stage"`
	Warnings  []string     `json:"warnings"`
	Audit     []AuditEntry `json:"audit"`
	Persisted bool         `json:"persisted"`
	Sessions  int          `json:"sessions"`
	Runtime   RuntimeStats `json:"runtime"`
}

// Store — потокобезопасная конфигурация с атомарным персистом и аудитом.
type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
	// defaults фиксируются на момент Init, чтобы Reset возвращал к исходным
	// значениям, а не к тому, что администратор успел сохранить.
	defaults Config
	audit    []AuditEntry
	now      func() time.Time

	// sessions — только память процесса, без записи на диск. TTL/LRU
	// применяются при каждом обращении; см. sessions.go.
	sessions map[string]*sessionEntry

	// C3: клиенты, которые сами сжимают историю. В auto для них оптимизатор
	// молчит; запись живёт в памяти и истекает по TTLSec.
	selfCompactionClients map[string]clientCompactionState

	// saveHook для тестов (атомарная запись) не нужен; path="" уже отключает
	// персист.
}

var (
	globalMu sync.RWMutex
	global   *Store
)

// Init создаёт глобальный Store и поднимает JSON-файл, если path задан.
// Битый/отсутствующий файл не фатален: работаем на дефолтах и пишем warn.
// mode=off по умолчанию.
func Init(path string) *Store {
	s := newStore(path)
	globalMu.Lock()
	global = s
	globalMu.Unlock()
	if path != "" {
		logger.Get().Infow("contextopt: initialised",
			"path", path, "mode", s.cfg.Mode, "active", s.cfg.Mode != ModeOff)
	} else {
		logger.Get().Infow("contextopt: initialised in-memory", "mode", s.cfg.Mode)
	}
	return s
}

// Default возвращает глобальный Store (nil, если Init не вызывался).
func Default() *Store {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return global
}

// SetGlobalForTests подменяет глобальный Store и возвращает функцию
// восстановления. Только для тестов; в рабочем коде используйте Init.
func SetGlobalForTests(s *Store) func() {
	globalMu.Lock()
	old := global
	global = s
	globalMu.Unlock()
	return func() {
		globalMu.Lock()
		global = old
		globalMu.Unlock()
	}
}

func newStore(path string) *Store {
	def := Defaults()
	s := &Store{
		path:     path,
		cfg:      def.Clone(),
		defaults: def.Clone(),
		now:      time.Now,
		sessions: make(map[string]*sessionEntry),
	}
	s.load()
	if err := s.validateAndNormalize(); err != nil {
		logger.Get().Warnw("contextopt: stored config invalid, using defaults", "error", err)
		s.cfg = s.defaults.Clone()
	}
	return s
}

// Current возвращает копию действующей конфигурации.
func (s *Store) Current() Config {
	if s == nil {
		return Defaults()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Clone()
}

// Snapshot — конфигурация, предупреждения и последние записи аудита.
func (s *Store) Snapshot() Snapshot {
	if s == nil {
		def := Defaults()
		return Snapshot{
			Config:    def,
			Defaults:  def,
			Mode:      def.Mode,
			Stage:     "C3",
			Warnings:  def.Warnings(),
			Audit:     []AuditEntry{},
			Persisted: false,
			Sessions:  0,
			Runtime:   RuntimeSnapshot(),
		}
	}
	s.mu.RLock()
	cfg := s.cfg.Clone()
	audit := append([]AuditEntry(nil), s.audit...)
	path := s.path
	s.mu.RUnlock()
	snap := Snapshot{
		Config:    cfg,
		Defaults:  s.defaults.Clone(),
		Mode:      cfg.Mode,
		Active:    cfg.Mode != ModeOff,
		Stage:     "C3",
		Warnings:  cfg.Warnings(),
		Audit:     audit,
		Persisted: strings.TrimSpace(path) != "",
		Sessions:  s.SessionCount(),
		Runtime:   RuntimeSnapshot(),
	}
	snap.Warnings = append(snap.Warnings, s.selfCompactionWarnings()...)
	return snap
}

// Update применяет полную конфигурацию, валидирует её, сохраняет и пишет
// запись аудита. При ошибке сохранения действующее значение НЕ меняется.
func (s *Store) Update(cfg Config, actor string) (Snapshot, error) {
	if s == nil {
		return Snapshot{}, errors.New("contextopt: store is not initialised")
	}
	cfg = cfg.Clone()
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return Snapshot{}, err
	}
	s.mu.Lock()
	old := s.cfg.Clone()
	changes := ChangesTo(old, cfg)
	if len(changes) == 0 {
		s.mu.Unlock()
		return s.Snapshot(), nil
	}
	s.cfg = cfg
	if err := s.persistLocked(); err != nil {
		s.cfg = old
		s.mu.Unlock()
		return Snapshot{}, fmt.Errorf("contextopt: persist failed: %w", err)
	}
	s.appendAuditLocked(AuditEntry{
		Time:    s.now(),
		Actor:   auditActor(actor),
		Action:  "update",
		Changes: changes,
	})
	s.mu.Unlock()
	logger.Get().Infow("contextopt: config updated",
		"actor", auditActor(actor), "mode", cfg.Mode, "changes", len(changes))
	return s.Snapshot(), nil
}

// Reset возвращает конфигурацию к дефолтам (аналог safety switch).
func (s *Store) Reset(actor string) (Snapshot, error) {
	if s == nil {
		return Snapshot{}, errors.New("contextopt: store is not initialised")
	}
	s.mu.Lock()
	old := s.cfg.Clone()
	s.cfg = s.defaults.Clone()
	if err := s.persistLocked(); err != nil {
		s.cfg = old
		s.mu.Unlock()
		return Snapshot{}, fmt.Errorf("contextopt: persist failed: %w", err)
	}
	s.appendAuditLocked(AuditEntry{
		Time:    s.now(),
		Actor:   auditActor(actor),
		Action:  "reset",
		Changes: ChangesTo(old, s.defaults),
	})
	s.selfCompactionClients = nil
	s.mu.Unlock()
	logger.Get().Infow("contextopt: config reset", "actor", auditActor(actor))
	return s.Snapshot(), nil
}

func auditActor(actor string) string {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return "unknown"
	}
	return actor
}

func (s *Store) appendAuditLocked(e AuditEntry) {
	s.audit = append(s.audit, e)
	if len(s.audit) > maxAuditEntries {
		s.audit = s.audit[len(s.audit)-maxAuditEntries:]
	}
}

// validateAndNormalize — проверка загруженного файла. Отдельный метод, чтобы
// не логировать ошибку Validate как «ошибку запроса».
func (s *Store) validateAndNormalize() error {
	s.cfg.Normalize()
	return s.cfg.Validate()
}

func (s *Store) load() {
	if s == nil || strings.TrimSpace(s.path) == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		logger.Get().Warnw("contextopt: read config failed", "path", s.path, "error", err)
		return
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		logger.Get().Warnw("contextopt: parse config failed", "path", s.path, "error", err)
		return
	}
	s.cfg = cfg.Clone()
}

func (s *Store) persistLocked() error {
	if strings.TrimSpace(s.path) == "" {
		return nil
	}
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if dir := filepath.Dir(s.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

