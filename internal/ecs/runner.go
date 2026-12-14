package ecs

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/engine"
	"github.com/aircwo-systems/tarn/internal/logs"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

const (
	stopContainerTimeout       = 10 * time.Second
	stopTimeoutGracePeriod     = 5 * time.Second
	maxRunTaskCount            = 10
	defaultLogDrainGracePeriod = 2 * time.Second
	healthStableAfter          = 4
	bytesPerMiBRunner          = int64(1024 * 1024)
)

var (
	reconcileTickInterval    = 2 * time.Second
	reconcileMaxInterval     = 15 * time.Second
	reconcileIdleInterval    = 5 * time.Minute
	stoppedTaskRetention     = 5 * time.Minute
	serviceLaunchBackoffBase = 1 * time.Second
	serviceLaunchBackoffMax  = 1 * time.Minute
	inactiveServiceRetention = 1 * time.Hour
	serviceStabilityWindow   = 30 * time.Second
	healthPollInterval       = 500 * time.Millisecond
	healthStablePollInterval = 5 * time.Second
	dependsOnPollInterval    = 25 * time.Millisecond
	dependsOnWaitTimeout     = 10 * time.Minute
)

type taskEngine interface {
	EnsureImageRef(ctx context.Context, ref string) error
	CreateAndStartTaskContainer(ctx context.Context, spec engine.TaskContainerSpec) (*engine.TaskContainerHandle, error)
	WaitTaskContainer(ctx context.Context, containerID string) (int64, error)
	FollowContainerLogs(ctx context.Context, containerID string, since time.Time, onLine func(line string, stderr bool)) error
	ListContainersByLabel(ctx context.Context, selector map[string]string) ([]engine.TaskContainerSummary, error)
	RemoveTaskContainer(ctx context.Context, containerID string) error
	StopContainer(ctx context.Context, containerID string, timeoutSec int) error
	InspectContainerHealth(ctx context.Context, containerID string) (string, error)
	EnsureTaskVolume(ctx context.Context, name, driver string, driverOpts, labels map[string]string) error
	TaskVolumeExists(ctx context.Context, name string) (bool, error)
	RemoveTaskVolume(ctx context.Context, name string) error
	ListTaskVolumesByLabel(ctx context.Context, selector map[string]string) ([]engine.TaskVolumeSummary, error)
}
type logSink interface {
	CreateLogGroup(name string)
	PutLogEvents(groupName, streamName string, events []logs.LogEvent)
}
type runningTask struct {
	mu                                                      sync.Mutex
	remaining                                               int
	launchComplete, stopRequested                           bool
	essentialExited, serviceKey, correlationID, clusterName string
	spanName, group, taskDefinitionArn                      string
	containerIDs                                            map[string]string
	essential                                               map[string]bool
	stopTimeouts                                            map[string]int
	taskVolumeNames                                         []string
}
type launchBackoffState struct {
	failures                    int
	nextRetry, serviceCreatedAt time.Time
	taskDefinitionArn           string
}
type serviceGate struct{ mu sync.RWMutex }

type Runner struct {
	cfg                     *config.Config
	svc                     *Service
	eng                     taskEngine
	logs                    logSink
	traceStore              *tracesvc.Store
	secretsResolver         SecretsResolver
	ctx, lifecycleCtx       context.Context
	cancel, lifecycleCancel context.CancelFunc
	startedAt               time.Time
	wg, reconcileWG         sync.WaitGroup
	logDrainGracePeriod     time.Duration
	reconcileDone           chan struct{}
	reconcileKick           chan struct{}
	reconcileStopOnce       sync.Once
	stopOnce, startOnce     sync.Once
	stopped                 atomic.Bool
	launchGate              sync.RWMutex
	mu, backoffMu           sync.Mutex
	serviceGatesMu          sync.Mutex
	tasks                   map[string]*runningTask
	launchBackoff           map[string]launchBackoffState
	serviceGates            map[string]*serviceGate
}

func NewRunner(cfg *config.Config, svc *Service, eng taskEngine, sink logSink) *Runner {
	ctx, cancel := context.WithCancel(context.Background())
	lifecycleCtx, lifecycleCancel := context.WithCancel(context.Background())
	return &Runner{
		cfg: cfg, svc: svc, eng: eng, logs: sink, logDrainGracePeriod: defaultLogDrainGracePeriod,
		ctx: ctx, cancel: cancel, lifecycleCtx: lifecycleCtx, lifecycleCancel: lifecycleCancel,
		startedAt: time.Now(), reconcileDone: make(chan struct{}), reconcileKick: make(chan struct{}, 1),
		tasks: map[string]*runningTask{}, launchBackoff: map[string]launchBackoffState{},
		serviceGates: map[string]*serviceGate{},
	}
}

func errOf[T any](_ T, err error) error { return err }
func logIfErr(err error, format string, args ...any) {
	if err != nil {
		log.Printf("[ecs] "+format+": %v", append(args, err)...)
	}
}
func derefBool(p *bool) bool                       { return p != nil && *p }
func (r *Runner) SetTraceStore(ts *tracesvc.Store) { r.traceStore = ts }
func containerDockerName(taskArn, containerName string) string {
	return "tarn-ecs-" + taskIDFromRef(taskArn) + "-" + containerName
}
func (r *Runner) StopTask(ctx context.Context, cluster, taskArn, reason string) error {
	return r.stopTask(ctx, cluster, taskArn, types.TaskStopCodeUserInitiated, reason)
}
func (r *Runner) launchTask(ctx context.Context, cluster *types.Cluster, td *types.TaskDefinition, overrides *types.TaskOverride, launchType, group, serviceName string, tags []types.Tag) (*types.Task, error) {
	return r.launchTaskWithPayload(ctx, cluster, td, overrides, nil, launchType, group, serviceName, "", tags)
}

func (r *Runner) Start() {
	r.startOnce.Do(func() {
		if r.stopped.Load() {
			return
		}
		r.recoverTasks(context.Background())
		if !r.stopped.Load() {
			r.reconcileWG.Add(1)
			go r.reconcileLoop()
		}
	})
}

func (r *Runner) Stop() {
	r.stopOnce.Do(func() {
		r.stopped.Store(true)
		r.cancel()
		r.reconcileStopOnce.Do(func() { close(r.reconcileDone) })
		r.reconcileWG.Wait()
		r.launchGate.Lock()
		r.mu.Lock()
		stops, taskArns := make(map[*runningTask][]string, len(r.tasks)), make([]string, 0, len(r.tasks))
		for taskArn, rt := range r.tasks {
			taskArns = append(taskArns, taskArn)
			r.markRunningTaskStopping(rt)
			stops[rt] = r.taskContainerIDs(rt)
		}
		r.mu.Unlock()
		r.launchGate.Unlock()
		for _, taskArn := range taskArns {
			logIfErr(errOf(r.svc.StopTaskRecord(taskArn, "ECS runner shutting down")), "mark task %s stopped during shutdown", taskArn)
		}
		for rt, ids := range stops {
			r.stopContainerIDs(context.Background(), rt, ids, "during shutdown")
		}
		done := make(chan struct{})
		go func() {
			r.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(stopContainerTimeout):
			log.Printf("[ecs] timed out waiting for task lifecycle cleanup")
		}
		r.lifecycleCancel()
	})
}

