// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/config"
)

func harnessAnswers(name string) wizardAnswers {
	for _, harness := range wizardHarnesses {
		if harness.name == name {
			return wizardAnswers{harness: harness, repoURL: "https://github.com/acme/app.git"}
		}
	}
	panic("unknown harness " + name)
}

// gitInit makes dir a git repository, optionally with an origin remote.
func gitInit(t *testing.T, dir, origin string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", origin}} {
		if origin == "" && args[0] == "remote" {
			continue
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestOriginURL(t *testing.T) {
	cases := []struct {
		name, origin, want string
	}{
		{"https is kept", "https://github.com/acme/app.git", "https://github.com/acme/app.git"},
		{"https without suffix is kept", "https://gitlab.com/acme/app", "https://gitlab.com/acme/app"},
		{"scp style becomes https", "git@github.com:acme/app.git", "https://github.com/acme/app.git"},
		{"scp style without user", "github.com:acme/app", "https://github.com/acme/app.git"},
		{"ssh urls become https", "ssh://git@github.com/acme/app.git", "https://github.com/acme/app.git"},
		{"ssh urls drop the ssh port", "ssh://git@gitlab.com:2222/a/b.git", "https://gitlab.com/a/b.git"},
		{"http urls give no default", "http://x.com/a", ""},
		{"local paths give no default", "/srv/git/app.git", ""},
		{"relative paths give no default", "../app", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			gitInit(t, dir, c.origin)
			if got := originURL(dir); got != c.want {
				t.Errorf("originURL(%q) = %q, want %q", c.origin, got, c.want)
			}
		})
	}

	t.Run("no origin", func(t *testing.T) {
		dir := t.TempDir()
		gitInit(t, dir, "")
		if got := originURL(dir); got != "" {
			t.Errorf("originURL = %q", got)
		}
	})
	t.Run("not a repository", func(t *testing.T) {
		if got := originURL(t.TempDir()); got != "" {
			t.Errorf("originURL = %q", got)
		}
	})
}

func TestWizardYAMLIsAValidProjectForEveryHarness(t *testing.T) {
	for _, harness := range wizardHarnesses {
		t.Run(harness.name, func(t *testing.T) {
			answers := harnessAnswers(harness.name)
			if harness.needsKey {
				answers.apiKey = "fake-anthropic-key"
			}
			text := wizardYAML(answers)
			file, err := config.Parse([]byte(text))
			if err != nil {
				t.Fatalf("the wizard's file does not parse: %v\n%s", err, text)
			}
			for _, workspace := range []string{"repo", "scratchpad"} {
				if _, ok := file.Workspaces[workspace]; !ok {
					t.Errorf("no %s workspace:\n%s", workspace, text)
				}
			}
			if len(file.Agents) != 1 {
				t.Errorf("agents = %v", file.Agents)
			}
			resolved, warnings, err := config.Resolve(file, "demo", t.TempDir())
			if err != nil {
				t.Errorf("the wizard's file does not resolve: %v\n%s", err, text)
			}
			if len(warnings) != 0 {
				t.Errorf("warnings = %v: the first agent must be able to reach its provider", warnings)
			}
			agent, ok := resolved.Agents[harness.agent]
			if !ok {
				t.Errorf("agents = %v, want one named %q", resolved.Agents, harness.agent)
			} else if agent.Workdir != config.WorkspaceRoot+"/repo" {
				t.Errorf("workdir = %q, want the repository", agent.Workdir)
			}
		})
	}
}

func TestWizardYAMLWithoutARepositoryOrHub(t *testing.T) {
	answers := harnessAnswers("claude-code")
	answers.repoURL = ""
	text := wizardYAML(answers)
	if strings.Contains(text, "github") || strings.Contains(text, "repo") || strings.Contains(text, "hub:") {
		t.Errorf("no repository or hub should have no github, repo or hub:\n%s", text)
	}
	file, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatalf("the wizard's file does not parse: %v\n%s", err, text)
	}
	if len(file.Workspaces) != 1 {
		t.Errorf("workspaces = %v, want only scratchpad", file.Workspaces)
	}
	if _, ok := file.Workspaces["scratchpad"]; !ok {
		t.Errorf("no scratchpad workspace:\n%s", text)
	}
	resolved, _, err := config.Resolve(file, "demo", t.TempDir())
	if err != nil {
		t.Fatalf("the wizard's file does not resolve: %v\n%s", err, text)
	}
	agent := resolved.Agents["claude"]
	if len(agent.Workspaces) != 1 || agent.Workspaces[0].Name != "scratchpad" {
		t.Errorf("workspaces = %+v, want only scratchpad", agent.Workspaces)
	}
	if agent.Workdir != config.WorkspaceRoot+"/scratchpad" {
		t.Errorf("workdir = %q, want scratchpad", agent.Workdir)
	}
	if resolved.Hub != nil {
		t.Errorf("hub = %+v, want none", resolved.Hub)
	}
}

