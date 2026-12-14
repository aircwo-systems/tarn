package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/pkg/types"
	cerrdefs "github.com/containerd/errdefs"
	units "github.com/docker/go-units"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

type TaskContainerSpec struct {
	Image, Name, NetworkMode, Region, EventPayloadFile, AccountID, CorrelationID string
	WorkingDirectory, User, Hostname                                             string
	Command, Entrypoint, CapAdd, CapDrop, DNSServers, ExtraHosts                 []string
	Binds, VolumesFrom                                                           []string
	Env, Labels, DockerLabels, Tmpfs                                             map[string]string
	CPU, Memory, MemoryReservation, ShmSize                                      int64
	Ports                                                                        []int
	FixedHostPorts                                                               map[int]int
	EventPayload                                                                 []byte
	StopTimeout                                                                  int
	Ulimits                                                                      []types.Ulimit
	ReadonlyRootFilesystem, Privileged, InitProcessEnabled                       bool
	Interactive, PseudoTerminal                                                  bool
	HealthCheck                                                                  *types.ContainerHealthCheck
}

const (
	defaultTaskAccountID = "000000000000"
	ecsCPUUnitsPerVCPU   = int64(1024)
	bytesPerMiB          = int64(1024 * 1024)
	taskHostGateway      = "host.docker.internal:host-gateway"
	maxTaskPayloadEnv    = types.TaskEventPayloadEnvMaxBytes
	taskPayloadPath      = "/tmp/tarn/event-payload.json"
)

type TaskContainerHandle struct {
	ID, Name        string
	NetworkBindings []types.NetworkBinding
}
type TaskContainerSummary struct {
	ID, State, Status string
	Names             []string
	Labels            map[string]string
}
type TaskVolumeSummary struct {
	Name   string
	Labels map[string]string
}

func (e *Engine) EnsureImageRef(ctx context.Context, ref string) error {
	return e.EnsureImagePlatform(ctx, ref, "")
}

func (e *Engine) EnsureImagePlatform(ctx context.Context, ref, platform string) error {
	if ref == "" {
		return fmt.Errorf("image reference must not be empty")
	}
	cacheKey := ref
	if platform != "" {
		cacheKey += "|" + platform
	}
	return ensureCached(ctx, &e.imageRefKnown, &e.refPullMus, cacheKey, ref, func() error {
		exists, err := e.imageHasRef(ctx, ref, true)
		if err != nil {
			return err
		}
		if exists && platform != "" {
			info, err := e.client.ImageInspect(ctx, ref)
			if err != nil {
				return err
			}
			exists = info.Os+"/"+info.Architecture == platform
		}
		if exists {
			return nil
		}
		log.Printf("[engine] image %s not found locally, pulling...", ref)
		reader, err := e.client.ImagePull(ctx, ref, client.ImagePullOptions{Platforms: pullPlatforms(platform)})
		if err != nil {
			return fmt.Errorf("image %s not found locally and pull failed: %w", ref, err)
		}
		defer func() { _ = reader.Close() }()
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return fmt.Errorf("image %s not found locally and pull failed: %w", ref, err)
		}
		log.Printf("[engine] image %s pulled successfully", ref)
		return nil
	})
}

func buildTaskContainerEnv(spec TaskContainerSpec, tarnPort int) []string {
	accountID := spec.AccountID
	if accountID == "" {
		accountID = defaultTaskAccountID
	}
	values := map[string]string{
		"AWS_ENDPOINT_URL": fmt.Sprintf("http://host.docker.internal:%d", tarnPort),
		"AWS_REGION":       spec.Region, "AWS_DEFAULT_REGION": spec.Region,
		"AWS_ACCESS_KEY_ID": accountID, "AWS_SECRET_ACCESS_KEY": "test",
	}
	if spec.CorrelationID != "" {
		values["TARN_CORRELATION_ID"] = spec.CorrelationID
	}
	maps.Copy(values, spec.Env)
	if len(spec.EventPayload) > 0 {
		if len(spec.EventPayload) <= maxTaskPayloadEnv {
			values["EVENT_PAYLOAD"] = string(spec.EventPayload)
		} else if spec.EventPayloadFile != "" {
			delete(values, "EVENT_PAYLOAD")
			values["EVENT_PAYLOAD_FILE"] = taskPayloadPath
		}
	}
	keys := slices.Sorted(maps.Keys(values))
	env := make([]string, len(keys))
	for i, k := range keys {
		env[i] = k + "=" + values[k]
	}
	return env
}