func (r *Runner) RunTask(ctx context.Context, in *types.RunTaskInput) (*types.RunTaskOutput, error) {
	if in == nil {
		return nil, invalidParameterError("RunTask input is required")
	}
	if r.stopped.Load() {
		return nil, clientError("ECS runner is shutting down")
	}
	cluster, err := r.svc.ResolveCluster(in.Cluster)
	if err != nil {
		return nil, err
	}
	td, err := r.svc.resolveTaskDefinition(in.TaskDefinition)
	if err != nil {
		return nil, err
	}
	if err := validateTaskDefinition(td); err != nil {
		return nil, invalidParameterError("%v", err)
	}
	if err := validateOverrides(td, in.Overrides); err != nil {
		return nil, err
	}
	if err := validateTags(in.Tags); err != nil {
		return nil, err
	}
	tags := cloneTags(in.Tags)
	if strings.EqualFold(in.PropagateTags, "TASK_DEFINITION") {
		tags = mergeTags(td.Tags, in.Tags)
	}
	if in.Count < 0 || in.Count > maxRunTaskCount {
		return nil, invalidParameterError("Count must be between 0 and %d", maxRunTaskCount)
	}
	out := &types.RunTaskOutput{}
	for range cmp.Or(in.Count, 1) {
		task, err := r.launchTaskWithPayload(ctx, cluster, td, in.Overrides, in.EventPayload, in.LaunchType, in.Group, "", in.CorrelationID, tags)
		if err != nil && task == nil {
			out.Failures = append(out.Failures, types.Failure{Reason: "TaskFailedToStart", Detail: err.Error()})
		} else {
			out.Tasks = append(out.Tasks, *task)
		}
	}
	return out, nil
}

func (r *Runner) stopTask(ctx context.Context, cluster, taskArn, stopCode, reason string) error {
	task, err := r.svc.GetTask(taskArn)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cluster) != "" {
		if c, cerr := r.svc.ResolveCluster(cluster); cerr == nil && task.ClusterArn != c.ClusterArn {
			return clientError("task %s is not in cluster %s", taskArn, cluster)
		}
	}
	if _, err := r.svc.StopTaskRecordWithCode(task.TaskArn, stopCode, reason); err != nil {
		return err
	}
	if rt, ok := r.getRunningTask(task.TaskArn); ok {
		r.stopTaskContainers(ctx, rt, fmt.Sprintf("(task %s)", task.TaskArn))
	}
	return nil
}

