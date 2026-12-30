// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/harness"
)

func instanceIDForTest(name string) string {
	sum := sha256.Sum256([]byte(name))
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	out := make([]byte, 26)
	for i := range out {
		out[i] = alphabet[int(sum[i])%len(alphabet)]
	}
	return string(out)
}

func desireProject() *config.Resolved {
	return &config.Resolved{
		Name:       "proj",
		Workspaces: map[string]config.ResolvedWorkspace{"shared": {}, "src": {}},
		Agents: map[string]config.ResolvedAgent{
			"coder": {
				Harness:    "claude-code",
				Workdir:    config.WorkspaceRoot + "/shared",
				Egress:     "default",
				Workspaces: []config.Mount{{Name: "shared", Mount: config.WorkspaceRoot + "/shared", Mode: "rw"}},
				Env:        map[string]string{"LOG": "debug"},
			},
			"review": {
				Harness:    "custom",
				Image:      "example/review:1",
				Workdir:    config.WorkspaceRoot,
				Egress:     "default",
				Workspaces: []config.Mount{{Name: "src", Mount: config.WorkspaceRoot + "/src", Mode: "ro"}},
			},
		},
	}
}

var desireInputs = Inputs{Image: "egzo:test", Tokens: map[string]string{"coder": "tok-coder", "review": "tok-review"}}

// desireErr is the infrastructure of the project plus every agent of the project as an instance of the
// same name: what the project looks like once each template was spawned once.
func desireErr(project *config.Resolved, dir string, inputs Inputs) (Desired, error) {
	inputs.Instances = sortedKeys(project.Agents)
	desired, err := Desire(project, dir, inputs)
	if err != nil {
		return desired, err
	}
	for _, name := range sortedKeys(project.Agents) {
		instance, err := DesireInstance(project, dir, inputs, name, InstanceIdentity{ID: instanceIDForTest(name), Template: name, Actor: "operator", TemplateHash: "th"})
		if err != nil {
			return desired, err
		}
		desired.Networks = append(desired.Networks, instance.Networks...)
		desired.Volumes = append(desired.Volumes, instance.Volumes...)
		desired.Containers = append(desired.Containers, instance.Containers...)
	}
	return desired, nil
}

func desire(t *testing.T, project *config.Resolved) Desired {
	return desireWith(t, project, desireInputs)
}

func desireWith(t *testing.T, project *config.Resolved, inputs Inputs) Desired {
	t.Helper()
	desired, err := desireErr(project, "/dir", inputs)
	if err != nil {
		t.Fatalf("Desire: %v", err)
	}
	return desired
}

