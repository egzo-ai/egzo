// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"

	"github.com/egzo-ai/egzo/internal/engine"
)

const (
	imageDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	otherDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// imageEngine fakes the two image calls a job's check makes: what the engine has locally, and what the registry says.
type imageEngine struct {
	local         bool
	repoDigests   []string // what the local image says it was pulled as
	distribution  bool     // whether the distribution call answers
	distributionN int
}

func (f *imageEngine) client(t *testing.T) *engine.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.45")
		reply := func(code int, body any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(body)
		}
		switch {
		case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
			if !f.local {
				reply(404, map[string]string{"message": "No such image"})
				return
			}
			repoDigests := f.repoDigests
			if len(repoDigests) == 0 {
				repoDigests = []string{"docker.io/library/alpine@" + imageDigest}
			}
			reply(200, map[string]any{"Id": "sha256:local", "RepoDigests": repoDigests})
		case strings.HasPrefix(path, "/distribution/") && strings.HasSuffix(path, "/json"):
			f.distributionN++
			if !f.distribution {
				reply(404, map[string]string{"message": "no such manifest"})
				return
			}
			reply(200, map[string]any{"Descriptor": map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json",
				"digest": otherDigest, "size": 1}})
		default:
			reply(404, map[string]string{"message": "not here"})
		}
	}))
	t.Cleanup(server.Close)
	api, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	return &engine.Client{API: api}
}

func TestAJobsImageResolvesToTheDigestItStandsFor(t *testing.T) {
	ctx := context.Background()
	// A reference that already names a digest is checked, not resolved again.
	if got, err := ResolveImageDigest(ctx, (&imageEngine{}).client(t), "alpine@"+imageDigest); err != nil || got != imageDigest {
		t.Errorf("a digest reference: %q %v", got, err)
	}
	// A local image says the digest it was pulled as, and the registry is not asked.
	local := &imageEngine{local: true}
	if got, err := ResolveImageDigest(ctx, local.client(t), "alpine:3"); err != nil || got != imageDigest {
		t.Errorf("a local image: %q %v", got, err)
	}
	if local.distributionN != 0 {
		t.Errorf("a local image asked the registry %d times", local.distributionN)
	}
	// One the engine does not have is resolved through the registry, without pulling it.
	remote := &imageEngine{distribution: true}
	if got, err := ResolveImageDigest(ctx, remote.client(t), "alpine:3"); err != nil || got != otherDigest || remote.distributionN != 1 {
		t.Errorf("a remote image: %q %v (%d calls)", got, err, remote.distributionN)
	}
	// A local image retagged from another repository does not lend it that repository's digest: the reference's own is asked for.
	retagged := &imageEngine{local: true, distribution: true, repoDigests: []string{
		"docker.io/library/alpine@" + imageDigest, "registry.example/app@" + otherDigest}}
	if got, err := ResolveImageDigest(ctx, retagged.client(t), "registry.example/app:1"); err != nil || got != otherDigest || retagged.distributionN != 0 {
		t.Errorf("a retagged image: %q %v (%d calls)", got, err, retagged.distributionN)
	}
	mismatched := &imageEngine{local: true, distribution: true, repoDigests: []string{"docker.io/library/alpine@" + imageDigest}}
	if got, err := ResolveImageDigest(ctx, mismatched.client(t), "registry.example/app:1"); err != nil || got != otherDigest || mismatched.distributionN != 1 {
		t.Errorf("a local image of another repository: %q %v (%d calls)", got, err, mismatched.distributionN)
	}
	// An image neither the engine nor the registry can name is refused with why.
	if _, err := ResolveImageDigest(ctx, (&imageEngine{}).client(t), "ghost:1"); err == nil || !strings.Contains(err.Error(), "registry did not say") {
		t.Errorf("an unknown image: %v", err)
	}
	if _, err := ResolveImageDigest(ctx, (&imageEngine{}).client(t), "alpine@sha256:nope"); err == nil {
		t.Error("a bad digest reference is taken")
	}
}
