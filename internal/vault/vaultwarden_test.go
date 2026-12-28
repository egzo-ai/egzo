// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vault

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const bwTestItemID = "11111111-1111-1111-1111-111111111111"

const bwScript = `#!/bin/sh
dir="$FAKE_BW_DIR"
{ printf 'ARGS %s\n' "$*"; printf 'ENV %s|%s|%s\n' "$BW_SESSION" "$BITWARDENCLI_APPDATA_DIR" "$EGZO_TEST_USER_ENV"; } >> "$dir/calls"
if [ "$1" = "--nointeraction" ]; then shift; fi
if [ -f "$dir/error" ]; then
  [ -f "$dir/leak" ] && cat "$dir/leak"
  cat "$dir/error" >&2
  exit 1
fi
if [ "$1" = "get" ] && [ "$2" = "item" ]; then
  if [ -f "$dir/item.json" ]; then cat "$dir/item.json"; else echo "Not found." >&2; exit 1; fi
  exit 0
fi
if [ "$1" = "list" ] && [ "$2" = "items" ]; then
  if [ -f "$dir/list.json" ]; then cat "$dir/list.json"; else echo "[]"; fi
  exit 0
fi
echo "unexpected arguments: $*" >&2
exit 2
`

type fakeBW struct {
	dir string
}

func newFakeBW(t *testing.T) *fakeBW {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bw"), []byte(bwScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_BW_DIR", dir)
	return &fakeBW{dir: dir}
}

func (f *fakeBW) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeBW) setJSON(t *testing.T, name string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, name, string(data))
}

func (f *fakeBW) item(t *testing.T, item map[string]any) {
	t.Helper()
	if _, ok := item["id"]; !ok {
		item["id"] = bwTestItemID
	}
	if _, ok := item["name"]; !ok {
		item["name"] = "Fixture"
	}
	f.setJSON(t, "item.json", item)
}

func (f *fakeBW) read(t *testing.T, name string, whole bool) (string, error) {
	t.Helper()
	backend, ok := Lookup("vaultwarden")
	if !ok {
		t.Fatal("no vaultwarden backend")
	}
	return backend.Read(nil, name, t.TempDir(), whole)
}

func (f *fakeBW) calls(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *fakeBW) contractFixture(t *testing.T) *contractFixture {
	t.Helper()
	names := contractNames{
		Scalar:     bwTestItemID + "/scalar",
		Multiline:  bwTestItemID + "/multiline",
		Empty:      bwTestItemID + "/empty",
		Missing:    bwTestItemID + "/missing",
		Unreadable: bwTestItemID + "/unreadable",
	}
	emptyPath := t.TempDir()
	return &contractFixture{
		backend: "vaultwarden",
		dir:     t.TempDir(),
		names:   names,
		put: func(t *testing.T, name, value string) {
			t.Helper()
			_, field, _ := strings.Cut(name, "/")
			f.item(t, map[string]any{
				"type": 1, "reprompt": 0,
				"login":  map[string]any{"username": "u", "password": "p"},
				"fields": []any{map[string]any{"name": field, "value": value, "type": 1}},
			})
		},
		unreadable: func(t *testing.T) { t.Helper(); f.write(t, "error", "Access denied\n") },
		global:     func(t *testing.T) { t.Setenv("PATH", emptyPath) },
	}
}

func TestVaultwardenBackendContract(t *testing.T) {
	runBackendContract(t, func(t *testing.T) *contractFixture { return newFakeBW(t).contractFixture(t) })
}

func TestVaultwardenReadsLoginBuiltinsNotesAndTOTPRawValue(t *testing.T) {
	f := newFakeBW(t)
	f.item(t, map[string]any{
		"type": 1, "reprompt": 0, "notes": "line-one\nline-two",
		"login": map[string]any{
			"username": "alice", "password": "the-password", "totp": "JBSWY3DPEHPK3PXP",
			"uris": []any{map[string]any{"uri": "https://example.com"}},
		},
		"fields": []any{},
	})
	cases := map[string]string{
		"username": "alice",
		"password": "the-password",
		"totp":     "JBSWY3DPEHPK3PXP",
		"uri":      "https://example.com",
		"notes":    "line-one\nline-two",
	}
	for field, want := range cases {
		got, err := f.read(t, bwTestItemID+"/"+field, true)
		if err != nil || got != want {
			t.Errorf("%s: read failed or mismatch: %v", field, err)
		}
	}
	if calls := f.calls(t); !strings.Contains(calls, "ARGS --nointeraction get item "+bwTestItemID+"\n") {
		t.Errorf("calls = %q", calls)
	}
	if calls := f.calls(t); strings.Contains(calls, "the-password") {
		t.Errorf("a secret went on the command line: %q", calls)
	}
}

