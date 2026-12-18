// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func writeDockerfile(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "ctx"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ctx", "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

const sharedCoreProject = `
secret_key: env/KEY
egress:
  default: {}
agents:
  coder:
    harness: custom
    build: ./ctx
    egress: default
    runtime: kata
    resources: { cpus: 1, memory: 512m, pids: 12 }
    drop_capabilities: false
  plain:
    harness: custom
    image: alpine:3
jobs:
  deploy:
    build: ./ctx
    egress: default
    runtime: kata
    resources: { cpus: 1, memory: 512m, pids: 12 }
    timeout: 5m
`

// The shared core is embedded inline in both kinds: the file keys stay as they were, YAML and JSON stay flat, and each kind
// marshals only its own extra keys.
func TestTheSharedContainerCoreRoundTripsInYAMLAndJSONForBothKinds(t *testing.T) {
	dir := t.TempDir()
	writeDockerfile(t, dir)
	resolved, _ := mustResolve(t, dir, sharedCoreProject)

	for name, value := range map[string]any{"coder": resolved.Agents["coder"], "deploy": resolved.Jobs["deploy"]} {
		out, err := yaml.Marshal(value)
		if err != nil {
			t.Fatalf("%s: yaml.Marshal: %v", name, err)
		}
		var keys map[string]any
		if err := yaml.Unmarshal(out, &keys); err != nil {
			t.Fatalf("%s: yaml.Unmarshal: %v", name, err)
		}
		if _, nested := keys["container"]; nested {
			t.Errorf("%s: the core is nested under container in YAML:\n%s", name, out)
		}
		for _, key := range []string{"build", "egress", "runtime", "resources"} {
			if _, ok := keys[key]; !ok {
				t.Errorf("%s: YAML lacks %q:\n%s", name, key, out)
			}
		}
		if _, isAgent := value.(ResolvedAgent); isAgent {
			if _, ok := keys["drop_capabilities"]; !ok {
				t.Errorf("agent YAML lacks drop_capabilities:\n%s", out)
			}
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("%s: json.Marshal: %v", name, err)
		}
		var jsonKeys map[string]any
		if err := json.Unmarshal(data, &jsonKeys); err != nil {
			t.Fatalf("%s: json.Unmarshal: %v", name, err)
		}
		for _, nested := range []string{"Container", "ResolvedContainer"} {
			if _, ok := jsonKeys[nested]; ok {
				t.Errorf("%s: the core is nested under %s in JSON: %s", name, nested, data)
			}
		}
		for _, key := range []string{"build", "egress", "runtime", "resources"} {
			if _, ok := jsonKeys[key]; !ok {
				t.Errorf("%s: JSON lacks %q: %s", name, key, data)
			}
		}
	}
	// YAML decodes back into the resolved types through the inline core.
	var job ResolvedJob
	jobYAML, _ := yaml.Marshal(resolved.Jobs["deploy"])
	if err := yaml.Unmarshal(jobYAML, &job); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(job, resolved.Jobs["deploy"]) {
		t.Errorf("job YAML round trip = %+v, want %+v", job, resolved.Jobs["deploy"])
	}
	var agent ResolvedAgent
	agentYAML, _ := yaml.Marshal(resolved.Agents["plain"])
	if err := yaml.Unmarshal(agentYAML, &agent); err != nil {
		t.Fatal(err)
	}
	if agent.Image != resolved.Agents["plain"].Image || agent.Harness != resolved.Agents["plain"].Harness || agent.Egress != resolved.Agents["plain"].Egress {
		t.Errorf("agent YAML round trip = %+v", agent)
	}
	// JSON decodes back into both types whole.
	jobsJSON, _ := json.Marshal(resolved.Jobs["deploy"])
	job = ResolvedJob{}
	if err := json.Unmarshal(jobsJSON, &job); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(job, resolved.Jobs["deploy"]) {
		t.Errorf("job JSON round trip = %+v, want %+v", job, resolved.Jobs["deploy"])
	}
	agentsJSON, _ := json.Marshal(resolved.Agents["coder"])
	agent = ResolvedAgent{}
	if err := json.Unmarshal(agentsJSON, &agent); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(agent, resolved.Agents["coder"]) {
		t.Errorf("agent JSON round trip = %+v, want %+v", agent, resolved.Agents["coder"])
	}
}

func TestAJobTakesABuildAndRefusesImageTogetherWithIt(t *testing.T) {
	dir := t.TempDir()
	writeDockerfile(t, dir)
	resolved, _ := mustResolve(t, dir, `
jobs:
  deploy:
    build: ./ctx
`)
	job := resolved.Jobs["deploy"]
	if job.Image != "" || job.Build == nil || job.Build.Context != "./ctx" || job.Build.Dockerfile != "Dockerfile" {
		t.Errorf("job with build = %+v, build %+v", job, job.Build)
	}
	wantProblems(t, dir, `
egress: { default: {} }
agents: { coder: { harness: custom, image: alpine:3, jobs: [deploy] } }
jobs: { deploy: { image: alpine:3, build: ./ctx } }
`, `job "deploy": build and image exclude each other`)

	// A build argument egzo sets for an agent's harness is not the job's: a job build has no harness image.
	mustResolve(t, dir, `
jobs:
  deploy: { build: { context: ./ctx, args: { EGZO_HARNESS_IMAGE: x } } }
`)
}

// The capability settings are agent-only by construction: they are not fields of the shared core, so a job cannot get them.
func TestTheSharedCoreCarriesNoCapabilitySettings(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(Container{}), reflect.TypeOf(ResolvedContainer{})} {
		for i := 0; i < typ.NumField(); i++ {
			name := typ.Field(i).Name
			for _, forbidden := range []string{"Drop", "Keep", "Cap", "Security"} {
				if strings.Contains(name, forbidden) {
					t.Errorf("%s carries %s: capability settings must be agent-only", typ, name)
				}
			}
		}
	}
}

func TestEachKindRefusesTheOtherKindsKeys(t *testing.T) {
	for _, key := range []string{"secrets", "services", "timeout"} {
		_, err := Parse([]byte("agents:\n  a:\n    harness: custom\n    image: x\n    " + key + ": x\n"))
		if err == nil || !strings.Contains(err.Error(), `unknown key "`+key+`"`) {
			t.Errorf("an agent template accepted job-only key %s: %v", key, err)
		}
	}
	for _, key := range []string{"drop_capabilities", "cap_add", "security_opt"} {
		_, err := Parse([]byte("jobs:\n  j:\n    image: x\n    " + key + ": x\n"))
		if err == nil || !strings.Contains(err.Error(), `unknown key "`+key+`"`) {
			t.Errorf("a job template accepted agent-only key %s: %v", key, err)
		}
	}
	if _, err := Parse([]byte("jobs:\n  j:\n    image: x\n    imge: y\n")); err == nil || !strings.Contains(err.Error(), `unknown key "imge"`) {
		t.Errorf("an unknown key beside the inline core was accepted: %v", err)
	}
}
