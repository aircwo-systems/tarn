package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/pkg/types"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	rieContainerPort       = "8080/tcp"
	labelManaged           = "tarn.managed"
	labelManagedLambda     = "lambda"
	labelPort              = "tarn.port"
	labelAccount           = "tarn.account"
	labelFunction          = "tarn.function"
	lambdaImagePrefix      = "public.ecr.aws/lambda/"
	pinnedImageRepository  = "tarn/pinned"
	containerRemoveTimeout = 30 * time.Second
	tarnLivenessTimeout    = 250 * time.Millisecond
	reaperInterval         = 30 * time.Second
	DefaultStopTimeoutSec  = 5
)

var (
	LambdaContainerName         = regexp.MustCompile(`^/(?:tarn|openstack)-lambda-.+-[0-9]{13}$`)
	secretsExtensionEnvPrefixes = []string{"PARAMETERS_SECRETS_EXTENSION_", "SECRETS_MANAGER_", "SSM_PARAMETER_STORE_"}
)

func PinnedImageTag(imageID string) string {
	return pinnedImageRepository + ":" + strings.Replace(imageID, ":", "-", 1)
}
func lambdaOwnerLabels(port int) map[string]string {
	return map[string]string{labelManaged: labelManagedLambda, labelPort: strconv.Itoa(port)}
}
func lambdaContainerLabels(port int, accountID, functionName string) map[string]string {
	m := lambdaOwnerLabels(port)
	m[labelAccount], m[labelFunction] = accountID, functionName
	return m
}

type ContainerInfo struct {
	ID, AccountID, FunctionName, HostPort, State, Revision string
	Runtime                                                types.Runtime
	CreatedAt, LastInvoked, logCursor                      time.Time
	Busy, Retired                                          bool
	onRemove                                               func()
	removeOnce                                             sync.Once
	logMu                                                  sync.Mutex
}

type LambdaContainerOptions struct {
	Revision string
	OnRemove func()
}

func (c *ContainerInfo) releaseDeployment() {
	c.removeOnce.Do(func() {
		if c.onRemove != nil {
			c.onRemove()
		}
	})
}
func (c *ContainerInfo) LogCursor() time.Time {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return c.logCursor
}
func (c *ContainerInfo) SetLogCursor(t time.Time) {
	c.logMu.Lock()
	c.logCursor = t
	c.logMu.Unlock()
}

func poolKey(accountID, functionName string) string { return accountID + "/" + functionName }

func (e *Engine) resolveAccount(accountID string) string {
	if accountID != "" {
		return accountID
	}
	if e.cfg != nil && e.cfg.AccountID != "" {
		return e.cfg.AccountID
	}
	return defaultTaskAccountID
}

type Engine struct {
	client                                         *client.Client
	cfg                                            *config.Config
	containers                                     map[string][]*ContainerInfo
	mu                                             sync.RWMutex
	availability                                   map[string]chan struct{}
	imageKnown, pullMus, imageRefKnown, refPullMus sync.Map
	taskPayloadFiles                               sync.Map
}

func New(cfg *config.Config) (*Engine, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("failed to create Docker client: %w", err)
	}
	return &Engine{client: cli, cfg: cfg, containers: map[string][]*ContainerInfo{}}, nil
}

func (e *Engine) Ping(ctx context.Context) error {
	if _, err := e.client.Ping(ctx, client.PingOptions{}); err != nil {
		return fmt.Errorf("docker daemon unreachable: %w", err)
	}
	return nil
}

// Gate is a context-cancellable binary mutex (capacity 1).
type Gate struct{ ch chan struct{} }

// NewGate creates an unlocked Gate.
func NewGate() *Gate { return &Gate{ch: make(chan struct{}, 1)} }

