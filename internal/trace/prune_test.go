package trace

import (
	"fmt"
	"testing"
	"time"
)

// TestAddPrunesWhileRunning covers a long-lived process: retention must hold
// without a restart, since prune otherwise only ran when the store opened.
func TestAddPrunesWhileRunning(t *testing.T) {
	s := NewStore()
	s.Add(&Trace{ID: "old", StartedAt: time.Now().Add(-2 * defaultRetention)})
	for i := range pruneEvery {
		s.Add(&Trace{ID: fmt.Sprintf("t%d", i), StartedAt: time.Now()})
	}
	if got := s.Count(); got != pruneEvery {
		t.Fatalf("count = %d, want %d: the expired trace should have been pruned", got, pruneEvery)
	}
}

func TestOpenStorePersistsAndQueries(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Millisecond)

	s := OpenStore(dir)
	s.Add(&Trace{
		ID:            "t1",
		AccountID:     "111111111111",
		CorrelationID: "corr-1",
		StartedAt:     now.Add(-500 * time.Millisecond),
		DurationMs:    100,
		Status:        200,
		Spans:         []Span{{Kind: "lambda", Name: "fn-a", DurationMs: 100, Status: "ok"}},
	})
	s.Add(&Trace{
		ID:            "t2",
		CorrelationID: "corr-shared",
		StartedAt:     now,
		DurationMs:    50,
		Status:        200,
		Spans:         []Span{{Kind: "lambda", Name: "fn-a", DurationMs: 50, Status: "ok"}},
	})
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened := OpenStore(dir)
	defer reopened.Close()

	if got := reopened.Count(); got != 2 {
		t.Fatalf("reopened count = %d, want 2", got)
	}
	if recent := reopened.RecentFor("222222222222", 10); len(recent) != 1 || recent[0].ID != "t2" {
		t.Fatalf("RecentFor(222) = %+v, want only shared t2", recent)
	}
	if got := reopened.FindByCorrelation("111111111111", "corr-1"); got == nil || got.ID != "t1" {
		t.Fatalf("FindByCorrelation = %+v, want t1", got)
	}
	if near := reopened.FindNear("fn-a", now, 2000); len(near) != 2 || near[0].ID != "t2" {
		t.Fatalf("FindNear = %+v, want t2 closest then t1", near)
	}
	if removed := reopened.PruneOlderThan(now.Add(-200 * time.Millisecond)); removed != 1 {
		t.Fatalf("PruneOlderThan removed %d, want 1", removed)
	}
}
