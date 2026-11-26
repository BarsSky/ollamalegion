// store_test.go — R774 (2026-11-26): профиль переживает рестарт и не пишется битым.
package fanctl

import (
	"os"
	"path/filepath"
	"testing"
)

func TestR774_StoreDefaultWhenMissing(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "нет-файла.json"))
	p, err := s.Load()
	if err != nil {
		t.Fatalf("отсутствие файла — не ошибка: %v", err)
	}
	if len(p.Points) < 2 || p.MinDuty <= 0 {
		t.Fatalf("вернулся не профиль по умолчанию: %+v", p)
	}
}

func TestR774_StoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fan-profiles.json")
	s := NewStore(path)
	custom := DefaultProfile()
	custom.Name = "тихий стенд"
	custom.Points = []Point{{TempC: 45, Duty: 35}, {TempC: 80, Duty: 90}}
	if err := s.Save(custom); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Name != custom.Name || len(got.Points) != 2 || got.Points[1].Duty != 90 {
		t.Fatalf("профиль не пережил запись/чтение: %+v", got)
	}
}

func TestR774_StoreRejectsUnsafeProfile(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "fan-profiles.json"))
	bad := DefaultProfile()
	bad.MinDuty = 0
	if err := s.Save(bad); err == nil {
		t.Fatal("профиль с minDuty=0 не должен сохраняться: он останавливает вентилятор")
	}
}

func TestR774_StoreInvalidFileFallsBackSafely(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fan-profiles.json")
	if err := os.WriteFile(path, []byte("{это не json"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := NewStore(path).Load()
	if err == nil {
		t.Fatal("битый файл обязан сообщать об ошибке")
	}
	if len(p.Points) < 2 {
		t.Fatalf("при ошибке обязан вернуться безопасный профиль: %+v", p)
	}
}
