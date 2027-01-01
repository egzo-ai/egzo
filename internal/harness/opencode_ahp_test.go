// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func ahpOptions(t *testing.T) Options {
	o := options(t)
	o.AHP = true
	o.Workdir = "/workspace/scratch"
	o.Exists = func(path string) bool { return path == OpenCodeAHPPlugin }
	o.ReadFile = os.ReadFile
	return o
}

// fakeOpenCode puts an `opencode` in PATH that answers a session made without an id with one of its own, and prints its arguments otherwise.
func fakeOpenCode(t *testing.T, answer string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = api ]; then echo '" + answer + "'; else echo \"$@\"; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

// start writes a plan and runs its setup and its command, and returns what the command printed.
func start(t *testing.T, plan Plan) string {
	t.Helper()
	if err := plan.Write(); err != nil {
		t.Fatal(err)
	}
	for _, command := range plan.Setup {
		_ = exec.Command(command[0], command[1:]...).Run() // best effort, as `egzo agent run`
	}
	out, err := exec.Command(plan.Command[0], plan.Command[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", plan.Command, err, out)
	}
	return strings.TrimSpace(string(out))
}

// OpenCode makes a session for a first prompt only: an agent in AHP mode with no task would have no main session, and its chat nothing to
// show or to send a first prompt to. OpenCode makes the main session when the agent starts, under a name of its own (its free models refuse
// one of egzo's), and the TUI starts on it.
func TestOpenCodeInAHPModeStartsItsTUIOnAMainSessionThatOpenCodeNames(t *testing.T) {
	fakeOpenCode(t, `{"data":{"id":"ses_d2d753c15ffe","projectID":"p"}}`)
	o := ahpOptions(t)
	mainFile := filepath.Join(o.Home, ".egzo", "main-session")
	plan, err := openCode{}.Plan(o, []string{"opencode", "--auto", "a dir"})
	if err != nil {
		t.Fatal(err)
	}
	if setup := strings.Join(plan.Setup[len(plan.Setup)-1], " "); strings.Contains(setup, `{"id"`) || !strings.Contains(setup, `"directory":"/workspace/scratch"`) {
		t.Errorf("setup = %s: a session in the agent's directory, with no name from egzo", setup)
	}
	if got := start(t, plan); got != "-s ses_d2d753c15ffe --auto a dir" {
		t.Errorf("the first start runs opencode %s", got)
	}
	if data, _ := os.ReadFile(mainFile); string(data) != "ses_d2d753c15ffe\n" {
		t.Errorf("main-session = %q", data)
	}

	// a restart keeps it
	again, _ := openCode{}.Plan(o, nil)
	if !reflect.DeepEqual(again.Command, []string{"opencode", "-s", "ses_d2d753c15ffe"}) {
		t.Errorf("after a restart, command = %v", again.Command)
	}
	if setup := strings.Join(again.Setup[len(again.Setup)-1], " "); !strings.Contains(setup, `"id":"ses_d2d753c15ffe"`) {
		t.Errorf("after a restart, setup = %s", setup)
	}
}

func TestOpenCodeInAHPModeStillStartsWhenItMakesNoSession(t *testing.T) {
	fakeOpenCode(t, `{"error":"no"}`)
	o := ahpOptions(t)
	plan, _ := openCode{}.Plan(o, []string{"opencode", "--auto"})
	if got := start(t, plan); got != "--auto" {
		t.Errorf("runs opencode %s", got)
	}
	if _, err := os.Stat(filepath.Join(o.Home, ".egzo", "main-session")); !os.IsNotExist(err) {
		t.Errorf("main-session: %v, want none, so that the next start asks again", err)
	}
}

func TestOpenCodeInAHPModeLeavesAChosenSessionOrAnotherCommandAlone(t *testing.T) {
	for _, args := range [][]string{
		{"opencode", "--continue"},
		{"opencode", "-c"},
		{"opencode", "-s", "ses_mine"},
		{"opencode", "--session=ses_mine"},
		{"opencode", "mini"},
		{"opencode", "run", "hello"},
		{"bash"},
	} {
		plan, _ := openCode{}.Plan(ahpOptions(t), args)
		if !reflect.DeepEqual(plan.Command, args) {
			t.Errorf("%v became %v", args, plan.Command)
		}
	}
}

func TestOpenCodeOutOfAHPModeNamesNoSession(t *testing.T) {
	o := ahpOptions(t)
	o.AHP = false
	plan, _ := openCode{}.Plan(o, nil)
	if _, named := plan.Files[filepath.Join(o.Home, ".egzo", "main-session")]; named || !reflect.DeepEqual(plan.Command, []string{"opencode"}) {
		t.Errorf("command = %v, files = %v", plan.Command, plan.Files)
	}
	// nor without the plugin in the image
	o = ahpOptions(t)
	o.Exists = func(string) bool { return false }
	plan, _ = openCode{}.Plan(o, nil)
	if !reflect.DeepEqual(plan.Command, []string{"opencode"}) {
		t.Errorf("command = %v", plan.Command)
	}
}

func TestOpenCodePluginMakesTheMainSessionBeforeItSaysItIsReady(t *testing.T) {
	o := ahpOptions(t)
	plan, _ := openCode{}.Plan(o, nil)
	plugin := string(plan.Files[filepath.Join(o.Home, ".config", "opencode", "plugins", "egzo.js")].Content)
	create, ready := strings.Index(plugin, "ctx.session.create("), strings.Index(plugin, "writeFileSync(readyFile")
	if create < 0 || ready < 0 || create > ready {
		t.Errorf("the plugin makes the main session (ctx.session.create) before it writes the ready file: create at %d, ready at %d", create, ready)
	}
}

// The TUI shows a session it is started on (-s) only if the session is there when it starts: one made after stays off its screen until
// someone types in it. So the background server is started first, and the main session made in it, by the plan's setup commands.
func TestOpenCodeInAHPModeMakesTheMainSessionBeforeTheTUIStarts(t *testing.T) {
	o := ahpOptions(t)
	plan, _ := openCode{}.Plan(o, nil)
	if len(plan.Setup) != 2 || !reflect.DeepEqual(plan.Setup[0], []string{"opencode", "service", "start"}) {
		t.Fatalf("setup = %v: the background server first", plan.Setup)
	}
	// a command that is not the TUI on the main session gets no setup, and its lines are typed
	other, _ := openCode{}.Plan(ahpOptions(t), []string{"opencode", "--continue"})
	if len(other.Setup) != 0 || other.Prompt != nil {
		t.Errorf("setup = %v, prompt = %v for a command that picks its own session", other.Setup, other.Prompt)
	}
	// the task and egzo's lines go to the main session through the server, not typed into a TUI that never says it is ready
	if !reflect.DeepEqual(plan.Prompt, []string{"egzo", "agent", "ahp", "--prompt"}) {
		t.Errorf("prompt = %v, want a turn started through the AHP server", plan.Prompt)
	}
	o.AHP = false
	if typed, _ := (openCode{}).Plan(o, nil); typed.Prompt != nil {
		t.Errorf("out of AHP mode, prompt = %v: lines are typed", typed.Prompt)
	}
}

// In AHP mode opencode.json carries the AHP plugin, beside the template's settings, and nothing goes over it in the environment.
func TestOpenCodeInAHPModeKeepsTheTemplatesSettingsBesideItsPlugin(t *testing.T) {
	o := ahpOptions(t)
	o.Settings = map[string]any{"share": "manual", "experimental": map[string]any{"other": true}}
	plan, _ := openCode{}.Plan(o, nil)
	config := decode(t, plan, filepath.Join(o.Home, ".config", "opencode", "opencode.json"))
	if config["share"] != "manual" || get(t, config, "experimental", "other") != true ||
		get(t, config, "experimental", "location_idle_timeout") != false {
		t.Errorf("opencode.json = %v", config)
	}
	plugins, _ := config["plugins"].([]any)
	if len(plugins) != 1 || get(t, plugins[0], "package") != OpenCodeAHPPlugin || get(t, plugins[0], "options", "port") != float64(openCodeAHPPort) {
		t.Errorf("plugins = %v", plugins)
	}
	endpoint := map[string]any{}
	json.Unmarshal(plan.Files[filepath.Join(o.Home, AHPEndpointFile)].Content, &endpoint)
	if token := get(t, plugins[0], "options", "token"); token == "" || token != endpoint["token"] {
		t.Errorf("the plugin's token %v is not the one `egzo agent ahp` reads (%v)", token, endpoint["token"])
	}
	if _, present := plan.Env["OPENCODE_CONFIG_CONTENT"]; present {
		t.Errorf("env = %v: nothing over the config file", plan.Env)
	}
}
