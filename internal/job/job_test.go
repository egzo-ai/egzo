// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package job

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/egzo-ai/egzo/internal/proxy"
)

func TestWriteSecretsPutsEachReferenceInItsFileWithTheModeTheJobNeeds(t *testing.T) {
	dir := t.TempDir()
	secrets := map[string]string{
		"env/DEPLOY_KEY":   "-----BEGIN KEY-----\nsecret\n-----END KEY-----",
		"main/db/password": "p@ss word",
	}
	if err := WriteSecrets(dir, secrets); err != nil {
		t.Fatal(err)
	}
	for ref, value := range secrets {
		file := filepath.Join(append([]string{dir}, strings.Split(ref, "/")...)...)
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if string(got) != value {
			t.Errorf("%s = %q, want %q", ref, got, value)
		}
		if info, _ := os.Stat(file); info.Mode().Perm() != 0o400 {
			t.Errorf("%s has mode %v, want 0400", ref, info.Mode().Perm())
		}
	}
	if info, _ := os.Stat(filepath.Join(dir, "env")); info.Mode().Perm() != 0o700 {
		t.Errorf("the directory has mode %v, want 0700", info.Mode().Perm())
	}
}

func TestWriteSecretsRefusesAReferenceThatWouldClimbOut(t *testing.T) {
	dir := t.TempDir()
	for _, ref := range []string{"../x", "env/../x", "env", "/env/x", "env//x", "env\\x/y"} {
		if err := WriteSecrets(dir, map[string]string{ref: "v"}); err == nil {
			t.Errorf("%q was written", ref)
		}
	}
}

func TestCommandPathStaysInsideTheBundle(t *testing.T) {
	if got, err := CommandPath("/job", "./deploy.sh"); err != nil || got != "/job/deploy.sh" {
		t.Errorf("CommandPath = %q, %v", got, err)
	}
	for _, file := range []string{"/bin/sh", "../x", "sub/../../x"} {
		if _, err := CommandPath("/job", file); err == nil {
			t.Errorf("%q was accepted", file)
		}
	}
}

func TestFetchAsksTheProxyWithTheJobCredentialAndTheRequestHash(t *testing.T) {
	var seen *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		if r.URL.Path != secretsPath || r.Method != http.MethodPost {
			http.Error(w, "wrong request", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"job": "01JOB", "template": "prod-deploy",
			"secrets": map[string]string{"env/DEPLOY_KEY": "a-deploy-key"}})
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	t.Setenv("HTTPS_PROXY", "http://01JOB:tok@"+host)
	secrets, err := fetch("hash")
	if err != nil {
		t.Fatal(err)
	}
	if secrets["env/DEPLOY_KEY"] != "a-deploy-key" || len(secrets) != 1 {
		t.Errorf("secrets = %v", secrets)
	}
	if got := seen.Header.Get(requestHeader); got != "hash" {
		t.Errorf("the request header = %q", got)
	}
	if got := seen.Header.Get("Proxy-Authorization"); got != "Basic "+base64.StdEncoding.EncodeToString([]byte("01JOB:tok")) {
		t.Errorf("the credential = %q", got)
	}
}

func TestFetchReportsARefusalWithoutTheSecrets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "the secrets of this job were already fetched", http.StatusForbidden)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	t.Setenv("HTTPS_PROXY", "http://01JOB:tok@"+host)
	if _, err := fetch("hash"); err == nil || !strings.Contains(err.Error(), "already fetched") {
		t.Errorf("fetch = %v", err)
	}
}

func TestSetupJobSSHWritesTheIdentityTheProxyBindsAndTheConfigForItsServers(t *testing.T) {
	home := t.TempDir()
	token := "the-job-token"
	if err := setupJobSSH(home, token, []string{"prod", "db", "prod"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".ssh")
	config, err := os.ReadFile(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(config)
	if strings.Count(text, "\nHost prod\n") != 1 || !strings.Contains(text, "\nHost db\n") {
		t.Fatalf("config:\n%s", text)
	}
	for _, line := range []string{"HostName proxy", "Port 2222", "User prod", "IdentityFile ~/.ssh/egzo_ed25519",
		"GlobalKnownHostsFile /etc/egzo/ca/ssh_known_hosts", "StrictHostKeyChecking yes", "ForwardAgent no", "ForwardX11 no"} {
		if !strings.Contains(text, "    "+line+"\n") {
			t.Errorf("missing %q in:\n%s", line, text)
		}
	}
	private, err := os.ReadFile(filepath.Join(dir, proxy.IdentityFile))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	bound, _ := proxy.IdentityPublicKey(token)
	if got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))); got != bound {
		t.Fatalf("the job signs in with %q, the proxy binds %q", got, bound)
	}
	for name, want := range map[string]os.FileMode{proxy.IdentityFile: 0o600, "config": 0o600} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", name, info.Mode().Perm(), want)
		}
	}
}

func TestSetupJobSSHDoesNothingWhenTheProfileHasNoSSHServers(t *testing.T) {
	home := t.TempDir()
	if err := setupJobSSH(home, "token", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh")); err == nil {
		t.Fatal("wrote ssh files for a profile with no ssh servers")
	}
}

func TestSetupJobSSHRefusesAServerNameThatIsNotAPlainName(t *testing.T) {
	home := t.TempDir()
	for _, server := range []string{"Prod", "prod server", "-oProxyCommand=x", "root", "a\nHost b"} {
		if err := setupJobSSH(home, "token", []string{server}); err == nil {
			t.Errorf("%q was accepted as a server name", server)
		}
	}
}

func TestSSHServersSplitsTheNamesTheProxyGaveTheJob(t *testing.T) {
	if got := sshServers("prod, db, ,staging"); len(got) != 3 || got[0] != "prod" || got[1] != "db" || got[2] != "staging" {
		t.Fatalf("sshServers = %v", got)
	}
	if got := sshServers(""); len(got) != 0 {
		t.Fatalf("sshServers(empty) = %v", got)
	}
}