func buildTaskPortBindings(ports []int, fixed map[int]int) (network.PortSet, network.PortMap) {
	exposed, bindings := network.PortSet{}, network.PortMap{}
	for _, p := range ports {
		natPort := network.MustParsePort(fmt.Sprintf("%d/tcp", p))
		exposed[natPort] = struct{}{}
		hostPort := ""
		if fixed[p] != 0 {
			hostPort = strconv.Itoa(fixed[p])
		}
		bindings[natPort] = []network.PortBinding{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: hostPort}}
	}
	return exposed, bindings
}

func decodeNetworkBindings(ports network.PortMap) []types.NetworkBinding {
	var out []types.NetworkBinding
	for port, bs := range ports {
		for _, b := range bs {
			if hostPort, err := strconv.Atoi(b.HostPort); err == nil {
				out = append(out, types.NetworkBinding{ContainerPort: int(port.Num()), HostPort: hostPort, Protocol: string(port.Proto()), BindIP: b.HostIP.String()})
			}
		}
	}
	return out
}

func resolveTaskNetworkMode(mode string, hasPorts bool) (dockerMode container.NetworkMode, publishPorts, hostGateway bool, err error) {
	publishPorts, hostGateway = true, true
	switch mode = strings.TrimSpace(mode); mode {
	case "", "awsvpc":
	case "bridge":
		dockerMode = container.NetworkMode("bridge")
	case "host":
		dockerMode, publishPorts = container.NetworkMode("host"), false
	case "none":
		dockerMode, publishPorts, hostGateway = container.NetworkMode("none"), false, false
	default:
		return "", false, false, fmt.Errorf("unsupported ECS network mode %q", mode)
	}
	if hasPorts && !publishPorts {
		return "", false, false, fmt.Errorf("ECS network mode %q does not support port mappings", mode)
	}
	return dockerMode, publishPorts, hostGateway, nil
}

func scaleResource(v, mult, div int64, name string) (int64, error) {
	if v < 0 {
		return 0, fmt.Errorf("%s must not be negative", name)
	}
	if v == 0 {
		return 0, nil
	}
	if v > math.MaxInt64/mult {
		return 0, fmt.Errorf("%s value %d is too large", name, v)
	}
	return v * mult / div, nil
}

func buildTaskResources(spec TaskContainerSpec) (container.Resources, error) {
	nanoCPUs, err := scaleResource(spec.CPU, 1_000_000_000, ecsCPUUnitsPerVCPU, "CPU")
	if err != nil {
		return container.Resources{}, err
	}
	memory, err := scaleResource(spec.Memory, bytesPerMiB, 1, "memory")
	if err != nil {
		return container.Resources{}, err
	}
	memRes, err := scaleResource(spec.MemoryReservation, bytesPerMiB, 1, "memory reservation")
	if err != nil {
		return container.Resources{}, err
	}
	if memory > 0 && memRes > memory {
		return container.Resources{}, fmt.Errorf("memory reservation cannot exceed memory")
	}
	res := container.Resources{Memory: memory, MemoryReservation: memRes}
	if spec.CPU > 0 {
		res.CPUShares, res.NanoCPUs = spec.CPU, nanoCPUs
	}
	return res, nil
}

func derefInt(p *int, def int) int {
	if p != nil {
		return *p
	}
	return def
}

