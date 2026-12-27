//go:build vaults

// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vault

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRealBackends runs the real-backend integration suite (`make test-vaults`). Each backend is enabled with its own
// environment flag. A disabled backend skips; an enabled backend with missing prerequisites fails clearly. The tests
// never print a secret value.
func TestRealBackends(t *testing.T) {
	t.Run("pass", func(t *testing.T) {
		if os.Getenv("EGZO_VAULT_PASS") == "" {
			t.Skip("disabled: set EGZO_VAULT_PASS=1 to run the real pass fixture")
		}
		runRealPass(t)
	})
}

func requireTool(t *testing.T, flag, tool string) string {
	t.Helper()
	path, err := exec.LookPath(tool)
	if err != nil {
		t.Fatalf("%s=1 requires %s on PATH: %v", flag, tool, err)
	}
	return path
}

func runTool(t *testing.T, stdin string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s failed: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(stdout))
}

func runRealPass(t *testing.T) {
	t.Helper()
	const flag = "EGZO_VAULT_PASS"
	requireTool(t, flag, "pass")
	requireTool(t, flag, "gpg")
	requireTool(t, flag, "gpgconf")
	config, err := exec.LookPath("gpgconf")
	if err != nil {
		t.Fatalf("%s=1 requires gpgconf on PATH: %v", flag, err)
	}
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	gnupg := filepath.Join(dir, "gnupg")
	if err := os.Mkdir(gnupg, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PASSWORD_STORE_DIR", store)
	t.Setenv("GNUPGHOME", gnupg)
	t.Cleanup(func() { _ = exec.Command(config, "--kill", "gpg-agent").Run() })

	runTool(t, "", "gpg", "--batch", "--pinentry-mode", "loopback", "--passphrase", "",
		"--quick-generate-key", "egzo vault test <vault-test@egzo.invalid>", "default", "default", "never")
	listing := runTool(t, "", "gpg", "--batch", "--with-colons", "--list-secret-keys", "--fingerprint")
	fingerprint := ""
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Split(line, ":")
		if len(fields) > 9 && fields[0] == "fpr" {
			fingerprint = fields[9]
			break
		}
	}
	if fingerprint == "" {
		t.Fatalf("%s=1 could not create a throwaway gpg key in %s", flag, gnupg)
	}
	runTool(t, "", "pass", "init", fingerprint)
	runTool(t, "real-pass-first-line\nnotes for the entry\n", "pass", "insert", "-m", "company/project/scalar")
	runTool(t, "line-one\nline-two\n", "pass", "insert", "-m", "company/multiline")
	runTool(t, "\n", "pass", "insert", "-m", "company/empty")

	results := Check(CheckOptions{
		Vaults: []CheckVault{{Name: "main", Backend: "pass"}},
		Secrets: []CheckSecret{
			{Ref: "main/company/project/scalar", Vault: "main", Name: "company/project/scalar"},
			{Ref: "main/company/multiline", Vault: "main", Name: "company/multiline"},
			{Ref: "main/company/empty", Vault: "main", Name: "company/empty"},
			{Ref: "main/company/missing", Vault: "main", Name: "company/missing"},
		},
	})
	want := []string{StateSet, StateSet, StateEmpty, StateMissing}
	if len(results) != len(want) {
		t.Fatalf("results = %+v", results)
	}
	for i, result := range results {
		if result.Status.State != want[i] {
			t.Errorf("%s: state = %q, want %q", result.Ref, result.Status.State, want[i])
		}
	}

	backend, _ := Lookup("pass")
	first, err := backend.Read(nil, "company/project/scalar", dir, false)
	if err != nil || first != "real-pass-first-line" {
		t.Errorf("first line read failed: %v", err)
	}
	whole, err := backend.Read(nil, "company/project/scalar", dir, true)
	if err != nil || whole != "real-pass-first-line\nnotes for the entry\n" {
		t.Errorf("whole entry read failed: %v", err)
	}
	multiline, err := backend.Read(nil, "company/multiline", dir, true)
	if err != nil || multiline != "line-one\nline-two\n" {
		t.Errorf("multiline read failed: %v", err)
	}
	if _, err := backend.Read(nil, "company/missing", dir, false); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing entry error = %v", err)
	}
	for _, result := range results {
		if strings.Contains(result.Status.Reason, "real-pass-first-line") {
			t.Errorf("%s leaks a secret value in its reason", result.Ref)
		}
	}
}
