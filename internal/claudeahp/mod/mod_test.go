// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package mod

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestFilesReplaceTheSocketAndTranscriptPaths(t *testing.T) {
	files := Files("/tmp/egzo/extension.sock", "/home/agent/.claude/projects/p/session.jsonl")
	module := string(files["hooks/register.ts"])
	if !strings.Contains(module, `const SOCKET = "/tmp/egzo/extension.sock"`) || strings.Contains(module, "__EGZO_SOCKET__") {
		t.Errorf("the module does not name the socket")
	}
	if !strings.Contains(module, `const TRANSCRIPT = "/home/agent/.claude/projects/p/session.jsonl"`) || strings.Contains(module, "__EGZO_TRANSCRIPT__") {
		t.Errorf("the module does not name the transcript")
	}
	if _, ok := files["hooks/mapping.js"]; !ok {
		t.Error("the mapping module is not written with the plugin")
	}
	if _, ok := files["hooks/mapping.test.mjs"]; ok {
		t.Error("the mapping test is not part of the plugin")
	}
}

func TestTheMappingHelpersMatchTheMod(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is required to run the Claude mapping tests in CI")
		}
		t.Skip("node is not installed")
	}
	cmd := exec.Command(node, "--test", "hooks/mapping.test.mjs")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the mapping tests failed: %v\n%s", err, out)
	}
}
