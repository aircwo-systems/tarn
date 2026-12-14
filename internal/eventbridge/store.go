package eventbridge

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/persist"
	"github.com/aircwo-systems/tarn/pkg/types"
)

type Store struct {
	mu      sync.RWMutex
	dirty   persist.Dirty
	flusher *persist.Flusher
	cfg     *config.Config
	rules   map[string]*types.EventBridgeRule
	buses   map[string]*types.EventBridgeEventBus
}

type stateSnapshot struct {
	Rules []*types.EventBridgeRule     `json:"rules"`
	Buses []*types.EventBridgeEventBus `json:"buses,omitempty"`
}

func NewStore(cfg *config.Config) *Store {
	return &Store{cfg: cfg, rules: map[string]*types.EventBridgeRule{}, buses: map[string]*types.EventBridgeEventBus{}}
}

// Default-bus rules keep bare names as keys for backwards-compatible state loading.
func ruleStoreKey(bus, name string) string {
	if bus == "" || bus == defaultEventBusName {
		return name
	}
	return bus + "|" + name
}

func ruleBus(rule *types.EventBridgeRule) string {
	if rule == nil || rule.EventBusName == "" {
		return defaultEventBusName
	}
	return rule.EventBusName
}

func (s *Store) Init() error {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	if err := os.MkdirAll(s.cfg.EventBridgeDir(), 0o755); err != nil {
		return fmt.Errorf("create eventbridge dir: %w", err)
	}
	var snap stateSnapshot
	if ok, err := persist.LoadJSON(s.cfg.EventBridgeStatePath(), &snap); err != nil {
		return fmt.Errorf("load eventbridge state: %w", err)
	} else if !ok {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.rules)
	clear(s.buses)
	for _, r := range snap.Rules {
		if r != nil && r.Name != "" {
			r.EventBusName = ruleBus(r)
			s.rules[ruleStoreKey(r.EventBusName, r.Name)] = r
		}
	}
	for _, b := range snap.Buses {
		if b != nil && b.Name != "" && b.Name != defaultEventBusName {
			s.buses[b.Name] = b
		}
	}
	return nil
}

func (s *Store) SaveRule(rule *types.EventBridgeRule) error {
	if rule == nil || rule.Name == "" {
		return fmt.Errorf("rule name is required")
	}
	c := cloneJSON(rule)
	c.EventBusName = ruleBus(c)
	return storePut(s, s.rules, ruleStoreKey(c.EventBusName, c.Name), c)
}

func (s *Store) SaveBus(bus *types.EventBridgeEventBus) error {
	if bus == nil || bus.Name == "" || bus.Name == defaultEventBusName {
		return fmt.Errorf("custom event bus name is required")
	}
	return storePut(s, s.buses, bus.Name, cloneJSON(bus))
}

func (s *Store) GetRule(bus, name string) (*types.EventBridgeRule, error) {
	return storeGet(s, s.rules, ruleStoreKey(bus, name), "rule", name)
}
func (s *Store) DeleteRule(bus, name string) error {
	return storeDelete(s, s.rules, ruleStoreKey(bus, name), "rule", name)
}
func (s *Store) ListRules() []*types.EventBridgeRule { return storeList(s, s.rules, cmpRule) }
func (s *Store) GetBus(name string) (*types.EventBridgeEventBus, error) {
	return storeGet(s, s.buses, name, "event bus", name)
}
func (s *Store) DeleteBus(name string) error             { return storeDelete(s, s.buses, name, "event bus", name) }
func (s *Store) ListBuses() []*types.EventBridgeEventBus { return storeList(s, s.buses, cmpBus) }
func (s *Store) Close()                                  { s.flusher.Close() }

func (s *Store) Flush() {
	if s.flusher != nil {
		s.flusher.Flush()
	} else {
		s.flushToDisk()
	}
}

func (s *Store) flushToDisk() {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return
	}
	s.mu.RLock()
	snap := stateSnapshot{Rules: sortedClones(s.rules, cmpRule), Buses: sortedClones(s.buses, cmpBus)}
	s.mu.RUnlock()
	_ = persist.SaveJSONAtomic(s.cfg.EventBridgeStatePath(), snap, false)
}

func storePut[V any](s *Store, m map[string]V, key string, val V) error {
	s.mu.Lock()
	m[key] = val
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

func storeGet[V any](s *Store, m map[string]V, key, kind, name string) (V, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := m[key]
	if !ok {
		var zero V
		return zero, fmt.Errorf("%s %s not found", kind, name)
	}
	return cloneJSON(v), nil
}

func storeDelete[V any](s *Store, m map[string]V, key, kind, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := m[key]; !ok {
		return fmt.Errorf("%s %s not found", kind, name)
	}
	delete(m, key)
	s.dirty.Store(true)
	return nil
}

func storeList[V any](s *Store, m map[string]V, cmpFn func(V, V) int) []V {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return sortedClones(m, cmpFn)
}

func sortedClones[K comparable, V any](m map[K]V, cmpFn func(V, V) int) []V {
	out := make([]V, 0, len(m))
	for _, v := range m {
		out = append(out, cloneJSON(v))
	}
	slices.SortFunc(out, cmpFn)
	return out
}

func cmpRule(a, b *types.EventBridgeRule) int {
	return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(ruleBus(a), ruleBus(b)))
}
func cmpBus(a, b *types.EventBridgeEventBus) int { return cmp.Compare(a.Name, b.Name) }

func cloneJSON[T any](src T) T {
	var dst T
	if data, err := json.Marshal(src); err == nil {
		_ = json.Unmarshal(data, &dst)
	}
	return dst
}
