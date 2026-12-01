// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package version

import "testing"

func TestReleasesAreOrderedAndADevelopmentBuildIsNot(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
		ok   bool
	}{
		{"1.0.0", "1.0.0", 0, true}, {"0.9.0", "1.0.0", -1, true}, {"1.10.0", "1.9.3", 1, true}, {"v1.2.3", "1.2.3", 0, true},
		{"1.0.0-rc.1", "1.0.0", -1, true}, {"1.0.0-rc.2", "1.0.0-rc.1", 1, true}, {"dev", "1.0.0", 0, false}, {"1.0", "1.0.0", 0, false},
		{"0.0.1", "dev", 0, false},
	} {
		if got, ok := Compare(c.a, c.b); got != c.want || ok != c.ok {
			t.Errorf("Compare(%q, %q) = %d, %v", c.a, c.b, got, ok)
		}
	}
}