func TestWizardYAMLWritesTheHub(t *testing.T) {
	for _, hub := range []string{"http://localhost:8080", "http://hub:"} {
		answers := harnessAnswers("claude-code")
		answers.hubURL = hub
		file, err := config.Parse([]byte(wizardYAML(answers)))
		if err != nil {
			t.Fatalf("hub %q: %v", hub, err)
		}
		resolved, _, err := config.Resolve(file, "demo", t.TempDir())
		if err != nil {
			t.Fatalf("hub %q: %v", hub, err)
		}
		if resolved.Hub == nil || resolved.Hub.URL != hub {
			t.Errorf("hub = %+v, want %s", resolved.Hub, hub)
		}
	}
}

func TestWizardYAMLKeepsServicesWithFullAccess(t *testing.T) {
	for _, harness := range wizardHarnesses {
		t.Run(harness.name, func(t *testing.T) {
			answers := harnessAnswers(harness.name)
			answers.fullAccess = true
			answers.githubToken = "fake-github-token"
			answers.github = true
			if harness.needsKey {
				answers.apiKey = "fake-anthropic-key"
			}
			file, err := config.Parse([]byte(wizardYAML(answers)))
			if err != nil {
				t.Fatal(err)
			}
			resolved, warnings, err := config.Resolve(file, "demo", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if len(warnings) != 0 {
				t.Errorf("warnings = %v", warnings)
			}
			profile := resolved.Egress["default"]
			if !slices.Equal(profile.Allow, []string{"*"}) {
				t.Errorf("allow = %v, want [*]", profile.Allow)
			}
			if _, ok := profile.Services["github"]; !ok {
				t.Errorf("services = %v, want github", profile.Services)
			}
			if len(profile.Services) != 1 {
				t.Errorf("services = %v, want github alone: the account is a provider", profile.Services)
			}
			if agent := resolved.Agents[harness.agent]; len(resolved.Providers) != 1 || resolved.Providers[agent.Provider] == nil {
				t.Errorf("providers = %v, the agent's = %q", resolved.Providers, agent.Provider)
			}
		})
	}
}

func TestWizardYAMLKeepsTheHarnessSpecificHosts(t *testing.T) {
	opencode := harnessAnswers("opencode")
	opencode.apiKey = "fake-anthropic-key"
	text := wizardYAML(opencode)
	if !strings.Contains(text, "models.opencode.ai") {
		t.Errorf("OpenCode's model list is not allowed:\n%s", text)
	}
	pi := harnessAnswers("pi")
	pi.apiKey = "fake-anthropic-key"
	if strings.Contains(wizardYAML(pi), "platform.claude.com") {
		t.Error("pi needs no platform.claude.com: the anthropic service covers api.anthropic.com")
	}
}

func TestWizardYAMLAddsThePackageRegistryHosts(t *testing.T) {
	answers := harnessAnswers("claude-code")
	answers.registries = []int{0, 1, 2, 3, 4}
	allow := wizardAllow(answers)
	for _, host := range []string{"registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "proxy.golang.org", "sum.golang.org", "index.crates.io", "static.crates.io", "rubygems.org", "index.rubygems.org"} {
		if !slices.Contains(allow, host) {
			t.Errorf("allow = %v, missing %s", allow, host)
		}
	}
	none := harnessAnswers("claude-code")
	if slices.Contains(wizardAllow(none), "registry.npmjs.org") {
		t.Errorf("nothing selected, but allow = %v", wizardAllow(none))
	}
}

func TestWizardYAMLQuotesAnUnusualURL(t *testing.T) {
	for _, url := range []string{"https://h/o/r.git#frag", "https://h/o/r.git?a=b, c: d", "https://h/{x}.git"} {
		answers := harnessAnswers("claude-code")
		answers.repoURL = url
		file, err := config.Parse([]byte(wizardYAML(answers)))
		if err != nil || file.Workspaces["repo"].Git.URL != url {
			t.Errorf("%s: err = %v, url = %v", url, err, file.Workspaces["repo"].Git)
		}
	}
}

func TestWizardNeverOverwritesAnExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, config.FileName)
	if err := os.WriteFile(path, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	err := runWizard(dir, cmd)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "mine\n" {
		t.Errorf("the existing file was modified: %q", data)
	}
}

