package ecs

import (
	"testing"

	"github.com/aircwo-systems/tarn/pkg/types"
)

func TestBuildContainerEnvViewPrecedenceAndSecretStatus(t *testing.T) {
	resolver := &fakeSecretsResolver{secrets: map[string]*types.Secret{
		"arn:aws:secretsmanager:eu-west-2:000000000000:secret:db": {Name: "db", SecretString: `{"password":"hunter2"}`},
		"api": {Name: "api", SecretString: "token-value"},
	}}
	reads := make(map[string]int)
	peek := func(id string) (*types.Secret, error) {
		reads[id]++
		return resolver.GetSecretValue(id)
	}
	cd := types.ContainerDefinition{
		Name: "app",
		Environment: []types.KeyValuePair{
			{Name: "LOG_LEVEL", Value: "info"},
			{Name: "API_TOKEN", Value: "placeholder"},
			{Name: "REGION", Value: "eu-west-2"},
		},
		Secrets: []types.ContainerSecret{
			{Name: "API_TOKEN", ValueFrom: "api"},
			{Name: "DB_PASSWORD", ValueFrom: " arn:aws:secretsmanager:eu-west-2:000000000000:secret:db:password:: "},
			{Name: "MISSING", ValueFrom: "ghost"},
		},
		EnvironmentFiles: []types.EnvironmentFile{{Value: "arn:aws:s3:::bucket/app.env", Type: "s3"}},
	}
	override := &types.ContainerOverride{Name: "app", Environment: []types.KeyValuePair{{Name: "LOG_LEVEL", Value: "debug"}}}

	view := BuildContainerEnvView(cd, override, peek)
	for _, id := range []string{"api", "ghost", "arn:aws:secretsmanager:eu-west-2:000000000000:secret:db"} {
		if reads[id] != 1 {
			t.Errorf("lookups for %q = %d, want 1", id, reads[id])
		}
	}
	if len(reads) != 3 {
		t.Errorf("unexpected lookups: %v", reads)
	}
	if view.Name != "app" || len(view.EnvironmentFiles) != 1 {
		t.Fatalf("unexpected view header: %+v", view)
	}

	find := func(name, source string) EnvEntry {
		t.Helper()
		for _, e := range view.Entries {
			if e.Name == name && e.Source == source {
				return e
			}
		}
		t.Fatalf("no %s entry from %s in %+v", name, source, view.Entries)
		return EnvEntry{}
	}

	if e := find("LOG_LEVEL", EnvSourceEnvironment); e.ShadowedBy != EnvSourceOverride || e.Value != "info" {
		t.Fatalf("definition LOG_LEVEL should be shadowed by override: %+v", e)
	}
	if e := find("LOG_LEVEL", EnvSourceOverride); e.ShadowedBy != "" || e.Value != "debug" {
		t.Fatalf("override LOG_LEVEL should be effective: %+v", e)
	}
	if e := find("API_TOKEN", EnvSourceEnvironment); e.ShadowedBy != EnvSourceSecret {
		t.Fatalf("plain API_TOKEN should be shadowed by secret: %+v", e)
	}
	if e := find("REGION", EnvSourceEnvironment); e.ShadowedBy != "" {
		t.Fatalf("REGION should be effective: %+v", e)
	}

	db := find("DB_PASSWORD", EnvSourceSecret)
	if db.Value != "" || db.SecretID != "arn:aws:secretsmanager:eu-west-2:000000000000:secret:db" || db.JSONKey != "password" {
		t.Fatalf("secret entry must carry its reference, never its value: %+v", db)
	}
	missing := find("MISSING", EnvSourceSecret)
	if db.SecretName != "db" {
		t.Fatalf("secret entry should name the secret it found: %+v", db)
	}
	if missing.Resolved == nil || *missing.Resolved || missing.ResolveError == "" {
		t.Fatalf("unresolvable secret should report why: %+v", missing)
	}
	if api := find("API_TOKEN", EnvSourceSecret); api.Resolved == nil || !*api.Resolved || api.Value != "" {
		t.Fatalf("resolvable secret should report resolved without value: %+v", api)
	}

	values, errs := RevealContainerSecrets(cd, resolver.GetSecretValue)
	if values["API_TOKEN"] != "token-value" || errs["MISSING"] == "" {
		t.Fatalf("reveal = %v, errs = %v", values, errs)
	}
}

func TestBuildContainerEnvViewWithoutResolver(t *testing.T) {
	cd := types.ContainerDefinition{Name: "app", Secrets: []types.ContainerSecret{{Name: "X", ValueFrom: "x"}}}
	view := BuildContainerEnvView(cd, nil, nil)
	if len(view.Entries) != 1 || view.Entries[0].Resolved == nil || *view.Entries[0].Resolved {
		t.Fatalf("secret without resolver should be unresolved: %+v", view.Entries)
	}
}

func TestBuildContainerEnvViewMatchesRunnerForDuplicateNames(t *testing.T) {
	cd := types.ContainerDefinition{
		Name: "app",
		Environment: []types.KeyValuePair{
			{Name: "MODE", Value: "first"}, {Name: "MODE", Value: "last"},
			{Name: "LOG", Value: "base"}, {Name: "TOKEN", Value: "plain"},
		},
		Secrets: []types.ContainerSecret{
			{Name: "TOKEN", ValueFrom: "first"}, {Name: "TOKEN", ValueFrom: "last"},
		},
	}
	override := &types.ContainerOverride{Environment: []types.KeyValuePair{
		{Name: "LOG", Value: "info"}, {Name: "LOG", Value: "debug"},
	}}
	resolver := &fakeSecretsResolver{secrets: map[string]*types.Secret{
		"first": {Name: "first", SecretString: "one"},
		"last":  {Name: "last", SecretString: "two"},
	}}
	view := BuildContainerEnvView(cd, override, resolver.GetSecretValue)
	winners := make(map[string]EnvEntry)
	for _, entry := range view.Entries {
		if entry.ShadowedBy != "" {
			continue
		}
		if _, exists := winners[entry.Name]; exists {
			t.Errorf("%s has multiple effective entries", entry.Name)
		}
		winners[entry.Name] = entry
	}
	if winners["MODE"].Value != "last" || winners["LOG"].Value != "debug" || winners["TOKEN"].ValueFrom != "last" {
		t.Fatalf("incorrect effective entries: %+v", winners)
	}
	runner := &Runner{secretsResolver: resolver}
	env, err := runner.resolveContainerEnvironment(cd, override)
	if err != nil || env["MODE"] != winners["MODE"].Value || env["LOG"] != winners["LOG"].Value || env["TOKEN"] != "two" {
		t.Fatalf("runner environment = %v, %v", env, err)
	}
}