// Acquire locks g or returns ctx.Err() if ctx is canceled first.
func (g *Gate) Acquire(ctx context.Context, _ int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case g.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release unlocks g.
func (g *Gate) Release(_ int64) { <-g.ch }

func pullSem(m *sync.Map, key any) *Gate {
	actual, _ := m.LoadOrStore(key, NewGate())
	return actual.(*Gate)
}
func (e *Engine) runtimePullMu(runtime types.Runtime) *Gate {
	return pullSem(&e.pullMus, runtime)
}

func ensureCached(ctx context.Context, cache, sems *sync.Map, cacheKey, semKey any, ensure func() error) error {
	if _, ok := cache.Load(cacheKey); ok {
		return nil
	}
	mu := pullSem(sems, semKey)
	if err := mu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer mu.Release(1)
	if _, ok := cache.Load(cacheKey); ok {
		return nil
	}
	if err := ensure(); err != nil {
		return err
	}
	cache.Store(cacheKey, struct{}{})
	return nil
}

func (e *Engine) imageHasRef(ctx context.Context, ref string, matchAll bool) (bool, error) {
	images, err := e.client.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return false, err
	}
	for _, img := range images.Items {
		if slices.Contains(img.RepoTags, ref) || (matchAll && (img.ID == ref || slices.Contains(img.RepoDigests, ref))) {
			return true, nil
		}
	}
	return false, nil
}

func (e *Engine) PullImage(ctx context.Context, runtime types.Runtime) error {
	img, ok := types.RuntimeImageMap[runtime]
	if !ok {
		return fmt.Errorf("unsupported runtime: %s", runtime)
	}
	log.Printf("[engine] pulling image %s...", img)
	reader, err := e.client.ImagePull(ctx, img, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("failed to pull image %s: %w", img, err)
	}
	defer func() { _ = reader.Close() }()
	if _, err = io.Copy(io.Discard, reader); err == nil {
		log.Printf("[engine] image %s pulled successfully", img)
	}
	return err
}

func (e *Engine) ImageExists(ctx context.Context, runtime types.Runtime) (bool, error) {
	img, ok := types.RuntimeImageMap[runtime]
	if !ok {
		return false, fmt.Errorf("unsupported runtime: %s", runtime)
	}
	return e.imageHasRef(ctx, img, false)
}

func (e *Engine) EnsureImage(ctx context.Context, runtime types.Runtime) error {
	return ensureCached(ctx, &e.imageKnown, &e.pullMus, runtime, runtime, func() error {
		exists, err := e.ImageExists(ctx, runtime)
		if err != nil || exists {
			return err
		}
		return e.PullImage(ctx, runtime)
	})
}

func lambdaPlatform(architectures []string) *ocispec.Platform {
	if len(architectures) != 1 {
		return nil
	}
	arch := architectures[0]
	if arch == "x86_64" {
		arch = "amd64"
	}
	return &ocispec.Platform{OS: "linux", Architecture: arch}
}
func lambdaPlatformString(architectures []string) string {
	if p := lambdaPlatform(architectures); p != nil {
		return p.OS + "/" + p.Architecture
	}
	return ""
}
func lambdaRuntimeImage(fn *types.FunctionConfig) (string, error) {
	ref, ok := types.RuntimeImageMap[fn.Runtime]
	if !ok {
		return "", fmt.Errorf("unsupported runtime: %s", fn.Runtime)
	}
	if len(fn.Architectures) == 1 {
		ref += "-" + fn.Architectures[0]
	}
	return ref, nil
}

func (e *Engine) EnsureLambdaImage(ctx context.Context, fn *types.FunctionConfig) error {
	platform := lambdaPlatformString(fn.Architectures)
	if fn.PackageType == "Image" {
		ref := fn.ImageURI
		if fn.ResolvedImageURI != "" {
			ref = fn.ResolvedImageURI
		}
		return e.EnsureImagePlatform(ctx, ref, platform)
	}
	if platform == "" {
		return e.EnsureImage(ctx, fn.Runtime)
	}
	ref, err := lambdaRuntimeImage(fn)
	if err != nil {
		return err
	}
	return e.EnsureImagePlatform(ctx, ref, platform)
}