func (r *Runner) DrainService(ctx context.Context, cluster *types.Cluster, serviceName string) error {
	if cluster == nil || strings.TrimSpace(serviceName) == "" {
		return fmt.Errorf("cluster and service name are required to drain ECS service")
	}
	ctx = cmp.Or(ctx, context.Background())
	key := serviceKey(cluster.ClusterArn, serviceName)
	gate := r.serviceGate(key)
	gate.mu.Lock()
	defer gate.mu.Unlock()
	r.recordServiceLaunchSuccess(key)

	group := serviceGroup(serviceName)
	for _, task := range r.serviceTasks(cluster.ClusterArn, group) {
		if task.LastStatus != types.TaskStatusStopped {
			if rt, ok := r.getRunningTask(task.TaskArn); ok {
				r.stopTaskContainers(ctx, rt, fmt.Sprintf("(drain service %s)", serviceName))
			}
		}
	}
	selector := selectorForService(r.cfg.AccountID, cluster.ClusterName, serviceName)
	for {
		summaries, err := r.eng.ListContainersByLabel(ctx, selector)
		if err != nil {
			return fmt.Errorf("list service containers while draining: %w", err)
		}
		var live []engine.TaskContainerSummary
		for _, s := range summaries {
			if taskContainerSummaryIsLive(s) {
				live = append(live, s)
			} else {
				logIfErr(r.eng.RemoveTaskContainer(ctx, s.ID), "drain service %s: remove container %s", serviceName, s.ID)
			}
		}
		if len(live) == 0 {
			for _, task := range r.serviceTasks(cluster.ClusterArn, group) {
				if task.LastStatus == types.TaskStatusStopped {
					continue
				}
				if _, tracked := r.getRunningTask(task.TaskArn); !tracked {
					if _, err := r.svc.SetTaskStatus(task.TaskArn, types.TaskStatusStopped); err != nil {
						return err
					}
					continue
				}
				ticker := time.NewTicker(10 * time.Millisecond)
				for _, tracked := r.getRunningTask(task.TaskArn); tracked; _, tracked = r.getRunningTask(task.TaskArn) {
					select {
					case <-ctx.Done():
						ticker.Stop()
						return ctx.Err()
					case <-ticker.C:
					}
				}
				ticker.Stop()
			}
			return nil
		}
		for _, s := range live {
			logIfErr(r.eng.StopContainer(ctx, s.ID, 0), "drain service %s: stop container %s", serviceName, s.ID)
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (r *Runner) serviceGate(key string) *serviceGate {
	r.serviceGatesMu.Lock()
	defer r.serviceGatesMu.Unlock()
	if r.serviceGates[key] == nil {
		r.serviceGates[key] = &serviceGate{}
	}
	return r.serviceGates[key]
}
func (r *Runner) getRunningTask(taskArn string) (*runningTask, bool) {
	r.mu.Lock()
	rt, ok := r.tasks[taskArn]
	r.mu.Unlock()
	return rt, ok
}

func (r *Runner) launchTaskWithPayload(ctx context.Context, cluster *types.Cluster, td *types.TaskDefinition, overrides *types.TaskOverride, eventPayload []byte, launchType, group, serviceName, correlationID string, tags []types.Tag) (*types.Task, error) {
	r.launchGate.RLock()
	defer r.launchGate.RUnlock()
	if r.stopped.Load() {
		return nil, clientError("ECS runner is shutting down")
	}
	if serviceName != "" {
		gate := r.serviceGate(serviceKey(cluster.ClusterArn, serviceName))
		gate.mu.RLock()
		defer gate.mu.RUnlock()
		if cur, err := r.svc.store.GetService(cluster.ClusterArn, serviceName); err != nil || cur.Status != types.ServiceStatusActive {
			return nil, clientError("service %s is not active", serviceName)
		}
	}
	launchCtx, cancelLaunch := context.WithCancel(cmp.Or(ctx, context.Background()))
	stopAfter := context.AfterFunc(r.ctx, cancelLaunch)
	defer func() {
		stopAfter()
		cancelLaunch()
	}()
	if err := validateTaskDefinition(td); err != nil {
		return nil, invalidParameterError("%v", err)
	}
	if err := validateOverrides(td, overrides); err != nil {
		return nil, err
	}
	resources, err := resolveTaskContainerResources(applyResourceOverrides(td, overrides))
	if err != nil {
		return nil, invalidParameterError("%v", err)
	}
	task, err := r.svc.NewTaskRecord(cluster, td, overrides, launchType, group)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(correlationID) == "" {
		correlationID = tracesvc.NewCorrelationID()
	}
	logIfErr(errOf(r.svc.SetTaskCorrelationID(task.TaskArn, correlationID)), "record correlation id for %s", task.TaskArn)
	if len(tags) > 0 {
		logIfErr(errOf(r.svc.SetTaskTags(task.TaskArn, tags)), "record tags for %s", task.TaskArn)
	}
	essential := make(map[string]bool, len(td.ContainerDefinitions))
	for _, cd := range td.ContainerDefinitions {
		essential[cd.Name] = cd.Essential == nil || *cd.Essential
	}
	rt := &runningTask{
		containerIDs: map[string]string{}, correlationID: correlationID, clusterName: cluster.ClusterName,
		spanName: cmp.Or(serviceName, td.Family), group: group, taskDefinitionArn: td.TaskDefinitionArn,
		essential: essential, stopTimeouts: containerStopTimeouts(td),
	}
	if serviceName != "" {
		rt.serviceKey = serviceKey(cluster.ClusterArn, serviceName)
	}
	r.mu.Lock()
	r.tasks[task.TaskArn] = rt
	r.mu.Unlock()
	if cur, getErr := r.svc.GetTask(task.TaskArn); getErr == nil && cur.DesiredStatus == types.TaskDesiredStatusStopped {
		r.markRunningTaskStopping(rt)
	}
	failLaunch := func(launchErr error, stopExisting bool) (*types.Task, error) {
		rt.mu.Lock()
		essentialExited := rt.essentialExited != ""
		rt.mu.Unlock()
		if !essentialExited {
			_, _ = r.svc.StopTaskRecordWithCode(task.TaskArn, types.TaskStopCodeTaskFailedToStart, launchErr.Error())
		}
		r.markRunningTaskStopping(rt)
		status := types.TaskStatusStopped
		if len(r.taskContainerIDs(rt)) > 0 {
			status = types.TaskStatusStopping
		}
		logIfErr(errOf(r.svc.SetTaskStatus(task.TaskArn, status)), "set failed task %s %s", task.TaskArn, status)
		r.completeLaunch(task.TaskArn, rt)
		if stopExisting {
			r.stopContainerIDs(context.Background(), rt, r.taskContainerIDs(rt), fmt.Sprintf("(failed launch %s)", task.TaskArn))
		}
		if refreshed, err := r.svc.GetTask(task.TaskArn); err == nil {
			return refreshed, launchErr
		}
		return task, launchErr
	}
	if rt.taskVolumeNames, err = r.resolveAndEnsureVolumes(launchCtx, td, task.TaskArn); err != nil {
		return failLaunch(err, false)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, len(td.ContainerDefinitions))
	for _, cd := range td.ContainerDefinitions {
		wg.Add(1)
		go func(cd types.ContainerDefinition) {
			defer wg.Done()
			for _, dep := range cd.DependsOn {
				if err := r.waitForDependency(launchCtx, task.TaskArn, dep); err != nil {
					errCh <- fmt.Errorf("container %s: %w", cd.Name, err)
					return
				}
			}
			if err := r.startContainer(launchCtx, cluster, task, td, cd, overrides, eventPayload, serviceName, resources[cd.Name], rt); err != nil {
				_, _ = r.svc.SetContainerExitCode(task.TaskArn, cd.Name, nil, err.Error())
				_, _ = r.svc.SetContainerStatus(task.TaskArn, cd.Name, types.TaskStatusStopped)
				errCh <- err
			}
		}(cd)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			return failLaunch(err, true)
		}
	}
	if remaining, stopping := r.completeLaunch(task.TaskArn, rt); remaining > 0 {
		if stopping || r.stopped.Load() {
			_, _ = r.svc.SetTaskStatus(task.TaskArn, types.TaskStatusStopping)
			r.stopContainerIDs(context.Background(), rt, r.taskContainerIDs(rt), fmt.Sprintf("(stopped during launch %s)", task.TaskArn))
		} else if rec, allowed, err := r.svc.SetTaskRunningIfDesired(task.TaskArn); err != nil {
			logIfErr(err, "set task %s running", task.TaskArn)
		} else if !allowed {
			_, _ = r.svc.SetTaskStatus(task.TaskArn, types.TaskStatusStopping)
			r.stopTaskContainers(context.Background(), rt, fmt.Sprintf("(stopped during launch %s)", task.TaskArn))
		} else if r.traceStore != nil && rec != nil {
			startedAt := rec.CreatedAt
			if rec.StartedAt != nil {
				startedAt = *rec.StartedAt
			}
			r.addTaskTrace(rt, startedAt, 0, "ok", ecsTraceMeta(rt, rec))
		}
	}
	if refreshed, err := r.svc.GetTask(task.TaskArn); err == nil {
		return refreshed, nil
	}
	return task, nil
}

func (r *Runner) startContainer(ctx context.Context, cluster *types.Cluster, task *types.Task, td *types.TaskDefinition, cd types.ContainerDefinition, overrides *types.TaskOverride, eventPayload []byte, serviceName string, resources taskContainerResources, rt *runningTask) error {
	rt.mu.Lock()
	stoppedBefore := rt.stopRequested || r.stopped.Load()
	rt.mu.Unlock()
	if stoppedBefore {
		return clientError("task %s was stopped before container %s could start", task.TaskArn, cd.Name)
	}
	override := ContainerOverrideFor(overrides, cd.Name)
	env, err := r.resolveContainerEnvironment(cd, override)
	if err != nil {
		return err
	}
	if err := r.eng.EnsureImageRef(ctx, cd.Image); err != nil {
		return fmt.Errorf("image %s: %w", cd.Image, err)
	}
	ports, fixedHostPorts := make([]int, 0, len(cd.PortMappings)), map[int]int(nil)
	for _, pm := range cd.PortMappings {
		ports = append(ports, pm.ContainerPort)
		if pm.HostPort != 0 {
			if fixedHostPorts == nil {
				fixedHostPorts = make(map[int]int, len(cd.PortMappings))
			}
			fixedHostPorts[pm.ContainerPort] = pm.HostPort
		}
	}
	var capAdd, capDrop []string
	var initEnabled bool
	var shmSize int64
	var tmpfs map[string]string
	if lp := cd.LinuxParameters; lp != nil {
		initEnabled = derefBool(lp.InitProcessEnabled)
		if lp.Capabilities != nil {
			capAdd, capDrop = lp.Capabilities.Add, lp.Capabilities.Drop
		}
		if lp.SharedMemorySize > 0 {
			shmSize = int64(lp.SharedMemorySize) * bytesPerMiBRunner
		}
		if len(lp.Tmpfs) > 0 {
			tmpfs = make(map[string]string, len(lp.Tmpfs))
			for _, tf := range lp.Tmpfs {
				opts := "rw"
				if tf.Size > 0 {
					opts = fmt.Sprintf("rw,size=%dm", tf.Size)
				}
				if len(tf.MountOptions) > 0 {
					opts += "," + strings.Join(tf.MountOptions, ",")
				}
				tmpfs[tf.ContainerPath] = opts
			}
		}
	}
	extraHosts := make([]string, 0, len(cd.ExtraHosts))
	for _, h := range cd.ExtraHosts {
		if h.Hostname != "" && h.IpAddress != "" {
			extraHosts = append(extraHosts, h.Hostname+":"+h.IpAddress)
		}
	}
	handle, err := r.eng.CreateAndStartTaskContainer(ctx, engine.TaskContainerSpec{
		Image: cd.Image, Name: containerDockerName(task.TaskArn, cd.Name),
		Command: resolveCommand(cd, override), Entrypoint: cd.EntryPoint, Env: env,
		CPU: resources.cpu, Memory: resources.memory, MemoryReservation: resources.memoryReservation,
		NetworkMode: td.NetworkMode, Ports: ports, FixedHostPorts: fixedHostPorts,
		Labels: taskLabels(r.cfg.AccountID, cluster.ClusterName, serviceName, task.TaskArn),
		Region: r.cfg.Region, EventPayload: slices.Clone(eventPayload),
		AccountID: r.cfg.AccountID, CorrelationID: rt.correlationID,
		WorkingDirectory: cd.WorkingDirectory, User: cd.User, StopTimeout: cd.StopTimeout,
		Ulimits: cd.Ulimits, DockerLabels: cd.DockerLabels,
		ReadonlyRootFilesystem: derefBool(cd.ReadonlyRootFilesystem),
		Privileged:             derefBool(cd.Privileged), InitProcessEnabled: initEnabled,
		CapAdd: capAdd, CapDrop: capDrop, ShmSize: shmSize, Tmpfs: tmpfs,
		Hostname: cd.Hostname, DNSServers: cd.DnsServers, ExtraHosts: extraHosts,
		Interactive: derefBool(cd.Interactive), PseudoTerminal: derefBool(cd.PseudoTerminal),
		Binds:       resolveContainerMounts(td, task.TaskArn, r.cfg.AccountID, cd),
		VolumesFrom: resolveVolumesFrom(task.TaskArn, cd), HealthCheck: cd.HealthCheck,
	})
	if err != nil {
		return fmt.Errorf("start container %s: %w", cd.Name, err)
	}
	logIfErr(errOf(r.svc.SetContainerID(task.TaskArn, cd.Name, handle.ID)), "record runtime ID for %s/%s", task.TaskArn, cd.Name)
	rt.mu.Lock()
	rt.containerIDs[cd.Name] = handle.ID
	rt.remaining++
	stopping := rt.stopRequested || r.stopped.Load()
	rt.mu.Unlock()

	logIfErr(errOf(r.svc.SetContainerNetworkBindings(task.TaskArn, cd.Name, handle.NetworkBindings)), "record network bindings for %s/%s", task.TaskArn, cd.Name)
	status := types.TaskStatusRunning
	if stopping {
		status = types.TaskStatusStopping
	}
	logIfErr(errOf(r.svc.SetContainerStatus(task.TaskArn, cd.Name, status)), "record container status for %s/%s", task.TaskArn, cd.Name)
	exited := r.spawnLifecycle(task.TaskArn, cd.Name, handle.ID, resolveLogGroup(td, cd), taskIDFromRef(task.TaskArn)+"/"+cd.Name, time.Time{}, rt)
	if cd.HealthCheck != nil && !stopping {
		r.spawnHealthPoller(task.TaskArn, cd.Name, handle.ID, rt, exited)
	}
	if stopping {
		r.stopContainerIDs(context.Background(), rt, []string{handle.ID}, fmt.Sprintf("(stopped during launch %s)", task.TaskArn))
	}
	return nil
}

func (r *Runner) markRunningTaskStopping(rt *runningTask) {
	if rt != nil {
		rt.mu.Lock()
		rt.stopRequested = true
		rt.mu.Unlock()
	}
}
func (r *Runner) stopTaskContainers(ctx context.Context, rt *runningTask, detail string) {
	r.markRunningTaskStopping(rt)
	r.stopContainerIDs(ctx, rt, r.taskContainerIDs(rt), detail)
}
func (r *Runner) taskContainerIDs(rt *runningTask) []string {
	if rt == nil {
		return nil
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	ids := make([]string, 0, len(rt.containerIDs))
	for _, id := range rt.containerIDs {
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}
func (r *Runner) completeLaunch(taskArn string, rt *runningTask) (int, bool) {
	rt.mu.Lock()
	rt.launchComplete = true
	remaining, stopping := rt.remaining, rt.stopRequested
	rt.mu.Unlock()
	if remaining <= 0 {
		r.finishTask(taskArn, rt)
	}
	return remaining, stopping
}
func (r *Runner) finishTask(taskArn string, rt *runningTask) {
	logIfErr(errOf(r.svc.SetTaskStatus(taskArn, types.TaskStatusStopped)), "record task %s stopped", taskArn)
	logIfErr(errOf(r.svc.SetTaskDesiredStatus(taskArn, types.TaskDesiredStatusStopped)), "record task %s desired-stopped", taskArn)
	r.recordTaskStoppedTrace(taskArn, rt)
	select {
	case r.reconcileKick <- struct{}{}:
	default:
	}
	r.mu.Lock()
	if r.tasks[taskArn] == rt {
		delete(r.tasks, taskArn)
	}
	r.mu.Unlock()
	for _, name := range rt.taskVolumeNames {
		logIfErr(r.eng.RemoveTaskVolume(context.Background(), name), "remove task volume %s for %s", name, taskArn)
	}
}

func (r *Runner) addTaskTrace(rt *runningTask, startedAt time.Time, durationMs int64, status string, meta map[string]string) {
	httpStatus := 200
	if status == "error" {
		httpStatus = 500
	}
	r.traceStore.Add(&tracesvc.Trace{
		ID: uuid.NewString()[:8], CorrelationID: rt.correlationID, StartedAt: startedAt,
		DurationMs: durationMs, Status: httpStatus, Method: "ECS",
		Path:  fmt.Sprintf("/ecs/%s/%s", rt.clusterName, rt.spanName),
		Spans: []tracesvc.Span{{Kind: "ecs", Name: rt.spanName, DurationMs: durationMs, Status: status, Meta: meta}},
	})
}
func (r *Runner) recordTaskStoppedTrace(taskArn string, rt *runningTask) {
	if r.traceStore == nil || rt == nil {
		return
	}
	task, err := r.svc.GetTask(taskArn)
	if err != nil {
		return
	}
	meta := ecsTraceMeta(rt, task)
	if task.StoppedReason != "" {
		meta["stoppedReason"] = task.StoppedReason
	}
	rt.mu.Lock()
	stopRequested, essentialExited := rt.stopRequested || r.stopped.Load(), rt.essentialExited
	rt.mu.Unlock()
	if stopRequested && essentialExited == "" {
		meta["stopRequested"] = "true"
	}
	status := "ok"
	for _, c := range task.Containers {
		if (rt.essential != nil && !rt.essential[c.Name]) || (essentialExited != "" && c.Name != essentialExited) {
			continue
		}
		if (essentialExited != "" || !stopRequested) && (c.ExitCode == nil || *c.ExitCode != 0) {
			status = "error"
		}
		if c.ExitCode != nil {
			meta["exitCode"] = strconv.FormatInt(*c.ExitCode, 10)
		}
		if c.Reason != "" {
			if _, ok := meta["stoppedReason"]; !ok {
				meta["stoppedReason"] = c.Reason
			}
		}
	}
	var durationMs int64
	startedAt := task.CreatedAt
	if task.StartedAt != nil {
		startedAt = *task.StartedAt
		if task.StoppedAt != nil {
			durationMs = task.StoppedAt.Sub(*task.StartedAt).Milliseconds()
		}
	}
	r.addTaskTrace(rt, startedAt, durationMs, status, meta)
}
func ecsTraceMeta(rt *runningTask, task *types.Task) map[string]string {
	meta := map[string]string{
		"cluster": rt.clusterName, "taskArn": task.TaskArn,
		"taskDefinitionArn": rt.taskDefinitionArn, "correlationId": rt.correlationID,
	}
	if rt.group != "" {
		meta["group"] = rt.group
	}
	var ports []string
	for _, c := range task.Containers {
		for _, nb := range c.NetworkBindings {
			ports = append(ports, strconv.Itoa(nb.HostPort))
		}
	}
	if len(ports) > 0 {
		meta["hostPorts"] = strings.Join(ports, ",")
	}
	return meta
}

func (r *Runner) stopContainerIDs(ctx context.Context, rt *runningTask, ids []string, detail string) {
	if len(ids) == 0 {
		return
	}
	timeouts, maxSec := make(map[string]int, len(ids)), 0
	if rt != nil {
		rt.mu.Lock()
		for name, id := range rt.containerIDs {
			if secs := rt.stopTimeouts[name]; secs > 0 {
				timeouts[id] = secs
			}
		}
		rt.mu.Unlock()
	}
	for _, id := range ids {
		timeouts[id] = cmp.Or(timeouts[id], engine.DefaultStopTimeoutSec)
		maxSec = max(maxSec, timeouts[id])
	}
	stopCtx, cancel := context.WithTimeout(cmp.Or(ctx, context.Background()), time.Duration(maxSec)*time.Second+stopTimeoutGracePeriod)
	defer cancel()
	seen := make(map[string]struct{}, len(ids))
	var wg sync.WaitGroup
	for _, id := range ids {
		if _, dup := seen[id]; id == "" || dup {
			continue
		}
		seen[id] = struct{}{}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			logIfErr(r.eng.StopContainer(stopCtx, id, timeouts[id]), "stop container %s %s", id, detail)
		}(id)
	}
	wg.Wait()
}
func containerStopTimeouts(td *types.TaskDefinition) map[string]int {
	out := map[string]int{}
	if td != nil {
		for _, cd := range td.ContainerDefinitions {
			if cd.StopTimeout > 0 {
				out[cd.Name] = cd.StopTimeout
			}
		}
	}
	return out
}

func (r *Runner) recoverTasks(ctx context.Context) {
	if isNilTaskEngine(r.eng) {
		return
	}
	summaries, err := r.eng.ListContainersByLabel(ctx, selectorForAccount(r.cfg.AccountID))
	if err != nil {
		logIfErr(err, "startup recovery: list account containers")
		return
	}
	slices.SortFunc(summaries, func(a, b engine.TaskContainerSummary) int { return cmp.Compare(a.ID, b.ID) })
	persisted := r.svc.store.ListTasks("")
	tasksByARN := make(map[string]*types.Task, len(persisted))
	for _, task := range persisted {
		tasksByARN[task.TaskArn] = task
	}
	matched, matchedIDs := make(map[string]map[string]engine.TaskContainerSummary, len(persisted)), make(map[string]bool, len(summaries))
	for _, s := range summaries {
		taskARN := strings.TrimSpace(s.Labels[labelTaskArn])
		task := tasksByARN[taskARN]
		if task == nil || task.LastStatus == types.TaskStatusStopped {
			continue
		}
		name := recoveredContainerName(task, s, matched[taskARN])
		if name == "" {
			log.Printf("[ecs] startup recovery: cannot match container %s to task %s", s.ID, taskARN)
			continue
		}
		if matched[taskARN] == nil {
			matched[taskARN] = map[string]engine.TaskContainerSummary{}
		}
		if _, dup := matched[taskARN][name]; dup {
			log.Printf("[ecs] startup recovery: duplicate container %s for task %s container %s", s.ID, taskARN, name)
			continue
		}
		matched[taskARN][name], matchedIDs[s.ID] = s, true
	}
	for _, task := range persisted {
		r.recoverTask(ctx, task, matched[task.TaskArn])
	}
	for _, s := range summaries {
		if !matchedIDs[s.ID] && s.ID != "" {
			if s.State == "running" {
				logIfErr(r.eng.StopContainer(ctx, s.ID, 0), "startup recovery: stop orphan container %s", s.ID)
			}
			logIfErr(r.eng.RemoveTaskContainer(ctx, s.ID), "startup recovery: remove orphan container %s", s.ID)
		}
	}
	r.recoverOrphanTaskVolumes(ctx, tasksByARN)
}
func (r *Runner) recoverOrphanTaskVolumes(ctx context.Context, tasksByARN map[string]*types.Task) {
	if isNilTaskEngine(r.eng) {
		return
	}
	volumes, err := r.eng.ListTaskVolumesByLabel(ctx, selectorForAccountTaskVolumes(r.cfg.AccountID))
	if err != nil {
		logIfErr(err, "startup recovery: list task volumes")
		return
	}
	for _, vol := range volumes {
		taskArn := strings.TrimSpace(vol.Labels[labelTaskArn])
		if taskArn == "" {
			continue
		}
		if task := tasksByARN[taskArn]; task != nil && task.LastStatus != types.TaskStatusStopped {
			continue
		}
		logIfErr(r.eng.RemoveTaskVolume(ctx, vol.Name), "startup recovery: remove orphan volume %s", vol.Name)
	}
}
func isNilTaskEngine(eng taskEngine) bool {
	if eng == nil {
		return true
	}
	v := reflect.ValueOf(eng)
	return v.Kind() == reflect.Ptr && v.IsNil()
}
func recoveredContainerName(task *types.Task, s engine.TaskContainerSummary, assigned map[string]engine.TaskContainerSummary) string {
	if task == nil {
		return ""
	}
	for _, c := range task.Containers {
		if _, used := assigned[c.Name]; !used && c.ContainerID == s.ID {
			return c.Name
		}
	}
	for _, name := range s.Names {
		name = strings.TrimPrefix(name, "/")
		for _, c := range task.Containers {
			if _, used := assigned[c.Name]; !used && name == containerDockerName(task.TaskArn, c.Name) {
				return c.Name
			}
		}
	}
	if len(task.Containers) == 1 && assigned == nil {
		return task.Containers[0].Name
	}
	return ""
}
func (r *Runner) recoverTask(ctx context.Context, task *types.Task, summaries map[string]engine.TaskContainerSummary) {
	if task == nil || task.LastStatus == types.TaskStatusStopped {
		return
	}
	td, err := r.svc.resolveTaskDefinition(task.TaskDefinitionArn)
	logIfErr(err, "startup recovery: resolve task definition for %s", task.TaskArn)
	rt := &runningTask{containerIDs: map[string]string{}, launchComplete: true, stopTimeouts: containerStopTimeouts(td)}
	if svcName, ok := strings.CutPrefix(task.Group, "service:"); ok {
		rt.serviceKey = serviceKey(task.ClusterArn, svcName)
	}
	var stopIDs []string
	missing, hasRunning := 0, false
	for _, c := range task.Containers {
		s, ok := summaries[c.Name]
		if !ok {
			missing++
			if _, err := r.svc.SetContainerStatus(task.TaskArn, c.Name, types.TaskStatusStopped); err == nil {
				_, _ = r.svc.SetContainerExitCode(task.TaskArn, c.Name, nil, "container missing during ECS runner recovery")
			}
			continue
		}
		rt.containerIDs[c.Name] = s.ID
		rt.remaining++
		if c.ContainerID != s.ID {
			logIfErr(errOf(r.svc.SetContainerID(task.TaskArn, c.Name, s.ID)), "startup recovery: record runtime ID for %s/%s", task.TaskArn, c.Name)
		}
		if s.State == "running" {
			hasRunning = true
			if task.DesiredStatus == types.TaskDesiredStatusStopped {
				stopIDs = append(stopIDs, s.ID)
			} else {
				logIfErr(errOf(r.svc.SetContainerStatus(task.TaskArn, c.Name, types.TaskStatusRunning)), "startup recovery: record running status for %s/%s", task.TaskArn, c.Name)
			}
		}
	}
	if missing > 0 {
		logIfErr(errOf(r.svc.StopTaskRecord(task.TaskArn, "container missing during ECS runner recovery")), "startup recovery: mark task %s desired-stopped", task.TaskArn)
		for _, s := range summaries {
			if s.State == "running" && !slices.Contains(stopIDs, s.ID) {
				stopIDs = append(stopIDs, s.ID)
			}
		}
	}
	if rt.remaining == 0 {
		_, _ = r.svc.SetTaskStatus(task.TaskArn, types.TaskStatusStopped)
		_, _ = r.svc.SetTaskDesiredStatus(task.TaskArn, types.TaskDesiredStatusStopped)
		return
	}
	if missing > 0 {
		_, _ = r.svc.SetTaskStatus(task.TaskArn, types.TaskStatusStopping)
	} else if hasRunning && task.DesiredStatus != types.TaskDesiredStatusStopped {
		_, _ = r.svc.SetTaskStatus(task.TaskArn, types.TaskStatusRunning)
	}
	r.mu.Lock()
	r.tasks[task.TaskArn] = rt
	r.mu.Unlock()
	for _, c := range task.Containers {
		s, ok := summaries[c.Name]
		if !ok {
			continue
		}
		var cd *types.ContainerDefinition
		if td != nil {
			if i := slices.IndexFunc(td.ContainerDefinitions, func(d types.ContainerDefinition) bool { return d.Name == c.Name }); i >= 0 {
				cd = &td.ContainerDefinitions[i]
			}
		}
		logGroup := "/ecs/recovered"
		if cd != nil {
			logGroup = resolveLogGroup(td, *cd)
		} else if family, _, _, err := parseTaskDefinitionRef(task.TaskDefinitionArn); err == nil && family != "" {
			logGroup = "/ecs/" + family
		}
		exited := r.spawnLifecycle(task.TaskArn, c.Name, s.ID, logGroup, taskIDFromRef(task.TaskArn)+"/"+c.Name, r.startedAt, rt)
		if cd != nil && cd.HealthCheck != nil && task.DesiredStatus != types.TaskDesiredStatusStopped {
			r.spawnHealthPoller(task.TaskArn, c.Name, s.ID, rt, exited)
		}
	}
	stopCtx, cancel := context.WithTimeout(ctx, stopContainerTimeout)
	defer cancel()
	for _, id := range stopIDs {
		logIfErr(r.eng.StopContainer(stopCtx, id, 0), "startup recovery: stop desired-stopped container %s", id)
	}
}

func (r *Runner) spawnLifecycle(taskArn, containerName, containerID, logGroup, streamName string, since time.Time, rt *runningTask) <-chan struct{} {
	pumpCtx, pumpCancel := context.WithCancel(r.lifecycleCtx)
	pumpDone, exited := make(chan struct{}), make(chan struct{})
	r.wg.Add(2)
	go func() {
		defer r.wg.Done()
		defer close(pumpDone)
		r.pumpLogs(pumpCtx, logGroup, streamName, containerID, since)
	}()
	go func() {
		defer r.wg.Done()
		exitCode, waitErr := r.eng.WaitTaskContainer(r.lifecycleCtx, containerID)
		close(exited)
		var ec *int64
		reason := ""
		if waitErr == nil {
			ec = &exitCode
		} else {
			reason = waitErr.Error()
		}
		logIfErr(errOf(r.svc.SetContainerExitCode(taskArn, containerName, ec, reason)), "record exit code for %s/%s", taskArn, containerName)
		logIfErr(errOf(r.svc.SetContainerStatus(taskArn, containerName, types.TaskStatusStopped)), "record container status for %s/%s", taskArn, containerName)
		r.logContainerExit(logGroup, streamName, containerName, ec, reason, rt)
		r.handleEssentialContainerExit(taskArn, containerName, rt)
		select {
		case <-pumpDone:
		case <-time.After(r.logDrainGracePeriod):
		}
		pumpCancel()
		<-pumpDone
		_ = r.eng.RemoveTaskContainer(context.Background(), containerID)
		rt.mu.Lock()
		delete(rt.containerIDs, containerName)
		rt.mu.Unlock()
		r.onContainerFinished(taskArn)
	}()
	return exited
}

func (r *Runner) logContainerExit(logGroup, streamName, containerName string, ec *int64, reason string, rt *runningTask) {
	rt.mu.Lock()
	stopRequested, essential := rt.stopRequested, rt.essential == nil || rt.essential[containerName]
	rt.mu.Unlock()
	if stopRequested || r.stopped.Load() || !essential || (ec != nil && *ec == 0) {
		return
	}
	msg := fmt.Sprintf("container %q stopped without an exit code", containerName)
	if ec != nil {
		msg = fmt.Sprintf("container %q exited with code %d", containerName, *ec)
	}
	if reason != "" {
		msg += ": " + reason
	}
	r.logs.CreateLogGroup(logGroup)
	r.logs.PutLogEvents(logGroup, streamName, []logs.LogEvent{{
		Timestamp: time.Now().UTC(), Message: msg, Level: logs.LevelERROR, Source: logs.SourceRuntime, StreamName: streamName,
	}})
}

func (r *Runner) handleEssentialContainerExit(taskArn, containerName string, rt *runningTask) {
	rt.mu.Lock()
	if (rt.essential != nil && !rt.essential[containerName]) || rt.stopRequested || rt.essentialExited != "" || r.stopped.Load() {
		rt.mu.Unlock()
		return
	}
	rt.essentialExited, rt.stopRequested = containerName, true
	var others []string
	for name, id := range rt.containerIDs {
		if name != containerName {
			others = append(others, id)
		}
	}
	rt.mu.Unlock()
	logIfErr(errOf(r.svc.StopTaskRecordWithCode(taskArn, types.TaskStopCodeEssentialContainerExited, "Essential container in task exited")), "mark task %s stopped after essential container %s exited", taskArn, containerName)
	if len(others) > 0 {
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			r.stopContainerIDs(context.Background(), rt, others, fmt.Sprintf("(essential container %s exited in %s)", containerName, taskArn))
		}()
	}
}

func (r *Runner) onContainerFinished(taskArn string) {
	rt, ok := r.getRunningTask(taskArn)
	if !ok {
		return
	}
	rt.mu.Lock()
	rt.remaining--
	done := rt.launchComplete && rt.remaining <= 0
	rt.mu.Unlock()
	if !done {
		return
	}
	if rt.serviceKey != "" {
		if cur, err := r.svc.GetTask(taskArn); err == nil && (cur.DesiredStatus == types.TaskDesiredStatusRunning || cur.StopCode == types.TaskStopCodeEssentialContainerExited) {
			if cur.StartedAt != nil && time.Since(*cur.StartedAt) >= serviceStabilityWindow {
				r.recordServiceLaunchSuccess(rt.serviceKey)
			} else {
				r.recordServiceLaunchFailureForService(rt.serviceKey, nil, time.Now())
			}
		}
	}
	r.finishTask(taskArn, rt)
}

func (r *Runner) pumpLogs(ctx context.Context, logGroup, streamName, containerID string, since time.Time) {
	r.logs.CreateLogGroup(logGroup)
	err := r.eng.FollowContainerLogs(ctx, containerID, since, func(line string, stderr bool) {
		r.logs.PutLogEvents(logGroup, streamName, []logs.LogEvent{{
			Timestamp: time.Now().UTC(), Message: line, Level: logs.DetectContainerLevel(line, stderr),
			Source: logs.SourceOutput, StreamName: streamName,
		}})
	})
	if err != nil && ctx.Err() == nil {
		logIfErr(err, "log pump for container %s ended", containerID)
	}
}

func (r *Runner) spawnHealthPoller(taskArn, containerName, containerID string, rt *runningTask, exited <-chan struct{}) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(healthPollInterval)
		defer ticker.Stop()
		var last string
		unchanged := 0
		for {
			select {
			case <-r.lifecycleCtx.Done():
				return
			case <-exited:
				return
			case <-ticker.C:
			}
			dockerStatus, err := r.eng.InspectContainerHealth(r.lifecycleCtx, containerID)
			if err != nil {
				return
			}
			status := map[string]string{"healthy": types.HealthStatusHealthy, "unhealthy": types.HealthStatusUnhealthy, "starting": types.HealthStatusUnknown}[dockerStatus]
			if status == "" {
				continue
			}
			if status == last {
				if unchanged++; unchanged == healthStableAfter {
					ticker.Reset(healthStablePollInterval)
				}
				continue
			}
			if last != "" {
				ticker.Reset(healthPollInterval)
			}
			last, unchanged = status, 0
			task, err := r.svc.SetContainerHealthStatus(taskArn, containerName, status)
			if err != nil {
				return
			}
			if status == types.HealthStatusUnhealthy {
				if rt != nil && (rt.essential == nil || rt.essential[containerName]) {
					if _, err := r.svc.StopTaskRecord(taskArn, "Task failed container health checks"); err == nil {
						r.stopTaskContainers(context.Background(), rt, fmt.Sprintf("(health check failed %s)", taskArn))
					} else {
						logIfErr(err, "mark task %s stopped after health check failure", taskArn)
					}
				}
				return
			}
			if task != nil && task.LastStatus == types.TaskStatusStopped {
				return
			}
		}
	}()
}

