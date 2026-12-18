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

// The capability settings give a container more privilege than it starts with: they are an agent's alone.
var capabilityKeys = []string{"drop_capabilities", "cap_add", "security_opt"}

func sortedKeysOf(t reflect.Type) []string {
	keys := []string{}
	for key := range keysOf(t) {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// Each kind accepts the core's keys and its own, and nothing else: a key on the outer struct cannot shadow one of the core.
func TestEachKindAcceptsTheCoresKeysAndItsOwn(t *testing.T) {
	core := []string{"build", "egress", "image", "resources", "runtime"}
	if got := sortedKeysOf(reflect.TypeOf(Container{})); !slices.Equal(got, core) {
		t.Errorf("the core's keys = %v, want %v", got, core)
	}
	agent := []string{"build", "cap_add", "drop_capabilities", "egress", "env", "harness", "image", "inject", "jobs", "model",
		"permissions", "ports", "prompt", "resources", "runtime", "security_opt", "spawns", "workdir", "workspaces"}
	if got := sortedKeysOf(reflect.TypeOf(Agent{})); !slices.Equal(got, agent) {
		t.Errorf("an agent's keys = %v, want %v", got, agent)
	}
	job := []string{"build", "egress", "image", "resources", "runtime", "secrets", "services", "timeout"}
	if got := sortedKeysOf(reflect.TypeOf(Job{})); !slices.Equal(got, job) {
		t.Errorf("a job's keys = %v, want %v", got, job)
	}
	for _, outer := range []reflect.Type{reflect.TypeOf(Agent{}), reflect.TypeOf(Job{}), reflect.TypeOf(ResolvedAgent{}), reflect.TypeOf(ResolvedJob{})} {
		for i := 0; i < outer.NumField(); i++ {
			field := outer.Field(i)
			if field.Anonymous {
				continue
			}
			for _, core := range []reflect.Type{reflect.TypeOf(Container{}), reflect.TypeOf(ResolvedContainer{})} {
				if _, shadows := core.FieldByName(field.Name); shadows {
					t.Errorf("%s.%s shadows the core's field of the same name", outer.Name(), field.Name)
				}
			}
		}
	}
}

// A job can never be given a capability setting: neither the core nor a job's own types have one, so there is nothing to forget at
// run time, and the file is refused.
func TestNoJobTypeHasACapabilitySetting(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(Container{}), reflect.TypeOf(Job{})} {
		for _, key := range capabilityKeys {
			if _, ok := keysOf(typ)[key]; ok {
				t.Errorf("%s has %s: capability settings are an agent's alone", typ.Name(), key)
			}
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeOf(ResolvedContainer{}), reflect.TypeOf(ResolvedJob{})} {
		for _, name := range []string{"KeepCapabilities", "CapAdd", "SecurityOpt"} {
			if _, ok := typ.FieldByName(name); ok {
				t.Errorf("%s has %s: capability settings are an agent's alone", typ.Name(), name)
			}
		}
	}
	for _, setting := range []string{"drop_capabilities: false", "cap_add: [SYS_ADMIN]", "security_opt: [seccomp=unconfined]"} {
		_, err := Parse([]byte("jobs:\n  j:\n    image: alpine:3\n    " + setting + "\n"))
		if err == nil || !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("a job with %s: err = %v, want an unknown key", setting, err)
		}
	}
}

// An unknown key is refused inside the inlined core as anywhere else, with the core's keys among the valid ones.
func TestAnUnknownKeyIsRefusedThroughTheInlinedCore(t *testing.T) {
	for _, file := range []string{"agents:\n  a:\n    harness: custom\n    imag: x\n", "jobs:\n  j:\n    imag: x\n"} {
		_, err := Parse([]byte(file))
		if err == nil || !strings.Contains(err.Error(), `unknown key "imag", did you mean "image"?`) {
			t.Errorf("Parse(%q) = %v, want the typo named", file, err)
		}
	}
}

const roundTripFile = `
secret_key: env/KEY
egress:
  prod:
    services:
      db: { hosts: [db.example.com], placeholder: DB_URL, headers: [X-Key], credential: env/PROD_DB_URL }
agents:
  coder:
    harness: custom
    build: { context: ., args: { A: b } }
    runtime: { name: kata, disk: 8GB }
    resources: { cpus: 1, memory: 1g, pids: 100 }
    egress: prod
    drop_capabilities: false
    cap_add: [SYS_ADMIN]
    jobs: [deploy]
jobs:
  deploy:
    image: alpine:3
    egress: prod
    runtime: kata
    resources: { cpus: 1, memory: 1g }
    secrets: { env/DEPLOY_KEY: the key }
    services: { db: the db }
`

// The resolved templates survive YAML (what `project check --resolved` prints) and JSON (what `up` publishes) whole, the core
// included, and the agent keeps its drop_capabilities through MarshalYAML.
func TestResolvedTemplatesRoundTripThroughYAMLAndJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, _ := mustResolve(t, dir, roundTripFile)
	for name, want := range map[string]any{"agent": resolved.Agents["coder"], "job": resolved.Jobs["deploy"]} {
		data, err := yaml.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		got := reflect.New(reflect.TypeOf(want))
		if err := yaml.Unmarshal(data, got.Interface()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if agent, ok := got.Interface().(*ResolvedAgent); ok {
			agent.KeepCapabilities = !strings.Contains(string(data), "drop_capabilities: true") // the YAML says it the file's way
		}
		if !reflect.DeepEqual(got.Elem().Interface(), want) {
			t.Errorf("%s through YAML:\n%s\ngot  %+v\nwant %+v", name, data, got.Elem().Interface(), want)
		}
		data, err = json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		got = reflect.New(reflect.TypeOf(want))
		if err := json.Unmarshal(data, got.Interface()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got.Elem().Interface(), want) {
			t.Errorf("%s through JSON:\n%s\ngot  %+v\nwant %+v", name, data, got.Elem().Interface(), want)
		}
	}
	agent, _ := yaml.Marshal(resolved.Agents["coder"])
	if !strings.Contains(string(agent), "drop_capabilities: false") || !strings.HasPrefix(string(agent), "harness: custom\nbuild:") {
		t.Errorf("the agent's YAML lost drop_capabilities or its order:\n%s", agent)
	}
}

// A job template published by the version before the common core (lower-case keys, no build) still loads, and an agent template
// published with Go's field names does too: encoding/json matches keys without regard to case.
func TestTemplatesPublishedBeforeTheCoreStillLoad(t *testing.T) {
	var job ResolvedJob
	if err := json.Unmarshal([]byte(`{"secrets":{"env/K":"k"},"image":"alpine@sha256:`+strings.Repeat("a", 64)+`","timeout":"10m",`+
		`"egress":"prod","runtime":{"name":"kata"},"resources":{"cpus":1,"pids":5}}`), &job); err != nil {
		t.Fatal(err)
	}
	if job.Image == "" || job.Egress != "prod" || job.Runtime == nil || job.Runtime.Name != "kata" || job.Resources.Pids != 5 || job.Timeout != "10m" {
		t.Errorf("job = %+v", job)
	}
	var agent ResolvedAgent
	if err := json.Unmarshal([]byte(`{"Harness":"custom","Image":"x","Build":null,"Workdir":"/w","Egress":"default",`+
		`"Resources":{"memory":"1g"},"Permissions":"bypass","KeepCapabilities":true}`), &agent); err != nil {
		t.Fatal(err)
	}
	if agent.Image != "x" || agent.Egress != "default" || agent.Resources.Memory != "1g" || !agent.KeepCapabilities {
		t.Errorf("agent = %+v", agent)
	}
}
