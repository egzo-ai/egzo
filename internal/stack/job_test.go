// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import "testing"

func TestImageAtDigestKeepsTheRepositoryAndPinsTheDigest(t *testing.T) {
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := map[string]string{
		"alpine:3":                       "docker.io/library/alpine",
		"docker.io/library/alpine:3":     "docker.io/library/alpine",
		"ghcr.io/acme/tool:v1":           "ghcr.io/acme/tool",
		"example.com:5000/acme/tool:1.2": "example.com:5000/acme/tool",
		"alpine@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": "docker.io/library/alpine",
	}
	for ref, repository := range cases {
		got, err := ImageAtDigest(ref, digest)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if want := repository + "@" + digest; got != want {
			t.Errorf("%s = %q, want %q", ref, got, want)
		}
	}
	if _, err := ImageAtDigest("alpine:3", "not-a-digest"); err == nil {
		t.Error("a digest that is not sha256 was accepted")
	}
}

func TestABundlePathStaysInsideTheBundle(t *testing.T) {
	for _, path := range []string{"run.sh", "sub/run.sh", "a/b/c.sh"} {
		if !safeJobPath(path) {
			t.Errorf("%q was refused", path)
		}
	}
	for _, path := range []string{"", "/run.sh", "../run.sh", "sub/../../run.sh", "sub//run.sh", "run\\sh", "dir/"} {
		if safeJobPath(path) {
			t.Errorf("%q was accepted", path)
		}
	}
}
