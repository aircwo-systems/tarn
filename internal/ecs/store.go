package ecs

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/persist"
	"github.com/aircwo-systems/tarn/pkg/types"
)

type Store struct {
	mu       sync.RWMutex
	dirty    persist.Dirty
	flusher  *persist.Flusher
	cfg      *config.Config
	clusters map[string]*types.Cluster
	taskDefs map[string]map[int]*types.TaskDefinition
	services map[string]*types.ECSService
	tasks    map[string]*types.Task
}

type storeSnapshot struct {
	Clusters        []*types.Cluster        `json:"clusters"`
	TaskDefinitions []*types.TaskDefinition `json:"taskDefinitions"`
	Services        []*types.ECSService     `json:"services"`
	Tasks           []*types.Task           `json:"tasks"`
}

type TaskDefinitionRef struct {
	Arn, Family, Status string
	Revision            int
}

func NewStore(cfg *config.Config) *Store {
	return &Store{
		cfg: cfg, clusters: map[string]*types.Cluster{},
		taskDefs: map[string]map[int]*types.TaskDefinition{},
		services: map[string]*types.ECSService{}, tasks: map[string]*types.Task{},
	}
}

func (s *Store) Init() error {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	if err := os.MkdirAll(s.cfg.ECSDir(), 0o755); err != nil {
		return fmt.Errorf("create ecs dir: %w", err)
	}
	var snap storeSnapshot
	ok, err := persist.LoadJSON(s.cfg.ECSStatePath(), &snap)
	if err != nil {
		return fmt.Errorf("decode ecs state: %w", err)
	}
	if !ok {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clusters, s.taskDefs = make(map[string]*types.Cluster, len(snap.Clusters)), map[string]map[int]*types.TaskDefinition{}
	s.services, s.tasks = make(map[string]*types.ECSService, len(snap.Services)), make(map[string]*types.Task, len(snap.Tasks))
	for _, c := range snap.Clusters {
		if c != nil && c.ClusterName != "" {
			s.clusters[c.ClusterName] = deepClone(c)
		}
	}
	for _, td := range snap.TaskDefinitions {
		if td != nil && td.Family != "" {
			if s.taskDefs[td.Family] == nil {
				s.taskDefs[td.Family] = map[int]*types.TaskDefinition{}
			}
			s.taskDefs[td.Family][td.Revision] = deepClone(td)
		}
	}
	for _, svc := range snap.Services {
		if svc != nil && svc.ServiceName != "" {
			s.services[serviceKey(svc.ClusterArn, svc.ServiceName)] = deepClone(svc)
		}
	}
	for _, t := range snap.Tasks {
		if t != nil && t.TaskArn != "" {
			s.tasks[t.TaskArn] = deepClone(t)
		}
	}
	return nil
}

func storeSave[V any](s *Store, m map[string]V, key string, val V) error {
	s.mu.Lock()
	m[key] = deepClone(val)
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}
func storeGet[V any](s *Store, m map[string]V, key, notFound string) (V, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := m[key]; ok {
		return deepClone(v), nil
	}
	var zero V
	return zero, fmt.Errorf("%s", notFound)
}
func storeDelete[V any](s *Store, m map[string]V, key, notFound string) error {
	s.mu.Lock()
	if _, ok := m[key]; !ok {
		s.mu.Unlock()
		return fmt.Errorf("%s", notFound)
	}
	delete(m, key)
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}
func storeList[V any](s *Store, m map[string]V, keep func(V) bool, less func(V, V) int) []V {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]V, 0, len(m))
	for _, v := range m {
		if keep == nil || keep(v) {
			out = append(out, deepClone(v))
		}
	}
	slices.SortFunc(out, less)
	return out
}
func storePrune[V any](s *Store, m map[string]V, match func(V) bool) (int, error) {
	s.mu.Lock()
	removed := 0
	for k, v := range m {
		if match(v) {
			delete(m, k)
			removed++
		}
	}
	s.mu.Unlock()
	if removed > 0 {
		s.dirty.Store(true)
	}
	return removed, nil
}