func buildTaskContainerConfig(spec TaskContainerSpec, tarnPort int) (*container.Config, *container.HostConfig, error) {
	dockerMode, publishPorts, hostGateway, err := resolveTaskNetworkMode(spec.NetworkMode, len(spec.Ports) > 0)
	if err != nil {
		return nil, nil, err
	}
	resources, err := buildTaskResources(spec)
	if err != nil {
		return nil, nil, err
	}
	dnsServers := make([]netip.Addr, 0, len(spec.DNSServers))
	for _, s := range spec.DNSServers {
		addr, err := netip.ParseAddr(s)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid DNS server %q: %w", s, err)
		}
		dnsServers = append(dnsServers, addr)
	}
	for _, port := range spec.Ports {
		if port < 1 || port > 65535 {
			return nil, nil, fmt.Errorf("invalid container port %d", port)
		}
	}
	exposedPorts, portBindings := network.PortSet{}, network.PortMap{}
	if publishPorts {
		exposedPorts, portBindings = buildTaskPortBindings(spec.Ports, spec.FixedHostPorts)
	}

	labels := spec.Labels
	if len(spec.DockerLabels) > 0 {
		labels = maps.Clone(spec.DockerLabels)
		maps.Copy(labels, spec.Labels)
	}
	containerCfg := &container.Config{
		Image: spec.Image, Env: buildTaskContainerEnv(spec, tarnPort), Cmd: spec.Command, Labels: labels,
		ExposedPorts: exposedPorts, WorkingDir: spec.WorkingDirectory, User: spec.User,
		Hostname: spec.Hostname, OpenStdin: spec.Interactive, Tty: spec.PseudoTerminal,
	}
	if len(spec.Entrypoint) > 0 {
		containerCfg.Entrypoint = spec.Entrypoint
	}
	if hc := spec.HealthCheck; hc != nil {
		containerCfg.Healthcheck = &container.HealthConfig{
			Test:        hc.Command,
			Interval:    time.Duration(derefInt(hc.Interval, types.DefaultHealthCheckIntervalSeconds)) * time.Second,
			Timeout:     time.Duration(derefInt(hc.Timeout, types.DefaultHealthCheckTimeoutSeconds)) * time.Second,
			StartPeriod: time.Duration(derefInt(hc.StartPeriod, types.DefaultHealthCheckStartPeriodSeconds)) * time.Second,
			Retries:     derefInt(hc.Retries, types.DefaultHealthCheckRetries),
		}
	}

	hostCfg := &container.HostConfig{
		NetworkMode: dockerMode, PortBindings: portBindings, Resources: resources,
		ReadonlyRootfs: spec.ReadonlyRootFilesystem, Privileged: spec.Privileged,
		DNS: dnsServers, VolumesFrom: spec.VolumesFrom, ShmSize: spec.ShmSize,
		LogConfig: container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "2"}},
	}
	if spec.InitProcessEnabled {
		v := true
		hostCfg.Init = &v
	}
	if len(spec.CapAdd) > 0 {
		hostCfg.CapAdd = spec.CapAdd
	}
	if len(spec.CapDrop) > 0 {
		hostCfg.CapDrop = spec.CapDrop
	}
	if len(spec.Ulimits) > 0 {
		hostCfg.Ulimits = make([]*units.Ulimit, len(spec.Ulimits))
		for i, u := range spec.Ulimits {
			hostCfg.Ulimits[i] = &units.Ulimit{Name: u.Name, Soft: int64(u.SoftLimit), Hard: int64(u.HardLimit)}
		}
	}
	if len(spec.Tmpfs) > 0 {
		hostCfg.Tmpfs = spec.Tmpfs
	}
	var binds []string
	if spec.EventPayloadFile != "" {
		binds = append(binds, spec.EventPayloadFile+":"+taskPayloadPath+":ro")
	}
	if binds = append(binds, spec.Binds...); len(binds) > 0 {
		hostCfg.Binds = binds
	}
	var extraHosts []string
	if hostGateway {
		extraHosts = append(extraHosts, taskHostGateway)
	}
	if extraHosts = append(extraHosts, spec.ExtraHosts...); len(extraHosts) > 0 {
		hostCfg.ExtraHosts = extraHosts
	}
	return containerCfg, hostCfg, nil
}

