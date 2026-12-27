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

const protonPassScript = `#!/bin/sh
dir="$FAKE_PROTON_DIR"
{ printf 'ARGS %s\n' "$*"; printf 'ENV %s|%s|%s|%s\n' "$PROTON_PASS_DISABLE_TELEMETRY" "$PROTON_PASS_NO_UPDATE_CHECK" "$PROTON_PASS_SESSION_DIR" "$EGZO_TEST_USER_ENV"; } >> "$dir/calls"
if [ "$1" = item ] && [ "$2" = list ]; then
  if [ -f "$dir/list_error" ]; then
    [ -f "$dir/leak" ] && cat "$dir/leak"
    cat "$dir/list_error" >&2
    exit 1
  fi
  cat "$dir/list.json"
  exit 0
fi
if [ "$1" = item ] && [ "$2" = view ]; then
  uri="$3"
  path="${uri%%\?*}"
  field="${path##*/}"
  if [ -f "$dir/view_error" ]; then
    [ -f "$dir/leak" ] && cat "$dir/leak"
    cat "$dir/view_error" >&2
    exit 1
  fi
  if [ -f "$dir/error.$field" ]; then
    [ -f "$dir/leak" ] && cat "$dir/leak"
    cat "$dir/error.$field" >&2
    exit 1
  fi
  if [ -f "$dir/view_output" ]; then
    cat "$dir/view_output"
    exit 0
  fi
  if [ -f "$dir/value.$field" ]; then
    cat "$dir/value.$field"
    exit 0
  fi
  echo "Field does not exist: $field" >&2
  exit 1
fi
echo "unexpected arguments" >&2
exit 2
`

type fakeProton struct {
	dir string
}

func newFakeProton(t *testing.T) *fakeProton {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "pass-cli")
	if err := os.WriteFile(path, []byte(protonPassScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_PROTON_DIR", dir)
	return &fakeProton{dir: dir}
}

func (f *fakeProton) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeProton) list(t *testing.T, items ...map[string]string) {
	t.Helper()
	type item struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	list := struct {
		Items []item `json:"items"`
	}{}
	for _, fields := range items {
		list.Items = append(list.Items, item{ID: fields["id"], Title: fields["title"]})
	}
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, "list.json", string(data))
}

func (f *fakeProton) calls(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *fakeProton) read(t *testing.T, name string, whole bool) (string, error) {
	t.Helper()
	backend, ok := Lookup("proton-pass")
	if !ok {
		t.Fatal("no proton-pass backend")
	}
	settings, problem := backend.ValidateOptions(map[string]string{"share_id": testProtonShare})
	if problem != "" {
		t.Fatal(problem)
	}
	return backend.Read(settings, name, t.TempDir(), whole)
}

func (f *fakeProton) fixture(t *testing.T) *contractFixture {
	t.Helper()
	backend, _ := Lookup("proton-pass")
	settings, problem := backend.ValidateOptions(map[string]string{"share_id": testProtonShare})
	if problem != "" {
		t.Fatal(problem)
	}
	item := testProtonItem
	names := contractNames{
		Scalar:     item + "/scalar",
		Multiline:  item + "/multiline",
		Empty:      item + "/empty",
		Missing:    item + "/missing",
		Unreadable: item + "/unreadable",
	}
	emptyPath := t.TempDir()
	return &contractFixture{
		backend:  "proton-pass",
		settings: settings,
		dir:      t.TempDir(),
		names:    names,
		put: func(t *testing.T, name, value string) {
			t.Helper()
			_, field, _ := strings.Cut(name, "/")
			f.write(t, "value."+field, value+"\n")
		},
		unreadable: func(t *testing.T) { t.Helper(); f.write(t, "error.unreadable", "gpg: decryption failed\n") },
		global:     func(t *testing.T) { t.Setenv("PATH", emptyPath) },
	}
}

