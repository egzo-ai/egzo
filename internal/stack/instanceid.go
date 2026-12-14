// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"time"

	"github.com/egzo-ai/egzo/internal/names"
)

// NewInstanceID makes the id of an instance: a ULID, so ids sort by the time they were made. Nothing derives it from the name,
// which can come back; the id never does. A job's id is one too (control makes it with names.NewULID).
func NewInstanceID() string { return names.NewULID() }

func newULID(now time.Time, random func([]byte) (int, error)) string {
	return names.NewULIDAt(now, random)
}
