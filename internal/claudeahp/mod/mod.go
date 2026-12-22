// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package mod is egzo's Claude Code mod: the Claude-specific extension side of the harness-agnostic AHP helper (internal/ahphelper), a plugin directory
// Claude Code's TUI loads with --plugin-dir. It holds the files only, with nothing to import, so the harness plan can write them.
package mod

import (
	"embed"
	"encoding/json"
	"io/fs"
	"strings"
)

//go:embed .claude-plugin/plugin.json hooks/hooks.json hooks/register.ts
var files embed.FS

// Files are the mod's files by path inside the plugin directory, for the helper whose Unix socket is socket.
func Files(socket string) map[string][]byte {
	quoted, _ := json.Marshal(socket)
	out := map[string][]byte{}
	_ = fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := files.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".ts") {
			// the socket's path, as a string literal of the module
			data = []byte(strings.ReplaceAll(string(data), "'__EGZO_SOCKET__'", string(quoted)))
		}
		out[path] = data
		return nil
	})
	return out
}