func (e *Engine) ResolveImageReference(ctx context.Context, reference string, architectures ...string) (string, error) {
	if err := e.EnsureImagePlatform(ctx, reference, lambdaPlatformString(architectures)); err != nil {
		return "", err
	}
	image, err := e.client.ImageInspect(ctx, reference)
	if err != nil {
		return "", err
	}
	if _, err := e.client.ImageTag(ctx, client.ImageTagOptions{Source: image.ID, Target: PinnedImageTag(image.ID)}); err != nil {
		return "", fmt.Errorf("pin image %s: %w", reference, err)
	}
	return image.ID, nil
}

func findRuntimeProxy(name string, architectures []string) string {
	names := []string{name + "-linux"}
	if len(architectures) == 1 {
		arch := architectures[0]
		if arch == "x86_64" {
			arch = "amd64"
		}
		names = []string{name + "-linux-" + arch}
		if arch == "amd64" {
			names = append(names, name+"-linux")
		}
	}
	exe, exeErr := os.Executable()
	for _, filename := range names {
		paths := []string{filepath.Join("build", filename)}
		if exeErr == nil {
			paths = append(paths, filepath.Join(filepath.Dir(exe), filename))
		}
		for _, p := range paths {
			if abs, err := filepath.Abs(p); err == nil {
				if _, err := os.Stat(abs); err == nil {
					return abs
				}
			}
		}
	}
	return ""
}

func buildLambdaContainerEnv(fn *types.FunctionConfig, accountID, region string, port int, dbURLRewrites map[string]string) []string {
	env := []string{
		"AWS_LAMBDA_FUNCTION_NAME=" + fn.FunctionName,
		"AWS_LAMBDA_FUNCTION_VERSION=" + fn.Version,
		fmt.Sprintf("AWS_LAMBDA_FUNCTION_MEMORY_SIZE=%d", fn.MemorySize),
		"AWS_REGION=" + region, "AWS_DEFAULT_REGION=" + region,
		"AWS_LAMBDA_LOG_GROUP_NAME=/aws/lambda/" + fn.FunctionName,
		"AWS_LAMBDA_LOG_STREAM_NAME=" + time.Now().Format("2006/01/02"),
		"_HANDLER=" + fn.Handler,
		fmt.Sprintf("AWS_LAMBDA_FUNCTION_TIMEOUT=%d", fn.Timeout),
		fmt.Sprintf("AWS_ENDPOINT_URL=http://host.docker.internal:%d", port),
		"AWS_ACCESS_KEY_ID=" + accountID, "AWS_SECRET_ACCESS_KEY=test",
	}
	for k, v := range fn.Environment {
		if rewritten, ok := dbURLRewrites[k]; ok {
			v = rewritten
		}
		env = append(env, k+"="+v)
	}
	return env
}

