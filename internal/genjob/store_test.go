package genjob

import (
	"context"
	"errors"
	"testing"
	"time"
)

// waitState — дождаться состояния с дедлайном: тесты не должны «спать наугад».
func waitState(t *testing.T, s *Store, id string, want State) Job {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := s.Get(id); ok && j.State == want {
			return j
		}
		time.Sleep(2 * time.Millisecond)
	}
	got, _ := s.Get(id)
	t.Fatalf("задание %s не дошло до %s (сейчас %s, stage=%s, err=%s)", id, want, got.State, got.Stage, got.Error)
	return Job{}
}

func TestStoreCreateListGet(t *testing.T) {
	s := NewStore(4)
	first, err := s.Create("media", "m1", map[string]any{"format": "wav"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	second, err := s.Create("train", "m2", nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if first.ID == second.ID || first.ID == "" {
		t.Fatalf("id должны быть уникальными и непустыми: %q %q", first.ID, second.ID)
	}

	list := s.List()
	if len(list) != 2 || list[0].ID != second.ID {
		t.Fatalf("List должен отдавать свежие первыми: %+v", list)
	}

	// Копия не должна менять хранилище: иначе JSON-ответ «протухает» на глазах.
	got, ok := s.Get(first.ID)
	if !ok {
		t.Fatal("Get не нашёл задание")
	}
	got.State = StateCompleted
	again, _ := s.Get(first.ID)
	if again.State != StateQueued {
		t.Fatalf("правка копии изменила хранилище: %s", again.State)
	}
	if _, ok := s.Get("job-missing"); ok {
		t.Fatal("Get несуществующего должен вернуть false")
	}
}

func TestStoreQueueLimit(t *testing.T) {
	s := NewStore(1)
	if _, err := s.Create("media", "m", nil); err != nil {
		t.Fatalf("первое задание: %v", err)
	}
	if _, err := s.Create("media", "m", nil); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("второе задание должно упереться в лимит, получено %v", err)
	}
}

func TestStoreCancelQueued(t *testing.T) {
	s := NewStore(2)
	job, _ := s.Create("media", "m", nil)
	if err := s.Cancel(job.ID); err != nil {
		t.Fatalf("Cancel queued: %v", err)
	}
	got, _ := s.Get(job.ID)
	if got.State != StateCanceled || got.FinishedAt == nil {
		t.Fatalf("queued-задание должно отменяться сразу: %+v", got)
	}
	if err := s.Cancel(job.ID); !errors.Is(err, ErrFinished) {
		t.Fatalf("повторная отмена — ErrFinished, получено %v", err)
	}
}

func TestStoreRunCompletesWithArtifacts(t *testing.T) {
	s := NewStore(2)
	job, _ := s.Create("media", "m", nil)
	art := Artifact{Name: "out.wav", Format: "wav", Size: 4}
	s.Run(context.Background(), job.ID, func(ctx context.Context, p *Progress) ([]Artifact, error) {
		p.Set(50, "rendering")
		return []Artifact{art}, nil
	})
	got, _ := s.Get(job.ID)
	if got.State != StateCompleted || got.Progress != 100 || len(got.Artifacts) != 1 {
		t.Fatalf("задание должно завершиться с артефактом: %+v", got)
	}
	if got.Artifacts[0].Name != "out.wav" {
		t.Fatalf("артефакт потерялся: %+v", got.Artifacts)
	}
}

func TestStoreRunFails(t *testing.T) {
	s := NewStore(2)
	job, _ := s.Create("train", "m", nil)
	s.Run(context.Background(), job.ID, func(ctx context.Context, p *Progress) ([]Artifact, error) {
		return nil, errors.New("движок упал")
	})
	got, _ := s.Get(job.ID)
	if got.State != StateFailed || got.Error != "движок упал" {
		t.Fatalf("ошибка работы должна попадать в задание: %+v", got)
	}
}

func TestStoreCancelRunning(t *testing.T) {
	s := NewStore(2)
	job, _ := s.Create("train", "m", nil)

	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		s.Run(context.Background(), job.ID, func(ctx context.Context, p *Progress) ([]Artifact, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		close(done)
	}()

	<-started
	waitState(t, s, job.ID, StateRunning)
	if err := s.Cancel(job.ID); err != nil {
		t.Fatalf("Cancel running: %v", err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run не завершился после отмены")
	}
	waitState(t, s, job.ID, StateCanceled)
}

func TestStorePurge(t *testing.T) {
	s := NewStore(2)
	job, _ := s.Create("media", "m", nil)
	s.Run(context.Background(), job.ID, func(ctx context.Context, p *Progress) ([]Artifact, error) {
		return nil, nil
	})
	waitState(t, s, job.ID, StateCompleted)
	if n := s.Purge(time.Now().Add(time.Minute)); n != 1 {
		t.Fatalf("Purge должен удалить завершённое: %d", n)
	}
	if _, ok := s.Get(job.ID); ok {
		t.Fatal("задание должно быть удалено")
	}
}
