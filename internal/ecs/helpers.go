package ecs

import (
	"cmp"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const (
	labelAccount         = "tarn.account"
	labelCluster         = "tarn.cluster"
	labelService         = "tarn.service"
	labelTaskArn         = "tarn.task-arn"
	labelVolumeScope     = "tarn.volume-scope"
	volumeScopeTask      = "task"
	volumeScopeShared    = "shared"
	EnvSourceEnvironment = "environment"
	EnvSourceOverride    = "override"
	EnvSourceSecret      = "secret"
)

func taskVolumeLabels(accountID, taskArn, scope string) map[string]string {
	m := map[string]string{labelAccount: accountID, labelVolumeScope: scope}
	if taskArn != "" {
		m[labelTaskArn] = taskArn
	}
	return m
}
func selectorForAccountTaskVolumes(accountID string) map[string]string {
	return map[string]string{labelAccount: accountID, labelVolumeScope: volumeScopeTask}
}
func taskLabels(accountID, clusterName, serviceName, taskArn string) map[string]string {
	m := map[string]string{labelAccount: accountID, labelCluster: clusterName, labelTaskArn: taskArn}
	if serviceName != "" {
		m[labelService] = serviceName
	}
	return m
}
func selectorForAccount(accountID string) map[string]string {
	return map[string]string{labelAccount: accountID}
}
func selectorForService(accountID, clusterName, serviceName string) map[string]string {
	return map[string]string{labelAccount: accountID, labelCluster: clusterName, labelService: serviceName}
}

func ecsARN(cfg *config.Config, res string) string {
	return fmt.Sprintf("arn:aws:ecs:%s:%s:%s", cfg.Region, cfg.AccountID, res)
}
func clusterARN(cfg *config.Config, name string) string { return ecsARN(cfg, "cluster/"+name) }
func taskDefinitionARN(cfg *config.Config, family string, rev int) string {
	return ecsARN(cfg, fmt.Sprintf("task-definition/%s:%d", family, rev))
}
func serviceARN(cfg *config.Config, cluster, name string) string {
	return ecsARN(cfg, "service/"+cluster+"/"+name)
}
func taskARN(cfg *config.Config, cluster, taskID string) string {
	return ecsARN(cfg, "task/"+cluster+"/"+taskID)
}
func containerARN(cfg *config.Config, cluster, taskID, cid string) string {
	return ecsARN(cfg, "container/"+cluster+"/"+taskID+"/"+cid)
}

func clusterNameFromRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if _, after, ok := strings.Cut(ref, ":cluster/"); ok {
		return after
	}
	return ref
}
func serviceNameFromRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if _, rest, ok := strings.Cut(ref, ":service/"); ok {
		if i := strings.LastIndex(rest, "/"); i >= 0 {
			return rest[i+1:]
		}
		return rest
	}
	return ref
}
func parseServiceArn(ref string) (string, string, bool) {
	if _, rest, ok := strings.Cut(ref, ":service/"); ok {
		return strings.Cut(rest, "/")
	}
	return "", "", false
}
func parseTaskDefinitionRef(ref string) (string, int, bool, error) {
	if ref = strings.TrimSpace(ref); ref == "" {
		return "", 0, false, fmt.Errorf("task definition is required")
	}
	if _, after, ok := strings.Cut(ref, ":task-definition/"); ok {
		ref = after
	}
	if i := strings.LastIndex(ref, ":"); i >= 0 {
		family, revStr := ref[:i], ref[i+1:]
		rev, err := strconv.Atoi(revStr)
		if err != nil || rev <= 0 {
			return "", 0, false, fmt.Errorf("invalid task definition revision %q", revStr)
		}
		if family == "" {
			return "", 0, false, fmt.Errorf("task definition family is required")
		}
		return family, rev, true, nil
	}
	if ref == "" {
		return "", 0, false, fmt.Errorf("task definition family is required")
	}
	return ref, 0, false, nil
}
func taskIDFromRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

func normalizeNetworkMode(mode string) (string, error) {
	switch mode = strings.TrimSpace(mode); mode {
	case "":
		return types.NetworkModeBridge, nil
	case types.NetworkModeAwsVPC, types.NetworkModeBridge, types.NetworkModeHost, types.NetworkModeNone:
		return mode, nil
	default:
		return "", fmt.Errorf("unsupported ECS network mode %q", mode)
	}
}
func validateNetworkMode(mode string, containers []types.ContainerDefinition) error {
	normalized, err := normalizeNetworkMode(mode)
	if err != nil || (normalized != types.NetworkModeHost && normalized != types.NetworkModeNone) {
		return err
	}
	for _, cd := range containers {
		if len(cd.PortMappings) > 0 {
			return fmt.Errorf("ECS network mode %q does not support port mappings", normalized)
		}
	}
	return nil
}

type taskContainerResources struct {
	cpu, memory, memoryReservation int64
}

