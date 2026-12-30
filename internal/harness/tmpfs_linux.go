// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

//go:build linux

package harness

import "golang.org/x/sys/unix"

// TmpfsBytes is the size of /tmp (the same as /var/tmp, a separate tmpfs of the same size), read when an agent starts.
func TmpfsBytes() int64 { return tmpfsBytes("/tmp") }

func tmpfsBytes(path string) int64 {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil || stat.Bsize <= 0 || stat.Blocks > uint64(^uint64(0)>>1)/uint64(stat.Bsize) {
		return 0
	}
	return int64(stat.Blocks) * int64(stat.Bsize)
}