func (r *Runner) waitForDependency(ctx context.Context, taskArn string, dep types.ContainerDependency) error {
	interval, maxInterval := dependsOnPollInterval, 20*dependsOnPollInterval
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	deadline := time.Now().Add(dependsOnWaitTimeout)
	for {
		task, err := r.svc.GetTask(taskArn)
		if err != nil {
			return fmt.Errorf("resolve dependency container %s: %w", dep.ContainerName, err)
		}
		idx := slices.IndexFunc(task.Containers, func(c types.TaskContainer) bool { return c.Name == dep.ContainerName })
		if idx < 0 {
			return fmt.Errorf("dependency container %s not found on task", dep.ContainerName)
		}
		c := &task.Containers[idx]
		switch dep.Condition {
		case types.ContainerConditionStart:
			if c.LastStatus != "" && c.LastStatus != types.TaskStatusProvisioning {
				return nil
			}
		case types.ContainerConditionComplete:
			if c.LastStatus == types.TaskStatusStopped {
				return nil
			}
		case types.ContainerConditionSuccess:
			if c.LastStatus == types.TaskStatusStopped {
				if c.ExitCode != nil && *c.ExitCode == 0 {
					return nil
				}
				return fmt.Errorf("dependency container %s did not exit successfully (condition SUCCESS)", dep.ContainerName)
			}
		case types.ContainerConditionHealthy:
			if c.HealthStatus == types.HealthStatusHealthy {
				return nil
			}
		default:
			return fmt.Errorf("unsupported dependsOn condition %q", dep.Condition)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for dependency container %s (condition %s)", dep.ContainerName, dep.Condition)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if interval < maxInterval {
				interval = min(interval*2, maxInterval)
				ticker.Reset(interval)
			}
		}
	}
}

