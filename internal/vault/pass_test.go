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

// stubPassStore puts a `pass` script on PATH. It logs "<args>\t<PASSWORD_STORE_DIR or unset>" and serves entries
// from files.
func stubPassStore(t *testing.T) (entries, log string) {
	t.Helper()
	dir := t.TempDir()
	entries = filepath.Join(dir, "entries")
	log = filepath.Join(dir, "log")
	if err := os.MkdirAll(entries, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\t%s\\n' \"$*\" \"${PASSWORD_STORE_DIR-unset}\" >> " + log + "\n" +
		"f=" + entries + "/$(printf %s \"$2\" | tr / _)\n" +
		"[ -f \"$f\" ] || { echo \"Error: $2 is not in the password store.\" >&2; echo second >&2; exit 1; }\ncat \"$f\"\n"
	if err := os.WriteFile(filepath.Join(dir, "pass"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return entries, log
}

func readPassSecret(t *testing.T, name string, whole bool) (string, error) {
	t.Helper()
	backend, ok := Lookup("pass")
	if !ok {
		t.Fatal("no pass backend")
	}
	return backend.Read(nil, name, t.TempDir(), whole)
}

func TestPassSecretIsTheFirstLineAndKeepsTheSlashes(t *testing.T) {
	entries, log := stubPassStore(t)
	putPass(t, entries, "company/project/test", "the-value\nnotes: other\n")
	t.Setenv("PASSWORD_STORE_DIR", "/some/store")
	got, err := readPassSecret(t, "company/project/test", false)
	if err != nil || got != "the-value" {
		t.Fatalf("got %q, %v", got, err)
	}
	logged, _ := os.ReadFile(log)
	if string(logged) != "show company/project/test\t/some/store\n" {
		t.Errorf("call = %q", logged)
	}
}

func TestPassWholeEntryKeepsItsNotesAndOneTrailingNewline(t *testing.T) {
	entries, _ := stubPassStore(t)
	putPass(t, entries, "key", "line-one\nline-two\n\n")
	got, err := readPassSecret(t, "key", true)
	if err != nil || got != "line-one\nline-two\n" {
		t.Errorf("whole = %q, %v", got, err)
	}
	putPass(t, entries, "empty", "\n\n")
	if _, err := readPassSecret(t, "empty", true); !errors.Is(err, ErrEmpty) {
		t.Errorf("whole empty: %v", err)
	}
}

func TestPassLeavesPasswordStoreDirUnsetWhenTheUserDidNotSetIt(t *testing.T) {
	entries, log := stubPassStore(t)
	putPass(t, entries, "t", "v\n")
	unsetenv(t, "PASSWORD_STORE_DIR")
	if _, err := readPassSecret(t, "t", false); err != nil {
		t.Fatal(err)
	}
	if logged, _ := os.ReadFile(log); !strings.HasSuffix(string(logged), "\tunset\n") {
		t.Errorf("call = %q", logged)
	}
}

func TestPassMissingEntryCarriesTheFirstStderrLine(t *testing.T) {
	stubPassStore(t)
	_, err := readPassSecret(t, "gone", false)
	var failure *Error
	if !errors.As(err, &failure) || failure.State != StateMissing || failure.Reason != "Error: gone is not in the password store." || !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	if strings.Contains(err.Error(), "second") {
		t.Errorf("the error carries pass's second stderr line: %v", err)
	}
}

func TestPassEmptyFirstLineIsEmpty(t *testing.T) {
	entries, _ := stubPassStore(t)
	putPass(t, entries, "e", "\nnote\n")
	if _, err := readPassSecret(t, "e", false); !errors.Is(err, ErrEmpty) {
		t.Errorf("err = %v", err)
	}
}

func TestPassDirectoryIsNotASecret(t *testing.T) {
	entries, _ := stubPassStore(t)
	putPass(t, entries, "company", "company\n├── project\n│   └── test\n└── other\n")
	_, err := readPassSecret(t, "company", false)
	if !errors.Is(err, ErrNotASecret) || !strings.Contains(err.Error(), "company is a directory in the password store, not a secret") {
		t.Errorf("err = %v", err)
	}
	// A note that merely looks like a tree on its first line is still a secret.
	putPass(t, entries, "ok", "├── value\n")
	if got, err := readPassSecret(t, "ok", false); err != nil || got != "├── value" {
		t.Errorf("got %q, %v", got, err)
	}
}
