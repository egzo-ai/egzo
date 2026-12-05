// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRig is a control sidecar that serves the base clone of a workspace "repo" in clone mode: coder's template lists it, reviewer's
// does too, and outsider's does not.
type gitRig struct {
	*rig
	root   string
	server *httptest.Server
}

func newGitRig(t *testing.T) *gitRig {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	r := newRig(t)
	r.register("outsider")
	clone := map[string]any{"repo": map[string]any{"Git": map[string]any{"URL": "https://example.com/r.git", "Layout": "clone"}}}
	worktree := map[string]any{"repo": map[string]any{"Git": map[string]any{"URL": "https://example.com/r.git", "Layout": "worktree"}}}
	data, _ := json.Marshal(map[string]any{"Templates": map[string]any{
		"coder": map[string]any{"Workspaces": clone}, "reviewer": map[string]any{"Workspaces": clone},
		"outsider": map[string]any{"Workspaces": worktree},
	}})
	if err := os.WriteFile(filepath.Join(r.srv.dir, "templates.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := r.put("/v1/identities", `{"coder":{"template":"coder"},"reviewer":{"template":"reviewer"},"outsider":{"template":"outsider"}}`); code != http.StatusNoContent {
		t.Fatal(code)
	}
	root := t.TempDir()
	base := filepath.Join(root, "repo")
	run(t, root, "git", "init", "-q", "-b", "main", base)
	run(t, base, "git", "commit", "-q", "--allow-empty", "-m", "first")
	run(t, base, "git", "branch", "egzo/coder")
	run(t, base, "git", "branch", "egzo/reviewer")
	g := &gitRig{rig: r, root: root}
	g.server = httptest.NewServer((&agentAPI{server: r.srv, gitRoot: root}).handler())
	t.Cleanup(g.server.Close)
	return g
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitCommand(dir, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@b.c", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@b.c")
	return cmd
}

// url is the workspace's URL with an agent's credentials in it.
func (g *gitRig) url(agent string) string {
	u, _ := url.Parse(g.server.URL + "/git/repo")
	u.User = url.UserPassword(agent, g.token(agent))
	return u.String()
}

func TestAnAgentClonesTheBaseAndPushesOnlyItsOwnBranch(t *testing.T) {
	g := newGitRig(t)
	work := filepath.Join(t.TempDir(), "coder")
	run(t, "", "git", "clone", "-q", "--branch", "egzo/coder", g.url("coder"), work)
	run(t, work, "git", "commit", "-q", "--allow-empty", "-m", "mine")
	run(t, work, "git", "push", "-q", "origin", "egzo/coder")
	base := filepath.Join(g.root, "repo")
	if got := run(t, base, "git", "log", "-1", "--format=%s", "egzo/coder"); got != "mine" {
		t.Errorf("the push did not reach the base: %q", got)
	}

	for _, refspec := range []string{"egzo/coder:main", "egzo/coder:egzo/reviewer", "egzo/coder:refs/tags/v1", ":egzo/coder"} {
		out, err := gitCommand(work, "git", "push", "origin", refspec).CombinedOutput()
		if err == nil {
			t.Errorf("push %s was taken", refspec)
		}
		if !strings.Contains(string(out), "egzo/coder") {
			t.Errorf("push %s: the refusal does not say which branch is the agent's:\n%s", refspec, out)
		}
	}
	if got := run(t, base, "git", "log", "-1", "--format=%s", "main"); got != "first" {
		t.Errorf("a refused push changed main: %q", got)
	}
	if out, _ := gitCommand(base, "git", "tag").CombinedOutput(); len(out) != 0 {
		t.Errorf("a refused push made a tag: %s", out)
	}

	// another agent of the workspace reads coder's work by fetching its branch
	other := filepath.Join(t.TempDir(), "reviewer")
	run(t, "", "git", "clone", "-q", "--branch", "egzo/reviewer", g.url("reviewer"), other)
	run(t, other, "git", "fetch", "-q", "origin", "egzo/coder")
	if got := run(t, other, "git", "log", "-1", "--format=%s", "FETCH_HEAD"); got != "mine" {
		t.Errorf("reviewer did not read coder's branch: %q", got)
	}
}

func TestOnlyTheAgentsOfAWorkspaceInCloneModeReachItsBase(t *testing.T) {
	g := newGitRig(t)
	get := func(agent, token, path string) int {
		request, _ := http.NewRequest("GET", g.server.URL+path, nil)
		request.SetBasicAuth(agent, token)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	refs := "/git/repo/info/refs?service=git-upload-pack"
	if code := get("coder", g.token("coder"), refs); code != http.StatusOK {
		t.Errorf("coder: %d", code)
	}
	if code := get("coder", "wrong", refs); code != http.StatusUnauthorized {
		t.Errorf("a wrong token: %d", code)
	}
	if code := get("outsider", g.token("outsider"), refs); code != http.StatusNotFound {
		t.Errorf("an agent whose template has the workspace as a worktree: %d", code)
	}
	if code := get("coder", g.token("coder"), "/git/other/info/refs?service=git-upload-pack"); code != http.StatusNotFound {
		t.Errorf("a workspace the template does not list: %d", code)
	}
	if code := get("coder", g.token("coder"), "/git/repo/info/refs"); code != http.StatusForbidden {
		t.Errorf("git's dumb protocol: %d", code)
	}
}
