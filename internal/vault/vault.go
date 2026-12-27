// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package vault is egzo's secret store backends: the built-in environment vault, pass, and any other store egzo reads.
// A backend owns its options, secret-name rules, read behavior, errors and the example command that makes a project
// secret key. A backend never writes to its store and never puts a secret value in an error.
package vault

import (
	"errors"
	"fmt"
	"strings"

	"github.com/egzo-ai/egzo/internal/seal"
	"github.com/egzo-ai/egzo/internal/vaultspec"
)

// The stable states a secret check reports.
const (
	StateSet        = "set"
	StateEmpty      = "empty"
	StateMissing    = "missing"
	StateUnreadable = "unreadable"
)

// EnvVault and EnvBackend name the built-in environment vault and its backend.
const (
	EnvVault   = vaultspec.EnvVault
	EnvBackend = vaultspec.EnvBackend
)

// Sentinel errors generalise the failures a backend can report. A backend wraps whichever fits in an Error.
var (
	ErrEmpty       = errors.New("empty secret")
	ErrNotFound    = errors.New("not found")
	ErrNotASecret  = errors.New("not a secret")
	ErrDenied      = errors.New("denied by policy")
	ErrUnavailable = errors.New("secret store unavailable")
	ErrUnreadable  = errors.New("secret cannot be read")
)

// Settings is a backend's validated vault options (defined with the backend specs).
type Settings = vaultspec.Settings

// Backend is one secret store: its spec (options, name rules, key hints) and its reader. Implementations must be
// read-only: egzo never creates, changes or removes a secret.
type Backend interface {
	vaultspec.Spec
	// Read returns the secret called name. whole asks for the whole multi-line value, such as an ssh private key.
	// dir is the project directory, read by the env backend's .env. An error never contains a value.
	Read(settings Settings, name, dir string, whole bool) (string, error)
}

type backend struct {
	vaultspec.Spec
	read func(settings Settings, name, dir string, whole bool) (string, error)
}

func (b backend) Read(settings Settings, name, dir string, whole bool) (string, error) {
	return b.read(settings, name, dir, whole)
}

var registry = map[string]Backend{}

func register(name string, read func(Settings, string, string, bool) (string, error)) {
	spec, ok := vaultspec.Lookup(name)
	if !ok {
		panic("vault: no spec registered for backend " + name)
	}
	registry[name] = backend{Spec: spec, read: read}
}

func init() {
	register(EnvBackend, readEnvBackend)
	register("pass", readPassBackend)
	register("proton-pass", readProtonPassBackend)
}

// Lookup returns the backend named name, including the built-in env backend.
func Lookup(name string) (Backend, bool) {
	backend, ok := registry[name]
	return backend, ok
}

// Names lists the backends a project file may declare, sorted. env is built in and not declared.
func Names() []string { return vaultspec.Names() }

// SecretKeyCommand is the example command for a secret key name in a backend, with no vault options.
func SecretKeyCommand(backendName string, settings Settings, name string) string {
	return vaultspec.SecretKeyCommand(backendName, settings, name)
}

// Error is a backend failure with a stable state and a safe reason. Message is what Read's callers (up, proxy
// restart) print; Reason is the short text project check puts after the state. Neither ever holds a secret value.
type Error struct {
	State   string
	Reason  string
	Message string
	// Global is true when the failure makes every secret of this backend unusable for now: its program is missing,
	// the session is logged out or locked, or the service is unreachable. Project check reports a global failure as
	// the command's error instead of per-secret statuses.
	Global bool
	Err    error
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Reason
}

func (e *Error) Unwrap() error { return e.Err }

// Status is the result of checking one secret. Reason is empty when the state says enough.
type Status struct {
	State  string
	Reason string
	Global bool
	// ShortKey is set when the secret key was read and is shorter than the minimum; project check formats it as
	// "too short: ..." rather than "unreadable (...)".
	ShortKey bool
}

// ShortSecretKeyError is a project secret key that is too short to be one. It never holds the value.
type ShortSecretKeyError struct{ Bytes int }

