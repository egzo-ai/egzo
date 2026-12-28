// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package vaultspec is the metadata of egzo's secret-store backends: names, strict options, secret-name rules and
// secret-key hints. Config validation and the hub import this package; it does not read secrets or parse .env, so
// the hub never links a backend client or compose-go. The readers live in internal/vault.
package vaultspec

import (
	"fmt"
	"sort"
	"strings"
)

// EnvVault and EnvBackend name the built-in environment vault and its backend. No project file declares it.
const (
	EnvVault   = "env"
	EnvBackend = "env"
)

// Settings is a backend's validated vault options, opaque to config.
type Settings any

// Spec is one backend's configuration surface.
type Spec interface {
	// Name is the backend name written in egzo.yaml.
	Name() string
	// OptionNames lists the vault option keys this backend accepts, besides backend itself.
	OptionNames() []string
	// ValidateOptions checks the vault's options strictly and returns the settings a reader needs, or a problem.
	ValidateOptions(options map[string]string) (Settings, string)
	// SecretNameProblem says why name is not a valid secret name in this backend, or "".
	SecretNameProblem(name string) string
	// SecretKeyCommand is a shell command example that makes the secret key called name.
	SecretKeyCommand(settings Settings, name string) string
	// SecretKeyExample chooses a secret name for the project's secret key and the command that makes it.
	SecretKeyExample(settings Settings, project string) (name, command string)
	// SecretKeyNote is an optional short instruction after the example when the command alone does not finish it.
	SecretKeyNote(settings Settings, secretName string) string
}

var registry = map[string]Spec{}

func register(spec Spec) { registry[spec.Name()] = spec }

// Lookup returns the spec named name, including the built-in env backend.
func Lookup(name string) (Spec, bool) {
	spec, ok := registry[name]
	return spec, ok
}

// Names lists the backends a project file may declare, sorted. env is built in and not declared.
func Names() []string {
	names := make([]string, 0, len(registry))
	for name := range registry {
		if name != EnvBackend {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// SecretKeyCommand is the example command for a secret key name in a backend, with no vault options.
func SecretKeyCommand(backendName string, settings Settings, name string) string {
	spec, ok := Lookup(backendName)
	if !ok {
		return ""
	}
	return spec.SecretKeyCommand(settings, name)
}

// SecretKeyNote is the backend's optional note for making a secret key, or "".
func SecretKeyNote(backendName string, settings Settings, secretName string) string {
	spec, ok := Lookup(backendName)
	if !ok {
		return ""
	}
	return spec.SecretKeyNote(settings, secretName)
}

// SplitItemField splits a backend secret name <item>/<field> at the last slash. Item IDs or titles may contain a
// slash (base64 item IDs can); the field name cannot.
func SplitItemField(name string) (item, field string, ok bool) {
	index := strings.LastIndex(name, "/")
	if index < 0 {
		return "", "", false
	}
	return name[:index], name[index+1:], true
}

// firstOption returns the first option key sorted, for a backend that takes none.
func firstOption(options map[string]string) string {
	if len(options) == 0 {
		return ""
	}
	keys := make([]string, 0, len(options))
	for key := range options {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys[0]
}

// unknownOption names an unknown option problem consistently.
func unknownOption(key, backend string, allowed []string) string {
	if len(allowed) == 0 {
		return fmt.Sprintf("unknown option %q (the %s backend takes no options)", key, backend)
	}
	return fmt.Sprintf("unknown option %q (the %s backend takes: %s)", key, backend, strings.Join(allowed, ", "))
}
