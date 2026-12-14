package ecs

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

const (
	defaultClusterName           = "default"
	maxTaskDefinitionListResults = 100
	maxResourceTags              = 50
)

var resourceNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

type ServiceError struct {
	Code, Message string
	HTTPStatus    int
}

func (e *ServiceError) Error() string { return e.Message }
func (e *ServiceError) StatusCode() int {
	if e == nil || e.HTTPStatus == 0 {
		return 400
	}
	return e.HTTPStatus
}
func svcErr(code, format string, args ...any) *ServiceError {
	return &ServiceError{Code: code, Message: fmt.Sprintf(format, args...), HTTPStatus: 400}
}
func clientError(format string, args ...any) *ServiceError {
	return svcErr("ClientException", format, args...)
}
func invalidParameterError(format string, args ...any) *ServiceError {
	return svcErr("InvalidParameterException", format, args...)
}
func clusterNotFoundError(ref string) *ServiceError {
	return svcErr("ClusterNotFoundException", "Cluster not found: %s", ref)
}
func serviceNotActiveError(name string) *ServiceError {
	return svcErr("ServiceNotActiveException", "The service %s is not active. You cannot delete an inactive service. If you have previously deleted this service, you can re-create it with CreateService.", name)
}

type Service struct {
	cfg            *config.Config
	store          *Store
	serviceChanged chan struct{}
	taskDrainer    func(context.Context, *types.Cluster, string) error
	mu             sync.Mutex
}

func NewService(cfg *config.Config, store *Store) *Service {
	if store == nil {
		store = NewStore(cfg)
	}
	return &Service{cfg: cfg, store: store, serviceChanged: make(chan struct{}, 1)}
}
func (s *Service) notifyServiceChanged() {
	if s.serviceChanged != nil {
		select {
		case s.serviceChanged <- struct{}{}:
		default:
		}
	}
}
func (s *Service) SetTaskDrainer(drainer func(context.Context, *types.Cluster, string) error) {
	s.mu.Lock()
	s.taskDrainer = drainer
	s.mu.Unlock()
}
func (s *Service) Init() error { return s.store.Init() }
func (s *Service) Close()      { s.store.Close() }
func (s *Service) ListTaskDefinitionRefs() []TaskDefinitionRef {
	return s.store.ListTaskDefinitionRefs()
}
func (s *Service) GetTask(taskRef string) (*types.Task, error) { return s.getTaskByRef(taskRef) }
func serviceGroup(serviceName string) string                   { return "service:" + serviceName }

