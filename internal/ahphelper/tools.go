// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package ahphelper

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// toolWords is how a tool call reads in the chat: its name for people, what it is about to do, and what it did. An extension supplies
// these with the tool call; a tool it does not describe reads by its own name.
type toolWords struct {
	display, invocation, past string
}

// oneLine flattens the first line of s for a label.
func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] + " …"
	}
	return s
}

// maxResult is the longest tool result the chat keeps, in bytes: a tool can print megabytes, and every snapshot carries them.
const maxResult = 16 << 10

func clipResult(s string) string {
	if len(s) <= maxResult {
		return s
	}
	cut := maxResult
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n… (%d more bytes)", len(s)-cut)
}
