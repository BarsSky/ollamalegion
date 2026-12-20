// Package studio2d — серверное хранение проектов 2D-студии.
//
// R1015 (2026-12-20): первый серверный срез по согласованному объёму
// (studio2dworker + проекты/очередь/экспорт). Здесь только проекты: клиентский
// .studio2d.json сохраняется как есть, а рядом лежит небольшая мета-карточка,
// чтобы список не читал многомегабайтные data URL.
package studio2d

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// ProjectFormat/Version — формат клиентского проекта .studio2d.json.
	ProjectFormat  = "studio2d-project"
	ProjectVersion = 1

	DefaultMaxProjectBytes = 64 << 20
	DefaultMaxProjects     = 500
	maxProjectNameRunes    = 200
)

var (
	// ErrNotFound — проекта с таким id нет.
	ErrNotFound = errors.New("studio2d: project not found")
	// ErrInvalid — тело не является корректным проектом.
	ErrInvalid = errors.New("studio2d: invalid project")
	// ErrTooLarge — проект больше лимита.
	ErrTooLarge = errors.New("studio2d: project too large")
	// ErrLimit — достигнут лимит числа проектов.
	ErrLimit = errors.New("studio2d: project limit reached")
)

// Meta — карточка проекта для списка (без тяжёлых data URL).
type Meta struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	SizeBytes   int64     `json:"sizeBytes"`
	SheetWidth  int       `json:"sheetWidth"`
	SheetHeight int       `json:"sheetHeight"`
	HasAudio    bool      `json:"hasAudio"`
	HasAudio2   bool      `json:"hasAudio2"`
}

// Record — метаданные + исходный JSON проекта.
type Record struct {
	Meta
	Project json.RawMessage `json:"project"`
}

// Options — лимиты и часы (часы подменяются тестами).
type Options struct {
	MaxProjectBytes int
	MaxProjects     int
	Now             func() time.Time
}

// Store — файловое хранилище проектов: <dir>/projects/<id>.json и
// <dir>/meta/<id>.json. Пути строятся только сервером.
type Store struct {
	mu          sync.RWMutex
	dir         string
	maxBytes    int
	maxProjects int
	now         func() time.Time
}

// NewStore открывает/создаёт каталог хранилища.
func NewStore(dir string, opts Options) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("%w: empty data dir", ErrInvalid)
	}
	if opts.MaxProjectBytes <= 0 {
		opts.MaxProjectBytes = DefaultMaxProjectBytes
	}
	if opts.MaxProjects <= 0 {
		opts.MaxProjects = DefaultMaxProjects
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	for _, sub := range []string{"projects", "meta"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return nil, err
		}
	}
	return &Store{
		dir: dir, maxBytes: opts.MaxProjectBytes, maxProjects: opts.MaxProjects, now: opts.Now,
	}, nil
}

// MaxProjectBytes — лимит тела проекта (для HTTP-слоя).
func (s *Store) MaxProjectBytes() int {
	if s == nil {
		return 0
	}
	return s.maxBytes
}

// MaxProjects — лимит числа проектов.
func (s *Store) MaxProjects() int {
	if s == nil {
		return 0
	}
	return s.maxProjects
}

// Dir — корень хранилища (для диагностики и capabilities).
func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

type projectHeader struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
	Name    string `json:"name"`
	Sheet   struct {
		Name    string  `json:"name"`
		DataURL string  `json:"dataUrl"`
		Width   float64 `json:"width"`
		Height  float64 `json:"height"`
	} `json:"sheet"`
	Audio  json.RawMessage `json:"audio"`
	Audio2 json.RawMessage `json:"audio2"`
}

func parseProjectMeta(data []byte) (name string, width, height int, hasAudio, hasAudio2 bool, err error) {
	var h projectHeader
	if err := json.Unmarshal(data, &h); err != nil {
		return "", 0, 0, false, false, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if h.Format != ProjectFormat || h.Version != ProjectVersion {
		return "", 0, 0, false, false, fmt.Errorf("%w: expected %s v%d", ErrInvalid, ProjectFormat, ProjectVersion)
	}
	if strings.TrimSpace(h.Sheet.DataURL) == "" || h.Sheet.Width <= 0 || h.Sheet.Height <= 0 {
		return "", 0, 0, false, false, fmt.Errorf("%w: sheet.dataUrl/width/height required", ErrInvalid)
	}
	name = strings.TrimSpace(h.Name)
	if strings.TrimSpace(h.Sheet.Name) != "" {
		name = strings.TrimSpace(h.Sheet.Name)
	}
	if name == "" {
		name = "untitled"
	}
	name = clipName(name)
	return name, int(h.Sheet.Width), int(h.Sheet.Height),
		hasJSONObject(h.Audio), hasJSONObject(h.Audio2), nil
}

func hasJSONObject(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && strings.HasPrefix(s, "{")
}

func clipName(name string) string {
	r := []rune(strings.TrimSpace(name))
	if len(r) > maxProjectNameRunes {
		r = r[:maxProjectNameRunes]
	}
	return string(r)
}

func validID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, ch := range id {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '-', ch == '_':
		default:
			return false
		}
	}
	return true
}