func (e *Engine) CreateContainer(ctx context.Context, fn *types.FunctionConfig, codeDir string, layerDirs []string, accountID string, options ...LambdaContainerOptions) (*ContainerInfo, error) {
	img, err := lambdaRuntimeImage(fn)
	ok := err == nil
	if fn.PackageType == "Image" {
		img = fn.ImageURI
		if fn.ResolvedImageURI != "" {
			img = fn.ResolvedImageURI
		}
		ok = img != ""
	}
	if !ok {
		return nil, fmt.Errorf("unsupported runtime: %s", fn.Runtime)
	}
	if len(layerDirs) > 1 {
		return nil, fmt.Errorf("layers must be merged into one directory before container creation")
	}
	accountID = e.resolveAccount(accountID)

	const dbProxyPort = 15432
	dbProxyPath := findRuntimeProxy("db-proxy", fn.Architectures)
	dbURLRewrites := map[string]string{}
	var dbUpstream, dbName string
	if dbProxyPath != "" {
		for k, v := range fn.Environment {
			if newURL, upstream, name, ok := rewritePostgresURL(v, dbProxyPort); ok {
				dbURLRewrites[k] = newURL
				if dbUpstream == "" {
					dbUpstream, dbName = upstream, name
				}
			}
		}
		if dbUpstream == "" {
			dbProxyPath = ""
		}
	}

	env := buildLambdaContainerEnv(fn, accountID, e.cfg.Region, e.cfg.Port, dbURLRewrites)
	var binds, bgCmds []string
	if codeDir != "" {
		binds = append(binds, codeDir+":/var/task:ro")
	}
	for _, layerDir := range layerDirs {
		binds = append(binds, layerDir+":/opt:ro")
	}
	if e.cfg.ExposeSecretsProxy || usesSecretsExtension(fn) {
		if p := findRuntimeProxy("secrets-proxy", fn.Architectures); p != "" {
			binds = append(binds, p+":/tarn-runtime/secrets-proxy:ro")
			env = append(env, "PARAMETERS_SECRETS_EXTENSION_HTTP_PORT=2773", "AWS_SESSION_TOKEN=local-dev-token", "TARN_INTERNAL_LAMBDA=1")
			bgCmds = append(bgCmds, "/tarn-runtime/secrets-proxy &")
		}
	}
	if dbProxyPath != "" {
		binds = append(binds, dbProxyPath+":/tarn-runtime/db-proxy:ro")
		env = append(env, "TARN_DB_UPSTREAM="+dbUpstream, "TARN_DB_NAME="+dbName, fmt.Sprintf("TARN_DB_PROXY_PORT=%d", dbProxyPort))
		bgCmds = append(bgCmds, "/tarn-runtime/db-proxy &")
	}

	containerCfg := &container.Config{
		Image: img, Env: env, Cmd: []string{fn.Handler},
		ExposedPorts: network.PortSet{network.MustParsePort(rieContainerPort): struct{}{}},
		Labels:       lambdaContainerLabels(e.cfg.Port, accountID, fn.FunctionName),
	}
	if fn.PackageType == "Image" {
		containerCfg.Cmd = nil
		if fn.Handler != "" {
			containerCfg.Cmd = []string{fn.Handler}
		}
		if fn.ImageConfig != nil {
			containerCfg.Cmd, containerCfg.Entrypoint, containerCfg.WorkingDir = fn.ImageConfig.Command, fn.ImageConfig.EntryPoint, fn.ImageConfig.WorkingDirectory
		}
	}
	if len(bgCmds) > 0 {
		containerCfg.Entrypoint = []string{"/bin/sh", "-c", strings.Join(bgCmds, " ") + " exec /lambda-entrypoint.sh " + fn.Handler}
	}
	hostCfg := &container.HostConfig{
		Binds:        binds,
		Resources:    container.Resources{Memory: int64(fn.MemorySize) * 1024 * 1024},
		PortBindings: network.PortMap{network.MustParsePort(rieContainerPort): []network.PortBinding{{HostIP: netip.MustParseAddr("127.0.0.1")}}},
		Tmpfs:        map[string]string{"/tmp": "rw,exec,nosuid,nodev,size=512m"},
		ExtraHosts:   []string{"host.docker.internal:host-gateway"},
		LogConfig:    container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "2"}},
	}

	name := fmt.Sprintf("tarn-lambda-%s-%d", sanitizeName(fn.FunctionName), time.Now().UnixMilli())
	resp, err := e.client.ContainerCreate(ctx, client.ContainerCreateOptions{Config: containerCfg, HostConfig: hostCfg, Platform: lambdaPlatform(fn.Architectures), Name: name})
	if err != nil {
		return nil, fmt.Errorf("failed to create container: %w", err)
	}
	now := time.Now()
	info := &ContainerInfo{
		ID: resp.ID, AccountID: accountID, FunctionName: fn.FunctionName, Runtime: fn.Runtime,
		CreatedAt: now, LastInvoked: now, State: "created", Busy: true,
	}
	if len(options) > 0 {
		info.Revision, info.onRemove = options[0].Revision, options[0].OnRemove
	}
	key := poolKey(accountID, fn.FunctionName)
	e.mu.Lock()
	e.containers[key] = append(e.containers[key], info)
	e.notifyLocked(key)
	e.mu.Unlock()
	return info, nil
}

func (e *Engine) AcquireIdle(accountID, functionName string) (*ContainerInfo, bool) {
	return e.AcquireIdleRevision(accountID, functionName, "")
}

