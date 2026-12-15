package pipes

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/persist"
	"github.com/aircwo-systems/tarn/pkg/types"
)

// Store persists EventBridge Pipes to an atomic JSON snapshot.
type Store struct {
	mu      sync.RWMutex
	dirty   persist.Dirty
	flusher *persist.Flusher
	cfg     *config.Config
	pipes   map[string]*types.Pipe
}

type stateSnapshot struct {
	Pipes []*types.Pipe `json:"pipes"`
}

func NewStore(cfg *config.Config) *Store {
	return &Store{cfg: cfg, pipes: map[string]*types.Pipe{}}
}

func clonePipe(p *types.Pipe) *types.Pipe {
	if p == nil {
		return nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		cp := *p
		return &cp
	}
	var out types.Pipe
	if err := json.Unmarshal(b, &out); err != nil {
		cp := *p
		return &cp
	}
	return &out
}

func (s *Store) Init() error {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	if err := os.MkdirAll(s.cfg.PipesDir(), 0o755); err != nil {
		return fmt.Errorf("create pipes dir: %w", err)
	}
	var snap stateSnapshot
	if ok, err := persist.LoadJSON(s.cfg.PipesStatePath(), &snap); err != nil {
		return fmt.Errorf("load pipes state: %w", err)
	} else if !ok {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.pipes)
	for _, p := range snap.Pipes {
		if p != nil && p.Name != "" {
			s.pipes[p.Name] = p
		}
	}
	return nil
}

func (s *Store) Close() { s.flusher.Close() }

func (s *Store) Flush() {
	if s.flusher != nil {
		s.flusher.Flush()
		return
	}
	s.flushToDisk()
}

func (s *Store) flushToDisk() {
	if s.cfg != nil && s.cfg.PersistenceEnabled {
		_ = persist.SaveJSONAtomic(s.cfg.PipesStatePath(), stateSnapshot{Pipes: s.List()}, true)
	}
}

func (s *Store) Save(p *types.Pipe) error {
	if p == nil || p.Name == "" {
		return fmt.Errorf("pipe name is required")
	}
	cp := clonePipe(p)
	s.mu.Lock()
	s.pipes[cp.Name] = cp
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

func (s *Store) Get(name string) (*types.Pipe, error) {
	s.mu.RLock()
	p, ok := s.pipes[name]
	s.mu.RUnlock()
	if !ok {
		return nil, notFoundError("Pipe %s does not exist.", name)
	}
	return clonePipe(p), nil
}

func (s *Store) GetByARN(arn string) (*types.Pipe, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.pipes {
		if p.Arn == arn {
			return clonePipe(p), nil
		}
	}
	return nil, notFoundError("Pipe %s does not exist.", arn)
}

func (s *Store) List() []*types.Pipe {
	s.mu.RLock()
	out := make([]*types.Pipe, 0, len(s.pipes))
	for _, p := range s.pipes {
		out = append(out, clonePipe(p))
	}
	s.mu.RUnlock()
	slices.SortFunc(out, func(a, b *types.Pipe) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

func (s *Store) Delete(name string) (*types.Pipe, error) {
	s.mu.Lock()
	p, ok := s.pipes[name]
	if !ok {
		s.mu.Unlock()
		return nil, notFoundError("Pipe %s does not exist.", name)
	}
	delete(s.pipes, name)
	s.mu.Unlock()
	s.dirty.Store(true)
	return clonePipe(p), nil
}

func (s *Store) UpdateTags(arn string, add map[string]string, remove []string) error {
	s.mu.Lock()
	var target *types.Pipe
	for _, p := range s.pipes {
		if p.Arn == arn {
			target = p
			break
		}
	}
	if target == nil {
		s.mu.Unlock()
		return notFoundError("Pipe %s does not exist.", arn)
	}
	if target.Tags == nil && len(add) > 0 {
		target.Tags = map[string]string{}
	}
	maps.Copy(target.Tags, add)
	for _, k := range remove {
		delete(target.Tags, k)
	}
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

// UpdateRuntime mutates only runtime/checkpoint counters on an existing pipe without
// clobbering concurrent config updates.
func (s *Store) UpdateRuntime(name string, fn func(p *types.Pipe)) {
	s.mu.Lock()
	p, ok := s.pipes[name]
	if ok {
		fn(p)
	}
	s.mu.Unlock()
	if ok {
		s.dirty.Store(true)
	}
}
