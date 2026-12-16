// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/image"
)

const (
	imageDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	otherDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	thirdDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	alpineRepo  = "docker.io/library/alpine"
	otherRepo   = "docker.io/library/other"
)

func inspectFromJSON(t *testing.T, text string) image.InspectResponse {
	t.Helper()
	var inspected image.InspectResponse
	if err := json.Unmarshal([]byte(text), &inspected); err != nil {
		t.Fatal(err)
	}
	return inspected
}

func TestRepositoryDigestPicksTheDigestToPin(t *testing.T) {
	// One repository digest: it is the one.
	one := inspectFromJSON(t, `{"RepoDigests":["`+alpineRepo+`@`+imageDigest+`"]}`)
	if got, err := RepositoryDigest(one, "alpine:3"); err != nil || got != imageDigest {
		t.Errorf("one repo digest: %q %v", got, err)
	}

	// A multi-arch image lists both its manifest-list digest and its platform digest of the same repository. The image's
	// Descriptor names the manifest-list digest, which wins over the platform digest whatever order RepoDigests has.
	for _, order := range [][]string{
		{alpineRepo + "@" + otherDigest, alpineRepo + "@" + imageDigest},
		{alpineRepo + "@" + imageDigest, alpineRepo + "@" + otherDigest},
	} {
		body, _ := json.Marshal(map[string]any{
			"RepoDigests": order,
			"Descriptor":  map[string]any{"mediaType": "application/vnd.oci.image.index.v1+json", "digest": imageDigest},
		})
		var multi image.InspectResponse
		if err := json.Unmarshal(body, &multi); err != nil {
			t.Fatal(err)
		}
		if got, err := RepositoryDigest(multi, "alpine:3"); err != nil || got != imageDigest {
			t.Errorf("list and platform digests (%v): %q %v", order, got, err)
		}
	}

	// Without a Descriptor (as on Podman), the choice is deterministic and independent of the order the engine lists them.
	first := inspectFromJSON(t, `{"RepoDigests":["`+alpineRepo+`@`+otherDigest+`","`+alpineRepo+`@`+imageDigest+`"]}`)
	second := inspectFromJSON(t, `{"RepoDigests":["`+alpineRepo+`@`+imageDigest+`","`+alpineRepo+`@`+otherDigest+`"]}`)
	a, errA := RepositoryDigest(first, "alpine:3")
	b, errB := RepositoryDigest(second, "alpine:3")
	if errA != nil || errB != nil || a != b || (a != imageDigest && a != otherDigest) {
		t.Errorf("deterministic choice: %q %v / %q %v", a, errA, b, errB)
	}

	// A digest of another repository is ignored, even when its digest is the one a Descriptor names; the reference's own
	// repository digest is chosen instead.
	other := inspectFromJSON(t, `{"RepoDigests":["`+otherRepo+`@`+imageDigest+`","`+alpineRepo+`@`+otherDigest+`"],
		"Descriptor":{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"`+imageDigest+`"}}`)
	if got, err := RepositoryDigest(other, "alpine:3"); err != nil || got != otherDigest {
		t.Errorf("a digest of another repository: %q %v", got, err)
	}
	for _, ref := range []string{"registry.example/app:1", "registry.example/app@" + thirdDigest} {
		foreign := inspectFromJSON(t, `{"RepoDigests":["`+otherRepo+`@`+imageDigest+`"]}`)
		if _, err := RepositoryDigest(foreign, ref); err == nil || !strings.Contains(err.Error(), "no repository digest") {
			t.Errorf("%s: a digest of another repository was taken: %v", ref, err)
		}
	}

	// No repository digest at all, as for a locally built image: refused with why.
	if _, err := RepositoryDigest(image.InspectResponse{}, "alpine:3"); err == nil || !strings.Contains(err.Error(), "no repository digest") {
		t.Errorf("no digest: %v", err)
	}
	if _, err := RepositoryDigest(inspectFromJSON(t, `{"RepoDigests":["`+alpineRepo+`@not-a-digest"]}`), "alpine:3"); err == nil {
		t.Error("a malformed digest was taken")
	}
}
