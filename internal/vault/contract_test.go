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

// contractNames are the secret names a backend contract fixture makes available. Backends with name restrictions
// choose their own names; all of them include a set, a multiline value, an empty value, a missing name and an
// unreadable one.
type contractNames struct {
	Scalar, Multiline, Empty, Missing, Unreadable string
}

// contractFixture is one backend set up for the shared contract. put stores a value; unreadable makes reads of
// names.Unreadable fail with an unreadable error; global, when non-nil, makes every read fail in a way that affects
// the whole vault (missing CLI, locked session, ...).
type contractFixture struct {
	backend    string
	settings   Settings
	dir        string
	names      contractNames
	put        func(t *testing.T, name, value string)
	unreadable func(t *testing.T)
	global     func(t *testing.T)
}

func (f *contractFixture) read(t *testing.T, name string, whole bool) (string, error) {
	t.Helper()
	backend, ok := Lookup(f.backend)
	if !ok {
		t.Fatalf("backend %q is not registered", f.backend)
	}
	return backend.Read(f.settings, name, f.dir, whole)
}

func (f *contractFixture) check(t *testing.T, names ...string) []CheckResult {
	t.Helper()
	secrets := make([]CheckSecret, len(names))
	for i, name := range names {
		secrets[i] = CheckSecret{Ref: "main/" + name, Vault: "main", Name: name, Backend: f.backend, Settings: f.settings}
	}
	return Check(CheckOptions{Secrets: secrets, Dir: f.dir})
}

// runBackendContract is the contract every backend runs with a fake CLI or a pure parser/OS fixture. It covers the
// stable states and the basic read behavior, including that no error carries a value.
func runBackendContract(t *testing.T, newFixture func(*testing.T) *contractFixture) {
	t.Helper()

	t.Run("a scalar value is set", func(t *testing.T) {
		f := newFixture(t)
		const value = "contract-secret-value"
		f.put(t, f.names.Scalar, value)
		if got, err := f.read(t, f.names.Scalar, false); err != nil || got != value {
			t.Fatalf("read = %q, %v", got, err)
		}
		results := f.check(t, f.names.Scalar)
		if len(results) != 1 || results[0].Status.State != StateSet || results[0].Status.Global || results[0].Status.Reason != "" {
			t.Fatalf("check = %+v", results)
		}
	})

	t.Run("a multiline value is read whole for text", func(t *testing.T) {
		f := newFixture(t)
		f.put(t, f.names.Multiline, "line-one\nline-two")
		got, err := f.read(t, f.names.Multiline, true)
		if err != nil || strings.TrimRight(got, "\r\n") != "line-one\nline-two" {
			t.Fatalf("read whole = %q, %v", got, err)
		}
		if results := f.check(t, f.names.Multiline); len(results) != 1 || results[0].Status.State != StateSet {
			t.Fatalf("check = %+v", results)
		}
	})

	t.Run("an empty value is empty", func(t *testing.T) {
		f := newFixture(t)
		f.put(t, f.names.Empty, "")
		results := f.check(t, f.names.Empty)
		if len(results) != 1 || results[0].Status.State != StateEmpty || results[0].Status.Global {
			t.Fatalf("check = %+v", results)
		}
		if _, err := f.read(t, f.names.Empty, false); !errors.Is(err, ErrEmpty) {
			t.Fatalf("read error = %v, want empty", err)
		}
	})

	t.Run("a missing secret is missing", func(t *testing.T) {
		f := newFixture(t)
		f.put(t, f.names.Scalar, "a-value")
		results := f.check(t, f.names.Missing)
		if len(results) != 1 || results[0].Status.State != StateMissing || results[0].Status.Global {
			t.Fatalf("check = %+v", results)
		}
		if _, err := f.read(t, f.names.Missing, false); err == nil || statusFromError(err).State != StateMissing {
			t.Fatalf("read error = %v", err)
		}
	})

	t.Run("an unreadable secret is unreadable with a safe reason", func(t *testing.T) {
		f := newFixture(t)
		f.unreadable(t)
		results := f.check(t, f.names.Unreadable)
		if len(results) != 1 || results[0].Status.State != StateUnreadable || results[0].Status.Reason == "" || results[0].Status.Global {
			t.Fatalf("check = %+v", results)
		}
	})

	t.Run("a global failure affects the vault", func(t *testing.T) {
		f := newFixture(t)
		if f.global == nil {
			t.Skip("this backend has no separate global failure state")
		}
		f.put(t, f.names.Scalar, "a-value")
		f.global(t)
		results := f.check(t, f.names.Scalar)
		if len(results) != 1 || results[0].Status.State != StateUnreadable || !results[0].Status.Global || results[0].Status.Reason == "" {
			t.Fatalf("check = %+v", results)
		}
	})

	t.Run("no error carries a secret value", func(t *testing.T) {
		f := newFixture(t)
		const marker = "contract-value-must-not-leak"
		f.put(t, f.names.Scalar, marker)
		f.unreadable(t)
		results := f.check(t, f.names.Unreadable, f.names.Missing)
		for _, result := range results {
			if strings.Contains(result.Status.Reason, marker) {
				t.Errorf("status leaks the value: %+v", result)
			}
		}
		for _, name := range []string{f.names.Unreadable, f.names.Missing} {
			if _, err := f.read(t, name, false); err != nil && strings.Contains(err.Error(), marker) {
				t.Errorf("error leaks the value: %v", err)
			}
		}
	})
}

