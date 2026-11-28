// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package claudeahp

import (
	"embed"
	"encoding/json"
	"io/fs"
	"strings"
)

//go:embed all:mod
var modFS embed.FS

// ModFiles are egzo's Claude Code mod (mod/), as files of a plugin directory by path inside it, for the adapter whose socket is socket:
// Claude Code loads the directory with --plugin-dir.
func ModFiles(socket string) map[string][]byte {
	quoted, _ := json.Marshal(socket)
	out := map[string][]byte{}
	_ = fs.WalkDir(modFS, "mod", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := modFS.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".ts") {
			// the socket's path, as a string literal of the module
			data = []byte(strings.ReplaceAll(string(data), "'__EGZO_SOCKET__'", string(quoted)))
		}
		out[strings.TrimPrefix(path, "mod/")] = data
		return nil
	})
	return out
}