func (e *Engine) AcquireIdleRevision(accountID, functionName, revision string, limits ...int) (*ContainerInfo, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	pool := e.containers[poolKey(e.resolveAccount(accountID), functionName)]
	if len(limits) > 0 {
		busy := 0
		for _, info := range pool {
			if info.Busy {
				busy++
			}
		}
		if busy >= limits[0] {
			return nil, false
		}
	}
	for _, info := range pool {
		if !info.Busy && !info.Retired && info.State == "running" && (revision == "" || info.Revision == revision) {
			info.Busy, info.LastInvoked = true, time.Now()
			return info, true
		}
	}
	return nil, false
}

func (e *Engine) Release(info *ContainerInfo) {
	if info == nil {
		return
	}
	e.mu.Lock()
	info.Busy, info.LastInvoked = false, time.Now()
	retired := info.Retired
	if retired {
		e.untrackLocked(info.ID)
	}
	e.notifyLocked(poolKey(e.resolveAccount(info.AccountID), info.FunctionName))
	e.mu.Unlock()
	if retired {
		go e.forceRemoveAll([]*ContainerInfo{info})
	}
}

func (e *Engine) CountContainers(accountID, functionName string) int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return len(e.containers[poolKey(e.resolveAccount(accountID), functionName)])
}

func (e *Engine) BusyContainers(accountID, functionName string) int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	count := 0
	for _, info := range e.containers[poolKey(e.resolveAccount(accountID), functionName)] {
		if info.Busy {
			count++
		}
	}
	return count
}

func (e *Engine) Availability(accountID, functionName string) <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	key := poolKey(e.resolveAccount(accountID), functionName)
	if e.availability == nil {
		e.availability = map[string]chan struct{}{}
	}
	if e.availability[key] == nil {
		e.availability[key] = make(chan struct{})
	}
	return e.availability[key]
}

func (e *Engine) notifyLocked(key string) {
	if ch := e.availability[key]; ch != nil {
		close(ch)
		delete(e.availability, key)
	}
}

func (e *Engine) SignalAvailability(accountID, functionName string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.notifyLocked(poolKey(e.resolveAccount(accountID), functionName))
}

func (e *Engine) untrackLocked(id string) *ContainerInfo {
	for key, pool := range e.containers {
		if i := slices.IndexFunc(pool, func(c *ContainerInfo) bool { return c.ID == id }); i >= 0 {
			info := pool[i]
			if pool = slices.Delete(pool, i, i+1); len(pool) == 0 {
				delete(e.containers, key)
			} else {
				e.containers[key] = pool
			}
			e.notifyLocked(key)
			return info
		}
	}
	return nil
}

func (e *Engine) filterPools(matchKey func(string) bool, matchInfo func(int, *ContainerInfo) bool) []*ContainerInfo {
	var removed []*ContainerInfo
	e.mu.Lock()
	for key, pool := range e.containers {
		if matchKey != nil && !matchKey(key) {
			continue
		}
		before := len(pool)
		kept := pool[:0]
		for i, info := range pool {
			if matchInfo(i, info) {
				removed = append(removed, info)
			} else {
				kept = append(kept, info)
			}
		}
		clear(pool[len(kept):])
		if len(kept) == 0 {
			delete(e.containers, key)
		} else {
			e.containers[key] = kept
		}
		if len(kept) != before {
			e.notifyLocked(key)
		}
	}
	e.mu.Unlock()
	return removed
}

func (e *Engine) retire(accountID, functionName string, matches func(*ContainerInfo) bool) {
	target := poolKey(e.resolveAccount(accountID), functionName)
	removed := e.filterPools(func(k string) bool { return k == target }, func(_ int, info *ContainerInfo) bool {
		if matches(info) {
			info.Retired = true
			return !info.Busy
		}
		return false
	})
	e.SignalAvailability(accountID, functionName)
	if len(removed) > 0 {
		go e.forceRemoveAll(removed)
	}
}