func envContractFixture(t *testing.T) *contractFixture {
	t.Helper()
	names := contractNames{
		Scalar:     "EGZO_CONTRACT_SCALAR",
		Multiline:  "EGZO_CONTRACT_MULTILINE",
		Empty:      "EGZO_CONTRACT_EMPTY",
		Missing:    "EGZO_CONTRACT_MISSING",
		Unreadable: "EGZO_CONTRACT_UNREADABLE",
	}
	for _, name := range []string{names.Scalar, names.Multiline, names.Empty, names.Missing, names.Unreadable} {
		hideEnv(t, name)
	}
	dir := t.TempDir()
	return &contractFixture{
		backend: EnvBackend,
		dir:     dir,
		names:   names,
		put: func(t *testing.T, name, value string) {
			t.Helper()
			if value == "" {
				hideEnv(t, name)
				appendFile(t, filepath.Join(dir, DotenvFile), name+"=\n")
				return
			}
			t.Setenv(name, value)
		},
		unreadable: func(t *testing.T) {
			t.Helper()
			hideEnv(t, names.Unreadable)
			if err := os.WriteFile(filepath.Join(dir, DotenvFile), []byte(names.Unreadable+"=\"unterminated-secret-value\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
}

func passContractFixture(t *testing.T) *contractFixture {
	t.Helper()
	dir := t.TempDir()
	entries := filepath.Join(dir, "entries")
	if err := os.MkdirAll(entries, 0o755); err != nil {
		t.Fatal(err)
	}
	names := contractNames{
		Scalar:     "company/project/scalar",
		Multiline:  "company/project/multiline",
		Empty:      "company/empty",
		Missing:    "company/missing",
		Unreadable: "__unreadable__",
	}
	script := "#!/bin/sh\n" +
		"name=$2\n" +
		"if [ \"$name\" = '" + names.Unreadable + "' ]; then echo 'gpg: decryption failed' >&2; exit 1; fi\n" +
		"f=" + entries + "/$(printf %s \"$name\" | tr / _)\n" +
		"[ -f \"$f\" ] || { echo \"Error: $name is not in the password store.\" >&2; exit 1; }\n" +
		"cat \"$f\"\n"
	if err := os.WriteFile(filepath.Join(dir, "pass"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	emptyPath := t.TempDir()
	return &contractFixture{
		backend: "pass",
		dir:     dir,
		names:   names,
		put: func(t *testing.T, name, value string) {
			t.Helper()
			path := filepath.Join(entries, strings.ReplaceAll(name, "/", "_"))
			if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		unreadable: func(t *testing.T) { t.Helper() },
		global:     func(t *testing.T) { t.Setenv("PATH", emptyPath) },
	}
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEnvBackendContract(t *testing.T)  { runBackendContract(t, envContractFixture) }
func TestPassBackendContract(t *testing.T) { runBackendContract(t, passContractFixture) }