func (e *Engine) CreateAndStartTaskContainer(ctx context.Context, spec TaskContainerSpec) (*TaskContainerHandle, error) {
	if spec.Image == "" {
		return nil, fmt.Errorf("task container spec requires an image")
	}
	tarnPort := 0
	if e.cfg != nil {
		tarnPort = e.cfg.Port
		if spec.Region == "" {
			spec.Region = e.cfg.Region
		}
		if spec.AccountID == "" {
			spec.AccountID = e.cfg.AccountID
		}
	}
	cleanupPayload := func() {}
	if len(spec.EventPayload) > maxTaskPayloadEnv {
		path, cleanup, err := e.writeTaskPayload(spec.EventPayload)
		if err != nil {
			return nil, err
		}
		spec.EventPayloadFile, cleanupPayload = path, cleanup
	}
	keepPayload := false
	defer func() {
		if !keepPayload {
			cleanupPayload()
		}
	}()

	containerCfg, hostCfg, err := buildTaskContainerConfig(spec, tarnPort)
	if err != nil {
		return nil, fmt.Errorf("invalid task container spec: %w", err)
	}
	name := spec.Name
	if name == "" {
		name = fmt.Sprintf("tarn-task-%d", time.Now().UnixNano())
	}
	resp, err := e.client.ContainerCreate(ctx, client.ContainerCreateOptions{Config: containerCfg, HostConfig: hostCfg, Name: name})
	if err != nil {
		return nil, fmt.Errorf("failed to create task container: %w", err)
	}
	if _, err := e.client.ContainerStart(ctx, resp.ID, client.ContainerStartOptions{}); err != nil {
		_, _ = e.client.ContainerRemove(context.Background(), resp.ID, client.ContainerRemoveOptions{Force: true})
		return nil, fmt.Errorf("failed to start task container: %w", err)
	}
	var bindings []types.NetworkBinding
	if len(spec.Ports) > 0 {
		if err := e.waitForContainerPorts(ctx, resp.ID, "task container", func(ports network.PortMap) bool {
			bindings = decodeNetworkBindings(ports)
			return len(bindings) >= len(spec.Ports)
		}); err != nil {
			_, _ = e.client.ContainerRemove(context.Background(), resp.ID, client.ContainerRemoveOptions{Force: true})
			return nil, err
		}
	}
	if spec.EventPayloadFile != "" {
		e.taskPayloadFiles.Store(resp.ID, spec.EventPayloadFile)
		keepPayload = true
	}
	return &TaskContainerHandle{ID: resp.ID, Name: name, NetworkBindings: bindings}, nil
}

func (e *Engine) writeTaskPayload(payload []byte) (string, func(), error) {
	dir := os.TempDir()
	if e.cfg != nil && e.cfg.DataDir != "" {
		dir = e.cfg.DataDir
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", nil, fmt.Errorf("create task payload directory: %w", err)
		}
	}
	file, err := os.CreateTemp(dir, ".tarn-ecs-payload-*.json")
	if err != nil {
		return "", nil, fmt.Errorf("create task event payload file: %w", err)
	}
	path := filepath.Clean(file.Name())
	cleanup := func() { _ = os.Remove(path) }
	if err := file.Chmod(0o644); err != nil {
		_ = file.Close()
		cleanup()
		return "", nil, fmt.Errorf("set task event payload permissions: %w", err)
	}
	if _, err := file.Write(payload); err != nil {
		_ = file.Close()
		cleanup()
		return "", nil, fmt.Errorf("write task event payload: %w", err)
	}
	if err := file.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("close task event payload: %w", err)
	}
	return path, cleanup, nil
}

func (e *Engine) WaitTaskContainer(ctx context.Context, containerID string) (int64, error) {
	wait := e.client.ContainerWait(ctx, containerID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case err := <-wait.Error:
		if err != nil {
			return 0, fmt.Errorf("failed waiting for container: %w", err)
		}
		return 0, nil
	case status := <-wait.Result:
		if status.Error != nil && status.Error.Message != "" {
			return status.StatusCode, fmt.Errorf("container wait error: %s", status.Error.Message)
		}
		return status.StatusCode, nil
	}
}

func (e *Engine) InspectContainerHealth(ctx context.Context, containerID string) (string, error) {
	inspect, err := e.client.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil || inspect.Container.State == nil || inspect.Container.State.Health == nil {
		return "", err
	}
	return string(inspect.Container.State.Health.Status), nil
}

