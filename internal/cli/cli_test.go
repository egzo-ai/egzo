// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/agentclient"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
)

// keyed is what every project file needs: a secret key, in a vault. Nothing reads it unless a test checks secrets.
const keyed = "secret_key: v/egzo/key\nvaults:\n  v: { backend: pass }\n"

func TestExitError(t *testing.T) {
	err := ExitError{Code: 3}
	if got := err.Error(); got != "command exited with code 3" {
		t.Errorf("Error() = %q", got)
	}

	code, ok := IsExitError(fmt.Errorf("while running: %w", err))
	if !ok || code != 3 {
		t.Errorf("IsExitError(wrapped) = %d, %v", code, ok)
	}
	if code, ok := IsExitError(errors.New("other")); ok || code != 0 {
		t.Errorf("IsExitError(other) = %d, %v", code, ok)
	}
	if _, ok := IsExitError(nil); ok {
		t.Error("IsExitError(nil) = true")
	}
}

func TestRootCommandTree(t *testing.T) {
	root := New()
	want := []string{
		"project", "agent", "message", "system",
		"ps", "logs", "exec", "start", "stop", "restart", "events", "proxy", "version", "control", "state", "prep",
	}
	removed := []string{"init", "config", "up", "down", "spawn", "rm", "prune", "send", "attach", "secrets", "doctor", "diff", "ca", "messages", "questions", "answer"}
	have := map[string]bool{}
	for _, c := range root.Commands() {
		have[c.Name()] = true
	}
	for _, name := range want {
		if !have[name] {
			t.Errorf("command %q is missing", name)
		}
	}
	for _, name := range removed {
		if have[name] {
			t.Errorf("command %q should have moved under a group", name)
		}
	}
	// workspaces are engine volumes, managed with the engine's own tools
	if have["workspace"] {
		t.Error("the workspace group is gone")
	}

	flag := root.PersistentFlags().Lookup("project-name")
	if flag == nil || flag.Shorthand != "p" {
		t.Errorf("--project-name flag = %+v", flag)
	}
	if !root.SilenceUsage || !root.SilenceErrors {
		t.Error("main prints errors itself, so cobra must stay silent")
	}
}

func TestCommandsRejectUnexpectedArguments(t *testing.T) {
	for _, name := range [][]string{{"project", "wizard"}, {"project", "check"}, {"project", "down"}, {"agent", "ls"}} {
		root := New()
		root.SetArgs(append(name, "surprise"))
		root.SetOut(new(strings.Builder))
		root.SetErr(new(strings.Builder))
		if err := root.Execute(); err == nil {
			t.Errorf("%v accepted a positional argument", name)
		}
	}
}

func writeProject(t *testing.T, yaml string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	return dir
}

func TestLoadProject(t *testing.T) {
	t.Run("name precedence follows the flag, the environment, the file", func(t *testing.T) {
		dir := writeProject(t, "name: from-file\n"+keyed)
		for _, c := range []struct{ flag, env, want string }{
			{"", "", "from-file"},
			{"", "from-env", "from-env"},
			{"from-flag", "from-env", "from-flag"},
		} {
			t.Setenv(config.EnvProjectName, c.env)
			p, err := loadProject(&options{projectName: c.flag})
			if err != nil {
				t.Fatal(err)
			}
			if p.Resolved.Name != c.want {
				t.Errorf("flag %q env %q: name = %q, want %q", c.flag, c.env, p.Resolved.Name, c.want)
			}
			if p.Dir != dir && p.Dir != mustEvalSymlinks(t, dir) {
				t.Errorf("Dir = %q, want %q", p.Dir, dir)
			}
		}
	})

	t.Run("falls back to the directory name", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "My App")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(keyed), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		t.Setenv(config.EnvProjectName, "")
		p, err := loadProject(&options{})
		if err != nil {
			t.Fatal(err)
		}
		if p.Resolved.Name != "my-app" {
			t.Errorf("name = %q, want my-app", p.Resolved.Name)
		}
	})

	t.Run("surfaces warnings", func(t *testing.T) {
		writeProject(t, "name: x\nagents:\n  a: { harness: claude-code }\n"+keyed)
		p, err := loadProject(&options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Warnings) != 1 {
			t.Errorf("warnings = %v", p.Warnings)
		}
	})

	t.Run("errors", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if _, err := loadProject(&options{}); err == nil || !strings.Contains(err.Error(), "no egzo.yaml") {
			t.Errorf("missing file: err = %v", err)
		}
		writeProject(t, "name: x\nagents:\n  a: {}\n")
		if _, err := loadProject(&options{}); err == nil || !strings.Contains(err.Error(), "harness is required") {
			t.Errorf("invalid file: err = %v", err)
		}
		writeProject(t, "name: x\n")
		if _, err := loadProject(&options{projectName: "bad name"}); err == nil || !strings.Contains(err.Error(), "invalid project name") {
			t.Errorf("invalid name: err = %v", err)
		}
	})
}

func mustEvalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestTheSameProjectThroughASymlinkIsTheSameProject(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "egzo.yaml"), []byte(keyed), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	viaLink, err := loadProject(&options{file: filepath.Join(link, "egzo.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	direct, err := loadProject(&options{file: filepath.Join(real, "egzo.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	if viaLink.Dir != direct.Dir {
		t.Errorf("Dir through the link = %q, direct = %q", viaLink.Dir, direct.Dir)
	}
}

func TestAStateIsRetriedWhileTheControlSidecarIsNotReadyAndNotAfterARefusal(t *testing.T) {
	var calls atomic.Int32
	failures := int32(2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= failures {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	api := &agentclient.Client{URL: server.URL, Agent: "coder", Token: "t", HTTP: server.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := postState(ctx, api, []byte(`{"state":"idle"}`)); err != nil {
		t.Fatalf("postState: %v", err)
	}
	if calls.Load() != 3 {
		t.Errorf("%d attempts, want 3", calls.Load())
	}

	calls.Store(0)
	failures = 0
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer refuse.Close()
	api.URL, api.HTTP = refuse.URL, refuse.Client()
	if err := postState(ctx, api, []byte(`{"state":"idle"}`)); err == nil || calls.Load() != 1 {
		t.Errorf("a refusal was retried: %d attempts, err = %v", calls.Load(), err)
	}
}

func TestAStateGivesUpWhenTheSidecarNeverAnswersWithinTheBudget(t *testing.T) {
	api := &agentclient.Client{URL: "http://127.0.0.1:1", Agent: "coder", Token: "t", HTTP: &http.Client{Timeout: 200 * time.Millisecond}}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := postState(ctx, api, []byte(`{"state":"idle"}`)); err == nil {
		t.Fatal("no error from an unreachable sidecar")
	}
	if time.Since(started) > 2*time.Second {
		t.Error("the state report held the harness up")
	}
}

func TestTheRunningTasksAreReadFromClaudeCodesStopHook(t *testing.T) {
	// as Claude Code 2.1.357 gives it: a task that ended, and a scheduled wake-up, are not running tasks
	stop := `{"hook_event_name":"Stop","last_assistant_message":"done","background_tasks":[` +
		`{"id":"b1","type":"shell","status":"running","description":"Run the Docker specs","command":"make specs"},` +
		`{"id":"b2","type":"shell","status":"running","description":"","command":"sleep 15"},` +
		`{"id":"b3","type":"shell","status":"completed","description":"Build","command":"make"}],"session_crons":[{"id":"c1"}]}`
	got := runningTasks([]byte(stop))
	want := []hublink.BackgroundTask{{Type: "shell", Text: "Run the Docker specs"}, {Type: "shell", Text: "sleep 15"}}
	if got == nil || !slices.Equal(*got, want) {
		t.Errorf("tasks = %+v, want %+v", got, want)
	}
	if none := runningTasks([]byte(`{"hook_event_name":"Stop","background_tasks":[]}`)); none == nil || len(*none) != 0 {
		t.Errorf("a turn that left nothing running says so: %+v", none)
	}
	for _, input := range []string{`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, `{"background_tasks":null}`, `{"background_tasks":"x"}`, `no json`} {
		if said := runningTasks([]byte(input)); said != nil {
			t.Errorf("%s says nothing of the tasks, got %+v", input, *said)
		}
	}
}
