package studio2d

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func testProject(name string, width, height int) []byte {
	return []byte(`{"format":"studio2d-project","version":1,"sheet":{"name":"` + name +
		`","dataUrl":"data:image/png;base64,AA==","width":` + itoa(width) + `,"height":` + itoa(height) +
		`,"cols":1,"rows":1,"fps":8},"audio":{"dataUrl":"data:audio/wav;base64,AA==","eventName":"footstep","frame":0},"audio2":null,"generation":{"prompt":"test"}}`)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func newTestStore(t *testing.T, opts Options) *Store {
	t.Helper()
	if opts.Now == nil {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		opts.Now = func() time.Time {
			now = now.Add(time.Second)
			return now
		}
	}
	s, err := NewStore(t.TempDir(), opts)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return s
}

func TestStoreCRUD(t *testing.T) {
	s := newTestStore(t, Options{})
	meta, err := s.Create(testProject("walk", 512, 64), "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if meta.ID == "" || meta.Name != "walk" || meta.SheetWidth != 512 || meta.SheetHeight != 64 {
		t.Fatalf("meta=%+v", meta)
	}
	if !meta.HasAudio || meta.HasAudio2 {
		t.Fatalf("audio flags=%+v", meta)
	}
	rec, err := s.Get(meta.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !strings.Contains(string(rec.Project), `"format":"studio2d-project"`) {
		t.Fatalf("project data lost: %s", rec.Project)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].ID != meta.ID {
		t.Fatalf("List=%+v err=%v", list, err)
	}
	updated, err := s.Update(meta.ID, testProject("run", 256, 128), "")
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Name != "run" || updated.CreatedAt != meta.CreatedAt || !updated.UpdatedAt.After(meta.UpdatedAt) {
		t.Fatalf("updated=%+v old=%+v", updated, meta)
	}
	got, err := s.Get(meta.ID)
	if err != nil || got.Name != "run" || got.SheetWidth != 256 {
		t.Fatalf("Get after update=%+v err=%v", got, err)
	}
	if err := s.Delete(meta.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get(meta.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete err=%v", err)
	}
	if _, err := os.Stat(s.projectPath(meta.ID)); !os.IsNotExist(err) {
		t.Fatalf("project file still exists: %v", err)
	}
}

func TestStoreValidationAndLimits(t *testing.T) {
	s := newTestStore(t, Options{MaxProjectBytes: 128, MaxProjects: 1})
	if _, err := s.Create([]byte(`not json`), ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid json err=%v", err)
	}
	if _, err := s.Create([]byte(`{"format":"other","version":1,"sheet":{"dataUrl":"x","width":1,"height":1}}`), ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong format err=%v", err)
	}
	if _, err := s.Create(testProject("big", 10, 10), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large err=%v", err)
	}
	s2 := newTestStore(t, Options{MaxProjects: 1})
	if _, err := s2.Create(testProject("one", 10, 10), ""); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, err := s2.Create(testProject("two", 10, 10), ""); !errors.Is(err, ErrLimit) {
		t.Fatalf("limit err=%v", err)
	}
}