func (e *Engine) RetireLatestRevision(accountID, functionName, revision string) {
	e.retire(accountID, functionName, func(info *ContainerInfo) bool {
		return info.Revision != revision && (info.Revision == "" || strings.HasSuffix(info.Revision, ":$LATEST"))
	})
}
func (e *Engine) RetireFunction(accountID, functionName string) {
	e.retire(accountID, functionName, func(*ContainerInfo) bool { return true })
}
func (e *Engine) RetireFunctionVersion(accountID, functionName, version string) {
	e.retire(accountID, functionName, func(info *ContainerInfo) bool { return strings.HasSuffix(info.Revision, ":"+version) })
}

func (e *Engine) DiscardIdleRevision(accountID, functionName, revision string) bool {
	e.mu.Lock()
	var discarded *ContainerInfo
	for _, info := range e.containers[poolKey(e.resolveAccount(accountID), functionName)] {
		if !info.Busy && (revision == "" || info.Revision != revision) {
			discarded = e.untrackLocked(info.ID)
			break
		}
	}
	e.mu.Unlock()
	if discarded == nil {
		return false
	}
	go e.forceRemoveAll([]*ContainerInfo{discarded})
	return true
}

func (e *Engine) DiscardContainerAsync(info *ContainerInfo) {
	if info != nil {
		e.mu.Lock()
		e.untrackLocked(info.ID)
		e.mu.Unlock()
		go e.forceRemoveAll([]*ContainerInfo{info})
	}
}

func (e *Engine) EvictContainerAsync(accountID, functionName string) {
	target := poolKey(e.resolveAccount(accountID), functionName)
	go e.forceRemoveAll(e.filterPools(func(k string) bool { return k == target }, func(int, *ContainerInfo) bool { return true }))
}

func (e *Engine) EvictAccount(accountID string) int {
	prefix := poolKey(e.resolveAccount(accountID), "")
	pool := e.filterPools(func(k string) bool { return strings.HasPrefix(k, prefix) }, func(int, *ContainerInfo) bool { return true })
	go e.forceRemoveAll(pool)
	return len(pool)
}

func (e *Engine) waitForContainerPorts(ctx context.Context, id, kind string, ready func(network.PortMap) bool) error {
	backoff := 10 * time.Millisecond
	for range 10 {
		inspect, err := e.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return fmt.Errorf("failed to inspect %s: %w", kind, err)
		}
		if inspect.Container.State != nil && inspect.Container.State.Status == "exited" {
			return fmt.Errorf("%s exited immediately (exit code %d)", kind, inspect.Container.State.ExitCode)
		}
		if ready(inspect.Container.NetworkSettings.Ports) {
			return nil
		}
		time.Sleep(backoff)
		backoff = min(backoff*2, 200*time.Millisecond)
	}
	return nil
}

func (e *Engine) StartContainer(ctx context.Context, info *ContainerInfo) error {
	if _, err := e.client.ContainerStart(ctx, info.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("failed to start container: %w", err)
	}
	var hostPort string
	if err := e.waitForContainerPorts(ctx, info.ID, "container", func(ports network.PortMap) bool {
		for port, bindings := range ports {
			if strings.Contains(port.String(), "8080") && len(bindings) > 0 {
				hostPort = bindings[0].HostPort
				return true
			}
		}
		return false
	}); err != nil {
		return err
	}
	if hostPort == "" {
		return fmt.Errorf("no port mapping found for container %s after retries", info.ID[:12])
	}
	e.mu.Lock()
	info.HostPort, info.State = hostPort, "running"
	e.mu.Unlock()
	log.Printf("[engine] container %s started for %s (port %s)", info.ID[:12], info.FunctionName, info.HostPort)
	return nil
}

func ResolveStopTimeoutSec(v int) int {
	if v <= 0 {
		return DefaultStopTimeoutSec
	}
	return v
}

func (e *Engine) StopContainer(ctx context.Context, containerID string, timeoutSec int) error {
	timeout := ResolveStopTimeoutSec(timeoutSec)
	_, err := e.client.ContainerStop(ctx, containerID, client.ContainerStopOptions{Timeout: &timeout})
	return err
}