func parseTaskResource(raw, name string) (int64, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer, got %q", name, raw)
	}
	return v, nil
}
func resolveTaskContainerResources(td *types.TaskDefinition) (map[string]taskContainerResources, error) {
	if td == nil {
		return nil, fmt.Errorf("task definition is required")
	}
	taskCPU, err := parseTaskResource(td.Cpu, "task CPU")
	if err != nil {
		return nil, err
	}
	taskMemory, err := parseTaskResource(td.Memory, "task memory")
	if err != nil {
		return nil, err
	}
	resources := make(map[string]taskContainerResources, len(td.ContainerDefinitions))
	var unspecCPU, unspecMem []string
	var usedCPU, usedMem int64
	for _, cd := range td.ContainerDefinitions {
		if _, exists := resources[cd.Name]; exists {
			return nil, fmt.Errorf("container definition names must be unique, duplicate: %s", cd.Name)
		}
		for _, chk := range []struct {
			v    int
			name string
		}{{cd.Cpu, "CPU"}, {cd.Memory, "memory"}, {cd.MemoryReservation, "memory reservation"}} {
			if chk.v < 0 {
				return nil, fmt.Errorf("container %s %s must not be negative", cd.Name, chk.name)
			}
		}
		if cd.Memory > 0 && cd.MemoryReservation > cd.Memory {
			return nil, fmt.Errorf("container %s memory reservation cannot exceed memory", cd.Name)
		}
		resources[cd.Name] = taskContainerResources{int64(cd.Cpu), int64(cd.Memory), int64(cd.MemoryReservation)}
		if cd.Cpu == 0 {
			unspecCPU = append(unspecCPU, cd.Name)
		} else {
			usedCPU += int64(cd.Cpu)
		}
		if cd.Memory == 0 {
			unspecMem = append(unspecMem, cd.Name)
		} else {
			usedMem += int64(cd.Memory)
		}
	}
	distribute := func(total, used int64, names []string, set func(*taskContainerResources, int64)) {
		if total <= used || len(names) == 0 {
			return
		}
		rem := total - used
		base, extra := rem/int64(len(names)), rem%int64(len(names))
		for i, name := range names {
			alloc := base
			if int64(i) < extra {
				alloc++
			}
			r := resources[name]
			set(&r, alloc)
			resources[name] = r
		}
	}
	distribute(taskCPU, usedCPU, unspecCPU, func(r *taskContainerResources, v int64) { r.cpu = v })
	distribute(taskMemory, usedMem, unspecMem, func(r *taskContainerResources, v int64) { r.memory = v })
	for name, r := range resources {
		if r.memory > 0 && r.memoryReservation > r.memory {
			return nil, fmt.Errorf("container %s memory reservation cannot exceed memory", name)
		}
	}
	return resources, nil
}
func applyResourceOverrides(td *types.TaskDefinition, overrides *types.TaskOverride) *types.TaskDefinition {
	if td == nil || overrides == nil {
		return td
	}
	out := *td
	out.Cpu, out.Memory = cmp.Or(overrides.Cpu, out.Cpu), cmp.Or(overrides.Memory, out.Memory)
	out.ContainerDefinitions = append([]types.ContainerDefinition(nil), td.ContainerDefinitions...)
	for i, cd := range out.ContainerDefinitions {
		if co := ContainerOverrideFor(overrides, cd.Name); co != nil {
			cd.Cpu, cd.Memory, cd.MemoryReservation = cmp.Or(co.Cpu, cd.Cpu), cmp.Or(co.Memory, cd.Memory), cmp.Or(co.MemoryReservation, cd.MemoryReservation)
			out.ContainerDefinitions[i] = cd
		}
	}
	return &out
}
func validateTaskDefinition(td *types.TaskDefinition) error {
	if td == nil {
		return fmt.Errorf("task definition is required")
	}
	if err := validateNetworkMode(td.NetworkMode, td.ContainerDefinitions); err != nil {
		return err
	}
	_, err := resolveTaskContainerResources(td)
	return err
}

type EnvEntry struct {
	Name         string `json:"name"`
	Source       string `json:"source"`
	Value        string `json:"value,omitempty"`
	ValueFrom    string `json:"valueFrom,omitempty"`
	SecretID     string `json:"secretId,omitempty"`
	JSONKey      string `json:"jsonKey,omitempty"`
	SecretName   string `json:"secretName,omitempty"`
	Resolved     *bool  `json:"resolved,omitempty"`
	ResolveError string `json:"resolveError,omitempty"`
	ShadowedBy   string `json:"shadowedBy,omitempty"`
}
type ContainerEnvView struct {
	Name             string                  `json:"name"`
	Entries          []EnvEntry              `json:"entries"`
	EnvironmentFiles []types.EnvironmentFile `json:"environmentFiles,omitempty"`
}
type SecretsResolver interface {
	GetSecretValue(nameOrArn string) (*types.Secret, error)
}

func (r *Runner) SetSecretsResolver(resolver SecretsResolver) { r.secretsResolver = resolver }

