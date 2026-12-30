// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

//go:build !linux

package harness

// TmpfsBytes is the size of /tmp (the same as /var/tmp, a separate tmpfs of the same size), read when an agent starts. It is unknown outside Linux.
func TmpfsBytes() int64 { return 0 }