func newProjectID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "p_" + hex.EncodeToString(b[:]), nil
}

func (s *Store) projectPath(id string) string {
	return filepath.Join(s.dir, "projects", id+".json")
}

func (s *Store) metaPath(id string) string {
	return filepath.Join(s.dir, "meta", id+".json")
}

// Create сохраняет проект и возвращает его карточку.
func (s *Store) Create(project []byte, name string) (Meta, error) {
	if s == nil {
		return Meta{}, ErrNotFound
	}
	if len(project) > s.maxBytes {
		return Meta{}, ErrTooLarge
	}
	parsedName, width, height, hasAudio, hasAudio2, err := parseProjectMeta(project)
	if err != nil {
		return Meta{}, err
	}
	if strings.TrimSpace(name) != "" {
		parsedName = clipName(name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxProjects > 0 {
		entries, err := os.ReadDir(filepath.Join(s.dir, "meta"))
		if err != nil {
			return Meta{}, err
		}
		if len(entries) >= s.maxProjects {
			return Meta{}, ErrLimit
		}
	}
	id, err := newProjectID()
	if err != nil {
		return Meta{}, err
	}
	now := s.now().UTC()
	meta := Meta{
		ID: id, Name: parsedName, CreatedAt: now, UpdatedAt: now,
		SizeBytes: int64(len(project)), SheetWidth: width, SheetHeight: height,
		HasAudio: hasAudio, HasAudio2: hasAudio2,
	}
	if err := writeAtomic(s.projectPath(id), project); err != nil {
		return Meta{}, err
	}
	rawMeta, _ := json.MarshalIndent(meta, "", "  ")
	if err := writeAtomic(s.metaPath(id), rawMeta); err != nil {
		_ = os.Remove(s.projectPath(id))
		return Meta{}, err
	}
	return meta, nil
}

// Get возвращает метаданные и исходный JSON проекта.
func (s *Store) Get(id string) (Record, error) {
	if s == nil || !validID(id) {
		return Record{}, ErrNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	meta, err := readMeta(s.metaPath(id))
	if err != nil {
		return Record{}, err
	}
	data, err := os.ReadFile(s.projectPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			return Record{}, ErrNotFound
		}
		return Record{}, err
	}
	return Record{Meta: meta, Project: json.RawMessage(data)}, nil
}

// List возвращает карточки проектов, новые сверху.
func (s *Store) List() ([]Meta, error) {
	if s == nil {
		return nil, ErrNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(filepath.Join(s.dir, "meta"))
	if err != nil {
		return nil, err
	}
	out := make([]Meta, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		meta, err := readMeta(filepath.Join(s.dir, "meta", entry.Name()))
		if err != nil {
			continue
		}
		out = append(out, meta)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Update заменяет содержимое существующего проекта.
func (s *Store) Update(id string, project []byte, name string) (Meta, error) {
	if s == nil || !validID(id) {
		return Meta{}, ErrNotFound
	}
	if len(project) > s.maxBytes {
		return Meta{}, ErrTooLarge
	}
	parsedName, width, height, hasAudio, hasAudio2, err := parseProjectMeta(project)
	if err != nil {
		return Meta{}, err
	}
	if strings.TrimSpace(name) != "" {
		parsedName = clipName(name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := readMeta(s.metaPath(id))
	if err != nil {
		return Meta{}, err
	}
	meta := Meta{
		ID: id, Name: parsedName, CreatedAt: old.CreatedAt, UpdatedAt: s.now().UTC(),
		SizeBytes: int64(len(project)), SheetWidth: width, SheetHeight: height,
		HasAudio: hasAudio, HasAudio2: hasAudio2,
	}
	if err := writeAtomic(s.projectPath(id), project); err != nil {
		return Meta{}, err
	}
	rawMeta, _ := json.MarshalIndent(meta, "", "  ")
	if err := writeAtomic(s.metaPath(id), rawMeta); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

// Delete удаляет проект и его карточку.
func (s *Store) Delete(id string) error {
	if s == nil || !validID(id) {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, metaErr := os.Stat(s.metaPath(id))
	_, projErr := os.Stat(s.projectPath(id))
	if os.IsNotExist(metaErr) && os.IsNotExist(projErr) {
		return ErrNotFound
	}
	if err := os.Remove(s.metaPath(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(s.projectPath(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func readMeta(path string) (Meta, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Meta{}, ErrNotFound
		}
		return Meta{}, err
	}
	var meta Meta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return Meta{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if meta.ID == "" {
		return Meta{}, ErrInvalid
	}
	return meta, nil
}

// writeAtomic — временный файл в том же каталоге + rename; читатель не видит
// полузаписанный JSON.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-studio2d-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		// Windows: если целевой файл уже есть, некоторые FS не заменяют.
		if removeErr := os.Remove(path); removeErr == nil {
			if retryErr := os.Rename(tmpName, path); retryErr == nil {
				return nil
			}
		}
		return err
	}
	return nil
}
