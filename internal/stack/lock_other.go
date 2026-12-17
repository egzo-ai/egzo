// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

//go:build !linux

package stack

// selfLockLabels writes no machine-readable identity on platforms without /proc: a lease keeps its full TTL.
func selfLockLabels() map[string]string { return nil }

// holderGone cannot prove a holder is gone without the boot id and pid namespace: a lease keeps its full TTL.
func holderGone(map[string]string) bool { return false }