var (
	testProtonShare = strings.Repeat("s", 86) + "=="
	testProtonItem  = strings.Repeat("i", 86) + "=="
	testProtonOther = strings.Repeat("o", 86) + "=="
)

func TestPassCLIProtonPassBackendReadsAFieldByItemID(t *testing.T) {
	f := newFakeProton(t)
	f.write(t, "view_output", "secret-value\n")
	got, err := f.read(t, testProtonItem+"/password", false)
	if err != nil || got != "secret-value" {
		t.Fatalf("read = %q, %v", got, err)
	}
	calls := f.calls(t)
	if strings.Contains(calls, "item list") {
		t.Errorf("an item ID should not list items: %q", calls)
	}
	want := "ARGS item view pass://" + testProtonShare + "/" + testProtonItem + "/password?totp=uri\n"
	if !strings.Contains(calls, want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	if strings.Contains(calls, "secret-value") {
		t.Errorf("the secret was passed on the command line: %q", calls)
	}
}

func TestPassCLIProtonPassBackendResolvesAnItemTitleThroughList(t *testing.T) {
	f := newFakeProton(t)
	f.list(t, map[string]string{"id": testProtonItem, "title": "My Login"}, map[string]string{"id": testProtonOther, "title": "Other"})
	f.write(t, "view_output", "title-value\n")
	got, err := f.read(t, "My Login/password", false)
	if err != nil || got != "title-value" {
		t.Fatalf("read = %q, %v", got, err)
	}
	calls := f.calls(t)
	if !strings.Contains(calls, "ARGS item list --share-id="+testProtonShare+" --output json\n") {
		t.Errorf("calls = %q", calls)
	}
	if !strings.Contains(calls, "pass://"+testProtonShare+"/"+testProtonItem+"/password?totp=uri") {
		t.Errorf("title did not resolve to its item ID: %q", calls)
	}
}

func TestPassCLIProtonPassBackendRefusesAnAmbiguousTitle(t *testing.T) {
	f := newFakeProton(t)
	f.list(t, map[string]string{"id": testProtonItem, "title": "Same"}, map[string]string{"id": testProtonOther, "title": "Same"})
	_, err := f.read(t, "Same/password", false)
	failure := errorOf(t, err)
	if failure.State != StateUnreadable || failure.Global || !strings.Contains(failure.Reason, "matches 2 items") {
		t.Errorf("failure = %+v", failure)
	}
	if strings.Contains(f.calls(t), "item view") {
		t.Errorf("an ambiguous title reached item view: %q", f.calls(t))
	}
}

func TestPassCLIProtonPassBackendMissingTitleAndInvalidList(t *testing.T) {
	f := newFakeProton(t)
	f.list(t, map[string]string{"id": testProtonOther, "title": "Other"})
	_, err := f.read(t, "Gone/password", false)
	if failure := errorOf(t, err); failure.State != StateMissing || !errors.Is(err, ErrNotFound) {
		t.Errorf("missing title failure = %+v", failure)
	}

	g := newFakeProton(t)
	g.write(t, "list.json", "not json with a-secret-value")
	_, err = g.read(t, "Title/password", false)
	if failure := errorOf(t, err); failure.State != StateUnreadable || strings.Contains(failure.Reason, "a-secret-value") {
		t.Errorf("invalid JSON failure = %+v", failure)
	}
}

func TestPassCLIProtonPassBackendKeepsTrailingNewlinesAndEmptyValues(t *testing.T) {
	f := newFakeProton(t)
	f.write(t, "view_output", "line-one\nline-two\n")
	if got, err := f.read(t, testProtonItem+"/note", true); err != nil || got != "line-one\nline-two" {
		t.Errorf("multiline = %q, %v", got, err)
	}
	// A stored value that itself ends in a newline: pass-cli prints its own newline after it.
	f.write(t, "view_output", "value-with-newline\n\n")
	if got, err := f.read(t, testProtonItem+"/note", true); err != nil || got != "value-with-newline\n" {
		t.Errorf("trailing newline = %q, %v", got, err)
	}
	f.write(t, "view_output", "\n")
	if _, err := f.read(t, testProtonItem+"/empty", false); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty = %v", err)
	}
}