func (s *Store) SaveCluster(c *types.Cluster) error {
	if c == nil || c.ClusterName == "" {
		return fmt.Errorf("cluster name is required")
	}
	return storeSave(s, s.clusters, c.ClusterName, c)
}
func (s *Store) GetCluster(name string) (*types.Cluster, error) {
	return storeGet(s, s.clusters, name, fmt.Sprintf("cluster %s not found", name))
}
func (s *Store) DeleteCluster(name string) error {
	return storeDelete(s, s.clusters, name, fmt.Sprintf("cluster %s not found", name))
}
func (s *Store) ListClusters() []*types.Cluster {
	return storeList(s, s.clusters, nil, func(a, b *types.Cluster) int { return cmp.Compare(a.ClusterName, b.ClusterName) })
}

func (s *Store) NextRevision(family string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	maxRev := 0
	for r := range s.taskDefs[family] {
		maxRev = max(maxRev, r)
	}
	return maxRev + 1
}
func (s *Store) SaveTaskDefinition(td *types.TaskDefinition) error {
	if td == nil || td.Family == "" || td.Revision <= 0 {
		return fmt.Errorf("task definition family and revision are required")
	}
	s.mu.Lock()
	if s.taskDefs[td.Family] == nil {
		s.taskDefs[td.Family] = map[int]*types.TaskDefinition{}
	}
	s.taskDefs[td.Family][td.Revision] = deepClone(td)
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}
func (s *Store) GetTaskDefinition(family string, revision int) (*types.TaskDefinition, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	revs, ok := s.taskDefs[family]
	if !ok {
		return nil, fmt.Errorf("task definition family %s not found", family)
	}
	if td, ok := revs[revision]; ok {
		return deepClone(td), nil
	}
	return nil, fmt.Errorf("task definition %s:%d not found", family, revision)
}
func (s *Store) LatestActiveTaskDefinition(family string) (*types.TaskDefinition, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	revs, ok := s.taskDefs[family]
	if !ok {
		return nil, fmt.Errorf("task definition family %s not found", family)
	}
	var best *types.TaskDefinition
	for _, td := range revs {
		if td.Status == types.TaskDefinitionStatusActive && (best == nil || td.Revision > best.Revision) {
			best = td
		}
	}
	if best == nil {
		return nil, fmt.Errorf("task definition family %s has no ACTIVE revision", family)
	}
	return deepClone(best), nil
}
func (s *Store) ListTaskDefinitionRefs() []TaskDefinitionRef {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TaskDefinitionRef, 0, len(s.taskDefs))
	for _, family := range slices.Sorted(maps.Keys(s.taskDefs)) {
		revs := s.taskDefs[family]
		refs := make([]TaskDefinitionRef, 0, len(revs))
		for _, td := range revs {
			refs = append(refs, TaskDefinitionRef{Arn: td.TaskDefinitionArn, Family: family, Revision: td.Revision, Status: td.Status})
		}
		slices.SortFunc(refs, func(a, b TaskDefinitionRef) int { return cmp.Compare(a.Revision, b.Revision) })
		out = append(out, refs...)
	}
	return out
}
func (s *Store) ListTaskDefinitionRevisions(family string) []*types.TaskDefinition {
	s.mu.RLock()
	defer s.mu.RUnlock()
	revs, ok := s.taskDefs[family]
	if !ok {
		return nil
	}
	out := make([]*types.TaskDefinition, 0, len(revs))
	for _, td := range revs {
		out = append(out, deepClone(td))
	}
	slices.SortFunc(out, func(a, b *types.TaskDefinition) int { return cmp.Compare(a.Revision, b.Revision) })
	return out
}
func (s *Store) ListTaskDefinitionFamilies() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Sorted(maps.Keys(s.taskDefs))
}