func TestVaultwardenBuiltinsAreMissingOnAnotherTypeAndEmptyWhenAbsent(t *testing.T) {
	f := newFakeBW(t)
	f.item(t, map[string]any{"type": 1, "reprompt": 0, "login": map[string]any{}, "fields": []any{}})
	if _, err := f.read(t, bwTestItemID+"/password", false); !errors.Is(err, ErrEmpty) {
		t.Errorf("an absent login password on a login should be empty: %v", err)
	}
	if _, err := f.read(t, bwTestItemID+"/uri", false); !errors.Is(err, ErrEmpty) {
		t.Errorf("absent uri should be empty: %v", err)
	}
	if _, err := f.read(t, bwTestItemID+"/private_key", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("ssh field on a login should be missing: %v", err)
	}
}

func TestVaultwardenReadsCustomFieldsAndLinkedFields(t *testing.T) {
	f := newFakeBW(t)
	f.item(t, map[string]any{
		"type": 1, "reprompt": 0,
		"login": map[string]any{"username": "alice", "password": "the-password"},
		"fields": []any{
			map[string]any{"name": "custom", "value": "custom-value", "type": 0},
			map[string]any{"name": "multiline", "value": "one\ntwo", "type": 1},
			map[string]any{"name": "empty", "value": "", "type": 1},
			map[string]any{"name": "linked_user", "value": nil, "type": 3, "linkedId": 100},
			map[string]any{"name": "linked_pass", "value": "stale", "type": 3, "linkedId": 101},
			map[string]any{"name": "unknown_link", "value": nil, "type": 3, "linkedId": 9999},
		},
	})
	checks := map[string]string{
		"custom":      "custom-value",
		"multiline":   "one\ntwo",
		"linked_user": "alice",
		"linked_pass": "the-password",
	}
	for field, want := range checks {
		got, err := f.read(t, bwTestItemID+"/"+field, false)
		if err != nil || got != want {
			t.Errorf("%s: read failed or mismatch: %v", field, err)
		}
	}
	if _, err := f.read(t, bwTestItemID+"/empty", false); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty custom field = %v", err)
	}
	if failure := errorOf(t, func() error { _, err := f.read(t, bwTestItemID+"/unknown_link", false); return err }()); failure.State != StateUnreadable {
		t.Errorf("unsupported linked field = %+v", failure)
	}

	g := newFakeBW(t)
	g.item(t, map[string]any{
		"type": 1, "reprompt": 0, "fields": []any{
			map[string]any{"name": "dup", "value": "one", "type": 0},
			map[string]any{"name": "dup", "value": "two", "type": 0},
		},
	})
	if failure := errorOf(t, func() error { _, err := g.read(t, bwTestItemID+"/dup", false); return err }()); failure.State != StateUnreadable || !strings.Contains(failure.Reason, "matches 2 fields") {
		t.Errorf("duplicate custom fields = %+v", failure)
	}
}

func TestVaultwardenReadsSSHKeyItemWhole(t *testing.T) {
	f := newFakeBW(t)
	const privateKey = "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----\n"
	f.item(t, map[string]any{
		"type": 5, "reprompt": 0,
		"sshKey": map[string]any{"privateKey": privateKey, "publicKey": "ssh-ed25519 AAAA", "keyFingerprint": "SHA256:abc"},
		"fields": []any{},
	})
	got, err := f.read(t, bwTestItemID+"/private_key", true)
	if err != nil || got != privateKey {
		t.Errorf("private_key read failed: %v", err)
	}
	if got, err := f.read(t, bwTestItemID+"/public_key", false); err != nil || got != "ssh-ed25519 AAAA" {
		t.Errorf("public_key = %q, %v", got, err)
	}
	if got, err := f.read(t, bwTestItemID+"/fingerprint", false); err != nil || got != "SHA256:abc" {
		t.Errorf("fingerprint = %q, %v", got, err)
	}
}