func TestPassCLIProtonPassBackendClassifiesErrors(t *testing.T) {
	cases := []struct {
		name       string
		stderr     string
		state      string
		global     bool
		reasonPart string
	}{
		{"not logged in", "This operation requires an authenticated client\n", StateUnreadable, true, "not logged in"},
		{"session expired", "Your session has been invalidated and you have been logged out automatically.\nPlease log in again with: pass login\n", StateUnreadable, true, "session expired"},
		{"extra password", "This operation requires an authenticated client: session needs extra password\n", StateUnreadable, true, "extra password"},
		{"locked", "Session is locked\n", StateUnreadable, true, "session locked"},
		{"policy", "Viewing the contents of this item is not allowed by policy\n", StateUnreadable, false, "not allowed by policy"},
		{"missing field", "Field does not exist: missing\n", StateMissing, false, "Field does not exist"},
		{"missing field whose name looks like a network error", "Field does not exist: dns_token\n", StateMissing, false, "Field does not exist"},
		{"missing item", "No item found with title: Gone\n", StateMissing, false, "No item found"},
		{"missing item whose name looks like a network error", "Item not found: api request\n", StateMissing, false, "Item not found"},
		{"network", "Error sending request: connection refused\n", StateUnreadable, true, "service error"},
		{"other", "something unexpected went wrong\n", StateUnreadable, false, "something unexpected"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeProton(t)
			f.write(t, "view_error", "Error: "+c.stderr)
			f.write(t, "leak", "the-value-must-not-leak")
			_, err := f.read(t, testProtonItem+"/password", false)
			failure := errorOf(t, err)
			if failure.State != c.state || failure.Global != c.global || !strings.Contains(failure.Reason, c.reasonPart) {
				t.Errorf("failure = %+v, want state %s global %v reason %q", failure, c.state, c.global, c.reasonPart)
			}
			if strings.Contains(failure.Error(), "the-value-must-not-leak") || strings.Contains(failure.Reason, "the-value-must-not-leak") {
				t.Errorf("error leaks stdout value: %q", failure.Error())
			}
		})
	}
}

func TestPassCLIProtonPassBackendForwardsEnvironmentAndDisablesTelemetry(t *testing.T) {
	f := newFakeProton(t)
	t.Setenv("PROTON_PASS_DISABLE_TELEMETRY", "0")
	t.Setenv("PROTON_PASS_NO_UPDATE_CHECK", "0")
	t.Setenv("PROTON_PASS_SESSION_DIR", "/tmp/user-session")
	t.Setenv("EGZO_TEST_USER_ENV", "user-value")
	f.write(t, "view_output", "secret-value\n")
	if _, err := f.read(t, testProtonItem+"/password", false); err != nil {
		t.Fatal(err)
	}
	calls := f.calls(t)
	if !strings.Contains(calls, "ENV 1|1|/tmp/user-session|user-value\n") {
		t.Errorf("environment = %q", calls)
	}
}

func TestPassCLIProtonPassBackendMissingProgramIsGlobal(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	backend, _ := Lookup("proton-pass")
	settings, _ := backend.ValidateOptions(map[string]string{"share_id": testProtonShare})
	_, err := backend.Read(settings, testProtonItem+"/password", t.TempDir(), false)
	if failure := errorOf(t, err); failure.State != StateUnreadable || !failure.Global || !strings.Contains(failure.Reason, "pass-cli") || !errors.Is(err, ErrUnavailable) {
		t.Errorf("failure = %+v", failure)
	}
}

