package trace

import (
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/persist"
	"github.com/aircwo-systems/tarn/internal/trace/span"
)

const (
	// maxTraces is the maximum number of traces retained in the store.
	maxTraces = 2000

	// defaultRetention is the default TTL for traces.
	defaultRetention = 24 * time.Hour

	// pruneEvery is how many traces are added between prunes, so retention and
	// the count cap hold while the process runs, not only at startup.
	pruneEvery = 200
)

// StatusForHTTP maps an HTTP status code to a span status.
func StatusForHTTP(code int) string {
	switch {
	case code >= 500:
		return "error"
	case code >= 400:
		return "client_error"
	default:
		return "ok"
	}
}

// Store is a thread-safe trace store backed by an atomic JSON snapshot when
// opened with OpenStore.
type Store struct {
	mu        sync.RWMutex
	traces    map[string]*Trace
	retention time.Duration
	added     int // traces added since the last prune; guarded by mu
	path      string
	dirty     persist.Dirty
	flusher   *persist.Flusher
}

// Trace records the full request lifecycle for one invocation.
type Trace struct {
	ID            string    `json:"id"`
	AccountID     string    `json:"accountId,omitempty"`
	CorrelationID string    `json:"correlationId,omitempty"`
	StartedAt     time.Time `json:"startedAt"`
	DurationMs    int64     `json:"durationMs"`
	Status        int       `json:"status"`
	Method        string    `json:"method,omitempty"`
	Path          string    `json:"path,omitempty"`
	GatewayID     string    `json:"gatewayId,omitempty"`
	GatewayName   string    `json:"gatewayName,omitempty"`
	Spans         []Span    `json:"spans"`
}

// Span is one hop in the trace path. It lives in the span package so
// lightweight binaries such as the secrets-proxy can build spans without
// linking the full trace store.
type Span = span.Span

// NewStore creates a new in-memory trace store.
// Use OpenStore for JSON-backed persistence.
func NewStore() *Store {
	return &Store{
		traces:    make(map[string]*Trace),
		retention: defaultRetention,
	}
}

// OpenStore opens a persistent trace store at the given data directory.
// Traces are persisted to <dataDir>/traces.json.
func OpenStore(dataDir string) *Store {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		log.Printf("[trace] failed to create data dir %s: %v; falling back to memory", dataDir, err)
		return NewStore()
	}

	s := NewStore()
	s.path = filepath.Join(dataDir, "traces.json")

	var loaded []*Trace
	if ok, err := persist.LoadJSON(s.path, &loaded); err != nil {
		log.Printf("[trace] failed to load %s: %v", s.path, err)
	} else if ok {
		for _, t := range loaded {
			if t == nil || t.ID == "" {
				continue
			}
			if strings.TrimSpace(t.CorrelationID) == "" {
				t.CorrelationID = t.ID
			}
			s.traces[t.ID] = t
		}
	}

	s.flusher = persist.StartFlusher(&s.dirty, s.save)

	s.mu.Lock()
	s.pruneLocked()
	s.mu.Unlock()

	log.Printf("[trace] opened persistent store at %s (%d traces)", s.path, len(s.traces))
	return s
}

func (s *Store) save() {
	if s.path == "" {
		return
	}
	s.mu.RLock()
	list := make([]*Trace, 0, len(s.traces))
	for _, t := range s.traces {
		list = append(list, cloneTrace(t))
	}
	s.mu.RUnlock()

	sortTracesDesc(list)
	if err := persist.SaveJSONAtomic(s.path, list, false); err != nil {
		log.Printf("[trace] failed to save %s: %v", s.path, err)
	}
}

func (s *Store) markDirty() {
	if s.path != "" {
		s.dirty.Store(true)
	}
}

// Add records a trace, evicting old entries beyond the retention window.
func (s *Store) Add(t *Trace) {
	if t == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.putLocked(t)
	s.countAdded(1)
	s.markDirty()
}

func (s *Store) putLocked(t *Trace) {
	if strings.TrimSpace(t.CorrelationID) == "" {
		t.CorrelationID = t.ID
	}
	s.traces[t.ID] = cloneTrace(t)
}

// countAdded prunes once every pruneEvery inserts. Callers hold mu.
func (s *Store) countAdded(n int) {
	if s.added += n; s.added >= pruneEvery {
		s.added = 0
		s.pruneLocked()
	}
}

// PruneOlderThan removes traces older than the provided cutoff.
func (s *Store) PruneOlderThan(cutoff time.Time) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	var removed int64
	for id, t := range s.traces {
		if t.StartedAt.Before(cutoff) {
			delete(s.traces, id)
			removed++
		}
	}
	if removed > 0 {
		s.markDirty()
	}
	return removed
}