func TestVaultwardenRefusesRepromptItems(t *testing.T) {
	f := newFakeBW(t)
	f.item(t, map[string]any{"type": 1, "reprompt": 1, "login": map[string]any{"password": "p"}, "fields": []any{}})
	_, err := f.read(t, bwTestItemID+"/password", false)
	if failure := errorOf(t, err); failure.State != StateUnreadable || !errors.Is(err, ErrDenied) || !strings.Contains(failure.Reason, "re-prompt") {
		t.Errorf("reprompt failure = %+v", failure)
	}
}

func TestVaultwardenResolvesExactItemNamesAndRefusesAmbiguousOnes(t *testing.T) {
	f := newFakeBW(t)
	f.setJSON(t, "list.json", []any{
		map[string]any{"id": bwTestItemID, "name": "My Login"},
		map[string]any{"id": "22222222-2222-2222-2222-222222222222", "name": "My Login Other"},
	})
	f.item(t, map[string]any{"type": 1, "reprompt": 0, "login": map[string]any{"password": "p"}, "fields": []any{}})
	if value, err := f.read(t, "My Login/password", false); err != nil || value != "p" {
		t.Errorf("name lookup = %q, %v", value, err)
	}
	if calls := f.calls(t); !strings.Contains(calls, "ARGS --nointeraction list items --search=My Login\n") || !strings.Contains(calls, "ARGS --nointeraction get item "+bwTestItemID+"\n") {
		t.Errorf("calls = %q", calls)
	}

	g := newFakeBW(t)
	g.setJSON(t, "list.json", []any{
		map[string]any{"id": bwTestItemID, "name": "Same"},
		map[string]any{"id": "22222222-2222-2222-2222-222222222222", "name": "Same"},
	})
	_, err := g.read(t, "Same/password", false)
	if failure := errorOf(t, err); failure.State != StateUnreadable || !strings.Contains(failure.Reason, "matches 2 items") {
		t.Errorf("ambiguous name = %+v", failure)
	}
	if strings.Contains(g.calls(t), "get item") {
		t.Errorf("ambiguous name reached get: %q", g.calls(t))
	}

	h := newFakeBW(t)
	h.setJSON(t, "list.json", []any{})
	_, err = h.read(t, "Gone/password", false)
	if failure := errorOf(t, err); failure.State != StateMissing || !strings.Contains(failure.Reason, "bw sync") {
		t.Errorf("missing name = %+v", failure)
	}
}

func TestVaultwardenClassifiesCLIErrorsAndKeepsEnvironment(t *testing.T) {
	cases := []struct {
		name       string
		stderr     string
		state      string
		global     bool
		reasonPart string
	}{
		{"not logged in", "(node:1) Warning: noise\n(Use `bw --trace-warnings ...`)\nYou are not logged in.\n", StateUnreadable, true, "not logged in"},
		{"locked", "(node:1) Warning: noise\nVault is locked.\n", StateUnreadable, true, "locked"},
		{"network", "(node:1) Warning: noise\nUnable to fetch ServerConfig from https://example.org/api FetchError: request failed\n", StateUnreadable, true, "cannot reach"},
		{"access denied", "Access denied\n", StateUnreadable, false, "access denied"},
		{"not found", "Not found.\n", StateMissing, false, "bw sync"},
		{"generic", "(node:1) Warning: noise\nsomething odd happened\n", StateUnreadable, false, "something odd"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeBW(t)
			f.write(t, "error", c.stderr)
			f.write(t, "leak", "the-value-must-not-leak")
			_, err := f.read(t, bwTestItemID+"/password", false)
			failure := errorOf(t, err)
			if failure.State != c.state || failure.Global != c.global || !strings.Contains(failure.Reason, c.reasonPart) {
				t.Errorf("failure = %+v, want state %s global %v reason %q", failure, c.state, c.global, c.reasonPart)
			}
			if strings.Contains(failure.Error(), "the-value-must-not-leak") || strings.Contains(failure.Reason, "the-value-must-not-leak") {
				t.Errorf("error leaks stdout value: %q", failure.Error())
			}
		})
	}

	f := newFakeBW(t)
	t.Setenv("BW_SESSION", "session-key")
	t.Setenv("BITWARDENCLI_APPDATA_DIR", "/tmp/bw-appdata")
	t.Setenv("EGZO_TEST_USER_ENV", "user-value")
	f.item(t, map[string]any{"type": 1, "reprompt": 0, "login": map[string]any{"password": "p"}, "fields": []any{}})
	if _, err := f.read(t, bwTestItemID+"/password", false); err != nil {
		t.Fatal(err)
	}
	if calls := f.calls(t); !strings.Contains(calls, "ENV session-key|/tmp/bw-appdata|user-value\n") {
		t.Errorf("environment = %q", calls)
	}
}