func TestWizardNeedsATerminal(t *testing.T) {
	dir := t.TempDir()
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	err := runWizard(dir, cmd)
	if err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, config.FileName)); err == nil {
		t.Error("a file was written without a terminal")
	}
}

func TestWriteWizardSecretsMakesTheSecretKeyInDotenv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(scaffoldSecretKey, "")
	if err := os.Unsetenv(scaffoldSecretKey); err != nil {
		t.Fatal(err)
	}
	result, err := writeWizardSecrets(dir, harnessAnswers("claude-code"))
	if err != nil {
		t.Fatal(err)
	}
	if !result.inDotenv {
		t.Errorf("result = %+v", result)
	}
	dotenv := filepath.Join(dir, stackDotenv())
	info, err := os.Stat(dotenv)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf(".env mode = %o, want 600", info.Mode().Perm())
	}
	lines := [][]string{}
	for _, line := range strings.Split(strings.TrimSpace(readFile(t, dotenv)), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, strings.SplitN(line, "=", 2))
		}
	}
	if len(lines) != 1 || lines[0][0] != scaffoldSecretKey || len(lines[0][1]) < 32 {
		t.Errorf(".env = %q", readFile(t, dotenv))
	}
}

func TestWriteWizardSecretsKeepsExistingDotenvAndKey(t *testing.T) {
	dir := t.TempDir()
	existingKey := "EGZO_PROJECT_SECRET_KEY=" + strings.Repeat("a", 64) + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("DATABASE_URL=postgres://localhost/shop\n"+existingKey), 0o644); err != nil {
		t.Fatal(err)
	}
	answers := harnessAnswers("opencode")
	answers.apiKey = "fake-anthropic-key"
	answers.githubToken = "fake-github-token"
	result, err := writeWizardSecrets(dir, answers)
	if err != nil {
		t.Fatal(err)
	}
	if !result.inDotenv {
		t.Errorf("result = %+v", result)
	}
	text := readFile(t, filepath.Join(dir, ".env"))
	if !strings.HasPrefix(text, "DATABASE_URL=postgres://localhost/shop\n"+existingKey) {
		t.Errorf("existing lines were changed:\n%s", text)
	}
	if !strings.Contains(text, "ANTHROPIC_API_KEY=fake-anthropic-key") || !strings.Contains(text, "GITHUB_TOKEN=fake-github-token") {
		t.Errorf("entered secrets are missing:\n%s", text)
	}
	if info, err := os.Stat(filepath.Join(dir, ".env")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf(".env mode = %v, %v, want 600", info, err)
	}
	for _, message := range result.messages {
		if strings.Contains(message, "fake-") {
			t.Errorf("a message contains a secret: %q", message)
		}
	}
}

func TestWriteWizardSecretsWritesNothingToATrackedDotenv(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("PUBLIC=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", ".env")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	answers := harnessAnswers("opencode")
	answers.apiKey = "fake-anthropic-key"
	answers.githubToken = "fake-github-token"
	result, err := writeWizardSecrets(dir, answers)
	if err != nil {
		t.Fatal(err)
	}
	if result.inDotenv {
		t.Errorf("result = %+v", result)
	}
	if got := readFile(t, filepath.Join(dir, ".env")); got != "PUBLIC=1\n" {
		t.Errorf(".env = %q", got)
	}
	joined := strings.Join(result.messages, "\n")
	if !strings.Contains(joined, "openssl rand -hex 32") || !strings.Contains(joined, "ANTHROPIC_API_KEY") || !strings.Contains(joined, "GITHUB_TOKEN") {
		t.Errorf("messages = %q", joined)
	}
	if strings.Contains(joined, "fake-") {
		t.Errorf("messages contain a secret: %q", joined)
	}
}

func TestWizardKeepsASecretKeyFromTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(scaffoldSecretKey, "a-key-from-the-environment")
	result, err := writeWizardSecrets(dir, harnessAnswers("claude-code"))
	if err != nil {
		t.Fatal(err)
	}
	if result.inDotenv {
		t.Errorf("result = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(dir, ".env")); err == nil {
		t.Error(".env was created when the key came from the environment")
	}
	if len(result.messages) == 0 || !strings.Contains(result.messages[0], "from your environment") {
		t.Errorf("messages = %q", result.messages)
	}
}