func scanDemuxedLines(muxed io.Reader, onLine func(line string, stderr bool)) error {
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	copyDone := make(chan error, 1)
	go func() {
		_, err := stdcopy.StdCopy(outW, errW, muxed)
		copyDone <- err
		_ = outW.CloseWithError(err)
		_ = errW.CloseWithError(err)
	}()
	var mu sync.Mutex
	scan := func(r *io.PipeReader, stderr bool) {
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			mu.Lock()
			onLine(scanner.Text(), stderr)
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		scan(errR, true)
	}()
	scan(outR, false)
	wg.Wait()
	return <-copyDone
}

func (e *Engine) FollowContainerLogs(ctx context.Context, containerID string, since time.Time, onLine func(line string, stderr bool)) error {
	opts := client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true}
	if !since.IsZero() {
		opts.Since = since.Format(time.RFC3339Nano)
	}
	reader, err := e.client.ContainerLogs(ctx, containerID, opts)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	done := make(chan error, 1)
	go func() { done <- scanDemuxedLines(reader, onLine) }()
	select {
	case <-ctx.Done():
		_ = reader.Close()
		<-done
		return ctx.Err()
	case err := <-done:
		return err
	}
}

func buildLabelFilterArgs(selector map[string]string) client.Filters {
	f := client.Filters{}
	for k, v := range selector {
		f.Add("label", k+"="+v)
	}
	return f
}

func (e *Engine) ListContainersByLabel(ctx context.Context, selector map[string]string) ([]TaskContainerSummary, error) {
	summaries, err := e.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: buildLabelFilterArgs(selector)})
	if err != nil {
		return nil, fmt.Errorf("failed to list containers by label: %w", err)
	}
	out := make([]TaskContainerSummary, len(summaries.Items))
	for i, c := range summaries.Items {
		out[i] = TaskContainerSummary{ID: c.ID, Names: c.Names, State: string(c.State), Status: c.Status, Labels: c.Labels}
	}
	return out, nil
}

func (e *Engine) RemoveTaskContainer(ctx context.Context, containerID string) error {
	defer func() {
		if path, ok := e.taskPayloadFiles.LoadAndDelete(containerID); ok {
			_ = os.Remove(path.(string))
		}
	}()
	_, err := e.client.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{Force: true})
	return err
}

func (e *Engine) EnsureTaskVolume(ctx context.Context, name, driver string, driverOpts, labels map[string]string) error {
	if _, err := e.client.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Driver: driver, DriverOpts: driverOpts, Labels: labels}); err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

func (e *Engine) TaskVolumeExists(ctx context.Context, name string) (bool, error) {
	if _, err := e.client.VolumeInspect(ctx, name, client.VolumeInspectOptions{}); err != nil {
		if cerrdefs.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("inspect volume %s: %w", name, err)
	}
	return true, nil
}

func (e *Engine) RemoveTaskVolume(ctx context.Context, name string) error {
	if _, err := e.client.VolumeRemove(ctx, name, client.VolumeRemoveOptions{}); err != nil {
		return fmt.Errorf("remove volume %s: %w", name, err)
	}
	return nil
}

func (e *Engine) ListTaskVolumesByLabel(ctx context.Context, selector map[string]string) ([]TaskVolumeSummary, error) {
	resp, err := e.client.VolumeList(ctx, client.VolumeListOptions{Filters: buildLabelFilterArgs(selector)})
	if err != nil {
		return nil, fmt.Errorf("failed to list volumes by label: %w", err)
	}
	out := make([]TaskVolumeSummary, len(resp.Items))
	for i, v := range resp.Items {
		out[i] = TaskVolumeSummary{Name: v.Name, Labels: v.Labels}
	}
	return out, nil
}

func pullPlatforms(platform string) []ocispec.Platform {
	if platform == "" {
		return nil
	}
	osName, arch, _ := strings.Cut(platform, "/")
	return []ocispec.Platform{{OS: osName, Architecture: arch}}
}
