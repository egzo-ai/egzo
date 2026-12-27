// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// ProtonPassMinVersion is the pass-cli release the Proton Pass backend is written against and tested with.
const ProtonPassMinVersion = "2.8.0"

type protonPassSettings struct {
	ShareID string
}

type protonPassBackend struct{}

func init() { register(protonPassBackend{}) }

func (protonPassBackend) Name() string { return "proton-pass" }

func (protonPassBackend) OptionNames() []string { return []string{"share_id"} }

func (protonPassBackend) ValidateOptions(options map[string]string) (Settings, string) {
	keys := make([]string, 0, len(options))
	for key := range options {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key != "share_id" {
			return nil, unknownOption(key, "proton-pass", []string{"share_id"})
		}
	}
	shareID, ok := options["share_id"]
	if !ok || shareID == "" {
		return nil, "share_id is required: the Proton Pass vault's Share ID (pass-cli vault list shows it)"
	}
	if !isProtonID(shareID) {
		return nil, "share_id must be the 88-character Share ID that ends in \"==\" (pass-cli vault list shows it)"
	}
	return &protonPassSettings{ShareID: shareID}, ""
}

func (protonPassBackend) SecretNameProblem(name string) string {
	if strings.Count(name, "/") != 1 {
		return "must be <item>/<field> (a Proton Pass item ID or title, then one field)"
	}
	item, field, _ := strings.Cut(name, "/")
	if strings.TrimSpace(item) == "" || strings.TrimSpace(field) == "" {
		return "must name both an item and a field"
	}
	for _, part := range []string{item, field} {
		for _, r := range part {
			if r < 0x20 || r == 0x7f {
				return "cannot contain a control character"
			}
		}
	}
	return ""
}

func (protonPassBackend) SecretKeyCommand(settings Settings, name string) string {
	item, _, _ := strings.Cut(name, "/")
	return protonCreateCommand(settings, item)
}

func (protonPassBackend) SecretKeyExample(settings Settings, project string) (string, string) {
	item := "egzo-" + project + "-key"
	return item + "/password", protonCreateCommand(settings, item)
}

func protonCreateCommand(settings Settings, title string) string {
	command := "pass-cli item create login"
	if s, ok := settings.(*protonPassSettings); ok && s != nil && s.ShareID != "" {
		command += " --share-id=" + s.ShareID
	}
	return command + " --title=" + title + " --generate-password=64,uppercase,symbols"
}

func (protonPassBackend) Read(settings Settings, name, _ string, _ bool) (string, error) {
	p, ok := settings.(*protonPassSettings)
	if !ok || p == nil || p.ShareID == "" {
		message := "proton-pass vault has no share_id"
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Err: ErrUnreadable}
	}
	item, field, found := strings.Cut(name, "/")
	if !found || item == "" || field == "" {
		message := fmt.Sprintf("invalid proton-pass secret name %q", name)
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Err: ErrUnreadable}
	}
	path, err := exec.LookPath("pass-cli")
	if err != nil {
		message := fmt.Sprintf("`pass-cli` was not found on PATH: %v", err)
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Global: true, Err: ErrUnavailable}
	}
	itemID, failure := p.resolveItemID(path, item)
	if failure != nil {
		return "", failure
	}
	return p.readField(path, itemID, field)
}