// Recent returns up to n of the most recent traces, newest first.
func (s *Store) Recent(n int) []*Trace {
	return s.recent("", false, n)
}

// RecentFor returns up to n recent traces visible to an account: its own
// imported traces plus the shared AWS invocation traces.
func (s *Store) RecentFor(accountID string, n int) []*Trace {
	return s.recent(accountID, true, n)
}

func (s *Store) recent(accountID string, filterAccount bool, n int) []*Trace {
	if n <= 0 {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	list := make([]*Trace, 0, len(s.traces))
	for _, t := range s.traces {
		if filterAccount && t.AccountID != "" && t.AccountID != accountID {
			continue
		}
		list = append(list, t)
	}
	sortTracesDesc(list)
	if len(list) > n {
		list = list[:n]
	}
	out := make([]*Trace, len(list))
	for i, t := range list {
		out[i] = cloneTrace(t)
	}
	return out
}

// FindNear returns traces whose execution window overlaps with [around-windowMs, around+windowMs]
// and which contain a lambda span named functionName. Results are ordered by proximity to around.
func (s *Store) FindNear(functionName string, around time.Time, windowMs int64) []*Trace {
	s.mu.RLock()
	defer s.mu.RUnlock()

	lo := around.Add(-time.Duration(windowMs) * time.Millisecond)
	hi := around.Add(time.Duration(windowMs) * time.Millisecond)
	aroundUnix := around.UnixMilli()

	type candidate struct {
		trace *Trace
		dist  int64
	}
	var candidates []candidate

	for _, t := range s.traces {
		if t.StartedAt.Before(lo) || t.StartedAt.After(hi) {
			continue
		}
		hasLambda := false
		for _, sp := range t.Spans {
			if strings.EqualFold(sp.Kind, "lambda") && sp.Name == functionName {
				hasLambda = true
				break
			}
		}
		if !hasLambda {
			continue
		}
		midUnix := t.StartedAt.UnixMilli() + t.DurationMs/2
		dist := aroundUnix - midUnix
		if dist < 0 {
			dist = -dist
		}
		candidates = append(candidates, candidate{trace: t, dist: dist})
	}

	if len(candidates) == 0 {
		return nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].dist != candidates[j].dist {
			return candidates[i].dist < candidates[j].dist
		}
		return candidates[i].trace.StartedAt.After(candidates[j].trace.StartedAt)
	})

	if len(candidates) > 100 {
		candidates = candidates[:100]
	}

	out := make([]*Trace, len(candidates))
	for i, c := range candidates {
		out[i] = cloneTrace(c.trace)
	}
	return out
}

// pruneLocked removes traces older than the retention window and caps total count.
// Callers hold mu.
func (s *Store) pruneLocked() {
	cutoff := time.Now().Add(-s.retention)
	var expired int
	for id, t := range s.traces {
		if t.StartedAt.Before(cutoff) {
			delete(s.traces, id)
			expired++
		}
	}
	if expired > 0 {
		log.Printf("[trace] pruned %d traces older than %s", expired, s.retention)
		s.markDirty()
	}

	if len(s.traces) <= maxTraces {
		return
	}
	list := make([]*Trace, 0, len(s.traces))
	for _, t := range s.traces {
		list = append(list, t)
	}
	sortTracesDesc(list)
	for _, t := range list[maxTraces:] {
		delete(s.traces, t.ID)
	}
	s.markDirty()
}

// Close flushes any pending traces to disk and stops the background flusher.
func (s *Store) Close() error {
	s.flusher.Close()
	return nil
}

// Count returns the total number of traces in the store.
func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.traces)
}

// String returns a summary of the store for debugging.
func (s *Store) String() string {
	return fmt.Sprintf("TraceStore(count=%d, retention=%s)", s.Count(), s.retention)
}

func sortTracesDesc(list []*Trace) {
	sort.Slice(list, func(i, j int) bool {
		if !list[i].StartedAt.Equal(list[j].StartedAt) {
			return list[i].StartedAt.After(list[j].StartedAt)
		}
		return list[i].ID > list[j].ID
	})
}

func cloneTrace(t *Trace) *Trace {
	cp := *t
	if t.Spans != nil {
		cp.Spans = make([]Span, len(t.Spans))
		for i, sp := range t.Spans {
			if sp.StartedAt != nil {
				ts := *sp.StartedAt
				sp.StartedAt = &ts
			}
			if sp.Meta != nil {
				sp.Meta = maps.Clone(sp.Meta)
			}
			cp.Spans[i] = sp
		}
	}
	return &cp
}
