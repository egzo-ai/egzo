// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/internal/names"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

func mustRequest(method, path string, body io.Reader) *http.Request {
	return httptest.NewRequest(method, path, body)
}

// memoryAppend adds an event to memory only: for building a long history without writing it.
func (s *store) memoryAppend(event Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	event.Seq = s.lastSeq + 1
	event.Time = time.Now().UTC()
	s.add(event)
}

// testID is the instance id a test agent named name has: a deterministic ULID-shaped string, or name itself when it already
// has the form of an instance id.
func testID(name string) string {
	if names.InstanceID(name) {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return strings.ToUpper(hex.EncodeToString(sum[:]))[:26]
}
