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

func unsetenv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	os.Unsetenv(name)
}

func writeDotenv(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DotenvFile), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readEnv(t *testing.T, name, dir string, whole bool) (string, error) {
	t.Helper()
	backend, ok := Lookup(EnvBackend)
	if !ok {
		t.Fatal("no env backend")
	}
	return backend.Read(nil, name, dir, whole)
}

func TestEnvSecret(t *testing.T) {
	unsetenv(t, "EGZO_STACK_SECRET")
	if _, err := readEnv(t, "EGZO_STACK_SECRET", "", false); err == nil || !strings.Contains(err.Error(), "is not set") {
		t.Errorf("empty: %v", err)
	}
	t.Setenv("EGZO_STACK_SECRET", "v")
	if got, err := readEnv(t, "EGZO_STACK_SECRET", "", false); err != nil || got != "v" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestEnvSecretFromDotenvWhenTheEnvironmentDoesNotHaveIt(t *testing.T) {
	unsetenv(t, "EGZO_STACK_SECRET")
	dir := writeDotenv(t, "EGZO_STACK_SECRET=from-file\n")
	if got, err := readEnv(t, "EGZO_STACK_SECRET", dir, false); err != nil || got != "from-file" {
		t.Errorf("got %q, %v", got, err)
	}
	if !FromDotenv(EnvBackend, "EGZO_STACK_SECRET", dir) {
		t.Error("FromDotenv = false")
	}
}

func TestEnvSecretTheEnvironmentWinsOverDotenvEvenEmpty(t *testing.T) {
	dir := writeDotenv(t, "EGZO_STACK_SECRET=from-file\n")
	t.Setenv("EGZO_STACK_SECRET", "from-shell")
	if got, err := readEnv(t, "EGZO_STACK_SECRET", dir, false); err != nil || got != "from-shell" {
		t.Errorf("got %q, %v", got, err)
	}
	if FromDotenv(EnvBackend, "EGZO_STACK_SECRET", dir) {
		t.Error("FromDotenv = true")
	}
	t.Setenv("EGZO_STACK_SECRET", "")
	_, err := readEnv(t, "EGZO_STACK_SECRET", dir, false)
	if err == nil || !strings.Contains(err.Error(), "hides the one in .env") {
		t.Errorf("empty: %v", err)
	}
}

func TestEnvSecretEmptyInDotenvIsEmpty(t *testing.T) {
	unsetenv(t, "EGZO_STACK_SECRET")
	_, err := readEnv(t, "EGZO_STACK_SECRET", writeDotenv(t, "EGZO_STACK_SECRET=\n"), false)
	if !errors.Is(err, ErrEmpty) {
		t.Errorf("err = %v", err)
	}
}

func TestDotenvErrorsNeverHoldAValue(t *testing.T) {
	unsetenv(t, "EGZO_STACK_SECRET")
	unsetenv(t, "EGZO_STACK_UNSET")
	cases := map[string]string{
		"bad name":     "OK=1\nBAD@NAME=the-value\n",
		"key space":    "MY KEY=the-value\n",
		"unterminated": "EGZO_STACK_SECRET=\"the-value\n",
		"template":     "EGZO_STACK_SECRET=the-value${\n",
		"required":     "EGZO_STACK_SECRET=${EGZO_STACK_UNSET:?the-value}\n",
	}
	for name, content := range cases {
		_, err := readEnv(t, "EGZO_STACK_SECRET", writeDotenv(t, content), false)
		var problem *DotenvError
		if !errors.As(err, &problem) || strings.Contains(err.Error(), "the-value") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestNoDotenvOrADirectoryIsNoVariable(t *testing.T) {
	unsetenv(t, "EGZO_STACK_SECRET")
	dir := t.TempDir()
	for _, prepare := range []func(){func() {}, func() { os.Mkdir(filepath.Join(dir, DotenvFile), 0o755) }} {
		prepare()
		_, err := readEnv(t, "EGZO_STACK_SECRET", dir, false)
		if err == nil || !strings.Contains(err.Error(), "is not set") {
			t.Errorf("err = %v", err)
		}
	}
}
