// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// yamlKeys are the keys a struct accepts in a file, through its inlined fields too.
func yamlKeys(t reflect.Type) []string {
	var keys []string
	for name := range keysOf(t) {
		keys = append(keys, name)
	}
	slices.Sort(keys)
	return keys
}

var containerKeys = []string{"build", "egress", "image", "resources", "runtime"}

func TestEachKindAcceptsExactlyItsKeys(t *testing.T) {
	agentOnly := []string{"cap_add", "drop_capabilities", "env", "harness", "inject", "jobs", "model", "permissions", "ports", "prompt",
		"security_opt", "spawns", "workdir", "workspaces"}
	jobOnly := []string{"secrets", "services", "timeout"}
	if got, want := yamlKeys(reflect.TypeOf(Agent{})), slices.Sorted(slices.Values(slices.Concat(containerKeys, agentOnly))); !slices.Equal(got, want) {
		t.Errorf("agent keys = %v, want %v", got, want)
	}
	if got, want := yamlKeys(reflect.TypeOf(Job{})), slices.Sorted(slices.Values(slices.Concat(containerKeys, jobOnly))); !slices.Equal(got, want) {
		t.Errorf("job keys = %v, want %v", got, want)
	}
}

// A job cannot be given a capability setting because no type it is made of has one: not the core, not Job, not what it resolves to.
func TestNoCapabilitySettingIsInTheCoreOrAJob(t *testing.T) {
	forbidden := []string{"DropCapabilities", "KeepCapabilities", "CapAdd", "SecurityOpt"}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if slices.Contains(forbidden, field.Name) {
				t.Errorf("%s has %s: capability settings are agent-only", typ.Name(), field.Name)
			}
			if field.Anonymous {
				walk(field.Type)
			}
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeOf(Container{}), reflect.TypeOf(ResolvedContainer{}), reflect.TypeOf(Job{}), reflect.TypeOf(ResolvedJob{})} {
		walk(typ)
	}
}

// Parse refuses a capability setting under a job whatever its value, with a reason.
func TestAJobCarryingACapabilitySettingIsRejected(t *testing.T) {
	for _, line := range []string{"drop_capabilities: false", "drop_capabilities: true", "cap_add: [SYS_ADMIN]", "security_opt: [seccomp=unconfined]"} {
		if _, err := Parse([]byte("jobs:\n  j:\n    image: alpine\n    " + line + "\n")); err == nil || !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("%s under a job: err = %v, want an unknown key", line, err)
		}
	}
}

func TestAJobMayBuildItsImage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, _ := mustResolve(t, dir, strings.Replace(jobsBase, "    image: alpine:3\n", "    build: .\n", 1))
	job := resolved.Jobs["prod-deploy"]
	if job.Image != "" || job.Build == nil || job.Build.Dockerfile != "Dockerfile" || job.Build.Context != "." {
		t.Errorf("job = %+v, want a build with its defaults and no image", job.ResolvedContainer)
	}
	wantProblems(t, dir, strings.Replace(jobsBase, "    image: alpine:3\n", "    image: alpine:3\n    build: .\n", 1), "build and image exclude each other")
	wantProblems(t, dir, strings.Replace(jobsBase, "    image: alpine:3\n", "    build: ./nowhere\n", 1), "is not an existing directory")
}

func TestTheCoreRoundTripsThroughYAMLAndJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, _ := mustResolve(t, dir, `
secret_key: env/KEY
agents:
  coder:
    harness: custom
    build: { context: ., args: { A: b } }
    runtime: { name: kata, disk: 4GB }
    egress: default
    resources: { cpus: 1, memory: 1g, pids: 99 }
    drop_capabilities: false
jobs:
  j:
    image: alpine:3
    runtime: kata
    resources: { memory: 1g }
`)
	agent, job := resolved.Agents["coder"], resolved.Jobs["j"]
	for name, value := range map[string]any{"agent": agent, "job": job} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		switch name {
		case "agent":
			var back ResolvedAgent
			if err := json.Unmarshal(data, &back); err != nil || !reflect.DeepEqual(back, agent) {
				t.Errorf("agent JSON round trip: %v, %+v", err, back)
			}
		case "job":
			var back ResolvedJob
			if err := json.Unmarshal(data, &back); err != nil || !reflect.DeepEqual(back, job) {
				t.Errorf("job JSON round trip: %v, %+v", err, back)
			}
		}
		// the inline core keeps the file's flat shape
		if strings.Contains(string(data), "ResolvedContainer") {
			t.Errorf("%s JSON nests the core: %s", name, data)
		}
	}
	out, err := yaml.Marshal(map[string]any{"agent": agent, "job": job})
	if err != nil {
		t.Fatal(err)
	}
	var flat map[string]map[string]any
	if err := yaml.Unmarshal(out, &flat); err != nil {
		t.Fatal(err)
	}
	for _, key := range containerKeys {
		for kind := range flat {
			if key == "build" && kind == "job" || key == "image" && kind == "agent" {
				continue
			}
			if _, ok := flat[kind][key]; !ok {
				t.Errorf("%s resolved YAML has no %s: %s", kind, key, out)
			}
		}
	}
	if flat["agent"]["drop_capabilities"] != false {
		t.Errorf("the resolved agent lost drop_capabilities: %s", out)
	}
	if _, ok := flat["job"]["drop_capabilities"]; ok {
		t.Errorf("the resolved job gained drop_capabilities: %s", out)
	}
}

// A template published before the core existed names its fields as the old struct did (the JSON decoder is case-insensitive).
func TestAJobPublishedBeforeTheCoreStillLoads(t *testing.T) {
	var job ResolvedJob
	old := `{"secrets":{"env/K":"d"},"image":"alpine@sha256:` + strings.Repeat("a", 64) + `","timeout":"10m","egress":"prod","runtime":{"name":"kata"},"resources":{"memory":"1g","pids":9}}`
	if err := json.Unmarshal([]byte(old), &job); err != nil {
		t.Fatal(err)
	}
	if job.Egress != "prod" || job.Runtime == nil || job.Runtime.Name != "kata" || job.Resources.Pids != 9 || !strings.HasPrefix(job.Image, "alpine@") {
		t.Errorf("job = %+v", job)
	}
	var agent ResolvedAgent
	if err := json.Unmarshal([]byte(`{"Harness":"custom","Image":"x","Egress":"default","Runtime":{"name":"kata"}}`), &agent); err != nil || agent.Image != "x" || agent.Egress != "default" || agent.Runtime == nil {
		t.Errorf("agent = %+v, %v", agent, err)
	}
}