func (r *Runner) reconcileLoop() {
	defer r.reconcileWG.Done()
	interval := reconcileTickInterval
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		kicked := false
		select {
		case <-r.reconcileDone:
			return
		case <-timer.C:
		case <-r.reconcileKick:
			kicked = true
		case <-r.svc.serviceChanged:
			kicked = true
		}
		switch active := r.reconcileOnce(r.ctx); {
		case active == 0:
			interval = reconcileIdleInterval
		case kicked || interval >= reconcileIdleInterval:
			interval = reconcileTickInterval
		default:
			interval = min(interval*2, max(reconcileMaxInterval, reconcileTickInterval))
		}
		timer.Reset(interval)
	}
}

func (r *Runner) reconcileOnce(ctx context.Context) (active int) {
	logIfErr(errOf(r.svc.store.PruneStoppedTasks(time.Now().UTC().Add(-stoppedTaskRetention))), "reconcile: prune stopped tasks")
	logIfErr(errOf(r.svc.store.PruneInactiveServices(time.Now().UTC().Add(-inactiveServiceRetention))), "reconcile: prune inactive services")
	for _, cluster := range r.svc.store.ListClusters() {
		for _, svc := range r.svc.store.ListServices(cluster.ClusterArn) {
			if svc.Status == types.ServiceStatusActive {
				active++
				r.reconcileService(ctx, cluster, svc)
			}
		}
	}
	return active
}

