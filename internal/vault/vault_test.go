// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hideEnv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	os.Unsetenv(name)
}

func TestCheckReportsStableStatesWithoutValues(t *testing.T) {
	hideEnv(t, "EGZO_VAULT_SET")
	hideEnv(t, "EGZO_VAULT_EMPTY")
	hideEnv(t, "EGZO_VAULT_MISSING")
	t.Setenv("EGZO_VAULT_SET", "the-secret-value")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DotenvFile), []byte("EGZO_VAULT_EMPTY=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	results := Check(CheckOptions{
		Vaults: []CheckVault{{Name: "env", Backend: EnvBackend}},
		Secrets: []CheckSecret{
			{Ref: "env/EGZO_VAULT_SET", Vault: "env", Name: "EGZO_VAULT_SET"},
			{Ref: "env/EGZO_VAULT_EMPTY", Vault: "env", Name: "EGZO_VAULT_EMPTY"},
			{Ref: "env/EGZO_VAULT_MISSING", Vault: "env", Name: "EGZO_VAULT_MISSING"},
		},
		Dir: dir,
	})
	want := []string{StateSet, StateEmpty, StateMissing}
	if len(results) != len(want) {
		t.Fatalf("results = %+v", results)
	}
	for i, result := range results {
		if result.Status.State != want[i] || result.Status.Global {
			t.Errorf("%s: %+v, want %s", result.Ref, result.Status, want[i])
		}
		if strings.Contains(result.Status.Reason, "the-secret-value") {
			t.Errorf("%s leaked the value: %q", result.Ref, result.Status.Reason)
		}
	}
}

func TestCheckAProjectSecretKeyTooShortIsUnreadable(t *testing.T) {
	t.Setenv("EGZO_VAULT_KEY", "short")
	results := Check(CheckOptions{
		Secrets:     []CheckSecret{{Ref: "env/EGZO_VAULT_KEY", Vault: "env", Name: "EGZO_VAULT_KEY", Backend: EnvBackend, SecretKey: true}},
		Dir:         t.TempDir(),
		MinKeyBytes: 32,
	})
	if len(results) != 1 || results[0].Status.State != StateUnreadable || !strings.Contains(results[0].Status.Reason, "5 bytes") || !strings.Contains(results[0].Status.Reason, "32 bytes") {
		t.Errorf("results = %+v", results)
	}
}

func TestCheckReportsADotenvProblemAsUnreadableWithoutItsValue(t *testing.T) {
	hideEnv(t, "EGZO_VAULT_TOKEN")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DotenvFile), []byte("BAD@NAME=the-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	results := Check(CheckOptions{Secrets: []CheckSecret{{Vault: "env", Name: "EGZO_VAULT_TOKEN", Backend: EnvBackend}}, Dir: dir})
	if len(results) != 1 || results[0].Status.State != StateUnreadable || !strings.Contains(results[0].Status.Reason, "line 1") || strings.Contains(results[0].Status.Reason, "the-secret-value") {
		t.Errorf("results = %+v", results)
	}
}

