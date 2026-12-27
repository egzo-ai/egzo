// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vaultspec

import (
	"fmt"
	"regexp"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type envSpec struct{}

func init() { register(envSpec{}) }

func (envSpec) Name() string { return EnvBackend }

func (envSpec) OptionNames() []string { return nil }

func (envSpec) ValidateOptions(options map[string]string) (Settings, string) {
	if key := firstOption(options); key != "" {
		return nil, fmt.Sprintf("option %q is not valid for the built-in env vault (env is built in and takes no options)", key)
	}
	return nil, ""
}

func (envSpec) SecretNameProblem(name string) string {
	if !envName.MatchString(name) {
		return "is not an environment variable name (letters, digits and '_', not starting with a digit)"
	}
	return ""
}

func (envSpec) SecretKeyCommand(_ Settings, name string) string {
	return fmt.Sprintf("export %s=$(openssl rand -hex 32)", name)
}

func (envSpec) SecretKeyExample(_ Settings, _ string) (string, string) {
	const name = "EGZO_PROJECT_SECRET_KEY"
	return name, fmt.Sprintf("export %s=$(openssl rand -hex 32)", name)
}

func (envSpec) SecretKeyNote(Settings, string) string { return "" }
