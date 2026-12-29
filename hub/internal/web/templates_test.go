// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web

import (
	"encoding/json"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/stack"
)

func TestATemplatesRuntimeIsReadFromTheSnapshotsMappingOrItsName(t *testing.T) {
	for _, tc := range []struct{ name, yaml, want string }{
		{"the resolved snapshot's mapping", "config:\n  agents:\n    coder:\n      runtime:\n        name: kata\n        disk: 8GB\n", "kata"},
		{"a bare runtime name", "config:\n  agents:\n    coder:\n      runtime: runsc\n", "runsc"},
		{"no runtime", "config:\n  agents:\n    coder:\n      harness: claude-code\n", ""},
		{"null", "config:\n  agents:\n    coder:\n      runtime: null\n", ""},
		{"a scalar that is not a name", "config:\n  agents:\n    coder:\n      runtime: 1\n", ""},
		{"a sequence", "config:\n  agents:\n    coder:\n      runtime: [kata]\n", ""},
		{"a mapping whose name is not a string", "config:\n  agents:\n    coder:\n      runtime: {name: [kata]}\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var snap snapshotFile
			if err := yaml.Unmarshal([]byte(tc.yaml), &snap); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got := snap.Config.Agents["coder"].Runtime.Name; got != tc.want {
				t.Errorf("runtime = %q, want %q", got, tc.want)
			}
		})
	}
}

// The snapshot shapes are core's to write; this reads them, so a real resolved project must decode into what the templates page uses.
func TestTheTemplatesReaderReadsAResolvedStockSnapshot(t *testing.T) {
	project := &config.Resolved{
		Name: "web",
		Agents: map[string]config.ResolvedAgent{
			"coder": {
				Harness: "claude-code", Image: "registry.example/team/coder:1", Runtime: &config.Runtime{Name: "kata", Disk: "8GB"},
				Egress: "default", Provider: "work", Model: "claude",
				Settings:   map[string]any{"permissions": map[string]any{"defaultMode": "default", "allow": []any{"Bash"}}, "cleanupPeriodDays": int64(30)},
				Workspaces: []config.Mount{{Name: "repo", Mount: "/workspace/repo", Mode: "rw"}, {Name: "docs", Mount: "/workspace/docs", Mode: "ro"}},
				Ports:      map[string]config.ResolvedPort{"web": {Port: 5173, Protocol: "http"}},
			},
			"builder": {
				Harness: "custom", Build: &config.ResolvedBuild{Context: "./builder", Dockerfile: "Dockerfile", Args: map[string]string{"BASE": "x"}},
				Egress: "locked",
			},
			"planner": {Harness: "custom", Spawns: []string{"self", "coder"}},
		},
		Workspaces: map[string]config.ResolvedWorkspace{
			"repo": {Git: &config.Git{URL: "https://github.com/acme/shop.git", Branch: "main"}},
			"docs": {Git: &config.Git{URL: "https://github.com/acme/docs.git", Layout: config.LayoutClone}},
		},
		Egress: map[string]*config.ResolvedProfile{
			"default": {
				Allow:    []string{"github.com"},
				Services: map[string]*config.ResolvedService{"claude": {Hosts: []string{"api.anthropic.com"}}},
				SSH:      map[string]*config.ResolvedSSH{"prod": {Host: "prod.example.com", Port: 22, User: "deploy", Key: "main/KEY", HostKey: "SHA256:x"}},
			},
			"locked": {
				Allow:    []string{"api.anthropic.com"},
				Services: map[string]*config.ResolvedService{"anthropic": {Hosts: []string{"api.anthropic.com"}}},
			},
		},
	}
	data, err := yaml.Marshal(stack.Snapshot{CreatedBy: "egzo/test", SpecVersion: "1", ConfigHashes: map[string]string{}, Config: project})
	if err != nil {
		t.Fatalf("marshal a resolved snapshot: %v", err)
	}
	var snap snapshotFile
	if err := yaml.Unmarshal(data, &snap); err != nil {
		t.Fatalf("read the resolved snapshot: %v\n%s", err, data)
	}
	coder, builder := snap.Config.Agents["coder"], snap.Config.Agents["builder"]
	if coder.Harness != "claude-code" || coder.Image != "registry.example/team/coder:1" || coder.Build != nil || coder.Runtime.Name != "kata" ||
		coder.Egress != "default" || coder.Provider != "work" || coder.Model != "claude" {
		t.Errorf("coder = %+v", coder)
	}
	if builder.Build == nil || builder.Runtime.Name != "" || builder.Egress != "locked" || builder.Settings != nil {
		t.Errorf("builder = %+v", builder)
	}
	encoded, err := json.Marshal(jsonSettings(coder.Settings))
	if err != nil || string(encoded) != `{"cleanupPeriodDays":30,"permissions":{"allow":["Bash"],"defaultMode":"default"}}` {
		t.Errorf("coder settings = %s (%v)", encoded, err)
	}
	if encoded, _ := json.Marshal(jsonSettings(builder.Settings)); string(encoded) != "{}" {
		t.Errorf("no settings: = %s, want an empty object", encoded)
	}
	if len(coder.Workspaces) != 2 || coder.Workspaces[0] != (struct {
		Name, Mount, Mode string
	}{"repo", "/workspace/repo", "rw"}) || coder.Workspaces[1].Mode != "ro" {
		t.Errorf("coder workspaces = %+v", coder.Workspaces)
	}
	for name, want := range map[string]bool{"coder": true, "builder": false, "planner": true} { // the planner has no git, but spawns the coder
		if got := snap.wantsGitIdentity(name); got != want {
			t.Errorf("%s wants a commit identity = %v, want %v", name, got, want)
		}
	}
	if coder.Ports["web"].Port != 5173 || coder.Ports["web"].Protocol != "http" {
		t.Errorf("coder ports = %+v", coder.Ports)
	}
	if repo := snap.Config.Workspaces["repo"].Git; repo == nil || repo.URL != "https://github.com/acme/shop.git" || repo.Branch != "main" || repo.Layout != "" {
		t.Errorf("repo workspace = %+v", repo)
	}
	if docs := snap.Config.Workspaces["docs"].Git; docs == nil || docs.URL != "https://github.com/acme/docs.git" || docs.Layout != "clone" {
		t.Errorf("docs workspace = %+v", docs)
	}
	profile := snap.Config.Egress["default"]
	if profile == nil || len(profile.Allow) != 1 || profile.Allow[0] != "github.com" || profile.Services["claude"] == nil || profile.SSH["prod"] == nil {
		t.Errorf("default egress = %+v", profile)
	}
	if locked := snap.Config.Egress["locked"]; locked == nil || locked.Services["anthropic"] == nil {
		t.Errorf("locked egress = %+v", locked)
	}
}

func TestARemoteIsShownWithoutCredentialsOrQueryAndUnreadableOnesAreDropped(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"plain", "https://github.com/acme/shop.git", "https://github.com/acme/shop.git"},
		{"credentials dropped", "https://bot:s3cret@github.com/acme/shop.git", "https://github.com/acme/shop.git"},
		{"user dropped", "https://git@github.com/acme/shop.git", "https://github.com/acme/shop.git"},
		{"query dropped", "https://github.com/acme/shop.git?token=s3cret", "https://github.com/acme/shop.git"},
		{"bad escape", "https://github.com/acme/%zz", ""},
		{"scp-like", "git@github.com:acme/shop.git", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := repoURL(tc.in); got != tc.want {
				t.Errorf("repoURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