func (e *Engine) RemoveContainer(ctx context.Context, containerID string) error {
	e.mu.Lock()
	info := e.untrackLocked(containerID)
	e.mu.Unlock()
	removeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), containerRemoveTimeout)
	defer cancel()
	_, err := e.client.ContainerRemove(removeCtx, containerID, client.ContainerRemoveOptions{Force: true})
	if info != nil && (err == nil || cerrdefs.IsNotFound(err)) {
		info.releaseDeployment()
	}
	return err
}

func (e *Engine) SweepOrphanedLambdaContainers(ctx context.Context) (int, error) {
	candidates, err := e.ListContainersByLabel(ctx, map[string]string{labelManaged: labelManagedLambda})
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, c := range candidates {
		port, err := strconv.Atoi(c.Labels[labelPort])
		if err == nil && port > 0 && port != e.cfg.Port && e.tarnListening(port) {
			continue
		}
		if err != nil || port <= 0 {
			log.Printf("[engine] removing Lambda container %s: its %s label is %q, so no Tarn can be holding it", shortID(c.ID), labelPort, c.Labels[labelPort])
		}
		if _, err := e.client.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			log.Printf("[engine] failed to remove orphaned Lambda container %s: %v", shortID(c.ID), err)
			continue
		}
		removed++
	}
	return removed, nil
}

func (e *Engine) tarnListening(port int) bool {
	hosts := []string{"127.0.0.1"}
	if h := e.cfg.Host; h != "" && h != "0.0.0.0" && h != "::" && h != "localhost" {
		hosts = append(hosts, h)
	}
	for _, host := range hosts {
		if conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), tarnLivenessTimeout); err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

func (e *Engine) SweepLegacyLambdaContainers(ctx context.Context) ([]string, error) {
	all, err := e.client.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("failed to list containers: %w", err)
	}
	var removed []string
	for _, c := range all.Items {
		name, ok := legacyStoppedLambdaName(c)
		if !ok {
			continue
		}
		if _, err := e.client.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			log.Printf("[engine] failed to remove stopped Lambda container %s: %v", name, err)
			continue
		}
		removed = append(removed, name)
	}
	return removed, nil
}

func legacyStoppedLambdaName(c container.Summary) (string, bool) {
	if _, labelled := c.Labels[labelManaged]; labelled || (c.State != "exited" && c.State != "dead" && c.State != "created") || !strings.HasPrefix(c.Image, lambdaImagePrefix) {
		return "", false
	}
	for _, name := range c.Names {
		if LambdaContainerName.MatchString(name) {
			return strings.TrimPrefix(name, "/"), true
		}
	}
	return "", false
}

func (e *Engine) forceRemoveAll(pool []*ContainerInfo) {
	var wg sync.WaitGroup
	for _, info := range pool {
		wg.Add(1)
		go func(info *ContainerInfo) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), containerRemoveTimeout)
			defer cancel()
			if _, err := e.client.ContainerRemove(ctx, info.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
				log.Printf("[engine] failed to remove Lambda container %s: %v", shortID(info.ID), err)
			} else {
				info.releaseDeployment()
			}
		}(info)
	}
	wg.Wait()
}

func (e *Engine) ContainerLogsSince(ctx context.Context, containerID string, since time.Time) (string, time.Time, error) {
	opts := client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true}
	if !since.IsZero() {
		opts.Since = since.Format(time.RFC3339Nano)
	}
	reader, err := e.client.ContainerLogs(ctx, containerID, opts)
	if err != nil {
		return "", since, err
	}
	defer func() { _ = reader.Close() }()
	return logFramesAfter(reader, since)
}

func logFramesAfter(r io.Reader, since time.Time) (string, time.Time, error) {
	var b strings.Builder
	last := since
	var header [8]byte
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if err == io.EOF {
				return b.String(), last, nil
			}
			return b.String(), last, err
		}
		frame := make([]byte, binary.BigEndian.Uint32(header[4:]))
		if _, err := io.ReadFull(r, frame); err != nil {
			return b.String(), last, err
		}
		stamp, entry, ok := bytes.Cut(frame, []byte(" "))
		ts, err := time.Parse(time.RFC3339Nano, string(stamp))
		if !ok || err != nil {
			b.Write(frame)
			continue
		}
		if ts.After(since) {
			b.Write(entry)
			if ts.After(last) {
				last = ts
			}
		}
	}
}

