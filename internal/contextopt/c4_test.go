package contextopt

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestC4_SessionMemoryStaysBoundedUnderConcurrentTraffic(t *testing.T) {
	old := Default()
	s := Init("")
	defer SetGlobalForTests(old)()
	cfg := Defaults()
	cfg.Mode = ModeOn
	cfg.MaxSessions = 8
	cfg.TTLSec = 60
	if _, err := s.Update(cfg, "test"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				key := fmt.Sprintf("user:load-%d-%d", g, i)
				s.SessionTouch(key, "headers", "m", "Cline")
				s.SessionObserveHistory(key, 3)
			}
		}(g)
	}
	wg.Wait()
	if got := s.SessionCount(); got > 8 {
		t.Fatalf("sessions grew beyond maxSessions: %d", got)
	}
	if got := s.DeleteAllSessions(); got == 0 {
		t.Fatal("expected bounded session set to be non-empty before delete")
	}
	if got := s.SessionCount(); got != 0 {
		t.Fatalf("sessions remain after delete-all: %d", got)
	}
}

func TestC4_ClientSuppressionDoesNotSurviveRestart(t *testing.T) {
	path := t.TempDir() + "/" + FileName
	old := Default()
	s := Init(path)
	defer SetGlobalForTests(old)()
	cfg := Defaults()
	cfg.Mode = ModeAuto
	cfg.ClientsAllow = []string{"Cline"}
	if _, err := s.Update(cfg, "test"); err != nil {
		t.Fatal(err)
	}
	s.NoteClientSelfCompaction("Cline", "marker")
	if _, ok := s.ClientSelfCompaction("Cline"); !ok {
		t.Fatal("suppression not recorded")
	}
	s2 := Init(path)
	if _, ok := s2.ClientSelfCompaction("Cline"); ok {
		t.Fatal("client suppression survived restart")
	}
}

func TestC4_HistoryObservationIsPerSession(t *testing.T) {
	s := newStore("")
	now := time.Date(2026, 12, 19, 21, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if shrunk, first := s.SessionObserveHistory("session-a", 10); shrunk || !first {
		t.Fatalf("session-a first = %v %v", shrunk, first)
	}
	if shrunk, first := s.SessionObserveHistory("session-b", 2); shrunk || !first {
		t.Fatalf("session-b first = %v %v", shrunk, first)
	}
	if shrunk, _ := s.SessionObserveHistory("session-a", 10); shrunk {
		t.Fatal("different session's smaller history must not mark session-a as shrunken")
	}
}
