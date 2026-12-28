// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vaultspec

import "strings"

type vaultwardenSpec struct{}

func init() { register(vaultwardenSpec{}) }

func (vaultwardenSpec) Name() string { return "vaultwarden" }

func (vaultwardenSpec) OptionNames() []string { return nil }

func (vaultwardenSpec) ValidateOptions(options map[string]string) (Settings, string) {
	if key := firstOption(options); key != "" {
		return nil, unknownOption(key, "vaultwarden", nil)
	}
	return nil, ""
}

func (vaultwardenSpec) SecretNameProblem(name string) string {
	item, field, ok := SplitItemField(name)
	if !ok {
		return "must be <item>/<field> (a Bitwarden item UUID or exact name, then one field; a field name cannot contain '/')"
	}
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

func (vaultwardenSpec) SecretKeyCommand(Settings, string) string {
	return "bw generate -uln --length 64"
}

func (vaultwardenSpec) SecretKeyExample(_ Settings, project string) (string, string) {
	return "egzo-" + project + "-key/password", "bw generate -uln --length 64"
}

func (vaultwardenSpec) SecretKeyNote(_ Settings, secretName string) string {
	item, _, _ := SplitItemField(secretName)
	return "Save the generated password as the password of a login item named " + item + ", then run `bw sync`."
}
