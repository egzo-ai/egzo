// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestATemplatesRuntimeIsReadFromTheSnapshotsMappingOrItsName(t *testing.T) {
	for _, tc := range []struct{ name, yaml, want string }{
		{"the resolved snapshot's mapping", "config:\n  agents:\n    coder:\n      runtime:\n        name: kata\n        disk: 8GB\n", "kata"},
		{"a bare runtime name", "config:\n  agents:\n    coder:\n      runtime: runsc\n", "runsc"},
		{"no runtime", "config:\n  agents:\n    coder:\n      harness: claude-code\n", ""},
		{"null", "config:\n  agents:\n    coder:\n      runtime: null\n", ""},
		{"a scalar that is not a name", "config:\n  agents:\n    coder:\n      runtime: 1\n", ""},
		{"a sequence", "config:\n  agents:\n    coder:\n      runtime: [kata]\n", ""},
		{"a mapping whose name is not a string", "config:\n  agents:\n    coder:\n      runtime: {name: [kata]}\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var snap snapshotFile
			if err := yaml.Unmarshal([]byte(tc.yaml), &snap); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got := snap.Config.Agents["coder"].Runtime.Name; got != tc.want {
				t.Errorf("runtime = %q, want %q", got, tc.want)
			}
		})
	}
}
