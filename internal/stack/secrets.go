// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"fmt"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/vault"
)

// ErrEmptySecret is wrapped by the error for a secret that holds nothing.
var ErrEmptySecret = vault.ErrEmpty

// ErrNotASecret is wrapped by the error for a name that is not a single secret (a pass directory).
var ErrNotASecret = vault.ErrNotASecret

// ShortSecretKeyError is a project secret key that is too short to be one. It never holds the value.
type ShortSecretKeyError = vault.ShortSecretKeyError

// ReadSecret reads the value of a secret from its backend. dir is the project directory, where the env backend finds
// the project's .env. An error never contains a value.
func ReadSecret(ref config.SecretRef, dir string) (string, error) {
	return readSecret(ref, dir, false)
}

// ReadSecretText is ReadSecret for a secret that is text of several lines, such as an ssh private key: a pass entry is
// read whole instead of by its first line (the other lines are notes for any other secret).
func ReadSecretText(ref config.SecretRef, dir string) (string, error) {
	return readSecret(ref, dir, true)
}

// ReadSecretKey reads the project's secret key: a secret like any other, at least seal.MinKeyBytes long.
func ReadSecretKey(ref config.SecretRef, dir string) (string, error) {
	value, err := ReadSecret(ref, dir)
	if err != nil {
		return "", err
	}
	if err := vault.CheckKeyLength(value); err != nil {
		return "", err
	}
	return value, nil
}

func readSecret(ref config.SecretRef, dir string, whole bool) (string, error) {
	backend, ok := vault.Lookup(ref.Backend)
	if !ok {
		message := fmt.Sprintf("unknown backend %q", ref.Backend)
		return "", &vault.Error{State: vault.StateUnreadable, Reason: message, Message: message}
	}
	return backend.Read(ref.Settings, ref.Name, dir, whole)
}

// DotenvFile is the file of the project directory the env backend reads a variable from when the environment does not
// have it, as Docker Compose does.
const DotenvFile = vault.DotenvFile

// FromDotenv tells whether the env backend reads ref from the project's .env rather than the environment.
func FromDotenv(ref config.SecretRef, dir string) bool {
	return vault.FromDotenv(ref.Backend, ref.Name, dir)
}

// DotenvError is a .env that cannot be parsed. It never holds a value: the parser's own messages can quote one.
type DotenvError = vault.DotenvError

// ReadDotenv reads the variables of the project's .env (none when there is no file). An error never holds a value.
func ReadDotenv(dir string) (map[string]string, error) { return vault.ReadDotenv(dir) }