func (e *ShortSecretKeyError) Error() string {
	return fmt.Sprintf("too short: %d bytes, a secret key is at least %d bytes (make one with `openssl rand -hex 32`)", e.Bytes, seal.MinKeyBytes)
}

// CheckKeyLength enforces the project secret key's minimum length.
func CheckKeyLength(value string) error {
	if len(value) < seal.MinKeyBytes {
		return &ShortSecretKeyError{Bytes: len(value)}
	}
	return nil
}

// CheckVault is a configured vault handed to Check.
type CheckVault struct {
	Name     string
	Backend  string
	Settings Settings
}

// CheckSecret is one secret reference to check, with its vault. Backend and Settings may be filled from CheckOptions.Vaults.
type CheckSecret struct {
	Ref       string
	Vault     string
	Name      string
	Backend   string
	Settings  Settings
	SecretKey bool
}

// CheckOptions is a vault-level check: configured vaults and the secret references to test. Dir is the project
// directory for env's .env; MinKeyBytes is the secret key floor (seal.MinKeyBytes in the CLI).
type CheckOptions struct {
	Vaults      []CheckVault
	Secrets     []CheckSecret
	Dir         string
	MinKeyBytes int
}

// CheckResult is the status of one secret. Results are in the order of CheckOptions.Secrets.
type CheckResult struct {
	Ref    string
	Status Status
}

// Check reads each secret through its backend and returns a stable status without ever returning a value. It is the
// API `egzo project check` formats and the backend integration tests call without a project or an engine.
func Check(opts CheckOptions) []CheckResult {
	vaults := make(map[string]CheckVault, len(opts.Vaults))
	for _, vault := range opts.Vaults {
		vaults[vault.Name] = vault
	}
	results := make([]CheckResult, 0, len(opts.Secrets))
	for _, secret := range opts.Secrets {
		if secret.Backend == "" {
			if vault, ok := vaults[secret.Vault]; ok {
				secret.Backend, secret.Settings = vault.Backend, vault.Settings
			}
		}
		ref := secret.Ref
		if ref == "" {
			ref = secret.Vault + "/" + secret.Name
		}
		results = append(results, CheckResult{Ref: ref, Status: checkOne(secret, opts.Dir, opts.MinKeyBytes)})
	}
	return results
}

func checkOne(secret CheckSecret, dir string, minKeyBytes int) Status {
	backend, ok := Lookup(secret.Backend)
	if !ok {
		return Status{State: StateUnreadable, Reason: fmt.Sprintf("unknown backend %q", secret.Backend)}
	}
	value, err := backend.Read(secret.Settings, secret.Name, dir, false)
	if err != nil {
		return statusFromError(err)
	}
	if secret.SecretKey && minKeyBytes > 0 && len(value) < minKeyBytes {
		return Status{State: StateUnreadable, Reason: (&ShortSecretKeyError{Bytes: len(value)}).Error(), ShortKey: true}
	}
	return Status{State: StateSet}
}

// statusFromError turns a backend failure into a stable status without quoting anything a backend did not mark safe.
func statusFromError(err error) Status {
	var failure *Error
	if errors.As(err, &failure) {
		return Status{State: failure.State, Reason: SafeReason(failure.Reason), Global: failure.Global}
	}
	switch {
	case errors.Is(err, ErrEmpty):
		return Status{State: StateEmpty}
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrNotASecret):
		return Status{State: StateMissing, Reason: SafeReason(err.Error())}
	}
	return Status{State: StateUnreadable, Reason: SafeReason(err.Error())}
}

// SafeReason makes an error text a single safe line: no control characters, bounded length. It never has a value in
// it because backend errors are written without one.
func SafeReason(text string) string {
	text = strings.TrimSpace(text)
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			// drop other control characters
		default:
			b.WriteRune(r)
		}
	}
	out := b.String()
	const limit = 500
	if runes := []rune(out); len(runes) > limit {
		out = string(runes[:limit]) + "..."
	}
	return out
}