func TestNormalizeRepoURL(t *testing.T) {
	cases := map[string]string{
		"https://alice:ghp_secret@github.com/acme/app.git": "https://github.com/acme/app.git",
		"git@github.com:acme/shop.git":                     "https://github.com/acme/shop.git",
		"ssh://git@github.com/acme/shop.git":               "https://github.com/acme/shop.git",
		"ssh://git@gitlab.com:2222/a/b.git":                "https://gitlab.com/a/b.git",
		"http://x.com/a":                                   "http://x.com/a",
		"acme/shop":                                        "acme/shop",
	}
	for in, want := range cases {
		if got := normalizeRepoURL(in); got != want {
			t.Errorf("normalizeRepoURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAskRepositoryConvertsSSHAndAsksAgainForBadURLs(t *testing.T) {
	t.Run("asks again with the reason, then converts scp style", func(t *testing.T) {
		in, err := os.CreateTemp(t.TempDir(), "in")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.WriteString("acme/shop\ngit@github.com:acme/shop.git\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		got, err := askRepository(&terminalUI{in: in, out: &out}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if got != "https://github.com/acme/shop.git" {
			t.Errorf("repo = %q", got)
		}
		if strings.Count(out.String(), "Git repository?") != 2 || !strings.Contains(out.String(), "must be an https URL") {
			t.Errorf("output = %q", out.String())
		}
		if !strings.Contains(out.String(), "[enter for none]") {
			t.Errorf("no hint for an empty answer without an origin: %q", out.String())
		}
	})
	t.Run("without an origin, Enter means none", func(t *testing.T) {
		in, err := os.CreateTemp(t.TempDir(), "in")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.WriteString("\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		got, err := askRepository(&terminalUI{in: in, out: &out}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if got != "" {
			t.Errorf("repo = %q, want none", got)
		}
		if !strings.Contains(out.String(), "[enter for none]") {
			t.Errorf("output = %q", out.String())
		}
	})
	t.Run("with an origin, none skips it", func(t *testing.T) {
		dir := t.TempDir()
		gitInit(t, dir, "git@github.com:acme/app.git")
		in, err := os.CreateTemp(t.TempDir(), "in")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.WriteString("none\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		got, err := askRepository(&terminalUI{in: in, out: &out}, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got != "" {
			t.Errorf("repo = %q, want none", got)
		}
		if !strings.Contains(out.String(), "[https://github.com/acme/app.git]") {
			t.Errorf("origin default missing: %q", out.String())
		}
	})
}

func TestAskHubDefaultsSkipsAndAsksAgain(t *testing.T) {
	t.Run("Enter takes the default", func(t *testing.T) {
		in, err := os.CreateTemp(t.TempDir(), "in")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.WriteString("\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		got, err := askHub(&terminalUI{in: in, out: &out})
		if err != nil {
			t.Fatal(err)
		}
		if got != "http://localhost:8080" {
			t.Errorf("hub = %q", got)
		}
		if !strings.Contains(out.String(), `[http://localhost:8080, "none" for no hub]`) {
			t.Errorf("output = %q", out.String())
		}
	})
	t.Run("none skips it", func(t *testing.T) {
		in, err := os.CreateTemp(t.TempDir(), "in")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.WriteString("none\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		got, err := askHub(&terminalUI{in: in, out: &out})
		if err != nil {
			t.Fatal(err)
		}
		if got != "" {
			t.Errorf("hub = %q, want none", got)
		}
	})
	t.Run("asks again with the config reason", func(t *testing.T) {
		in, err := os.CreateTemp(t.TempDir(), "in")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.WriteString("hub.example.org\nhttp://hub.example.org/\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		got, err := askHub(&terminalUI{in: in, out: &out})
		if err != nil {
			t.Fatal(err)
		}
		if got != "http://hub.example.org" {
			t.Errorf("hub = %q", got)
		}
		if strings.Count(out.String(), "Hub address?") != 2 || !strings.Contains(out.String(), "not an address like https://hub.example.org") {
			t.Errorf("output = %q", out.String())
		}
	})
}

func TestWithoutCredentials(t *testing.T) {
	cases := map[string]string{
		"https://alice:ghp_secret@github.com/a/b.git": "https://github.com/a/b.git",
		"https://ghp_secret@github.com/a/b.git":       "https://github.com/a/b.git",
		"https://github.com/a/b.git":                  "https://github.com/a/b.git",
		"https://":                                    "",
	}
	for in, want := range cases {
		if got := withoutCredentials(in); got != want {
			t.Errorf("withoutCredentials(%q) = %q, want %q", in, got, want)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func stackDotenv() string { return ".env" }