// resolveItemID accepts a Proton Pass Item ID, or resolves an exact item title through `item list --output json`
// (whose summaries carry no secret material). Titles that match more than one item are refused rather than resolved
// arbitrarily; IDs are the stable identifier.
func (p *protonPassSettings) resolveItemID(path, item string) (string, *Error) {
	if isProtonID(item) {
		return item, nil
	}
	stdout, failure := runProtonCLI(path, "item", "list", "--share-id="+p.ShareID, "--output", "json")
	if failure != nil {
		return "", failure
	}
	var list struct {
		Items []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"items"`
	}
	if err := json.Unmarshal(stdout, &list); err != nil {
		message := "pass-cli item list returned invalid JSON"
		return "", &Error{State: StateUnreadable, Reason: message, Message: "proton-pass: " + message, Err: ErrUnreadable}
	}
	matches := make([]string, 0, 1)
	for _, entry := range list.Items {
		if entry.Title == item {
			matches = append(matches, entry.ID)
		}
	}
	switch len(matches) {
	case 0:
		message := "item title not found in the Proton Pass vault"
		return "", &Error{State: StateMissing, Reason: message, Message: "proton-pass: " + message, Err: ErrNotFound}
	case 1:
		if !isProtonID(matches[0]) {
			message := "pass-cli item list returned an item with an invalid item ID"
			return "", &Error{State: StateUnreadable, Reason: message, Message: "proton-pass: " + message, Err: ErrUnreadable}
		}
		return matches[0], nil
	default:
		message := fmt.Sprintf("item title matches %d items; use the item ID", len(matches))
		return "", &Error{State: StateUnreadable, Reason: message, Message: "proton-pass: " + message, Err: ErrUnreadable}
	}
}

// readField asks pass-cli for one field through a pass:// reference with ?totp=uri, so a TOTP field returns its
// stored otpauth:// URI rather than a code that changes every thirty seconds. pass-cli prints the field followed by
// its own newline; exactly that one newline is removed.
func (p *protonPassSettings) readField(path, itemID, field string) (string, error) {
	reference := "pass://" + url.PathEscape(p.ShareID) + "/" + url.PathEscape(itemID) + "/" + url.PathEscape(field) + "?totp=uri"
	stdout, failure := runProtonCLI(path, "item", "view", reference)
	if failure != nil {
		return "", failure
	}
	value := string(stdout)
	if strings.HasSuffix(value, "\n") {
		value = value[:len(value)-1]
	}
	if value == "" {
		message := fmt.Sprintf("%v: pass-cli field %s is empty", ErrEmpty, field)
		return "", &Error{State: StateEmpty, Message: message, Err: ErrEmpty}
	}
	return value, nil
}

func isProtonID(value string) bool {
	return len(value) == 88 && strings.HasSuffix(value, "==")
}

// protonPassEnv forwards the user's environment untouched, disabling only pass-cli's telemetry and update check.
func protonPassEnv() []string {
	env := os.Environ()
	env = setEnv(env, "PROTON_PASS_DISABLE_TELEMETRY", "1")
	env = setEnv(env, "PROTON_PASS_NO_UPDATE_CHECK", "1")
	return env
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+value)
}

func runProtonCLI(path string, args ...string) ([]byte, *Error) {
	cmd := exec.Command(path, args...)
	cmd.Env = protonPassEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			message := fmt.Sprintf("cannot run `pass-cli`: %v", err)
			return nil, &Error{State: StateUnreadable, Reason: message, Message: message, Global: true, Err: ErrUnavailable}
		}
		return nil, classifyProtonError(protonErrorLine(stderr.String(), exit))
	}
	return stdout.Bytes(), nil
}

// protonErrorLine takes the first non-empty stderr line and strips anyhow's "Error: " prefix. It never uses stdout,
// which could hold part of a secret.
func protonErrorLine(stderr string, exit *exec.ExitError) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = strings.TrimPrefix(line, "Error: ")
		line = strings.TrimPrefix(line, "error: ")
		return line
	}
	return exit.Error()
}

func classifyProtonError(line string) *Error {
	lower := strings.ToLower(line)
	fail := func(state, reason string, global bool, cause error) *Error {
		return &Error{State: state, Reason: reason, Message: "proton-pass: " + reason, Global: global, Err: cause}
	}
	switch {
	case strings.Contains(lower, "session has been invalidated") || strings.Contains(lower, "please log in again") || strings.Contains(lower, "session expired"):
		return fail(StateUnreadable, "session expired: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "extra password"):
		return fail(StateUnreadable, "session needs extra password: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "requires an authenticated client") || strings.Contains(lower, "not logged in") || strings.Contains(lower, "no active session") || strings.Contains(lower, "logged out"):
		return fail(StateUnreadable, "not logged in: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "session locked") || strings.Contains(lower, "session is locked") || lower == "locked":
		return fail(StateUnreadable, "session locked: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "not allowed by policy") || strings.Contains(lower, "hidden-sensitive-content") || strings.Contains(lower, "hide sensitive content"):
		return fail(StateUnreadable, line, false, ErrDenied)
	case strings.Contains(lower, "field does not exist"):
		return fail(StateMissing, line, false, ErrNotFound)
	case strings.Contains(lower, "no item found") || strings.Contains(lower, "item not found") || strings.Contains(lower, "could not find item") || strings.Contains(lower, "not found"):
		return fail(StateMissing, line, false, ErrNotFound)
	case strings.Contains(lower, "error sending request") || strings.Contains(lower, "connection refused") || strings.Contains(lower, "dns") || strings.Contains(lower, "timed out") || strings.Contains(lower, "error making api request") || strings.Contains(lower, "api request"):
		return fail(StateUnreadable, "service error: "+line, true, ErrUnavailable)
	}
	return fail(StateUnreadable, line, false, ErrUnreadable)
}
