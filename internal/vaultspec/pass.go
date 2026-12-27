// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vaultspec

import (
	"fmt"
	"strings"
)

type passSpec struct{}

func init() { register(passSpec{}) }

func (passSpec) Name() string { return "pass" }

func (passSpec) OptionNames() []string { return nil }

func (passSpec) ValidateOptions(options map[string]string) (Settings, string) {
	if key := firstOption(options); key != "" {
		return nil, unknownOption(key, "pass", nil)
	}
	return nil, ""
}

func (passSpec) SecretNameProblem(name string) string {
	if strings.HasPrefix(name, "-") {
		return "cannot start with '-' (pass would read it as an option)"
	}
	for _, char := range name {
		if char < 0x20 || char == 0x7f {
			return "cannot contain a control character"
		}
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
		return "cannot start or end with '/'"
	}
	for _, segment := range strings.Split(name, "/") {
		switch segment {
		case "":
			return "cannot have an empty segment"
		case ".", "..":
			return "cannot have a '.' or '..' segment"
		}
	}
	return ""
}

func (passSpec) SecretKeyCommand(_ Settings, name string) string {
	return fmt.Sprintf("openssl rand -hex 32 | pass insert --multiline %s", name)
}

func (passSpec) SecretKeyExample(_ Settings, project string) (string, string) {
	name := "egzo/" + project + "-key"
	return name, fmt.Sprintf("openssl rand -hex 32 | pass insert --multiline %s", name)
}

func (passSpec) SecretKeyNote(Settings, string) string { return "" }