func putPass(t *testing.T, entries, name, content string) {
	t.Helper()
	path := filepath.Join(entries, strings.ReplaceAll(name, "/", "_"))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPassBackendReadsAndClassifies(t *testing.T) {
	dir := t.TempDir()
	entries := filepath.Join(dir, "entries")
	log := filepath.Join(dir, "log")
	if err := os.MkdirAll(entries, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\t%s\\n' \"$*\" \"${PASSWORD_STORE_DIR-unset}\" >> " + log + "\n" +
		"name=$2\n" +
		"if [ \"$name\" = error ]; then echo 'gpg: decryption failed' >&2; exit 1; fi\n" +
		"f=" + entries + "/$(printf %s \"$name\" | tr / _)\n" +
		"[ -f \"$f\" ] || { echo \"Error: $name is not in the password store.\" >&2; exit 1; }\n" +
		"cat \"$f\"\n"
	if err := os.WriteFile(filepath.Join(dir, "pass"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PASSWORD_STORE_DIR", "/some/store")
	putPass(t, entries, "company/test", "the-value\nnotes\n")
	putPass(t, entries, "empty", "\n")
	putPass(t, entries, "tree", "tree\n├── child\n")

	results := Check(CheckOptions{Secrets: []CheckSecret{
		{Ref: "main/company/test", Vault: "main", Name: "company/test", Backend: "pass"},
		{Ref: "main/empty", Vault: "main", Name: "empty", Backend: "pass"},
		{Ref: "main/gone", Vault: "main", Name: "gone", Backend: "pass"},
		{Ref: "main/error", Vault: "main", Name: "error", Backend: "pass"},
		{Ref: "main/tree", Vault: "main", Name: "tree", Backend: "pass"},
	}})
	wantStates := []string{StateSet, StateEmpty, StateMissing, StateUnreadable, StateMissing}
	for i, result := range results {
		if result.Status.State != wantStates[i] {
			t.Errorf("%s: %+v, want %s", result.Ref, result.Status, wantStates[i])
		}
	}
	if !strings.Contains(results[2].Status.Reason, "is not in the password store") || !strings.Contains(results[3].Status.Reason, "decryption failed") {
		t.Errorf("reasons = %+v", results)
	}
	if logged, _ := os.ReadFile(log); !strings.Contains(string(logged), "\t/some/store") {
		t.Errorf("pass did not see the user's environment: %q", logged)
	}

	whole, err := LookupRead("pass", nil, "company/test", "", true)
	if err != nil || whole != "the-value\nnotes\n" {
		t.Errorf("whole = %q, %v", whole, err)
	}
}

func LookupRead(backend string, settings Settings, name, dir string, whole bool) (string, error) {
	implementation, ok := Lookup(backend)
	if !ok {
		return "", errors.New("no backend")
	}
	return implementation.Read(settings, name, dir, whole)
}

func TestPassNotOnPathIsAGlobalUnreadable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	results := Check(CheckOptions{Secrets: []CheckSecret{{Ref: "main/t", Vault: "main", Name: "t", Backend: "pass"}}})
	if len(results) != 1 || results[0].Status.State != StateUnreadable || !results[0].Status.Global || !strings.Contains(results[0].Status.Reason, "pass") {
		t.Errorf("results = %+v", results)
	}
}

func TestBackendOptionAndNameValidation(t *testing.T) {
	pass, _ := Lookup("pass")
	if pass == nil {
		t.Fatal("no pass backend")
	}
	if _, problem := pass.ValidateOptions(map[string]string{"store": "/x"}); !strings.Contains(problem, `unknown option "store"`) {
		t.Errorf("pass options problem = %q", problem)
	}
	env, _ := Lookup(EnvBackend)
	if env == nil {
		t.Fatal("env backend missing")
	}
	if _, problem := env.ValidateOptions(map[string]string{"x": "y"}); problem == "" {
		t.Fatal("env backend accepted an option")
	}
	if reason := env.SecretNameProblem("MY-TOKEN"); !strings.Contains(reason, "environment variable name") {
		t.Errorf("env name problem = %q", reason)
	}
	if reason := pass.SecretNameProblem("../outside"); reason == "" {
		t.Error("pass accepted a path traversal name")
	}
	if name, got := env.SecretKeyExample(nil, "shop"); name != "EGZO_PROJECT_SECRET_KEY" || got != "export EGZO_PROJECT_SECRET_KEY=$(openssl rand -hex 32)" {
		t.Errorf("env key example = %q, %q", name, got)
	}
	if name, got := pass.SecretKeyExample(nil, "shop"); name != "egzo/shop-key" || got != "openssl rand -hex 32 | pass insert --multiline egzo/shop-key" {
		t.Errorf("pass key example = %q, %q", name, got)
	}
}