func findContainer(t *testing.T, d Desired, name string) ContainerSpec {
	t.Helper()
	for _, c := range d.Containers {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no container %q in %v", name, containerNames(d))
	return ContainerSpec{}
}

func containerNames(d Desired) []string {
	var names []string
	for _, c := range d.Containers {
		names = append(names, c.Name)
	}
	return names
}

func TestDesireLayout(t *testing.T) {
	d := desire(t, desireProject())

	if want := []string{"proj-control-1", "proj-proxy-1", "proj-coder", "proj-review"}; !slices.Equal(containerNames(d), want) {
		t.Errorf("containers = %v, want %v", containerNames(d), want)
	}
	if d.Control != "proj-control-1" || d.Proxy != "proj-proxy-1" {
		t.Errorf("control %q proxy %q", d.Control, d.Proxy)
	}

	networks := map[string]bool{}
	for _, n := range d.Networks {
		networks[n.Name] = n.Internal
	}
	wantNetworks := map[string]bool{
		"proj_control": true, "proj_egress": false, "proj_coder": true, "proj_review": true,
	}
	if len(networks) != len(wantNetworks) {
		t.Errorf("networks = %v, want %v", networks, wantNetworks)
	}
	for name, internal := range wantNetworks {
		if got, ok := networks[name]; !ok || got != internal {
			t.Errorf("network %s: present %v internal %v, want internal %v", name, ok, got, internal)
		}
	}

	var volumes []string
	for _, v := range d.Volumes {
		volumes = append(volumes, v.Name)
	}
	if want := []string{"proj_control", "proj_ca-private", "proj_ca", "proj_coder-home", "proj_review-home"}; !slices.Equal(volumes, want) {
		t.Errorf("volumes = %v, want %v", volumes, want)
	}
}

func TestDesireAttachesSidecarsToEveryAgentNetwork(t *testing.T) {
	d := desire(t, desireProject())
	want := []Attachment{
		{Container: "proj-control-1", Alias: "control", Networks: []string{"proj_coder", "proj_review"}},
		{Container: "proj-proxy-1", Alias: "proxy", Networks: []string{"proj_coder", "proj_review"}},
	}
	if len(d.Attachments) != len(want) {
		t.Fatalf("attachments = %+v", d.Attachments)
	}
	for i, a := range want {
		got := d.Attachments[i]
		if got.Container != a.Container || got.Alias != a.Alias || !slices.Equal(got.Networks, a.Networks) {
			t.Errorf("attachment %d = %+v, want %+v", i, got, a)
		}
	}
}

func TestDesireWithoutAgentsHasNoProxy(t *testing.T) {
	d := desire(t, &config.Resolved{Name: "proj"})
	if d.Proxy != "" {
		t.Errorf("proxy = %q, want none", d.Proxy)
	}
	if want := []string{"proj-control-1"}; !slices.Equal(containerNames(d), want) {
		t.Errorf("containers = %v", containerNames(d))
	}
	if len(d.Attachments) != 1 || len(d.Attachments[0].Networks) != 0 {
		t.Errorf("attachments = %+v", d.Attachments)
	}
}

func TestDesireSidecarsAreHardened(t *testing.T) {
	d := desire(t, desireProject())
	for _, name := range []string{"proj-control-1", "proj-proxy-1"} {
		c := findContainer(t, d, name)
		if !c.ReadonlyRootfs {
			t.Errorf("%s has a writable root filesystem", name)
		}
		if c.Image != "egzo:test" {
			t.Errorf("%s image = %q", name, c.Image)
		}
		if len(c.Healthcheck) == 0 {
			t.Errorf("%s has no healthcheck", name)
		}
		if c.Init {
			t.Errorf("%s runs under init; only agents do", name)
		}
		if c.Sysctls["net.ipv4.ip_forward"] != "0" {
			t.Errorf("%s forwards IP packets: sysctls %v", name, c.Sysctls)
		}
	}
	if c := findContainer(t, d, "proj-coder"); c.ReadonlyRootfs || !c.Init {
		t.Errorf("agent: readonly=%v init=%v, want a writable rootfs under init", c.ReadonlyRootfs, c.Init)
	}
}

func TestDesireProxyGetsTheUpstreamProxy(t *testing.T) {
	inputs := desireInputs
	inputs.UpstreamProxy = "http://outer:secret@192.0.2.10:3128"
	inputs.UpstreamResolves = "1"
	d := desireWith(t, desireProject(), inputs)
	proxy := findContainer(t, d, "proj-proxy-1")
	for _, want := range []string{"EGZO_UPSTREAM_PROXY=http://outer:secret@192.0.2.10:3128", "EGZO_UPSTREAM_RESOLVES=1"} {
		if !slices.Contains(proxy.Env, want) {
			t.Errorf("proxy env lacks %s: %v", want, proxy.Env)
		}
	}
	if coder := findContainer(t, d, "proj-coder"); slices.Contains(coder.Env, "EGZO_UPSTREAM_PROXY=http://outer:secret@192.0.2.10:3128") {
		t.Errorf("an agent got the upstream proxy: %v", coder.Env)
	}
	with := inputs
	with.UpstreamProxy = "http://outer:another-secret@192.0.2.10:3128"
	if again := findContainer(t, desireWith(t, desireProject(), with), "proj-proxy-1"); again.Identity.ConfigHash != proxy.Identity.ConfigHash {
		t.Errorf("the proxy config hash includes the upstream proxy's password")
	}
	with.UpstreamProxy = "http://outer:secret@192.0.2.11:3128"
	if moved := findContainer(t, desireWith(t, desireProject(), with), "proj-proxy-1"); moved.Identity.ConfigHash == proxy.Identity.ConfigHash {
		t.Error("the proxy config hash ignored the upstream proxy's address")
	}
}

func TestDesireAgentContainer(t *testing.T) {
	d := desire(t, desireProject())
	coder := findContainer(t, d, "proj-coder")

	if coder.Network != "proj_coder" || coder.WorkingDir != config.WorkspaceRoot+"/shared" || coder.Harness != "claude-code" {
		t.Errorf("coder = %+v", coder)
	}
	if want := "ghcr.io/egzo-ai/egzo-harness-claude-code:"; !strings.HasPrefix(coder.Image, want) {
		t.Errorf("default image = %q, want prefix %q", coder.Image, want)
	}
	if findContainer(t, d, "proj-review").Image != "example/review:1" {
		t.Error("an explicit image was not used")
	}

	if !slices.IsSorted(coder.Env) {
		t.Errorf("env is not sorted, so the config hash would be unstable: %v", coder.Env)
	}
	for _, want := range []string{
		"EGZO_AGENT=" + instanceIDForTest("coder"), "EGZO_AGENT_NAME=coder", "EGZO_PROJECT=proj", "EGZO_TOKEN=tok-coder", "LOG=debug",
		"HTTPS_PROXY=http://" + instanceIDForTest("coder") + ":tok-coder@proxy:3128",
		"SSL_CERT_FILE=/etc/egzo/ca/ca-bundle.crt", "NODE_EXTRA_CA_CERTS=/etc/egzo/ca/ca.crt",
		"EGZO_CONTROL_URL=http://control:7777",
	} {
		if !slices.Contains(coder.Env, want) {
			t.Errorf("env lacks %s\n%v", want, coder.Env)
		}
	}

	wantMounts := []MountSpec{
		{Source: "proj_coder-home", Target: "/home/agent"},
		{Source: "proj_ca", Target: "/etc/egzo/ca", ReadOnly: true},
		{Source: "proj_ws.shared", Target: config.WorkspaceRoot + "/shared"},
	}
	if !slices.Equal(coder.Mounts, wantMounts) {
		t.Errorf("mounts = %+v, want %+v", coder.Mounts, wantMounts)
	}
	review := findContainer(t, d, "proj-review")
	if want := (MountSpec{Source: "proj_ws.src", Target: config.WorkspaceRoot + "/src", ReadOnly: true}); !slices.Contains(review.Mounts, want) {
		t.Errorf("review mounts = %+v, want %+v", review.Mounts, want)
	}
	for _, spec := range []ContainerSpec{coder, review} {
		for _, m := range spec.Mounts {
			if m.Bind {
				t.Errorf("%s binds %s from the host: workspaces are volumes", spec.Name, m.Source)
			}
		}
	}
	if !slices.Contains(coder.OwnedVolumes, "proj_ws.shared") {
		t.Errorf("owned volumes = %v: a workspace the agent writes must be handed to the agent user", coder.OwnedVolumes)
	}
}

func TestDesireAgentEnvOverridesTheDefaults(t *testing.T) {
	project := desireProject()
	agent := project.Agents["coder"]
	agent.Env = map[string]string{"NO_PROXY": "custom"}
	project.Agents["coder"] = agent
	coder := findContainer(t, desire(t, project), "proj-coder")
	if !slices.Contains(coder.Env, "NO_PROXY=custom") || slices.Contains(coder.Env, "NO_PROXY=control,localhost,127.0.0.1") {
		t.Errorf("env = %v", coder.Env)
	}
}

func TestDesireResources(t *testing.T) {
	project := desireProject()
	agent := project.Agents["coder"]
	agent.Resources = config.Resources{CPUs: 1.5, Memory: "2g"}
	project.Agents["coder"] = agent
	coder := findContainer(t, desire(t, project), "proj-coder")

	if coder.NanoCPUs != 1_500_000_000 {
		t.Errorf("NanoCPUs = %d", coder.NanoCPUs)
	}
	if coder.Memory != 2<<30 {
		t.Errorf("Memory = %d", coder.Memory)
	}
	if review := findContainer(t, desire(t, project), "proj-review"); review.NanoCPUs != 0 || review.Memory != 0 {
		t.Errorf("unset resources should stay zero: %+v", review)
	}
}

func TestDesireErrors(t *testing.T) {
	t.Run("invalid memory", func(t *testing.T) {
		project := desireProject()
		agent := project.Agents["coder"]
		agent.Resources.Memory = "lots"
		project.Agents["coder"] = agent
		if _, err := desireErr(project, "/dir", desireInputs); err == nil || !strings.Contains(err.Error(), "invalid memory") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("an undeclared workspace", func(t *testing.T) {
		project := desireProject()
		agent := project.Agents["coder"]
		agent.Workspaces = []config.Mount{{Name: "ghost", Mount: config.WorkspaceRoot + "/ghost", Mode: "rw"}}
		project.Agents["coder"] = agent
		if _, err := desireErr(project, "/dir", desireInputs); err == nil || !strings.Contains(err.Error(), "not declared") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestDesireIdentityAndLabels(t *testing.T) {
	d := desire(t, desireProject())
	coder := findContainer(t, d, "proj-coder")
	labels := coder.Identity.Labels()

	for key, want := range map[string]string{
		engine.LabelProject:         "proj",
		engine.LabelService:         "coder",
		engine.LabelKind:            "agent",
		engine.LabelProjectDir:      "/dir",
		engine.LabelAgentHarness:    "claude-code",
		engine.LabelAgentWorkspaces: "shared",
		engine.LabelConfigHash:      coder.Identity.ConfigHash,
	} {
		if labels[key] != want {
			t.Errorf("label %s = %q, want %q", key, labels[key], want)
		}
	}
	if coder.Identity.ConfigHash == "" {
		t.Error("no config hash")
	}
	if kind := findContainer(t, d, "proj-proxy-1").Identity.Kind; kind != "proxy" {
		t.Errorf("proxy kind = %q", kind)
	}
	if kind := findContainer(t, d, "proj-control-1").Identity.Kind; kind != "control" {
		t.Errorf("control kind = %q", kind)
	}
	for _, v := range d.Volumes {
		if v.Name == "proj_shared" {
			t.Errorf("a workspace is a directory on the host, not a volume: %s", v.Name)
		}
		if v.Identity.ConfigHash == "" {
			t.Errorf("volume %s has no config hash", v.Name)
		}
	}
}

func TestDesireIsDeterministic(t *testing.T) {
	a, b := desire(t, desireProject()), desire(t, desireProject())
	for i := range a.Containers {
		if a.Containers[i].Identity.ConfigHash != b.Containers[i].Identity.ConfigHash {
			t.Errorf("%s hash changed between identical runs", a.Containers[i].Name)
		}
	}
}

func TestConfigHashTracksWhatRunsNotWhereItIsDeclared(t *testing.T) {
	base := findContainer(t, desire(t, desireProject()), "proj-coder").Identity.ConfigHash

	moved, err := desireErr(desireProject(), "/another/dir", desireInputs)
	if err != nil {
		t.Fatal(err)
	}
	if got := findContainer(t, moved, "proj-coder").Identity.ConfigHash; got != base {
		t.Error("moving the project directory changed the config hash, which would recreate every container")
	}

	for name, change := range map[string]func(*config.Resolved, *Inputs){
		"image": func(p *config.Resolved, _ *Inputs) {
			a := p.Agents["coder"]
			a.Image = "other:1"
			p.Agents["coder"] = a
		},
		"env": func(p *config.Resolved, _ *Inputs) {
			a := p.Agents["coder"]
			a.Env = map[string]string{"X": "1"}
			p.Agents["coder"] = a
		},
		"token": func(_ *config.Resolved, in *Inputs) { in.Tokens = map[string]string{"coder": "different"} },
		"memory": func(p *config.Resolved, _ *Inputs) {
			a := p.Agents["coder"]
			a.Resources.Memory = "1g"
			p.Agents["coder"] = a
		},
	} {
		project, inputs := desireProject(), Inputs{Image: "egzo:test", Tokens: map[string]string{"coder": "tok-coder"}}
		change(project, &inputs)
		changed, err := desireErr(project, "/dir", inputs)
		if err != nil {
			t.Fatal(err)
		}
		if got := findContainer(t, changed, "proj-coder").Identity.ConfigHash; got == base {
			t.Errorf("changing the %s did not change the config hash", name)
		}
	}
}

func TestAgentImage(t *testing.T) {
	if got := agentImage(config.ResolvedAgent{Image: "mine:1", Harness: "pi"}, ""); got != "mine:1" {
		t.Errorf("explicit image = %q", got)
	}
	if got := agentImage(config.ResolvedAgent{Harness: "pi"}, ""); !strings.HasPrefix(got, "ghcr.io/egzo-ai/egzo-harness-pi:") {
		t.Errorf("default image = %q", got)
	}
	if got := agentImage(config.ResolvedAgent{Harness: "pi"}, "localhost:5000/h-"); !strings.HasPrefix(got, "localhost:5000/h-pi:") {
		t.Errorf("image with a registry prefix = %q", got)
	}
}

func TestSortedKeys(t *testing.T) {
	got := sortedKeys(map[string]int{"b": 1, "c": 2, "a": 3})
	if !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("sortedKeys = %v", got)
	}
	if got := sortedKeys[int](nil); len(got) != 0 {
		t.Errorf("sortedKeys(nil) = %v", got)
	}
}

func TestAgentsRunAsTheGivenUserAndTheirHomeIsHandedToIt(t *testing.T) {
	in := desireInputs
	in.User = "1234:5678"
	d, err := desireErr(desireProject(), "/dir", in)
	if err != nil {
		t.Fatal(err)
	}
	if findContainer(t, d, "proj-coder").User != "1234:5678" {
		t.Error("the agent does not run as the given user")
	}
	if findContainer(t, d, "proj-control-1").User != sidecarUser || findContainer(t, d, "proj-proxy-1").User != sidecarUser {
		t.Error("the sidecars must keep their own user")
	}
	if got := findContainer(t, d, "proj-coder").OwnedVolumes; !slices.Equal(got, []string{"proj_coder-home", "proj_ws.shared"}) {
		t.Errorf("volumes handed to the agent = %v", got)
	}
	if got := findContainer(t, d, "proj-review").OwnedVolumes; !slices.Equal(got, []string{"proj_review-home", "proj_ws.src"}) {
		t.Errorf("a custom agent's home holds its workspaces: %v", got)
	}
	if d.PrepImage != in.Image {
		t.Errorf("prep image = %q", d.PrepImage)
	}
}

func TestHarnessAgentsCarryTheirIntegrationInTheirDefinition(t *testing.T) {
	project := desireProject()
	coder := project.Agents["coder"]
	coder.Harness = "claude-code"
	coder.Image = ""
	coder.Model = "claude-sonnet-5-5"
	coder.Settings = map[string]any{"permissions": map[string]any{"defaultMode": "bypassPermissions"}}
	coder.Inject = config.ResolvedInject{HumanQuiet: "30s", AckTimeout: "60s", IdleSignal: "state", Quiescence: "5s"}
	project.Agents["coder"] = coder
	d := desire(t, project)
	spec := findContainer(t, d, "proj-coder")
	for _, want := range []string{
		"EGZO_HARNESS=claude-code", "EGZO_TEMPLATE=coder", "EGZO_MODEL=claude-sonnet-5-5", "IS_SANDBOX=1",
		`EGZO_SETTINGS={"permissions":{"defaultMode":"bypassPermissions"}}`,
		"EGZO_HUMAN_QUIET=30s", "EGZO_ACK_TIMEOUT=60s", "EGZO_IDLE_SIGNAL=state", "EGZO_WORKSPACES=" + config.WorkspaceRoot + "/shared",
	} {
		if !slices.Contains(spec.Env, want) {
			t.Errorf("env lacks %s\n%v", want, spec.Env)
		}
	}
	for _, entry := range spec.Env {
		if strings.HasPrefix(entry, "ANTHROPIC_API_KEY=") && !strings.Contains(entry, "placeholder") {
			t.Errorf("a real-looking credential in the definition: %s", entry)
		}
	}
	coder.Settings = nil
	project.Agents["coder"] = coder
	env := findContainer(t, desire(t, project), "proj-coder").Env
	if !slices.Contains(env, "IS_SANDBOX=1") {
		t.Error("IS_SANDBOX is always set for Claude Code: the container is a sandbox")
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "EGZO_SETTINGS=") || strings.HasPrefix(entry, "EGZO_PERMISSIONS=") {
			t.Errorf("%s without settings:", entry)
		}
	}
}

func TestAnAgentPromptIsInTheEnvironmentAndNothingIsMounted(t *testing.T) {
	project := desireProject()
	inputs := desireInputs
	inputs.Prompts = map[string]string{"coder": "be brief\n"}
	spec := findContainer(t, desireWith(t, project, inputs), "proj-coder")
	if !slices.Contains(spec.Env, "EGZO_PROMPT=be brief\n") {
		t.Errorf("env = %v", spec.Env)
	}
	for _, m := range spec.Mounts {
		if m.Bind {
			t.Errorf("a host path is mounted: %+v", m)
		}
	}
}

func TestAGitWorkspaceIsMountedAsTwoSiblingVolumes(t *testing.T) {
	project := desireProject()
	project.Workspaces["repo"] = config.ResolvedWorkspace{Git: &config.Git{URL: "https://github.com/acme/shop.git"}}
	coder := project.Agents["coder"]
	coder.Workspaces = []config.Mount{{Name: "repo", Mount: config.WorkspaceRoot + "/repo", Mode: "rw"}}
	coder.Workdir = config.WorkspaceRoot + "/repo"
	project.Agents["coder"] = coder
	spec := findContainer(t, desire(t, project), "proj-coder")
	for _, want := range []MountSpec{
		{Source: "proj_ws.repo.wt.coder", Target: config.WorkspaceRoot + "/repo/coder"},
		{Source: "proj_ws.repo.base", Target: config.WorkspaceRoot + "/repo/.base"},
	} {
		if !slices.Contains(spec.Mounts, want) {
			t.Errorf("mounts = %+v, want %+v", spec.Mounts, want)
		}
	}
	if spec.WorkingDir != config.WorkspaceRoot+"/repo/coder" {
		t.Errorf("working dir = %q", spec.WorkingDir)
	}
}

func TestAWorkspaceInCloneModeHasNoVolumeAndTheInstanceStartsAtTheWorkspaceRoot(t *testing.T) {
	project := desireProject()
	project.Workspaces["repo"] = config.ResolvedWorkspace{Git: &config.Git{URL: "https://github.com/acme/shop.git", Layout: config.LayoutClone}}
	coder := project.Agents["coder"]
	coder.Workspaces = []config.Mount{{Name: "repo", Mount: config.WorkspaceRoot + "/repo", Mode: "rw"}}
	coder.Workdir = config.WorkspaceRoot + "/repo"
	project.Agents["coder"] = coder
	spec := findContainer(t, desire(t, project), "proj-coder")
	// the clone is a directory in the home volume, made by `egzo agent run`: no clone volume, no base
	for _, name := range []string{"proj_ws.repo.clone.coder", "proj_ws.repo.base"} {
		for _, mount := range spec.Mounts {
			if mount.Source == name {
				t.Errorf("a clone mode instance mounts %s: %+v", name, mount)
			}
		}
		if slices.Contains(spec.OwnedVolumes, name) {
			t.Errorf("owned volumes = %v", spec.OwnedVolumes)
		}
	}
	if spec.WorkingDir != config.WorkspaceRoot {
		t.Errorf("the container starts at %q, not the workspace root: the clone is not there yet", spec.WorkingDir)
	}
	if !slices.Contains(spec.Env, "EGZO_WORKDIR="+config.WorkspaceRoot+"/repo") {
		t.Errorf("the harness is not told where to work: %v", spec.Env)
	}
	var told []harness.Workspace
	for _, e := range spec.Env {
		if value, ok := strings.CutPrefix(e, harness.WorkspacesEnv+"="); ok {
			_ = json.Unmarshal([]byte(value), &told)
		}
	}
	if len(told) != 1 || told[0].Path != config.WorkspaceRoot+"/repo" || told[0].Layout != "clone" || told[0].Origin != "https://github.com/acme/shop.git" ||
		told[0].Branch != "egzo/coder" {
		t.Errorf("the agent is told %+v", told)
	}
}

func TestAGitWorkspaceWithoutALayoutChangesNothingThatIsHashed(t *testing.T) {
	data, _ := json.Marshal(config.Git{URL: "https://github.com/acme/shop.git", Branch: "main"})
	if string(data) != `{"URL":"https://github.com/acme/shop.git","Branch":"main"}` {
		t.Errorf("a git source without a layout hashes as %s", data)
	}
	described, _ := json.Marshal(harness.Workspace{Name: "repo", Kind: "git", Path: config.WorkspaceRoot + "/repo/coder", Mode: "rw", Branch: "egzo/coder"})
	if strings.Contains(string(described), "layout") || strings.Contains(string(described), "origin") {
		t.Errorf("a worktree is described as %s", described)
	}
}

func TestACustomAgentGetsAHomeOnlyForItsWorkspaces(t *testing.T) {
	project := desireProject()
	custom := project.Agents["review"]
	custom.Workspaces = nil
	project.Agents["review"] = custom
	d := desire(t, project)
	for _, volume := range d.Volumes {
		if volume.Name == "proj_review-home" {
			t.Error("a custom harness image with no workspaces has no egzo home")
		}
	}
	// with a workspace, its home is a volume: the workspaces are directories of it
	project = desireProject()
	d = desire(t, project)
	found := false
	for _, volume := range d.Volumes {
		if volume.Name == "proj_review-home" {
			found = true
		}
	}
	if !found {
		t.Error("a custom agent that lists a workspace has no home volume to hold it")
	}
}

func TestTheLinkIsDesiredOnlyForAProjectThatNamesAHub(t *testing.T) {
	inputs := Inputs{Image: "egzo:test", LinkSocket: LinkSocket{Path: "/var/run/docker.sock", Group: "109"}}
	without, err := Desire(&config.Resolved{Name: "web"}, "/p", inputs)
	if err != nil || without.Link != "" {
		t.Fatalf("link %q, err %v", without.Link, err)
	}
	with, err := Desire(&config.Resolved{Name: "web", Hub: &config.ResolvedHub{URL: "https://hub.example.org"}}, "/p", inputs)
	if err != nil || with.Link != "web-link-1" {
		t.Fatalf("link %q, err %v", with.Link, err)
	}
	link := findContainer(t, with, "web-link-1")
	if link.User != "65532:109" || !link.ReadonlyRootfs || link.Network != "web_link" || link.Sysctls["net.ipv4.ip_forward"] != "0" {
		t.Errorf("link %+v", link)
	}
	for _, network := range with.Networks {
		if network.Name == "web_link" && network.Internal {
			t.Error("the link's network has no way out")
		}
	}
	for _, attachment := range with.Attachments {
		if attachment.Container == link.Name {
			t.Errorf("the link joined the agents' networks: %+v", attachment)
		}
	}
}

func TestALinkToALocalhostHubGetsTheHostGatewayOnlyWhereTheEngineHasIt(t *testing.T) {
	base := Inputs{Image: "egzo:test", LinkSocket: LinkSocket{Path: "/var/run/docker.sock", Group: "109"}}
	linkHosts := func(hub string, inputs Inputs) []string {
		t.Helper()
		desired, err := Desire(&config.Resolved{Name: "web", Hub: &config.ResolvedHub{URL: hub}}, "/p", inputs)
		if err != nil {
			t.Fatal(err)
		}
		return findContainer(t, desired, "web-link-1").ExtraHosts
	}
	withGateway := base
	withGateway.LinkHostGateway = true
	if got := linkHosts("http://localhost:8080", withGateway); !slices.Equal(got, []string{"localhost:host-gateway"}) {
		t.Errorf("link to localhost: ExtraHosts = %v", got)
	}
	for _, tc := range []struct {
		name string
		hub  string
		in   Inputs
	}{
		{"another host", "https://hub.example.org", withGateway},
		{"an address", "http://127.0.0.1:8080", withGateway},
		{"Podman", "http://localhost:8080", base},
	} {
		if got := linkHosts(tc.hub, tc.in); len(got) != 0 {
			t.Errorf("%s: ExtraHosts = %v, want none", tc.name, got)
		}
	}
}

func TestAnObservedLinkGivesBackTheSocketItWasMadeWith(t *testing.T) {
	defaults := LinkSocket{Path: "/var/run/docker.sock"}
	for _, want := range []LinkSocket{{Path: "/run/podman/podman.sock", Group: "998"}, {Path: "/run/user/1000/docker.sock"}, {Path: "/var/run/docker.sock", Group: "0"}} {
		mounts := []mount.Mount{{Target: linkState, Source: "web_link"}, {Target: LinkEngineSocket, Source: want.Path}}
		if got := linkSocketOf(defaults, linkUser(want), mounts); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
}

func TestOnlyAnAgentWithPortsIsToldThemAndTheEnvironmentSaysWhatTheProjectCanOpen(t *testing.T) {
	project := desireProject()
	coder := project.Agents["coder"]
	coder.Ports = map[string]config.ResolvedPort{"web": {Port: 5173, Protocol: "http"}, "db": {Port: 5432, Protocol: "tcp"}}
	project.Agents["coder"] = coder
	project.LocalPorts = &config.ResolvedLocalPorts{Bind: "127.0.0.1", Host: "127.0.0.1", PoolLow: 20000, PoolHigh: 29999, MaxExposed: 10}
	env := func(name string) []string {
		spec, err := agentContainer(project, "/p", name, project.Agents[name], "n", Inputs{Tokens: map[string]string{name: "t"}}, engine.Identity{})
		if err != nil {
			t.Fatal(err)
		}
		return spec.Env
	}
	want := `EGZO_PORTS={"ports":{"db":"5432/tcp","web":"5173/http"},"hub":false,"local":true}`
	if !slices.Contains(env("coder"), want) {
		t.Errorf("%v", env("coder"))
	}
	for _, line := range env("review") {
		if strings.HasPrefix(line, "EGZO_PORTS=") {
			t.Errorf("an agent without ports got %s", line)
		}
	}
}

func TestEveryAgentIsToldItsHomeAndWhetherTheProjectHasAHub(t *testing.T) {
	project := desireProject()
	custom := project.Agents["review"]
	custom.Workspaces = nil
	project.Agents["review"] = custom
	project.Hub = &config.ResolvedHub{URL: "https://hub.example.org"}
	env := func(name string) []string {
		spec, err := agentContainer(project, "/p", name, project.Agents[name], "n", Inputs{Tokens: map[string]string{name: "t"}}, engine.Identity{})
		if err != nil {
			t.Fatal(err)
		}
		return spec.Env
	}
	if got := env("coder"); !slices.Contains(got, `EGZO_FILES_INFO={"home":true,"hub":true}`) {
		t.Errorf("a harness agent's files = %v", got)
	}
	if got := env("review"); !slices.Contains(got, `EGZO_FILES_INFO={"home":false,"hub":true}`) {
		t.Errorf("a custom agent with no workspace's files = %v", got)
	}
	project.FeaturesOff = []string{"files"}
	if got := env("coder"); !slices.Contains(got, `EGZO_FILES_INFO={"home":true,"hub":false}`) {
		t.Errorf("a project that turned the files feature off still promises the hub's Files page: %v", got)
	}
	project.Hub = nil
	project.FeaturesOff = nil
	if got := env("coder"); !slices.Contains(got, `EGZO_FILES_INFO={"home":true,"hub":false}`) {
		t.Errorf("an agent of a project without a hub's files = %v", got)
	}
}

func TestOnlyAnAgentWhoseTemplateSaysSoKeepsItsCapabilities(t *testing.T) {
	project := desireProject()
	coder := project.Agents["coder"]
	coder.KeepCapabilities = true
	project.Agents["coder"] = coder
	d := desire(t, project)
	if !findContainer(t, d, "proj-coder").KeepCapabilities {
		t.Errorf("coder drops its capabilities")
	}
	for _, c := range d.Containers {
		if c.Name != "proj-coder" && c.KeepCapabilities {
			t.Errorf("%s keeps its capabilities", c.Name)
		}
	}
}

func TestOnlyTheAgentWhoseTemplateNamesARuntimeRunsUnderIt(t *testing.T) {
	project := desireProject()
	coder := project.Agents["coder"]
	coder.Runtime = &config.Runtime{Name: "kata"}
	project.Agents["coder"] = coder
	d := desire(t, project)
	if got := findContainer(t, d, "proj-coder").Runtime; got != "kata" {
		t.Errorf("coder runs under %q", got)
	}
	for _, c := range d.Containers {
		if c.Name != "proj-coder" && c.Runtime != "" {
			t.Errorf("%s runs under %q, not the engine's default", c.Name, c.Runtime)
		}
	}
}

func TestEveryAgentHasTmpAndVarTmpInATmpfsOfHalfItsMemoryLimit(t *testing.T) {
	project := desireProject()
	coder := project.Agents["coder"]
	coder.Resources.Memory = "2g"
	project.Agents["coder"] = coder
	d := desire(t, project)
	agents := 0
	for _, c := range d.Containers {
		if c.Identity.Kind != kindAgent {
			continue
		}
		agents++
		for _, target := range []string{"/tmp", "/var/tmp"} {
			options := c.Tmpfs[target]
			if options == "" {
				t.Fatalf("%s has no tmpfs at %s: %v", c.Name, target, c.Tmpfs)
			}
			for _, want := range []string{"exec", "mode=1777", "nosuid", "nodev"} {
				if !strings.Contains(strings.ReplaceAll(options, "noexec", ""), want) {
					t.Errorf("%s %s: %q lacks %s", c.Name, target, options, want)
				}
			}
			if strings.Contains(options, "noexec") {
				t.Errorf("%s %s: %q is noexec, and programs run from /tmp", c.Name, target, options)
			}
			size := strings.Contains(options, "size=")
			switch {
			case c.Name == "proj-coder" && !strings.Contains(options, fmt.Sprintf("size=%d", int64(1)<<30)):
				t.Errorf("%s %s: %q is not half its 2g limit", c.Name, target, options)
			case c.Name != "proj-coder" && c.Memory == 0 && size:
				t.Errorf("%s %s: %q has a size without a memory limit", c.Name, target, options)
			}
		}
	}
	if agents < 2 {
		t.Fatalf("%d agents", agents)
	}
}

func TestOnlyTheAgentWhoseTemplateSaysSoGetsCapAddAndSecurityOpt(t *testing.T) {
	project := desireProject()
	coder := project.Agents["coder"]
	coder.CapAdd, coder.SecurityOpt = []string{"SYS_ADMIN"}, []string{"seccomp=unconfined"}
	project.Agents["coder"] = coder
	d := desire(t, project)
	if got := findContainer(t, d, "proj-coder"); len(got.CapAdd) != 1 || len(got.SecurityOpt) != 1 {
		t.Errorf("coder: cap_add %v, security_opt %v", got.CapAdd, got.SecurityOpt)
	}
	for _, c := range d.Containers {
		if c.Name != "proj-coder" && (c.CapAdd != nil || c.SecurityOpt != nil) {
			t.Errorf("%s: cap_add %v, security_opt %v", c.Name, c.CapAdd, c.SecurityOpt)
		}
	}
}

func TestConfineComposesCapAddAndSecurityOptWithDropCapabilitiesAsDockerDoes(t *testing.T) {
	options := []string{"seccomp=unconfined", "apparmor=unconfined", "systempaths=unconfined"}
	for _, keep := range []bool{false, true} {
		host := &container.HostConfig{}
		confine(host, ContainerSpec{KeepCapabilities: keep, CapAdd: []string{"SYS_ADMIN", "NET_ADMIN"}, SecurityOpt: options})
		wantDrop, wantOpt := "[ALL]", "[no-new-privileges seccomp=unconfined apparmor=unconfined]"
		if keep {
			wantDrop, wantOpt = "[]", "[seccomp=unconfined apparmor=unconfined]"
		}
		if fmt.Sprint(host.CapDrop) != wantDrop || fmt.Sprint(host.CapAdd) != "[SYS_ADMIN NET_ADMIN]" || fmt.Sprint(host.SecurityOpt) != wantOpt {
			t.Errorf("keep %v: drop %v add %v opt %v", keep, host.CapDrop, host.CapAdd, host.SecurityOpt)
		}
		if host.MaskedPaths == nil || len(host.MaskedPaths) != 0 || host.ReadonlyPaths == nil || len(host.ReadonlyPaths) != 0 {
			t.Errorf("systempaths=unconfined: masked %#v read-only %#v", host.MaskedPaths, host.ReadonlyPaths)
		}
	}
	host := &container.HostConfig{}
	confine(host, ContainerSpec{})
	if fmt.Sprint(host.CapDrop) != "[ALL]" || host.CapAdd != nil || fmt.Sprint(host.SecurityOpt) != "[no-new-privileges]" || host.MaskedPaths != nil {
		t.Errorf("a plain container: %+v", host)
	}
}