func (e *Engine) Cleanup(ctx context.Context) {
	e.forceRemoveAll(e.filterPools(nil, func(int, *ContainerInfo) bool { return true }))
	e.cleanupTaskPayloadFiles()
}

func (e *Engine) Close() error {
	e.cleanupTaskPayloadFiles()
	return e.client.Close()
}

func (e *Engine) cleanupTaskPayloadFiles() {
	e.taskPayloadFiles.Range(func(key, value any) bool {
		e.taskPayloadFiles.Delete(key)
		_ = os.Remove(value.(string))
		return true
	})
}

func usesSecretsExtension(fn *types.FunctionConfig) bool {
	for _, layer := range fn.Layers {
		if strings.Contains(strings.ToLower(layer), "parameters-and-secrets-lambda-extension") {
			return true
		}
	}
	for key := range fn.Environment {
		for _, prefix := range secretsExtensionEnvPrefixes {
			if strings.HasPrefix(key, prefix) {
				return true
			}
		}
	}
	return false
}

func rewritePostgresURL(rawURL string, proxyPort int) (newURL, upstream, dbName string, ok bool) {
	jdbcPrefix, parseURL := "", rawURL
	if after, found := strings.CutPrefix(rawURL, "jdbc:"); found {
		jdbcPrefix, parseURL = "jdbc:", after
	}
	u, err := url.Parse(parseURL)
	if err != nil || (u.Scheme != "postgresql" && u.Scheme != "postgres") {
		return "", "", "", false
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	upstream = u.Hostname() + ":" + port
	if dbName = strings.TrimPrefix(u.Path, "/"); dbName == "" {
		dbName = upstream
	}
	u.Host = fmt.Sprintf("localhost:%d", proxyPort)
	return jdbcPrefix + u.String(), upstream, dbName, true
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
func sanitizeName(name string) string {
	return strings.ToLower(strings.NewReplacer("/", "-", ":", "-", " ", "-").Replace(name))
}

type WarmPool struct {
	engine                       *Engine
	keepAlive, overflowKeepAlive time.Duration
	mu                           sync.Mutex
	stopCh                       chan struct{}
}

func NewWarmPool(engine *Engine, keepAliveMS, overflowKeepAliveMS int) *WarmPool {
	keep, overflow := time.Duration(keepAliveMS)*time.Millisecond, time.Duration(overflowKeepAliveMS)*time.Millisecond
	if overflow <= 0 || overflow > keep {
		overflow = keep
	}
	return &WarmPool{engine: engine, keepAlive: keep, overflowKeepAlive: overflow, stopCh: make(chan struct{})}
}

func (wp *WarmPool) Start() { go wp.reaper() }
func (wp *WarmPool) Stop()  { close(wp.stopCh) }

func (wp *WarmPool) reaper() {
	ticker := time.NewTicker(reaperInterval)
	defer ticker.Stop()
	for {
		select {
		case <-wp.stopCh:
			return
		case <-ticker.C:
			wp.evictIdle()
		}
	}
}

func (wp *WarmPool) evictIdle() {
	wp.mu.Lock()
	defer wp.mu.Unlock()
	var overflowFlags []bool
	toEvict := wp.engine.filterPools(nil, func(i int, info *ContainerInfo) bool {
		limit := wp.keepAlive
		if i > 0 {
			limit = wp.overflowKeepAlive
		}
		if !info.Busy && time.Since(info.LastInvoked) > limit {
			overflowFlags = append(overflowFlags, i > 0)
			return true
		}
		return false
	})
	for i, info := range toEvict {
		kind := "baseline"
		if overflowFlags[i] {
			kind = "burst"
		}
		log.Printf("[warm-pool] evicting idle %s container for %s (idle %s)", kind, info.FunctionName, time.Since(info.LastInvoked).Round(time.Second))
	}
	wp.engine.forceRemoveAll(toEvict)
}
