// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vaultspec

import (
	"sort"
	"strings"
)

// ProtonPassMinVersion is the pass-cli release the Proton Pass backend is written against and tested with.
const ProtonPassMinVersion = "2.8.2"

// ProtonPassSettings is the validated Proton Pass vault option: its 88-character Share ID.
type ProtonPassSettings struct {
	ShareID string
}

type protonPassSpec struct{}

func init() { register(protonPassSpec{}) }

func (protonPassSpec) Name() string { return "proton-pass" }

func (protonPassSpec) OptionNames() []string { return []string{"share_id"} }

func (protonPassSpec) ValidateOptions(options map[string]string) (Settings, string) {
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
	if !IsProtonID(shareID) {
		return nil, "share_id must be the 88-character Share ID that ends in \"==\" (pass-cli vault list shows it)"
	}
	return &ProtonPassSettings{ShareID: shareID}, ""
}

// IsProtonID reports whether value has the form of a Proton Pass Share/Item ID.
func IsProtonID(value string) bool {
	return len(value) == 88 && strings.HasSuffix(value, "==")
}

func (protonPassSpec) SecretNameProblem(name string) string {
	item, field, ok := SplitItemField(name)
	if !ok {
		return "must be <item>/<field> (a Proton Pass item ID or title, then one field; a field name cannot contain '/')"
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

func (protonPassSpec) SecretKeyCommand(settings Settings, name string) string {
	item, _, _ := SplitItemField(name)
	return protonCreateCommand(settings, item)
}

func (protonPassSpec) SecretKeyExample(settings Settings, project string) (string, string) {
	item := "egzo-" + project + "-key"
	return item + "/password", protonCreateCommand(settings, item)
}

func (protonPassSpec) SecretKeyNote(Settings, string) string { return "" }

func protonCreateCommand(settings Settings, title string) string {
	command := "pass-cli item create login"
	if s, ok := settings.(*ProtonPassSettings); ok && s != nil && s.ShareID != "" {
		command += " --share-id=" + s.ShareID
	}
	return command + " --title=" + title + " --generate-password=64,uppercase,symbols"
}

// SplitItemField splits a backend secret name <item>/<field> at the last slash. Item IDs or titles may contain a
// slash (base64 Proton Pass IDs can); the field name cannot.
func SplitItemField(name string) (item, field string, ok bool) {
	index := strings.LastIndex(name, "/")
	if index < 0 {
		return "", "", false
	}
	return name[:index], name[index+1:], true
}