func (r *Runner) reconcileService(ctx context.Context, cluster *types.Cluster, svc *types.ECSService) {
	if cluster == nil || svc == nil {
		return
	}
	fresh, err := r.svc.store.GetService(cluster.ClusterArn, svc.ServiceName)
	if err != nil {
		logIfErr(err, "reconcile: load service %s", svc.ServiceName)
		return
	}
	svc = fresh
	summaries, err := r.eng.ListContainersByLabel(ctx, selectorForService(r.cfg.AccountID, cluster.ClusterName, svc.ServiceName))
	if err != nil {
		logIfErr(err, "reconcile: list containers for service %s", svc.ServiceName)
		return
	}
	running := 0
	for _, c := range summaries {
		if c.State == "running" {
			running++
		}
	}
	group := serviceGroup(svc.ServiceName)
	defer func() {
		pending := 0
		for _, t := range r.svc.store.ListTasks(cluster.ClusterArn) {
			if t.Group == group && (t.LastStatus == types.TaskStatusProvisioning || t.LastStatus == types.TaskStatusPending) {
				pending++
			}
		}
		logIfErr(errOf(r.svc.SetServiceCounts(cluster, svc.ServiceName, running, pending)), "reconcile: update counts for service %s", svc.ServiceName)
	}()

	tasks := r.serviceTasks(cluster.ClusterArn, group)
	var activeTasks []*types.Task
	for _, t := range tasks {
		if t != nil && t.LastStatus != types.TaskStatusStopped && t.DesiredStatus != types.TaskDesiredStatusStopped {
			activeTasks = append(activeTasks, t)
		}
	}
	oldVisible := slices.ContainsFunc(tasks, func(t *types.Task) bool {
		return t != nil && t.TaskDefinitionArn != svc.TaskDefinitionArn && t.LastStatus != types.TaskStatusStopped && t.DesiredStatus == types.TaskDesiredStatusStopped && r.taskHasLiveContainer(t, summaries)
	})
	if oldVisible || len(activeTasks) > svc.DesiredCount {
		if len(activeTasks) > svc.DesiredCount {
			r.stopServiceTasks(ctx, cluster, svc, activeTasks, len(activeTasks)-svc.DesiredCount)
		}
		return
	}
	for _, task := range activeTasks {
		if task.TaskDefinitionArn != svc.TaskDefinitionArn {
			logIfErr(r.stopTask(ctx, cluster.ClusterArn, task.TaskArn, types.TaskStopCodeServiceSchedulerInitiated, "rolling deployment to new task definition"), "reconcile: stop old task %s for service %s", task.TaskArn, svc.ServiceName)
			return
		}
	}
	if len(activeTasks) >= svc.DesiredCount || r.stopped.Load() {
		return
	}
	diff, launchKey := svc.DesiredCount-len(activeTasks), serviceKey(cluster.ClusterArn, svc.ServiceName)
	r.resetStaleLaunchBackoff(launchKey, svc)
	running = max(0, running-r.reapOrphanServiceContainers(ctx, svc.ServiceName, summaries, tasks))
	td, err := r.svc.resolveTaskDefinition(svc.TaskDefinitionArn)
	if err != nil {
		logIfErr(err, "reconcile: resolve task definition for service %s", svc.ServiceName)
		r.recordServiceLaunchFailureForService(launchKey, svc, time.Now())
		return
	}
	var launchTags []types.Tag
	switch strings.ToUpper(svc.PropagateTags) {
	case "SERVICE":
		launchTags = cloneTags(svc.Tags)
	case "TASK_DEFINITION":
		launchTags = cloneTags(td.Tags)
	}
	for range diff {
		if !r.serviceLaunchAllowed(launchKey, time.Now()) {
			return
		}
		launched, err := r.launchTask(ctx, cluster, td, nil, svc.LaunchType, group, svc.ServiceName, launchTags)
		if err != nil {
			logIfErr(err, "reconcile: start task for service %s", svc.ServiceName)
			r.recordServiceLaunchFailureForService(launchKey, svc, time.Now())
			return
		}
		if launched != nil {
			for _, c := range launched.Containers {
				if c.LastStatus == types.TaskStatusRunning {
					running++
				}
			}
		}
	}
}

