// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"slices"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/gitident"
	"github.com/egzo-ai/egzo/internal/harness"
)

func TestGitIdentityEnvJoinsTheCredentialHelpersInGitConfig(t *testing.T) {
	env := map[string]string{
		"GIT_CONFIG_COUNT":   "1",
		"GIT_CONFIG_KEY_0":   "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_0": "helper",
	}
	gitIdentityEnv(env, gitident.Identity{Name: "Ada Lovelace", Email: "ada@example.com", CoAuthor: true})
	for key, want := range map[string]string{
		"GIT_CONFIG_COUNT":   "3",
		"GIT_CONFIG_KEY_1":   "user.name",
		"GIT_CONFIG_VALUE_1": "Ada Lovelace",
		"GIT_CONFIG_KEY_2":   "user.email",
		"GIT_CONFIG_VALUE_2": "ada@example.com",
		harness.GitNameEnv:   "Ada Lovelace",
		harness.GitEmailEnv:  "ada@example.com",
		harness.CoAuthorEnv:  "1",
		"GIT_CONFIG_KEY_0":   "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_0": "helper",
	} {
		if env[key] != want {
			t.Errorf("%s = %q, want %q", key, env[key], want)
		}
	}
	denied := map[string]string{}
	gitIdentityEnv(denied, gitident.Identity{Name: "Ada", Email: "ada@example.com", CoAuthor: false})
	if denied[harness.CoAuthorEnv] != "0" || denied["GIT_CONFIG_COUNT"] != "2" {
		t.Errorf("without co-author: %v", denied)
	}
}

func TestAnInstanceWithAGitIdentityCarriesItAsLabelsAndItsInstructions(t *testing.T) {
	project := &config.Resolved{
		Name:       "proj",
		Workspaces: map[string]config.ResolvedWorkspace{"repo": {Git: &config.Git{URL: "https://example.com/r.git"}}},
		Agents: map[string]config.ResolvedAgent{
			"coder": {Harness: "custom", Image: "example/coder:1", Workdir: config.WorkspaceRoot, Egress: "default",
				Workspaces: []config.Mount{{Name: "repo", Mount: config.WorkspaceRoot + "/repo", Mode: "rw"}}},
		},
	}
	inputs := Inputs{Image: "egzo:test", Tokens: map[string]string{"coder": "tok"}}
	git := &gitident.Identity{Name: "Ada Lovelace", Email: "ada@example.com", CoAuthor: true}
	desired, err := DesireInstance(project, "/dir", inputs, "coder", InstanceIdentity{
		ID: instanceIDForTest("coder"), Template: "coder", Actor: "user:u7", Principal: "user:u7", TemplateHash: "th", GitIdentity: git,
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := desired.Containers[0]
	for key, want := range map[string]string{
		engine.LabelAgentGitName:     "Ada Lovelace",
		engine.LabelAgentGitEmail:    "ada@example.com",
		engine.LabelAgentGitCoAuthor: "1",
	} {
		if spec.Identity.Extra[key] != want {
			t.Errorf("label %s = %q, want %q", key, spec.Identity.Extra[key], want)
		}
	}

	noCoAuthor := *git
	noCoAuthor.CoAuthor = false
	desired, err = DesireInstance(project, "/dir", inputs, "coder", InstanceIdentity{
		ID: instanceIDForTest("coder2"), Template: "coder", Actor: "user:u7", Principal: "user:u7", TemplateHash: "th", GitIdentity: &noCoAuthor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := desired.Containers[0].Identity.Extra[engine.LabelAgentGitCoAuthor]; ok {
		t.Error("the co-author label is set when the instructions forbid the trailer")
	}
	if got := engine.GitIdentityOf(desired.Containers[0].Identity.Labels()); got == nil || got.Name != "Ada Lovelace" || got.CoAuthor {
		t.Errorf("labels read back as %+v", got)
	}
	if got := desired.Containers[0].Identity.Labels(); !slices.Equal([]string{
		got[engine.LabelAgentGitName], got[engine.LabelAgentGitEmail],
	}, []string{"Ada Lovelace", "ada@example.com"}) {
		t.Errorf("labels = %v", got)
	}
}

func TestAGitIdentityIsForATemplateWithAGitWorkspaceOrThatCanSpawnOne(t *testing.T) {
	gitTemplates := Published{Templates: map[string]Template{
		"coder": {Workspaces: map[string]config.ResolvedWorkspace{"repo": {Git: &config.Git{URL: "https://example.com/r.git"}}}},
		"docs":  {Workspaces: map[string]config.ResolvedWorkspace{"docs": {}}},
		"bare":  {},
	}}
	if !templateHasGitWorkspace(gitTemplates.Templates["coder"]) {
		t.Error("a template with a git workspace has none")
	}
	if templateHasGitWorkspace(gitTemplates.Templates["docs"]) || templateHasGitWorkspace(gitTemplates.Templates["bare"]) {
		t.Error("a template without a git workspace has one")
	}
	gitTemplates.Templates["planner"] = Template{Agent: config.ResolvedAgent{Spawns: []string{"docs", "coder"}}}
	if !wantsGitIdentity(gitTemplates, "coder") || !wantsGitIdentity(gitTemplates, "planner") {
		t.Error("a template with a git workspace, or that can spawn one with it, keeps no identity")
	}
	if wantsGitIdentity(gitTemplates, "docs") || wantsGitIdentity(gitTemplates, "bare") {
		t.Error("a template that has no use for an identity keeps one")
	}
}

func TestMalformedGitLabelsAreNoIdentity(t *testing.T) {
	for _, labels := range []map[string]string{
		{engine.LabelAgentGitName: "Ada", engine.LabelAgentGitEmail: "not-an-email"},
		{engine.LabelAgentGitName: "Ada"},
		{engine.LabelAgentGitEmail: "ada@example.com"},
		{engine.LabelAgentGitName: "Ada\nLovelace", engine.LabelAgentGitEmail: "ada@example.com"},
	} {
		if got := engine.GitIdentityOf(labels); got != nil {
			t.Errorf("labels %v read as %+v", labels, got)
		}
	}
}
