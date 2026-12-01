// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package version holds the build version, set with -ldflags "-X .../version.Version=...".
package version

import (
	"strconv"
	"strings"
)

// Version is the egzo version. Development builds report "dev".
var Version = "dev"

// Compare orders two releases, a against b: -1, 0 or 1, and false when either is not a release (a development build, "dev"). A release is
// MAJOR.MINOR.PATCH with an optional leading v and -prerelease, which comes before the release itself.
func Compare(a, b string) (int, bool) {
	x, xok := parse(a)
	y, yok := parse(b)
	if !xok || !yok {
		return 0, false
	}
	for i := range 3 {
		if x.numbers[i] != y.numbers[i] {
			return sign(x.numbers[i] - y.numbers[i]), true
		}
	}
	switch {
	case x.pre == y.pre:
		return 0, true
	case x.pre == "":
		return 1, true
	case y.pre == "":
		return -1, true
	case x.pre < y.pre:
		return -1, true
	}
	return 1, true
}

type release struct {
	numbers [3]int
	pre     string
}

func parse(s string) (release, bool) {
	s = strings.TrimPrefix(s, "v")
	s, _, _ = strings.Cut(s, "+")
	core, pre, _ := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return release{}, false
	}
	var r release
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || part == "" {
			return release{}, false
		}
		r.numbers[i] = n
	}
	r.pre = pre
	return r, true
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