func TestVaultwardenMissingProgramIsGlobal(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	backend, _ := Lookup("vaultwarden")
	_, err := backend.Read(nil, bwTestItemID+"/password", t.TempDir(), false)
	if failure := errorOf(t, err); failure.State != StateUnreadable || !failure.Global || !strings.Contains(failure.Reason, "bw") || !errors.Is(err, ErrUnavailable) {
		t.Errorf("failure = %+v", failure)
	}
}

func TestVaultwardenRefusesATrashedItem(t *testing.T) {
	f := newFakeBW(t)
	f.item(t, map[string]any{
		"type": 1, "reprompt": 0, "deletedDate": "2026-12-01T00:00:00Z",
		"login": map[string]any{"password": "p"}, "fields": []any{},
	})
	_, err := f.read(t, bwTestItemID+"/password", false)
	if failure := errorOf(t, err); failure.State != StateMissing || !errors.Is(err, ErrNotFound) || !strings.Contains(failure.Reason, "trash") {
		t.Errorf("trashed item failure = %+v", failure)
	}
}

func TestVaultwardenSplitsItemWithSlashAtLastSlash(t *testing.T) {
	backend, _ := Lookup("vaultwarden")
	if problem := backend.SecretNameProblem("item/field/extra"); problem != "" {
		t.Fatalf("a field name after an item containing a slash was rejected: %s", problem)
	}
	f := newFakeBW(t)
	f.setJSON(t, "list.json", []any{map[string]any{"id": bwTestItemID, "name": "item/field"}})
	f.item(t, map[string]any{
		"type": 1, "reprompt": 0, "fields": []any{map[string]any{"name": "extra", "value": "slash-value", "type": 0}},
	})
	got, err := f.read(t, "item/field/extra", false)
	if err != nil || got != "slash-value" {
		t.Fatalf("read = %q, %v", got, err)
	}
	calls := f.calls(t)
	if !strings.Contains(calls, "ARGS --nointeraction list items --search=item/field\n") || !strings.Contains(calls, "ARGS --nointeraction get item "+bwTestItemID+"\n") {
		t.Errorf("last slash did not split item/field from extra: %q", calls)
	}
}

func TestVaultwardenSecretKeyHelpSaysToSaveThePassword(t *testing.T) {
	backend, _ := Lookup("vaultwarden")
	note := backend.SecretKeyNote(nil, "egzo-p-key/password")
	if !strings.Contains(note, "login item named egzo-p-key") || !strings.Contains(note, "bw sync") {
		t.Errorf("secret key note = %q", note)
	}
}

func TestVaultwardenValidatesNamesAndOptions(t *testing.T) {
	backend, _ := Lookup("vaultwarden")
	for _, name := range []string{"item/password", "My Login/notes", bwTestItemID + "/private_key", "item/Section.field"} {
		if problem := backend.SecretNameProblem(name); problem != "" {
			t.Errorf("%q rejected: %s", name, problem)
		}
	}
	for _, name := range []string{"item", "/field", "item/", "item/a\nb"} {
		if problem := backend.SecretNameProblem(name); problem == "" {
			t.Errorf("%q accepted", name)
		}
	}
	if _, problem := backend.ValidateOptions(map[string]string{"server": "https://example.org"}); !strings.Contains(problem, `unknown option "server"`) {
		t.Errorf("options problem = %q", problem)
	}
	if command := backend.SecretKeyCommand(nil, "item/password"); !strings.Contains(command, "bw generate") {
		t.Errorf("key command = %q", command)
	}
}

func errorOf(t *testing.T, err error) *Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	var failure *Error
	if !errors.As(err, &failure) {
		t.Fatalf("error %v is not a *Error", err)
	}
	return failure
}
