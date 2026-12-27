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
	"regexp"
	"strings"

	"github.com/egzo-ai/egzo/internal/vaultspec"
)

// ProtonPassMinVersion is the pass-cli release this backend is written against and tested with.
const ProtonPassMinVersion = vaultspec.ProtonPassMinVersion

func readProtonPassBackend(settings Settings, name, _ string, _ bool) (string, error) {
	return readProtonPass(settings, name)
}

func readProtonPass(settings Settings, name string) (string, error) {
	p, ok := settings.(*vaultspec.ProtonPassSettings)
	if !ok || p == nil || p.ShareID == "" {
		message := "proton-pass vault has no share_id"
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Err: ErrUnreadable}
	}
	item, field, found := vaultspec.SplitItemField(name)
	if !found || item == "" || field == "" {
		message := fmt.Sprintf("invalid proton-pass secret name %q", name)
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Err: ErrUnreadable}
	}
	path, err := exec.LookPath("pass-cli")
	if err != nil {
		message := fmt.Sprintf("`pass-cli` was not found on PATH: %v", err)
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Global: true, Err: ErrUnavailable}
	}
	itemID, failure := resolveProtonItemID(p, path, item)
	if failure != nil {
		return "", failure
	}
	return readProtonField(p, path, itemID, field)
}

// resolveItemID accepts a Proton Pass Item ID, or resolves an exact item title through `item list --output json`
// (whose summaries carry no secret material). Titles that match more than one item are refused rather than resolved
// arbitrarily; IDs are the stable identifier.
func resolveProtonItemID(p *vaultspec.ProtonPassSettings, path, item string) (string, *Error) {
	if vaultspec.IsProtonID(item) {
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
		if !vaultspec.IsProtonID(matches[0]) {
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
func readProtonField(p *vaultspec.ProtonPassSettings, path, itemID, field string) (string, error) {
	reference := "pass://" + url.PathEscape(p.ShareID) + "/" + url.PathEscape(itemID) + "/" + url.PathEscape(field) + "?totp=uri"
	stdout, failure := runProtonCLI(path, "item", "view", reference)
	if failure != nil {
		return "", failure
	}
	value := strings.TrimSuffix(string(stdout), "\n")
	if value == "" {
		message := fmt.Sprintf("%v: pass-cli field %s is empty", ErrEmpty, field)
		return "", &Error{State: StateEmpty, Message: message, Err: ErrEmpty}
	}
	return value, nil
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
		return nil, classifyProtonError(stderr.String(), exit)
	}
	return stdout.Bytes(), nil
}

var (
	protonANSI    = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	protonLogLine = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T`)
)

// protonErrorText strips ANSI sequences from stderr, prefers an anyhow "Error:" line, and otherwise skips log lines
// (pass-cli logs to stderr too). whole is the cleaned stderr for classification; line is the safe reason. It never
// uses stdout, which could hold part of a secret.
func protonErrorText(stderr string, exit *exec.ExitError) (line, whole string) {
	whole = protonANSI.ReplaceAllString(stderr, "")
	for _, raw := range strings.Split(whole, "\n") {
		candidate := strings.TrimSpace(raw)
		if strings.HasPrefix(candidate, "Error: ") {
			return strings.TrimPrefix(candidate, "Error: "), whole
		}
	}
	for _, raw := range strings.Split(whole, "\n") {
		candidate := strings.TrimSpace(raw)
		if candidate == "" || protonLogLine.MatchString(candidate) {
			continue
		}
		return strings.TrimPrefix(candidate, "error: "), whole
	}
	return exit.Error(), whole
}

func classifyProtonError(stderr string, exit *exec.ExitError) *Error {
	line, whole := protonErrorText(stderr, exit)
	lower := strings.ToLower(whole)
	lineLower := strings.ToLower(line)
	fail := func(state, reason string, global bool, cause error) *Error {
		return &Error{State: state, Reason: reason, Message: "proton-pass: " + reason, Global: global, Err: cause}
	}
	switch {
	case strings.HasPrefix(lineLower, "field does not exist:"):
		return fail(StateMissing, line, false, ErrNotFound)
	case strings.HasPrefix(lineLower, "no item found with title:") || strings.HasPrefix(lineLower, "item not found:") || strings.HasPrefix(lineLower, "could not find item:"):
		return fail(StateMissing, line, false, ErrNotFound)
	case strings.Contains(lower, "session has been invalidated") || strings.Contains(lower, "please log in again") || strings.Contains(lower, "session expired"):
		return fail(StateUnreadable, "session expired: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "extra password"):
		return fail(StateUnreadable, "session needs extra password: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "requires an authenticated client") || strings.Contains(lower, "not logged in") || strings.Contains(lower, "no active session") || strings.Contains(lower, "not logout there is no session"):
		return fail(StateUnreadable, "not logged in: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "session locked") || strings.Contains(lower, "session is locked") || lower == "locked":
		return fail(StateUnreadable, "session locked: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "error sending request") || strings.Contains(lower, "connection refused") || strings.Contains(lower, "dns") || strings.Contains(lower, "timed out") || strings.Contains(lower, "error making api request") || strings.Contains(lower, "api request") || strings.Contains(lower, "name or service not known") || strings.Contains(lower, "no such host"):
		return fail(StateUnreadable, "service error: "+line, true, ErrUnavailable)
	case strings.Contains(lower, "not allowed by policy") || strings.Contains(lower, "hidden-sensitive-content") || strings.Contains(lower, "hide sensitive content"):
		return fail(StateUnreadable, line, false, ErrDenied)
	}
	return fail(StateUnreadable, line, false, ErrUnreadable)
}
