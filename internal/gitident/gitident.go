// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package gitident holds the commit identity egzo gives an agent at spawn: the name and address its
// commits are authored and committed as, and whether its instructions let it add a Co-authored-by
// trailer. It is fixed at spawn and reaches git through GIT_CONFIG_COUNT, never through the
// repository's own configuration.
package gitident

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxName is the longest commit author name, in bytes.
	MaxName = 100
	// MaxEmail is the longest commit author address: what an email address may be.
	MaxEmail = 254
	// MaxLocal is the longest part of an address before the @.
	MaxLocal = 64
)

// Identity is an agent's commit identity and whether its instructions may add a Co-authored-by trailer.
type Identity struct {
	Name     string
	Email    string
	CoAuthor bool
}

// IsZero reports whether no identity is set.
func (i Identity) IsZero() bool { return i.Name == "" && i.Email == "" }

// String is the identity as git writes it: Name <email>.
func (i Identity) String() string { return i.Name + " <" + i.Email + ">" }

// ErrEmptyIdentity means only one of the name and the email was given.
var ErrEmptyIdentity = errors.New("a git identity needs both a name and an email")

// ErrBadName means the name is empty, too long, or holds a line break or control character.
var ErrBadName = errors.New("a git author name is one line of 1 to 100 characters, with no control characters")

// ErrBadEmail means the address does not have a basic email shape.
var ErrBadEmail = errors.New("a git author email must look like name@example.com")

// Validate checks an identity. An empty one (neither name nor email) is valid: no identity is set.
func Validate(i Identity) error {
	if i.IsZero() {
		return nil
	}
	if i.Name == "" || i.Email == "" {
		return ErrEmptyIdentity
	}
	if err := validateName(i.Name); err != nil {
		return err
	}
	if err := validateEmail(i.Email); err != nil {
		return err
	}
	return nil
}

// Wanted reports whether an agent of a template gets a commit identity: its template has a git workspace, or can spawn, itself or
// through what it spawns, one that has. An agent with no git workspace keeps the identity only to give it to its children. spawns
// lists what a template may spawn, as in the project file: self there is the template itself, never one named self, and adds nothing.
func Wanted(template string, hasGit func(string) bool, spawns func(string) []string) bool {
	seen := map[string]bool{template: true, "self": true}
	for next := []string{template}; len(next) > 0; next = next[1:] {
		if hasGit(next[0]) {
			return true
		}
		for _, name := range spawns(next[0]) {
			if !seen[name] {
				seen[name] = true
				next = append(next, name)
			}
		}
	}
	return false
}

func validateName(name string) error {
	if len(name) > MaxName || !utf8.ValidString(name) || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\n\r") ||
		strings.ContainsFunc(name, unicode.IsControl) {
		return ErrBadName
	}
	return nil
}

func validateEmail(email string) error {
	if len(email) > MaxEmail || !utf8.ValidString(email) || strings.ContainsFunc(email, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return ErrBadEmail
	}
	local, domain, found := strings.Cut(email, "@")
	if !found || strings.Contains(domain, "@") || len(local) == 0 || len(local) > MaxLocal || len(domain) == 0 {
		return ErrBadEmail
	}
	if strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return ErrBadEmail
	}
	for _, r := range local {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune(".!#$%&'*+/=?^_`{|}~-", r)) {
			return ErrBadEmail
		}
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return ErrBadEmail
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return ErrBadEmail
		}
		for _, r := range label {
			if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return ErrBadEmail
			}
		}
	}
	return nil
}

// Env sets the git configuration variables of an environment map: user.name and user.email through
// GIT_CONFIG_COUNT / GIT_CONFIG_KEY_n / GIT_CONFIG_VALUE_n, keeping the entries already there (git's
// credential helpers). It also tells the harness what the agent's instructions say. An identity with
// neither name nor email changes nothing.
func Env(env map[string]string, i Identity) {
	if i.IsZero() {
		return
	}
	count := 0
	if n, err := strconv.Atoi(env["GIT_CONFIG_COUNT"]); err == nil && n > 0 {
		count = n // the entries already there (credential helpers) keep their numbers
	}
	env[fmt.Sprintf("GIT_CONFIG_KEY_%d", count)] = "user.name"
	env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", count)] = i.Name
	count++
	env[fmt.Sprintf("GIT_CONFIG_KEY_%d", count)] = "user.email"
	env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", count)] = i.Email
	count++
	env["GIT_CONFIG_COUNT"] = fmt.Sprint(count)
}