func (s *Service) CreateCluster(in *types.CreateClusterInput) (*types.CreateClusterOutput, error) {
	name := defaultClusterName
	if in != nil {
		name = cmp.Or(strings.TrimSpace(in.ClusterName), defaultClusterName)
	}
	if !resourceNamePattern.MatchString(name) {
		return nil, invalidParameterError("Invalid cluster name: %s", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var tags []types.Tag
	if in != nil {
		if err := validateTags(in.Tags); err != nil {
			return nil, err
		}
		tags = cloneTags(in.Tags)
	}
	if existing, err := s.store.GetCluster(name); err == nil {
		s.hydrateClusterCounts(existing)
		return &types.CreateClusterOutput{Cluster: existing}, nil
	}
	cluster := &types.Cluster{ClusterName: name, ClusterArn: clusterARN(s.cfg, name), Status: types.ClusterStatusActive, Tags: tags}
	if err := s.store.SaveCluster(cluster); err != nil {
		return nil, err
	}
	return &types.CreateClusterOutput{Cluster: cluster}, nil
}

func (s *Service) ListClusters(_ *types.ListClustersInput) (*types.ListClustersOutput, error) {
	if _, err := s.ensureDefaultCluster(); err != nil {
		return nil, err
	}
	clusters := s.store.ListClusters()
	arns := make([]string, len(clusters))
	for i, c := range clusters {
		arns[i] = c.ClusterArn
	}
	return &types.ListClustersOutput{ClusterArns: arns}, nil
}

func (s *Service) DescribeClusters(in *types.DescribeClustersInput) (*types.DescribeClustersOutput, error) {
	var refs, include []string
	if in != nil {
		refs, include = in.Clusters, in.Include
	}
	if len(refs) == 0 {
		refs = []string{defaultClusterName}
	}
	withTags, out := includesTag(include), &types.DescribeClustersOutput{}
	for _, ref := range refs {
		name := clusterNameFromRef(ref)
		cluster, err := s.store.GetCluster(name)
		if name == defaultClusterName {
			cluster, err = s.ensureDefaultCluster()
		}
		if err != nil {
			out.Failures = append(out.Failures, types.Failure{Arn: ref, Reason: "MISSING", Detail: fmt.Sprintf("cluster %s does not exist", name)})
			continue
		}
		s.hydrateClusterCounts(cluster)
		if !withTags {
			cluster.Tags = nil
		}
		out.Clusters = append(out.Clusters, *cluster)
	}
	return out, nil
}

func (s *Service) DeleteCluster(ref string) (*types.Cluster, error) {
	name := clusterNameFromRef(ref)
	if name == "" {
		return nil, invalidParameterError("Cluster is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cluster, err := s.store.GetCluster(name)
	if err != nil {
		return nil, clusterNotFoundError(ref)
	}
	s.hydrateClusterCounts(cluster)
	if cluster.RunningTasksCount > 0 || cluster.PendingTasksCount > 0 {
		return nil, clientError("The Cluster cannot be deleted while Tasks are active.")
	}
	if cluster.ActiveServicesCount > 0 {
		return nil, clientError("The Cluster cannot be deleted while Services are active.")
	}
	if err := s.store.DeleteCluster(name); err != nil {
		return nil, clusterNotFoundError(ref)
	}
	cluster.Status = types.ClusterStatusInactive
	return cluster, nil
}

func (s *Service) ResolveCluster(ref string) (*types.Cluster, error) {
	name := clusterNameFromRef(ref)
	if name == "" || name == defaultClusterName {
		return s.ensureDefaultCluster()
	}
	cluster, err := s.store.GetCluster(name)
	if err != nil {
		return nil, clusterNotFoundError(ref)
	}
	return cluster, nil
}
func (s *Service) ensureDefaultCluster() (*types.Cluster, error) {
	if c, err := s.store.GetCluster(defaultClusterName); err == nil {
		return c, nil
	}
	c := &types.Cluster{ClusterName: defaultClusterName, ClusterArn: clusterARN(s.cfg, defaultClusterName), Status: types.ClusterStatusActive}
	if err := s.store.SaveCluster(c); err != nil {
		return nil, err
	}
	return c, nil
}
func (s *Service) hydrateClusterCounts(cluster *types.Cluster) {
	cluster.RunningTasksCount, cluster.PendingTasksCount, cluster.ActiveServicesCount, cluster.RegisteredContainerInstancesCount = 0, 0, 0, 0
	for _, t := range s.store.ListTasks(cluster.ClusterArn) {
		switch t.LastStatus {
		case types.TaskStatusRunning:
			cluster.RunningTasksCount++
		case types.TaskStatusProvisioning, types.TaskStatusPending:
			cluster.PendingTasksCount++
		}
	}
	for _, svc := range s.store.ListServices(cluster.ClusterArn) {
		if svc.Status == types.ServiceStatusActive {
			cluster.ActiveServicesCount++
		}
	}
}

func validateDependsOn(cds []types.ContainerDefinition, names map[string]bool) *ServiceError {
	essential, adj := make(map[string]bool, len(cds)), make(map[string][]string, len(cds))
	for _, cd := range cds {
		essential[cd.Name] = cd.Essential == nil || *cd.Essential
	}
	for _, cd := range cds {
		for _, dep := range cd.DependsOn {
			switch {
			case !names[dep.ContainerName]:
				return clientError("container %s depends on unknown container %s", cd.Name, dep.ContainerName)
			case dep.ContainerName == cd.Name:
				return clientError("container %s cannot depend on itself", cd.Name)
			case dep.Condition != types.ContainerConditionStart && dep.Condition != types.ContainerConditionComplete &&
				dep.Condition != types.ContainerConditionSuccess && dep.Condition != types.ContainerConditionHealthy:
				return clientError("container %s: unsupported dependsOn condition %q", cd.Name, dep.Condition)
			case (dep.Condition == types.ContainerConditionComplete || dep.Condition == types.ContainerConditionSuccess) && essential[dep.ContainerName]:
				return clientError("container %s: dependsOn condition %s can't be set on essential container %s", cd.Name, dep.Condition, dep.ContainerName)
			}
			adj[cd.Name] = append(adj[cd.Name], dep.ContainerName)
		}
	}
	state := make(map[string]int, len(adj))
	var path []string
	var visit func(string) string
	visit = func(node string) string {
		if state[node] == 1 {
			return strings.Join(append(path, node), " -> ")
		}
		if state[node] == 2 {
			return ""
		}
		state[node] = 1
		path = append(path, node)
		for _, dep := range adj[node] {
			if c := visit(dep); c != "" {
				return c
			}
		}
		path, state[node] = path[:len(path)-1], 2
		return ""
	}
	for node := range adj {
		if state[node] == 0 {
			if c := visit(node); c != "" {
				return clientError("container dependency cycle detected: %s", c)
			}
		}
	}
	return nil
}

func (s *Service) RegisterTaskDefinition(in *types.RegisterTaskDefinitionInput) (*types.RegisterTaskDefinitionOutput, error) {
	if in == nil {
		return nil, invalidParameterError("RegisterTaskDefinition input is required")
	}
	family := strings.TrimSpace(in.Family)
	switch {
	case family == "":
		return nil, invalidParameterError("Family is required")
	case !resourceNamePattern.MatchString(family):
		return nil, invalidParameterError("Invalid family name: %s", family)
	case len(in.ContainerDefinitions) == 0:
		return nil, invalidParameterError("ContainerDefinitions must contain at least one entry")
	}
	names := make(map[string]bool, len(in.ContainerDefinitions))
	for _, cd := range in.ContainerDefinitions {
		switch {
		case strings.TrimSpace(cd.Name) == "":
			return nil, invalidParameterError("Container definition Name is required")
		case strings.TrimSpace(cd.Image) == "":
			return nil, invalidParameterError("Container definition %s: Image is required", cd.Name)
		case names[cd.Name]:
			return nil, invalidParameterError("Container definition names must be unique, duplicate: %s", cd.Name)
		}
		names[cd.Name] = true
	}
	if err := validateDependsOn(in.ContainerDefinitions, names); err != nil {
		return nil, err
	}
	if err := validateTags(in.Tags); err != nil {
		return nil, err
	}
	networkMode, err := normalizeNetworkMode(in.NetworkMode)
	if err != nil {
		return nil, invalidParameterError("%v", err)
	}
	if err := validateNetworkMode(networkMode, in.ContainerDefinitions); err != nil {
		return nil, invalidParameterError("%v", err)
	}
	if _, err := resolveTaskContainerResources(&types.TaskDefinition{Cpu: in.Cpu, Memory: in.Memory, ContainerDefinitions: in.ContainerDefinitions}); err != nil {
		return nil, invalidParameterError("%v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rev := s.store.NextRevision(family)
	td := &types.TaskDefinition{
		TaskDefinitionArn: taskDefinitionARN(s.cfg, family, rev), Family: family, Revision: rev,
		ContainerDefinitions: slices.Clone(in.ContainerDefinitions), Cpu: in.Cpu, Memory: in.Memory,
		NetworkMode: networkMode, Status: types.TaskDefinitionStatusActive,
		RequiresCompatibilities: slices.Clone(in.RequiresCompatibilities), RegisteredAt: time.Now().UTC(),
		TaskRoleArn: in.TaskRoleArn, ExecutionRoleArn: in.ExecutionRoleArn, PidMode: in.PidMode, IpcMode: in.IpcMode,
		RuntimePlatform: in.RuntimePlatform, EphemeralStorage: in.EphemeralStorage,
		Volumes: slices.Clone(in.Volumes), PlacementConstraints: slices.Clone(in.PlacementConstraints),
		Tags: cloneTags(in.Tags),
	}
	if err := s.store.SaveTaskDefinition(td); err != nil {
		return nil, err
	}
	return &types.RegisterTaskDefinitionOutput{TaskDefinition: td, Tags: cloneTags(td.Tags)}, nil
}

func (s *Service) DescribeTaskDefinition(ref string, include []string) (*types.DescribeTaskDefinitionOutput, error) {
	td, err := s.resolveTaskDefinition(ref)
	if err != nil {
		return nil, err
	}
	out := &types.DescribeTaskDefinitionOutput{TaskDefinition: td}
	if includesTag(include) {
		out.Tags = cloneTags(td.Tags)
	}
	return out, nil
}

func (s *Service) ListTaskDefinitions(in *types.ListTaskDefinitionsInput) (*types.ListTaskDefinitionsOutput, error) {
	familyPrefix, nextToken, maxResults := "", "", maxTaskDefinitionListResults
	sortOrder, status := types.TaskDefinitionSortAscending, types.TaskDefinitionStatusActive
	if in != nil {
		familyPrefix, nextToken, maxResults = strings.TrimSpace(in.FamilyPrefix), in.NextToken, cmp.Or(in.MaxResults, maxResults)
		sortOrder = strings.ToUpper(cmp.Or(strings.TrimSpace(in.Sort), sortOrder))
		status = strings.ToUpper(cmp.Or(strings.TrimSpace(in.Status), status))
	}
	switch {
	case maxResults < 1 || maxResults > maxTaskDefinitionListResults:
		return nil, invalidParameterError("MaxResults must be between 1 and %d", maxTaskDefinitionListResults)
	case sortOrder != types.TaskDefinitionSortAscending && sortOrder != types.TaskDefinitionSortDescending:
		return nil, invalidParameterError("Sort must be ASC or DESC")
	case status != types.TaskDefinitionStatusActive && status != types.TaskDefinitionStatusInactive && status != types.TaskDefinitionStatusDeleteInProgress:
		return nil, invalidParameterError("Status must be ACTIVE, INACTIVE, or DELETE_IN_PROGRESS")
	}
	offset := 0
	if tok := strings.TrimSpace(nextToken); tok != "" {
		v, err := strconv.Atoi(tok)
		if err != nil || v < 0 {
			return nil, invalidParameterError("NextToken is invalid")
		}
		offset = v
	}
	refs := s.store.ListTaskDefinitionRefs()
	if sortOrder == types.TaskDefinitionSortDescending {
		slices.Reverse(refs)
	}
	arns := make([]string, 0, len(refs))
	for _, ref := range refs {
		if (familyPrefix == "" || strings.HasPrefix(ref.Family, familyPrefix)) && ref.Status == status {
			arns = append(arns, ref.Arn)
		}
	}
	if offset >= len(arns) {
		return &types.ListTaskDefinitionsOutput{TaskDefinitionArns: []string{}}, nil
	}
	end, next := min(offset+maxResults, len(arns)), ""
	if end < len(arns) {
		next = strconv.Itoa(end)
	}
	return &types.ListTaskDefinitionsOutput{TaskDefinitionArns: arns[offset:end], NextToken: next}, nil
}

func (s *Service) resolveTaskDefinition(ref string) (*types.TaskDefinition, error) {
	family, rev, hasRev, err := parseTaskDefinitionRef(ref)
	if err != nil {
		return nil, clientError("Unable to describe task definition: %v", err)
	}
	if hasRev {
		td, err := s.store.GetTaskDefinition(family, rev)
		if err != nil {
			return nil, clientError("Unable to describe task definition: %s:%d does not exist.", family, rev)
		}
		return td, nil
	}
	td, err := s.store.LatestActiveTaskDefinition(family)
	if err != nil {
		return nil, clientError("Unable to describe task definition: family %s has no ACTIVE revision.", family)
	}
	return td, nil
}

func (s *Service) DeregisterTaskDefinition(ref string) (*types.DescribeTaskDefinitionOutput, error) {
	family, rev, hasRev, err := parseTaskDefinitionRef(ref)
	if err != nil {
		return nil, clientError("Unable to deregister task definition: %v", err)
	}
	if !hasRev {
		return nil, invalidParameterError("TaskDefinition must include a revision, e.g. %s:1", family)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	td, err := s.store.GetTaskDefinition(family, rev)
	if err != nil {
		return nil, clientError("Unable to deregister task definition: %s:%d does not exist.", family, rev)
	}
	td.Status = types.TaskDefinitionStatusInactive
	if err := s.store.SaveTaskDefinition(td); err != nil {
		return nil, err
	}
	return &types.DescribeTaskDefinitionOutput{TaskDefinition: td}, nil
}

func (s *Service) NewTaskRecord(cluster *types.Cluster, taskDef *types.TaskDefinition, overrides *types.TaskOverride, launchType, group string) (*types.Task, error) {
	if cluster == nil {
		return nil, invalidParameterError("cluster is required")
	}
	if taskDef == nil {
		return nil, invalidParameterError("task definition is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	taskID := strings.ReplaceAll(uuid.NewString(), "-", "")
	containers := make([]types.TaskContainer, len(taskDef.ContainerDefinitions))
	for i, cd := range taskDef.ContainerDefinitions {
		cid := strings.ReplaceAll(uuid.NewString(), "-", "")
		containers[i] = types.TaskContainer{Name: cd.Name, ContainerArn: containerARN(s.cfg, cluster.ClusterName, taskID, cid), LastStatus: types.TaskStatusProvisioning}
	}
	task := &types.Task{
		TaskArn: taskARN(s.cfg, cluster.ClusterName, taskID), ClusterArn: cluster.ClusterArn,
		TaskDefinitionArn: taskDef.TaskDefinitionArn, Group: group, LaunchType: cmp.Or(launchType, types.LaunchTypeFargate),
		LastStatus: types.TaskStatusProvisioning, DesiredStatus: types.TaskDesiredStatusRunning,
		Containers: containers, CreatedAt: time.Now().UTC(), Overrides: overrides,
	}
	if err := s.store.SaveTask(task); err != nil {
		return nil, err
	}
	return task, nil
}

func (s *Service) mutateTask(taskArn string, fn func(*types.Task)) (*types.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.getTaskByRef(taskArn)
	if err != nil {
		return nil, err
	}
	fn(task)
	if err := s.store.SaveTask(task); err != nil {
		return nil, err
	}
	return task, nil
}
func (s *Service) mutateContainer(taskArn, containerName string, fn func(*types.Task, *types.TaskContainer)) (*types.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.getTaskByRef(taskArn)
	if err != nil {
		return nil, err
	}
	for i := range task.Containers {
		if task.Containers[i].Name == containerName {
			fn(task, &task.Containers[i])
			if err := s.store.SaveTask(task); err != nil {
				return nil, err
			}
			return task, nil
		}
	}
	return nil, clientError("container %s not found on task %s", containerName, taskArn)
}

func (s *Service) SetTaskStatus(taskArn, status string) (*types.Task, error) {
	return s.mutateTask(taskArn, func(t *types.Task) {
		t.LastStatus = status
		now := time.Now().UTC()
		if status == types.TaskStatusRunning && t.StartedAt == nil {
			t.StartedAt = &now
		}
		if status == types.TaskStatusStopped && t.StoppedAt == nil {
			t.StoppedAt = &now
		}
	})
}
func (s *Service) SetTaskRunningIfDesired(taskArn string) (*types.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.getTaskByRef(taskArn)
	if err != nil || task.DesiredStatus == types.TaskDesiredStatusStopped {
		return task, false, err
	}
	task.LastStatus = types.TaskStatusRunning
	if task.StartedAt == nil {
		now := time.Now().UTC()
		task.StartedAt = &now
	}
	if err := s.store.SaveTask(task); err != nil {
		return nil, false, err
	}
	return task, true, nil
}
func (s *Service) SetTaskDesiredStatus(taskArn, status string) (*types.Task, error) {
	return s.mutateTask(taskArn, func(t *types.Task) { t.DesiredStatus = status })
}
func (s *Service) SetTaskCorrelationID(taskArn, correlationID string) (*types.Task, error) {
	return s.mutateTask(taskArn, func(t *types.Task) { t.CorrelationID = correlationID })
}
func (s *Service) StopTaskRecord(taskArn, reason string) (*types.Task, error) {
	return s.StopTaskRecordWithCode(taskArn, "", reason)
}
func (s *Service) StopTaskRecordWithCode(taskArn, stopCode, reason string) (*types.Task, error) {
	return s.mutateTask(taskArn, func(t *types.Task) {
		t.DesiredStatus, t.StoppedReason, t.StopCode = types.TaskDesiredStatusStopped, reason, cmp.Or(stopCode, t.StopCode)
	})
}
func (s *Service) SetTaskTags(taskArn string, tags []types.Tag) (*types.Task, error) {
	if len(tags) == 0 {
		return s.GetTask(taskArn)
	}
	return s.mutateTask(taskArn, func(t *types.Task) { t.Tags = cloneTags(tags) })
}
func (s *Service) SetContainerStatus(taskArn, containerName, status string) (*types.Task, error) {
	return s.mutateContainer(taskArn, containerName, func(_ *types.Task, c *types.TaskContainer) { c.LastStatus = status })
}
func (s *Service) SetContainerID(taskArn, containerName, containerID string) (*types.Task, error) {
	return s.mutateContainer(taskArn, containerName, func(_ *types.Task, c *types.TaskContainer) { c.ContainerID = containerID })
}
func (s *Service) SetContainerNetworkBindings(taskArn, containerName string, bindings []types.NetworkBinding) (*types.Task, error) {
	return s.mutateContainer(taskArn, containerName, func(_ *types.Task, c *types.TaskContainer) { c.NetworkBindings = slices.Clone(bindings) })
}
func (s *Service) SetContainerExitCode(taskArn, containerName string, exitCode *int64, reason string) (*types.Task, error) {
	return s.mutateContainer(taskArn, containerName, func(_ *types.Task, c *types.TaskContainer) {
		c.ExitCode, c.Reason = deepClone(exitCode), reason
	})
}
func (s *Service) SetContainerHealthStatus(taskArn, containerName, status string) (*types.Task, error) {
	return s.mutateContainer(taskArn, containerName, func(t *types.Task, c *types.TaskContainer) {
		c.HealthStatus = status
		rank := map[string]int{types.HealthStatusHealthy: 1, types.HealthStatusUnknown: 2, types.HealthStatusUnhealthy: 3}
		best := ""
		for _, tc := range t.Containers {
			if rank[tc.HealthStatus] > rank[best] {
				best = tc.HealthStatus
			}
		}
		t.HealthStatus = best
	})
}

func (s *Service) getTaskByRef(ref string) (*types.Task, error) {
	if task, err := s.store.GetTask(ref); err == nil {
		return task, nil
	}
	id := taskIDFromRef(ref)
	for _, task := range s.store.ListTasks("") {
		if taskIDFromRef(task.TaskArn) == id {
			return task, nil
		}
	}
	return nil, clientError("task %s not found", ref)
}

func (s *Service) ListTasks(in *types.ListTasksInput) (*types.ListTasksOutput, error) {
	clusterRef := ""
	if in != nil {
		clusterRef = in.Cluster
	}
	cluster, err := s.ResolveCluster(clusterRef)
	if err != nil {
		return nil, err
	}
	out := &types.ListTasksOutput{}
	for _, t := range s.store.ListTasks(cluster.ClusterArn) {
		if in != nil {
			if in.Family != "" {
				if family, _, _, parseErr := parseTaskDefinitionRef(t.TaskDefinitionArn); parseErr != nil || family != in.Family {
					continue
				}
			}
			if (in.ServiceName != "" && t.Group != serviceGroup(in.ServiceName)) || (in.DesiredStatus != "" && !strings.EqualFold(t.DesiredStatus, in.DesiredStatus)) {
				continue
			}
		}
		out.TaskArns = append(out.TaskArns, t.TaskArn)
	}
	return out, nil
}

func (s *Service) DescribeTasks(in *types.DescribeTasksInput) (*types.DescribeTasksOutput, error) {
	if in == nil || len(in.Tasks) == 0 {
		return nil, invalidParameterError("Tasks is required")
	}
	cluster, err := s.ResolveCluster(in.Cluster)
	if err != nil {
		return nil, err
	}
	withTags, out := includesTag(in.Include), &types.DescribeTasksOutput{}
	for _, ref := range in.Tasks {
		task, err := s.getTaskByRef(ref)
		if err != nil || task.ClusterArn != cluster.ClusterArn {
			out.Failures = append(out.Failures, types.Failure{Arn: ref, Reason: "MISSING", Detail: fmt.Sprintf("task %s does not exist in cluster %s", ref, cluster.ClusterName)})
			continue
		}
		if !withTags {
			task.Tags = nil
		}
		out.Tasks = append(out.Tasks, *task)
	}
	return out, nil
}

func (s *Service) CreateService(in *types.CreateServiceInput) (*types.CreateServiceOutput, error) {
	if in == nil {
		return nil, invalidParameterError("CreateService input is required")
	}
	name := strings.TrimSpace(in.ServiceName)
	switch {
	case name == "":
		return nil, invalidParameterError("serviceName is required")
	case !resourceNamePattern.MatchString(name):
		return nil, invalidParameterError("Invalid service name: %s", name)
	case in.DesiredCount < 0:
		return nil, invalidParameterError("desiredCount must be >= 0")
	}
	if err := validateTags(in.Tags); err != nil {
		return nil, err
	}
	cluster, err := s.ResolveCluster(in.Cluster)
	if err != nil {
		return nil, err
	}
	td, err := s.resolveTaskDefinition(in.TaskDefinition)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.store.GetService(cluster.ClusterArn, name); err == nil && existing.Status != types.ServiceStatusInactive {
		return nil, clientError("Service already exists: %s", name)
	}
	launchType := cmp.Or(in.LaunchType, types.LaunchTypeFargate)
	sched := strings.ToUpper(cmp.Or(strings.TrimSpace(in.SchedulingStrategy), "REPLICA"))
	if sched != "REPLICA" && sched != "DAEMON" {
		return nil, invalidParameterError("schedulingStrategy must be REPLICA or DAEMON")
	}
	platformVersion := in.PlatformVersion
	if platformVersion == "" && launchType == types.LaunchTypeFargate {
		platformVersion = "LATEST"
	}
	deployCfg := deepClone(in.DeploymentConfiguration)
	if deployCfg == nil {
		deployCfg = &types.DeploymentConfiguration{}
	}
	deployCfg.MaximumPercent, deployCfg.MinimumHealthyPercent = cmp.Or(deployCfg.MaximumPercent, 200), cmp.Or(deployCfg.MinimumHealthyPercent, 100)
	svc := &types.ECSService{
		ServiceArn: serviceARN(s.cfg, cluster.ClusterName, name), ServiceName: name, ClusterArn: cluster.ClusterArn,
		TaskDefinitionArn: td.TaskDefinitionArn, DesiredCount: in.DesiredCount, LaunchType: launchType,
		Status: types.ServiceStatusActive, CreatedAt: time.Now().UTC(), SchedulingStrategy: sched,
		NetworkConfiguration: deepClone(in.NetworkConfiguration), PlatformVersion: platformVersion,
		DeploymentConfiguration: deployCfg, EnableECSManagedTags: in.EnableECSManagedTags,
		PropagateTags: cmp.Or(in.PropagateTags, "NONE"), Tags: cloneTags(in.Tags),
	}
	if err := s.store.SaveService(svc); err != nil {
		return nil, err
	}
	s.notifyServiceChanged()
	return &types.CreateServiceOutput{Service: svc}, nil
}

func (s *Service) UpdateService(in *types.UpdateServiceInput) (*types.UpdateServiceOutput, error) {
	if in == nil || strings.TrimSpace(in.Service) == "" {
		return nil, invalidParameterError("service is required")
	}
	cluster, err := s.ResolveCluster(in.Cluster)
	if err != nil {
		return nil, err
	}
	var td *types.TaskDefinition
	if in.TaskDefinition != "" {
		if td, err = s.resolveTaskDefinition(in.TaskDefinition); err != nil {
			return nil, err
		}
	}
	if in.DesiredCount != nil && *in.DesiredCount < 0 {
		return nil, invalidParameterError("desiredCount must be >= 0")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	name := serviceNameFromRef(in.Service)
	svc, err := s.store.GetService(cluster.ClusterArn, name)
	if err != nil {
		return nil, clientError("Service not found: %s", in.Service)
	}
	if svc.Status == types.ServiceStatusInactive {
		return nil, serviceNotActiveError(name)
	}
	if td != nil {
		svc.TaskDefinitionArn = td.TaskDefinitionArn
	}
	if in.DesiredCount != nil {
		svc.DesiredCount = *in.DesiredCount
	}
	if in.NetworkConfiguration != nil {
		svc.NetworkConfiguration = deepClone(in.NetworkConfiguration)
	}
	svc.PlatformVersion = cmp.Or(in.PlatformVersion, svc.PlatformVersion)
	if in.DeploymentConfiguration != nil {
		svc.DeploymentConfiguration = deepClone(in.DeploymentConfiguration)
	}
	if err := s.store.SaveService(svc); err != nil {
		return nil, err
	}
	s.notifyServiceChanged()
	return &types.UpdateServiceOutput{Service: svc}, nil
}

func (s *Service) DeleteService(in *types.DeleteServiceInput) (*types.DeleteServiceOutput, error) {
	if in == nil || strings.TrimSpace(in.Service) == "" {
		return nil, invalidParameterError("service is required")
	}
	cluster, err := s.ResolveCluster(in.Cluster)
	if err != nil {
		return nil, err
	}
	name := serviceNameFromRef(in.Service)
	s.mu.Lock()
	svc, err := s.store.GetService(cluster.ClusterArn, name)
	if err != nil {
		s.mu.Unlock()
		return nil, clientError("Service not found: %s", in.Service)
	}
	if svc.Status == types.ServiceStatusInactive {
		s.mu.Unlock()
		return nil, serviceNotActiveError(name)
	}
	if !in.Force && svc.DesiredCount > 0 {
		s.mu.Unlock()
		return nil, clientError("The service cannot be stopped while it is scaled above 0.")
	}
	active := s.serviceTasksToDrainLocked(cluster.ClusterArn, name)
	if len(active) == 0 && svc.RunningCount == 0 && (!in.Force || s.taskDrainer == nil) {
		err := s.tombstoneServiceLocked(svc)
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &types.DeleteServiceOutput{Service: svc}, nil
	}
	drainer := s.taskDrainer
	svc.DesiredCount, svc.Status = 0, types.ServiceStatusDraining
	if err := s.store.SaveService(svc); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	for _, task := range active {
		task.DesiredStatus, task.StoppedReason = types.TaskDesiredStatusStopped, "service force-deleted"
		if err := s.store.SaveTask(task); err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}
	s.mu.Unlock()
	if (len(active) > 0 || svc.RunningCount > 0) && drainer == nil {
		return nil, clientError("The service has active tasks but no task drainer is configured")
	}
	if drainer != nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		drainErr := drainer(drainCtx, cluster, name)
		cancel()
		if drainErr != nil {
			return nil, clientError("failed to drain service %s before deletion: %v", name, drainErr)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.serviceTasksToDrainLocked(cluster.ClusterArn, name)) > 0 {
		return nil, clientError("service %s still has active tasks after drain", name)
	}
	if err := s.tombstoneServiceLocked(svc); err != nil {
		return nil, err
	}
	return &types.DeleteServiceOutput{Service: svc}, nil
}

func (s *Service) tombstoneServiceLocked(svc *types.ECSService) error {
	now := time.Now().UTC()
	svc.Status, svc.DesiredCount, svc.RunningCount, svc.PendingCount, svc.InactiveAt = types.ServiceStatusInactive, 0, 0, 0, &now
	return s.store.SaveService(svc)
}
func (s *Service) serviceTasksToDrainLocked(clusterArn, serviceName string) []*types.Task {
	var active []*types.Task
	for _, t := range s.store.ListTasks(clusterArn) {
		if t.Group == serviceGroup(serviceName) && t.LastStatus != types.TaskStatusStopped {
			active = append(active, t)
		}
	}
	return active
}

func (s *Service) ListServices(in *types.ListServicesInput) (*types.ListServicesOutput, error) {
	clusterRef := ""
	if in != nil {
		clusterRef = in.Cluster
	}
	cluster, err := s.ResolveCluster(clusterRef)
	if err != nil {
		return nil, err
	}
	out := &types.ListServicesOutput{}
	for _, svc := range s.store.ListServices(cluster.ClusterArn) {
		if svc.Status != types.ServiceStatusInactive {
			out.ServiceArns = append(out.ServiceArns, svc.ServiceArn)
		}
	}
	return out, nil
}

func (s *Service) DescribeServices(in *types.DescribeServicesInput) (*types.DescribeServicesOutput, error) {
	if in == nil || len(in.Services) == 0 {
		return nil, invalidParameterError("services is required")
	}
	cluster, err := s.ResolveCluster(in.Cluster)
	if err != nil {
		return nil, err
	}
	withTags, out := includesTag(in.Include), &types.DescribeServicesOutput{}
	for _, ref := range in.Services {
		name := serviceNameFromRef(ref)
		svc, err := s.store.GetService(cluster.ClusterArn, name)
		if err != nil {
			out.Failures = append(out.Failures, types.Failure{Arn: ref, Reason: "MISSING", Detail: fmt.Sprintf("service %s does not exist", name)})
			continue
		}
		if !withTags {
			svc.Tags = nil
		}
		out.Services = append(out.Services, *svc)
	}
	return out, nil
}

func (s *Service) SetServiceCounts(cluster *types.Cluster, serviceName string, running, pending int) (*types.ECSService, error) {
	if cluster == nil {
		return nil, invalidParameterError("cluster is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	svc, err := s.store.GetService(cluster.ClusterArn, serviceName)
	if err != nil {
		return nil, clientError("Service not found: %s", serviceName)
	}
	if svc.Status == types.ServiceStatusInactive || (svc.RunningCount == running && svc.PendingCount == pending) {
		return svc, nil
	}
	svc.RunningCount, svc.PendingCount = running, pending
	if err := s.store.SaveService(svc); err != nil {
		return nil, err
	}
	return svc, nil
}

func includesTag(include []string) bool {
	return slices.ContainsFunc(include, func(v string) bool { return strings.EqualFold(v, "TAGS") })
}
func validateTags(tags []types.Tag) error {
	if len(tags) > maxResourceTags {
		return invalidParameterError("tags: the maximum number of tags per resource is %d", maxResourceTags)
	}
	seen := make(map[string]bool, len(tags))
	for _, t := range tags {
		switch {
		case len(t.Key) < 1 || len(t.Key) > 128:
			return invalidParameterError("Tag key must be between 1 and 128 characters: %q", t.Key)
		case len(t.Value) > 256:
			return invalidParameterError("Tag value must be 256 characters or fewer: %q", t.Value)
		case strings.HasPrefix(strings.ToLower(t.Key), "aws:"):
			return invalidParameterError("Tag keys beginning with 'aws:' are reserved: %q", t.Key)
		case seen[t.Key]:
			return invalidParameterError("Duplicate tag key in request: %q", t.Key)
		}
		seen[t.Key] = true
	}
	return nil
}
func cloneTags(tags []types.Tag) []types.Tag {
	if len(tags) == 0 {
		return nil
	}
	return slices.Clone(tags)
}
func mergeTags(existing, updates []types.Tag) []types.Tag {
	byKey, order := make(map[string]string, len(existing)+len(updates)), make([]string, 0, len(existing)+len(updates))
	for _, list := range [][]types.Tag{existing, updates} {
		for _, t := range list {
			if _, ok := byKey[t.Key]; !ok {
				order = append(order, t.Key)
			}
			byKey[t.Key] = t.Value
		}
	}
	if len(order) == 0 {
		return nil
	}
	out := make([]types.Tag, len(order))
	for i, k := range order {
		out[i] = types.Tag{Key: k, Value: byKey[k]}
	}
	return out
}

func (s *Service) withTaggable(arn string, fn func([]types.Tag, func([]types.Tag) error) error) error {
	if strings.TrimSpace(arn) == "" {
		return invalidParameterError("resourceArn is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(arn, ":cluster/"):
		c, err := s.store.GetCluster(clusterNameFromRef(arn))
		if err != nil {
			return clientError("Cluster not found: %s", arn)
		}
		return fn(c.Tags, func(t []types.Tag) error {
			c.Tags = t
			return s.store.SaveCluster(c)
		})
	case strings.Contains(arn, ":task-definition/"):
		td, err := s.resolveTaskDefinition(arn)
		if err != nil {
			return clientError("Task definition not found: %s", arn)
		}
		return fn(td.Tags, func(t []types.Tag) error {
			td.Tags = t
			return s.store.SaveTaskDefinition(td)
		})
	case strings.Contains(arn, ":service/"):
		clusterName, name, ok := parseServiceArn(arn)
		if !ok {
			return invalidParameterError("Invalid service ARN: %s", arn)
		}
		svc, err := s.store.GetService(clusterARN(s.cfg, clusterName), name)
		if err != nil {
			return clientError("Service not found: %s", arn)
		}
		return fn(svc.Tags, func(t []types.Tag) error {
			svc.Tags = t
			return s.store.SaveService(svc)
		})
	case strings.Contains(arn, ":task/"):
		task, err := s.getTaskByRef(arn)
		if err != nil {
			return clientError("Task not found: %s", arn)
		}
		return fn(task.Tags, func(t []types.Tag) error {
			task.Tags = t
			return s.store.SaveTask(task)
		})
	default:
		return invalidParameterError("Long arn format is not supported for this resource: %s", arn)
	}
}

func (s *Service) TagResource(in *types.TagResourceInput) (*types.TagResourceOutput, error) {
	if in == nil {
		return nil, invalidParameterError("resourceArn is required")
	}
	if err := validateTags(in.Tags); err != nil {
		return nil, err
	}
	if err := s.withTaggable(in.ResourceArn, func(cur []types.Tag, set func([]types.Tag) error) error {
		merged := mergeTags(cur, in.Tags)
		if len(merged) > maxResourceTags {
			return invalidParameterError("tags: the maximum number of tags per resource is %d", maxResourceTags)
		}
		return set(merged)
	}); err != nil {
		return nil, err
	}
	return &types.TagResourceOutput{}, nil
}

func (s *Service) UntagResource(in *types.UntagResourceInput) (*types.UntagResourceOutput, error) {
	if in == nil {
		return nil, invalidParameterError("resourceArn is required")
	}
	if err := s.withTaggable(in.ResourceArn, func(cur []types.Tag, set func([]types.Tag) error) error {
		if len(cur) == 0 || len(in.TagKeys) == 0 {
			return set(cur)
		}
		var out []types.Tag
		for _, t := range cur {
			if !slices.Contains(in.TagKeys, t.Key) {
				out = append(out, t)
			}
		}
		return set(cloneTags(out))
	}); err != nil {
		return nil, err
	}
	return &types.UntagResourceOutput{}, nil
}

func (s *Service) ListTagsForResource(in *types.ListTagsForResourceInput) (*types.ListTagsForResourceOutput, error) {
	if in == nil {
		return nil, invalidParameterError("resourceArn is required")
	}
	var tags []types.Tag
	if err := s.withTaggable(in.ResourceArn, func(cur []types.Tag, _ func([]types.Tag) error) error {
		tags = cloneTags(cur)
		return nil
	}); err != nil {
		return nil, err
	}
	return &types.ListTagsForResourceOutput{Tags: tags}, nil
}
