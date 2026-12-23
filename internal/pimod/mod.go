// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package pimod holds egzo's pi extension file: the harness-specific half of AHP for pi. It maps pi's extension events to the
// harness-agnostic event vocabulary of internal/ahphelper and takes the helper's commands through pi's own API.
package pimod

import (
	_ "embed"
	"encoding/json"
	"strings"
)

//go:embed extension.js
var extension string

// Extension is the pi extension file with socket as the AHP helper's Unix socket path.
func Extension(socket string) []byte {
	quoted, _ := json.Marshal(socket)
	return []byte(strings.ReplaceAll(extension, "'__EGZO_SOCKET__'", string(quoted)))
}