func TestPassCLIProtonPassBackendValidatesNamesAndOptions(t *testing.T) {
	backend, _ := Lookup("proton-pass")
	for _, name := range []string{"item/password", "item/Section.field", "My Item/API key", testProtonItem + "/private_key"} {
		if problem := backend.SecretNameProblem(name); problem != "" {
			t.Errorf("%q rejected: %s", name, problem)
		}
	}
	for _, name := range []string{"item", "/field", "item/", "item/a\nb", " /field"} {
		if problem := backend.SecretNameProblem(name); problem == "" {
			t.Errorf("%q accepted", name)
		}
	}
	if _, problem := backend.ValidateOptions(map[string]string{}); !strings.Contains(problem, "share_id is required") {
		t.Errorf("missing share_id = %q", problem)
	}
	if _, problem := backend.ValidateOptions(map[string]string{"share_id": "not-an-id"}); !strings.Contains(problem, "88-character") {
		t.Errorf("short share_id = %q", problem)
	}
	if _, problem := backend.ValidateOptions(map[string]string{"share_id": testProtonShare, "path": "/x"}); !strings.Contains(problem, `unknown option "path"`) {
		t.Errorf("unknown option = %q", problem)
	}
	if command := backend.SecretKeyCommand(nil, "My Key/password"); !strings.Contains(command, "--share-id") && !strings.Contains(command, "pass-cli item create login") {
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

func TestPassCLIProtonPassBackendSplitsItemWithSlashAtLastSlash(t *testing.T) {
	backend, _ := Lookup("proton-pass")
	if problem := backend.SecretNameProblem("item/field/extra"); problem != "" {
		t.Fatalf("a field name after an item containing a slash was rejected: %s", problem)
	}
	f := newFakeProton(t)
	f.list(t, map[string]string{"id": testProtonItem, "title": "item/field"})
	f.write(t, "view_output", "slash-value\n")
	got, err := f.read(t, "item/field/extra", false)
	if err != nil || got != "slash-value" {
		t.Fatalf("read = %q, %v", got, err)
	}
	calls := f.calls(t)
	if !strings.Contains(calls, "ARGS item list --share-id="+testProtonShare+" --output json\n") {
		t.Errorf("calls = %q", calls)
	}
	if !strings.Contains(calls, "pass://"+testProtonShare+"/"+testProtonItem+"/extra?totp=uri") {
		t.Errorf("last slash did not split item/field from extra: %q", calls)
	}
}

func TestPassCLIProtonPassBackendClassifiesRealLoggedOutOutput(t *testing.T) {
	f := newFakeProton(t)
	f.write(t, "view_error", "\x1b[2m2026-12-27T14:41:36.954622Z\x1b[0m \x1b[31mERROR\x1b[0m \x1b[2mpass-cli/src/main.rs:378\x1b[0m: Command is not logout there is no session\nError: This operation requires an authenticated client\n")
	_, err := f.read(t, testProtonItem+"/password", false)
	failure := errorOf(t, err)
	if failure.State != StateUnreadable || !failure.Global || !strings.Contains(failure.Reason, "not logged in") || !strings.Contains(failure.Reason, "requires an authenticated client") {
		t.Errorf("failure = %+v", failure)
	}
	if strings.Contains(failure.Reason, "\x1b") || strings.Contains(failure.Reason, "Command is not logout") || strings.Contains(failure.Reason, "ERROR") {
		t.Errorf("reason still carries a log line: %q", failure.Reason)
	}
}

func TestPassCLIProtonPassBackendDoesNotCallADnsFailureMissing(t *testing.T) {
	f := newFakeProton(t)
	f.write(t, "view_error", "error sending request: dns error: Name or service not found\n")
	_, err := f.read(t, testProtonItem+"/password", false)
	if failure := errorOf(t, err); failure.State != StateUnreadable || !failure.Global || !strings.Contains(failure.Reason, "service error") {
		t.Errorf("DNS failure = %+v", failure)
	}
}

func TestProtonPassBackendContract(t *testing.T) {
	runBackendContract(t, func(t *testing.T) *contractFixture { return newFakeProton(t).fixture(t) })
}