func (r *Runner) reapOrphanServiceContainers(ctx context.Context, serviceName string, summaries []engine.TaskContainerSummary, tasks []*types.Task) int {
	known := make(map[string]struct{}, len(tasks))
	for _, t := range tasks {
		if t != nil && t.TaskArn != "" {
			known[t.TaskArn] = struct{}{}
		}
	}
	removedRunning := 0
	for _, s := range summaries {
		taskArn := strings.TrimSpace(s.Labels[labelTaskArn])
		if _, ok := known[taskArn]; taskArn == "" || ok {
			continue
		}
		if s.State == "running" {
			removedRunning++
		}
		if taskContainerSummaryIsLive(s) {
			logIfErr(r.eng.StopContainer(ctx, s.ID, 0), "reconcile: stop orphan container %s for service %s", s.ID, serviceName)
		}
		logIfErr(r.eng.RemoveTaskContainer(ctx, s.ID), "reconcile: remove orphan container %s for service %s", s.ID, serviceName)
	}
	return removedRunning
}

func (r *Runner) resetStaleLaunchBackoff(key string, svc *types.ECSService) {
	if key == "" || svc == nil {
		return
	}
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	if state, ok := r.launchBackoff[key]; ok && ((!state.serviceCreatedAt.IsZero() && !state.serviceCreatedAt.Equal(svc.CreatedAt)) || (state.taskDefinitionArn != "" && state.taskDefinitionArn != svc.TaskDefinitionArn)) {
		delete(r.launchBackoff, key)
	}
}
func (r *Runner) serviceLaunchAllowed(key string, now time.Time) bool {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	state, ok := r.launchBackoff[key]
	return !ok || !now.Before(state.nextRetry)
}
func (r *Runner) recordServiceLaunchFailureForService(key string, svc *types.ECSService, now time.Time) {
	if key == "" {
		return
	}
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	state := r.launchBackoff[key]
	if svc != nil {
		state.serviceCreatedAt, state.taskDefinitionArn = svc.CreatedAt, svc.TaskDefinitionArn
	}
	state.failures++
	delay := serviceLaunchBackoffBase
	for i := 1; i < state.failures && delay < serviceLaunchBackoffMax; i++ {
		delay = min(delay*2, serviceLaunchBackoffMax)
	}
	state.nextRetry = now.Add(delay)
	r.launchBackoff[key] = state
}
func (r *Runner) recordServiceLaunchSuccess(key string) {
	if key != "" {
		r.backoffMu.Lock()
		delete(r.launchBackoff, key)
		r.backoffMu.Unlock()
	}
}
func (r *Runner) serviceTasks(clusterArn, group string) []*types.Task {
	var out []*types.Task
	for _, t := range r.svc.store.ListTasks(clusterArn) {
		if t.Group == group {
			out = append(out, t)
		}
	}
	return out
}
func (r *Runner) stopServiceTasks(ctx context.Context, cluster *types.Cluster, svc *types.ECSService, tasks []*types.Task, count int) {
	var old, current []*types.Task
	for _, t := range tasks {
		if t.TaskDefinitionArn != svc.TaskDefinitionArn {
			old = append(old, t)
		} else {
			current = append(current, t)
		}
	}
	for i, t := range append(old, current...) {
		if i >= count {
			break
		}
		logIfErr(r.stopTask(ctx, cluster.ClusterArn, t.TaskArn, types.TaskStopCodeServiceSchedulerInitiated, "scaling down to desired count"), "reconcile: stop task %s", t.TaskArn)
	}
}

