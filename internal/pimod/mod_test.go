// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package pimod

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestTheExtensionAndItsMappingCarryTheSocketAndNoPlaceholder(t *testing.T) {
	extension := string(Extension("/tmp/egzo/pi/extension.sock"))
	if !strings.Contains(extension, `const SOCKET = "/tmp/egzo/pi/extension.sock"`) || strings.Contains(extension, "__EGZO_SOCKET__") {
		t.Error("the extension does not name the helper socket")
	}
	if !strings.Contains(extension, `from "./egzo-ahp-mapping.mjs"`) {
		t.Error("the extension does not import its mapping module")
	}
	mapping := string(Mapping())
	for _, want := range []string{"export function textOf", "export function blockOf", "export function turnEndEvent", "export function sendChoice", "export function toolExecutionStartEvents"} {
		if !strings.Contains(mapping, want) {
			t.Errorf("the mapping module lacks %s", want)
		}
	}
}

func TestTheMappingHelpersMatchTheExtension(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is required to run the pi mapping tests in CI")
		}
		t.Skip("node is not installed")
	}
	cmd := exec.Command(node, "--test", "mapping.test.mjs", "extension.test.mjs")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the mapping tests failed: %v\n%s", err, out)
	}
}
