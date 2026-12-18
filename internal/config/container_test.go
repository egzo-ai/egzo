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

// containerProject is a project exercising the shared container core from both kinds: an agent and a job that each
// build or name an image, with the same runtime, egress and resources keys.
const containerProject = `
secret_key: env/KEY
hub: https://hub.example.org
egress:
  default: { allow: [example.com] }
workspaces:
  repo: {}
agents:
  coder:
    harness: custom
    build: ./agentctx
    workspaces: [repo]
    runtime: kata
    resources: { cpus: 2, memory: 1g, pids: 128 }
    model: m
    env: { FOO: bar }
    ports: { web: "8080/http" }
jobs:
  deploy:
    build: ./jobctx
    timeout: 3m
    resources: { memory: 512m }
    secrets: { env/DEPLOY_KEY: "the key" }
`

func containerProjectDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, ctx := range []string{"agentctx", "jobctx"} {
		if err := os.MkdirAll(filepath.Join(dir, ctx), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ctx, "Dockerfile"), []byte("FROM alpine\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAJobTemplateTakesABuildLikeATemplate(t *testing.T) {
	dir := containerProjectDir(t)
	resolved, _ := mustResolve(t, dir, containerProject)
	job := resolved.Jobs["deploy"]
	if job.Build == nil || job.Build.Context != "./jobctx" || job.Build.Dockerfile != "Dockerfile" {
		t.Errorf("job build = %+v, want the jobctx context with the default Dockerfile", job.Build)
	}
	if job.Image != "" {
		t.Errorf("job image = %q, want none: the build makes it", job.Image)
	}
	if job.Timeout != "3m" || job.Egress != defaultProfile || job.Resources != (Resources{Memory: "512m"}) {
		t.Errorf("job = %+v, want 3m, the default profile and its resources", job)
	}
	agent := resolved.Agents["coder"]
	if agent.Build == nil || agent.Image != "" || agent.Runtime == nil || agent.Runtime.Name != "kata" {
		t.Errorf("agent = %+v, want its build, no image and kata", agent.ResolvedContainer)
	}
}

func TestAJobBuildRefusesWhatAnAgentBuildRefuses(t *testing.T) {
	dir := containerProjectDir(t)
	with := func(build string) string {
		return strings.Replace(containerProject, "    build: ./jobctx\n", build, 1)
	}
	wantProblems(t, dir, with("    build: ./jobctx\n    image: alpine:3\n"),
		`job "deploy": build and image exclude each other`)
	wantProblems(t, dir, with("    build: ./missing\n"),
		`job "deploy": build context "./missing" is not an existing directory`)
	wantProblems(t, dir, with("    build: { context: ./jobctx, args: { EGZO_HARNESS_IMAGE: x } }\n"),
		`job "deploy": build argument EGZO_HARNESS_IMAGE is set by egzo`)
	// The long form resolves like an agent's.
	resolved, _ := mustResolve(t, dir, with("    build: { context: ./jobctx, dockerfile: Dockerfile, target: run }\n"))
	if build := resolved.Jobs["deploy"].Build; build == nil || build.Target != "run" {
		t.Errorf("long-form job build = %+v, want target run", build)
	}
}

// TestEachKindAcceptsOnlyItsOwnKeys: the core's keys reach both kinds through the embedding, and no key of one kind
// is accepted by the other — a job template carrying an agent-only key is refused at parse, capabilities included.
func TestEachKindAcceptsOnlyItsOwnKeys(t *testing.T) {
	agentOnly := []string{
		"harness: custom", "model: m", "prompt: ./p.md", "ports: { web: \"8080/http\" }",
		"spawns: [self]", "jobs: [deploy]", "inject: {}", "workspaces: [repo]", "workdir: repo",
		"permissions: bypass", "env: { FOO: bar }",
		"drop_capabilities: false", "cap_add: [SYS_ADMIN]", "security_opt: [seccomp=unconfined]",
	}
	for _, key := range agentOnly {
		name, _, _ := strings.Cut(key, ":")
		if _, err := Parse([]byte("jobs:\n  deploy:\n    image: alpine:3\n    " + key + "\n")); err == nil ||
			!strings.Contains(err.Error(), `unknown key "`+name+`"`) {
			t.Errorf("a job template accepted %s: %v", name, err)
		}
		own := "agents:\n  coder:\n    image: alpine:3\n    " + key + "\n"
		if name != "harness" {
			own = "agents:\n  coder:\n    harness: custom\n    image: alpine:3\n    " + key + "\n"
		}
		if _, err := Parse([]byte(own)); err != nil {
			t.Errorf("an agent template refused its own key %s: %v", name, err)
		}
	}
	// The core's keys are accepted by both, through the inlined struct.
	for _, key := range []string{
		"image: alpine:3", "build: ./ctx", "runtime: kata", "egress: default", "resources: { cpus: 1 }",
	} {
		if _, err := Parse([]byte("jobs:\n  deploy:\n    " + key + "\n")); err != nil {
			t.Errorf("a job template refused a core key %q: %v", key, err)
		}
		if _, err := Parse([]byte("agents:\n  coder:\n    harness: custom\n    " + key + "\n")); err != nil {
			t.Errorf("an agent template refused a core key %q: %v", key, err)
		}
	}
	// Unknown keys are still refused inside both, through the inlined struct.
	for _, kind := range []string{
		"jobs:\n  deploy:\n    imag: alpine:3\n",
		"agents:\n  coder:\n    harness: custom\n    imag: alpine:3\n",
	} {
		if _, err := Parse([]byte(kind)); err == nil || !strings.Contains(err.Error(), `unknown key "imag"`) {
			t.Errorf("%q: a typo'd core key was accepted: %v", kind, err)
		}
	}
	jobOnly := "jobs:\n  deploy:\n    timeout: 3m\n    secrets: { env/K: x }\n    services: { db: y }\n"
	if _, err := Parse([]byte(jobOnly)); err != nil {
		t.Errorf("a job template refused its own keys: %v", err)
	}
	for _, key := range []string{"timeout: 3m", "secrets: { env/K: x }", "services: { db: y }"} {
		if _, err := Parse([]byte("agents:\n  coder:\n    harness: custom\n    image: alpine:3\n    " + key + "\n")); err == nil {
			t.Errorf("an agent template accepted a job-only key %q", key)
		}
	}
}

func TestResolvedKindsRoundTripThroughYAMLAndJSON(t *testing.T) {
	dir := containerProjectDir(t)
	resolved, _ := mustResolve(t, dir, containerProject)
	job := resolved.Jobs["deploy"]
	agent := resolved.Agents["coder"] // drop_capabilities at its default: KeepCapabilities false

	data, err := yaml.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"build:", "timeout: 3m", "secrets:"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("job YAML %q lacks %q", data, want)
		}
	}
	var jobBack ResolvedJob
	if err := yaml.Unmarshal(data, &jobBack); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(jobBack, job) {
		t.Errorf("job YAML round-trip: %+v, want %+v", jobBack.ResolvedContainer, job.ResolvedContainer)
	}
	data, err = yaml.Marshal(agent)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "drop_capabilities: true") {
		t.Errorf("agent YAML %q lacks the spelled-out default", data)
	}
	var agentBack ResolvedAgent
	if err := yaml.Unmarshal(data, &agentBack); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(agentBack, agent) {
		t.Errorf("agent YAML round-trip:\n got %+v\nwant %+v", agentBack, agent)
	}

	for name, roundTrip := range map[string]func() error{
		"job": func() error {
			raw, err := json.Marshal(job)
			if err != nil {
				return err
			}
			var back ResolvedJob
			if err := json.Unmarshal(raw, &back); err != nil {
				return err
			}
			if !reflect.DeepEqual(back, job) {
				t.Errorf("job JSON round-trip: %+v, want %+v", back, job)
			}
			return nil
		},
		"agent": func() error {
			raw, err := json.Marshal(agent)
			if err != nil {
				return err
			}
			var back ResolvedAgent
			if err := json.Unmarshal(raw, &back); err != nil {
				return err
			}
			if !reflect.DeepEqual(back, agent) {
				t.Errorf("agent JSON round-trip:\n got %+v\nwant %+v", back, agent)
			}
			return nil
		},
	} {
		if err := roundTrip(); err != nil {
			t.Errorf("%s JSON round-trip: %v", name, err)
		}
	}
}
