// envview.go describes the environment a container is (or would be) launched
// with, for the admin console: every variable, where it comes from, which
// entries another one shadows, and whether each secret reference resolves.
// It is built from the same merge order and secret resolution as
// startContainer, so what the console shows is what the container gets.
package ecs

import (
	"sort"

	"github.com/aircwo-systems/tarn/pkg/types"
)

// Environment variable sources, in increasing precedence.
const (
	EnvSourceEnvironment = "environment" // container definition Environment
	EnvSourceOverride    = "override"    // RunTask containerOverrides Environment
	EnvSourceSecret      = "secret"      // container definition Secrets (resolved at launch)
)

// EnvEntry is one variable as configured. Value is set for plain environment
// and override entries only; a secret's value is never included, only its
// reference and whether that reference resolves right now.
type EnvEntry struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Value  string `json:"value,omitempty"`

	ValueFrom string `json:"valueFrom,omitempty"`
	// SecretID is the Secrets Manager secret the reference points at (name or
	// ARN, without any jsonKey suffix); JSONKey is the key extracted from it.
	SecretID string `json:"secretId,omitempty"`
	JSONKey  string `json:"jsonKey,omitempty"`
	// SecretName is the referenced secret's own name, when it exists.
	SecretName string `json:"secretName,omitempty"`
	// Resolved reports whether the secret reference resolves against the
	// account's Secrets Manager now; ResolveError says why not. Both are only
	// set for secret entries.
	Resolved     *bool  `json:"resolved,omitempty"`
	ResolveError string `json:"resolveError,omitempty"`

	// ShadowedBy names the source of the entry that replaces this one at
	// launch. Empty for the last entry with this name.
	ShadowedBy string `json:"shadowedBy,omitempty"`
}

// ContainerEnvView is the environment view of one container.
type ContainerEnvView struct {
	Name    string     `json:"name"`
	Entries []EnvEntry `json:"entries"`
	// EnvironmentFiles are stored and echoed but not loaded by Tarn.
	EnvironmentFiles []types.EnvironmentFile `json:"environmentFiles,omitempty"`
}

// containerEnvironment lists entries in launch order. The last occurrence of
// a name wins, including when entries come from the same source.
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
		entry := &entries[i]
		if source, found := winners[entry.Name]; found {
			entry.ShadowedBy = source
		} else {
			winners[entry.Name] = entry.Source
		}
	}
	return entries
}

// BuildContainerEnvView lists configured variables and checks secret references
// with a lookup that does not record an access. A nil peek leaves secrets unresolved.
func BuildContainerEnvView(cd types.ContainerDefinition, override *types.ContainerOverride, peek func(string) (*types.Secret, error)) ContainerEnvView {
	view := ContainerEnvView{
		Name:             cd.Name,
		Entries:          containerEnvironment(cd, override),
		EnvironmentFiles: append([]types.EnvironmentFile(nil), cd.EnvironmentFiles...),
	}
	if override != nil {
		view.EnvironmentFiles = append(view.EnvironmentFiles, override.EnvironmentFiles...)
	}
	for i := range view.Entries {
		entry := &view.Entries[i]
		if entry.Source != EnvSourceSecret {
			continue
		}
		secret, err := resolveSecretRef(peek, entry.ValueFrom)
		entry.SecretID = secret.id
		entry.JSONKey = secret.jsonKey
		entry.SecretName = secret.name
		ok := err == nil
		entry.Resolved = &ok
		if err != nil {
			entry.ResolveError = err.Error()
		}
	}

	sort.SliceStable(view.Entries, func(i, j int) bool { return view.Entries[i].Name < view.Entries[j].Name })
	return view
}

// RevealContainerSecrets resolves the effective secret reference for each
// variable and returns the values by variable name. References that fail
// are reported in errs instead. For the admin console's explicit reveal only.
func RevealContainerSecrets(cd types.ContainerDefinition, lookup func(string) (*types.Secret, error)) (values map[string]string, errs map[string]string) {
	values = make(map[string]string, len(cd.Secrets))
	errs = map[string]string{}
	for _, entry := range containerEnvironment(cd, nil) {
		if entry.Source != EnvSourceSecret || entry.ShadowedBy != "" {
			continue
		}
		secret, err := resolveSecretRef(lookup, entry.ValueFrom)
		if err != nil {
			errs[entry.Name] = err.Error()
			continue
		}
		values[entry.Name] = secret.value
	}
	return values, errs
}