func serviceKey(clusterArn, serviceName string) string { return clusterArn + "/" + serviceName }
func (s *Store) SaveService(svc *types.ECSService) error {
	if svc == nil || svc.ServiceName == "" || svc.ClusterArn == "" {
		return fmt.Errorf("service name and cluster are required")
	}
	return storeSave(s, s.services, serviceKey(svc.ClusterArn, svc.ServiceName), svc)
}
func (s *Store) GetService(clusterArn, serviceName string) (*types.ECSService, error) {
	return storeGet(s, s.services, serviceKey(clusterArn, serviceName), fmt.Sprintf("service %s not found", serviceName))
}
func (s *Store) DeleteService(clusterArn, serviceName string) error {
	return storeDelete(s, s.services, serviceKey(clusterArn, serviceName), fmt.Sprintf("service %s not found", serviceName))
}
func (s *Store) PruneInactiveServices(cutoff time.Time) (int, error) {
	return storePrune(s, s.services, func(svc *types.ECSService) bool {
		return svc.Status == types.ServiceStatusInactive && svc.InactiveAt != nil && !svc.InactiveAt.After(cutoff)
	})
}
func (s *Store) ListServices(clusterArn string) []*types.ECSService {
	return storeList(s, s.services, func(svc *types.ECSService) bool { return clusterArn == "" || svc.ClusterArn == clusterArn },
		func(a, b *types.ECSService) int { return cmp.Compare(a.ServiceName, b.ServiceName) })
}

func (s *Store) SaveTask(t *types.Task) error {
	if t == nil || t.TaskArn == "" {
		return fmt.Errorf("task ARN is required")
	}
	return storeSave(s, s.tasks, t.TaskArn, t)
}
func (s *Store) GetTask(taskArn string) (*types.Task, error) {
	return storeGet(s, s.tasks, taskArn, fmt.Sprintf("task %s not found", taskArn))
}
func (s *Store) DeleteTask(taskArn string) error {
	return storeDelete(s, s.tasks, taskArn, fmt.Sprintf("task %s not found", taskArn))
}
func (s *Store) PruneStoppedTasks(cutoff time.Time) (int, error) {
	return storePrune(s, s.tasks, func(t *types.Task) bool {
		return t.LastStatus == types.TaskStatusStopped && t.StoppedAt != nil && !t.StoppedAt.After(cutoff)
	})
}
func (s *Store) ListTasks(clusterArn string) []*types.Task {
	return storeList(s, s.tasks, func(t *types.Task) bool { return clusterArn == "" || t.ClusterArn == clusterArn },
		func(a, b *types.Task) int { return cmp.Compare(a.TaskArn, b.TaskArn) })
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
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return
	}
	snap := storeSnapshot{Clusters: s.ListClusters(), Services: s.ListServices(""), Tasks: s.ListTasks("")}
	s.mu.RLock()
	for _, revs := range s.taskDefs {
		for _, td := range revs {
			snap.TaskDefinitions = append(snap.TaskDefinitions, deepClone(td))
		}
	}
	s.mu.RUnlock()
	slices.SortFunc(snap.TaskDefinitions, func(a, b *types.TaskDefinition) int {
		return cmp.Or(cmp.Compare(a.Family, b.Family), cmp.Compare(a.Revision, b.Revision))
	})
	_ = persist.SaveJSONAtomic(s.cfg.ECSStatePath(), snap, false)
}

var timeType = reflect.TypeFor[time.Time]()

func deepClone[T any](v T) T {
	if rv := reflect.ValueOf(v); rv.IsValid() {
		return cloneValue(rv).Interface().(T)
	}
	return v
}
func cloneValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		p := reflect.New(v.Type().Elem())
		p.Elem().Set(cloneValue(v.Elem()))
		return p
	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(cloneValue(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.Len() == 0 {
			return reflect.Zero(v.Type())
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for iter := v.MapRange(); iter.Next(); {
			out.SetMapIndex(iter.Key(), cloneValue(iter.Value()))
		}
		return out
	case reflect.Struct:
		if v.Type() == timeType {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		for i := range v.NumField() {
			if out.Field(i).CanSet() {
				out.Field(i).Set(cloneValue(v.Field(i)))
			}
		}
		return out
	default:
		return v
	}
}
func cloneContainerDefinition(src types.ContainerDefinition) types.ContainerDefinition {
	return deepClone(src)
}
func cloneStringMap(src map[string]string) map[string]string { return deepClone(src) }