func (r *Runner) taskHasLiveContainer(task *types.Task, summaries []engine.TaskContainerSummary) bool {
	if task == nil {
		return false
	}
	containerIDs := make(map[string]struct{}, len(task.Containers))
	for _, c := range task.Containers {
		if c.ContainerID != "" {
			containerIDs[c.ContainerID] = struct{}{}
		}
	}
	terminalIDs, reported := make(map[string]struct{}, len(containerIDs)), false
	for _, s := range summaries {
		if _, matchesID := containerIDs[s.ID]; s.Labels[labelTaskArn] != task.TaskArn && !matchesID {
			continue
		}
		reported = true
		if taskContainerSummaryIsLive(s) {
			return true
		}
		if s.ID != "" {
			terminalIDs[s.ID] = struct{}{}
		}
	}
	if reported {
		allTerminal := true
		for id := range containerIDs {
			if _, ok := terminalIDs[id]; !ok {
				allTerminal = false
				break
			}
		}
		if allTerminal {
			return false
		}
	}
	rt, ok := r.getRunningTask(task.TaskArn)
	if !ok {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return len(rt.containerIDs) > 0
}
func taskContainerSummaryIsLive(s engine.TaskContainerSummary) bool {
	switch strings.ToLower(strings.TrimSpace(s.State)) {
	case "exited", "dead", "removed":
		return false
	default:
		return true
	}
}

func validateOverrides(td *types.TaskDefinition, overrides *types.TaskOverride) error {
	if overrides == nil {
		return nil
	}
	names := make(map[string]bool, len(td.ContainerDefinitions))
	for _, cd := range td.ContainerDefinitions {
		names[cd.Name] = true
	}
	for _, co := range overrides.ContainerOverrides {
		if !names[co.Name] {
			return invalidParameterError("container override %q does not match any container in task definition %s", co.Name, td.Family)
		}
	}
	return nil
}
func ContainerOverrideFor(overrides *types.TaskOverride, containerName string) *types.ContainerOverride {
	if overrides != nil {
		if i := slices.IndexFunc(overrides.ContainerOverrides, func(co types.ContainerOverride) bool { return co.Name == containerName }); i >= 0 {
			return &overrides.ContainerOverrides[i]
		}
	}
	return nil
}
func resolveCommand(cd types.ContainerDefinition, override *types.ContainerOverride) []string {
	if override != nil && len(override.Command) > 0 {
		return override.Command
	}
	return cd.Command
}

func resolveContainerMounts(td *types.TaskDefinition, taskArn, accountID string, cd types.ContainerDefinition) []string {
	if len(cd.MountPoints) == 0 {
		return nil
	}
	volumes := make(map[string]types.Volume, len(td.Volumes))
	for _, v := range td.Volumes {
		volumes[v.Name] = v
	}
	var binds []string
	for _, mp := range cd.MountPoints {
		vol, ok := volumes[mp.SourceVolume]
		if !ok || mp.ContainerPath == "" {
			continue
		}
		source, isNamed := volumeDockerName(vol, taskArn, accountID)
		if source == "" && !isNamed {
			continue
		}
		bind := source + ":" + mp.ContainerPath
		if mp.ReadOnly {
			bind += ":ro"
		}
		binds = append(binds, bind)
	}
	return binds
}
func volumeDockerName(v types.Volume, taskArn, accountID string) (string, bool) {
	if v.Host != nil && v.Host.SourcePath != "" {
		return v.Host.SourcePath, false
	}
	if v.EfsVolumeConfiguration != nil && v.DockerVolumeConfiguration == nil {
		return "", false
	}
	if v.DockerVolumeConfiguration != nil && v.DockerVolumeConfiguration.Scope == volumeScopeShared {
		return "tarn-ecs-shared-" + accountID + "-" + v.Name, true
	}
	return "tarn-ecs-task-" + taskIDFromRef(taskArn) + "-" + v.Name, true
}
func (r *Runner) resolveAndEnsureVolumes(ctx context.Context, td *types.TaskDefinition, taskArn string) ([]string, error) {
	var taskScoped []string
	accountID := r.cfg.AccountID
	for _, v := range td.Volumes {
		name, isNamed := volumeDockerName(v, taskArn, accountID)
		if !isNamed {
			continue
		}
		scope, autoprovision := volumeScopeTask, true
		var driver string
		var driverOpts, dockerLabels map[string]string
		if dvc := v.DockerVolumeConfiguration; dvc != nil {
			driver, driverOpts, dockerLabels = dvc.Driver, dvc.DriverOpts, dvc.Labels
			if dvc.Scope == volumeScopeShared {
				scope, autoprovision = volumeScopeShared, dvc.Autoprovision
			}
		}
		if scope == volumeScopeShared && !autoprovision {
			exists, err := r.eng.TaskVolumeExists(ctx, name)
			if err != nil {
				return taskScoped, fmt.Errorf("volume %q: check shared Docker volume %q: %w", v.Name, name, err)
			}
			if !exists {
				return taskScoped, clientError("volume %q: shared Docker volume %q does not exist and autoprovision is false", v.Name, name)
			}
			continue
		}
		ownTaskArn := ""
		if scope == volumeScopeTask {
			ownTaskArn = taskArn
		}
		labels := make(map[string]string, len(dockerLabels)+3)
		maps.Copy(labels, dockerLabels)
		maps.Copy(labels, taskVolumeLabels(accountID, ownTaskArn, scope))
		if err := r.eng.EnsureTaskVolume(ctx, name, driver, driverOpts, labels); err != nil {
			return taskScoped, fmt.Errorf("volume %q: %w", v.Name, err)
		}
		if scope == volumeScopeTask {
			taskScoped = append(taskScoped, name)
		}
	}
	return taskScoped, nil
}
func resolveVolumesFrom(taskArn string, cd types.ContainerDefinition) []string {
	if len(cd.VolumesFrom) == 0 {
		return nil
	}
	out := make([]string, 0, len(cd.VolumesFrom))
	for _, vf := range cd.VolumesFrom {
		if vf.SourceContainer != "" {
			ref := containerDockerName(taskArn, vf.SourceContainer)
			if vf.ReadOnly {
				ref += ":ro"
			}
			out = append(out, ref)
		}
	}
	return out
}
func resolveLogGroup(td *types.TaskDefinition, cd types.ContainerDefinition) string {
	if cd.LogConfiguration != nil {
		if g := cd.LogConfiguration.Options["awslogs-group"]; g != "" {
			return g
		}
	}
	return "/ecs/" + td.Family
}