func containerEnvironment(cd types.ContainerDefinition, override *types.ContainerOverride) []EnvEntry {
	entries := make([]EnvEntry, 0, len(cd.Environment)+len(cd.Secrets))
	for _, kv := range cd.Environment {
		entries = append(entries, EnvEntry{Name: kv.Name, Source: EnvSourceEnvironment, Value: kv.Value})
	}
	if override != nil {
		for _, kv := range override.Environment {
			entries = append(entries, EnvEntry{Name: kv.Name, Source: EnvSourceOverride, Value: kv.Value})
		}
	}
	for _, s := range cd.Secrets {
		entries = append(entries, EnvEntry{Name: s.Name, Source: EnvSourceSecret, ValueFrom: s.ValueFrom})
	}
	winners := make(map[string]string, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		if source, found := winners[entries[i].Name]; found {
			entries[i].ShadowedBy = source
		} else {
			winners[entries[i].Name] = entries[i].Source
		}
	}
	return entries
}

func BuildContainerEnvView(cd types.ContainerDefinition, override *types.ContainerOverride, peek func(string) (*types.Secret, error)) ContainerEnvView {
	view := ContainerEnvView{
		Name: cd.Name, Entries: containerEnvironment(cd, override),
		EnvironmentFiles: append([]types.EnvironmentFile(nil), cd.EnvironmentFiles...),
	}
	if override != nil {
		view.EnvironmentFiles = append(view.EnvironmentFiles, override.EnvironmentFiles...)
	}
	for i := range view.Entries {
		e := &view.Entries[i]
		if e.Source != EnvSourceSecret {
			continue
		}
		id, jsonKey, name, _, err := resolveSecretRef(peek, e.ValueFrom)
		e.SecretID, e.JSONKey, e.SecretName = id, jsonKey, name
		ok := err == nil
		e.Resolved = &ok
		if err != nil {
			e.ResolveError = err.Error()
		}
	}
	sort.SliceStable(view.Entries, func(i, j int) bool { return view.Entries[i].Name < view.Entries[j].Name })
	return view
}

func RevealContainerSecrets(cd types.ContainerDefinition, lookup func(string) (*types.Secret, error)) (values, errs map[string]string) {
	values, errs = make(map[string]string, len(cd.Secrets)), map[string]string{}
	for _, e := range containerEnvironment(cd, nil) {
		if e.Source == EnvSourceSecret && e.ShadowedBy == "" {
			if _, _, _, val, err := resolveSecretRef(lookup, e.ValueFrom); err != nil {
				errs[e.Name] = err.Error()
			} else {
				values[e.Name] = val
			}
		}
	}
	return values, errs
}

func (r *Runner) resolveContainerEnvironment(cd types.ContainerDefinition, override *types.ContainerOverride) (map[string]string, error) {
	if len(cd.Secrets) > 0 && r.secretsResolver == nil {
		return nil, fmt.Errorf("ResourceInitializationError: unable to pull secrets or registry auth: no secrets resolver configured for this account")
	}
	entries := containerEnvironment(cd, override)
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		value := e.Value
		if e.Source == EnvSourceSecret {
			var err error
			if _, _, _, value, err = resolveSecretRef(r.secretsResolver.GetSecretValue, e.ValueFrom); err != nil {
				return nil, fmt.Errorf("ResourceInitializationError: unable to pull secrets or registry auth: unable to retrieve secret from valueFrom %q: %w", e.ValueFrom, err)
			}
		}
		if e.ShadowedBy == "" {
			out[e.Name] = value
		}
	}
	return out, nil
}

func resolveSecretRef(lookup func(string) (*types.Secret, error), valueFrom string) (id, jsonKey, name, value string, err error) {
	ref := strings.TrimSpace(valueFrom)
	id = ref
	if parts := strings.Split(ref, ":"); len(parts) >= 7 && parts[0] == "arn" && parts[2] == "secretsmanager" {
		id = strings.Join(parts[:7], ":")
		if len(parts) >= 8 {
			jsonKey = parts[7]
		}
	}
	switch {
	case lookup == nil:
		return id, jsonKey, "", "", fmt.Errorf("no secrets resolver configured for this account")
	case ref == "":
		return id, jsonKey, "", "", fmt.Errorf("empty valueFrom")
	case strings.HasPrefix(ref, "arn:aws:ssm:") || strings.Contains(ref, ":parameter/"):
		return id, jsonKey, "", "", fmt.Errorf("SSM parameters are not supported")
	}
	secret, err := lookup(id)
	if err != nil {
		return id, jsonKey, "", "", fmt.Errorf("secret not found: %w", err)
	}
	if jsonKey == "" {
		return id, jsonKey, secret.Name, secret.SecretString, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(secret.SecretString), &fields); err != nil {
		return id, jsonKey, secret.Name, "", fmt.Errorf("secret value is not a JSON object, cannot extract key %q: %w", jsonKey, err)
	}
	raw, ok := fields[jsonKey]
	if !ok {
		return id, jsonKey, secret.Name, "", fmt.Errorf("secret JSON has no key %q", jsonKey)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return id, jsonKey, secret.Name, s, nil
	}
	return id, jsonKey, secret.Name, string(raw), nil
}
