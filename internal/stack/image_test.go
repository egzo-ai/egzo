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

const imageDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// imageEngine fakes the two image calls a job's check makes: what the engine has locally, and what the registry says.
type imageEngine struct {
	local         bool
	distribution  bool // whether the distribution call answers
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
			reply(200, map[string]any{"Id": "sha256:local", "RepoDigests": []string{"docker.io/library/alpine@" + imageDigest}})
		case strings.HasPrefix(path, "/distribution/") && strings.HasSuffix(path, "/json"):
			f.distributionN++
			if !f.distribution {
				reply(404, map[string]string{"message": "no such manifest"})
				return
			}
			reply(200, map[string]any{"Descriptor": map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json",
				"digest": imageDigest, "size": 1}})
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
	if got, err := ResolveImageDigest(ctx, remote.client(t), "alpine:3"); err != nil || got != imageDigest || remote.distributionN != 1 {
		t.Errorf("a remote image: %q %v (%d calls)", got, err, remote.distributionN)
	}
	// An image neither the engine nor the registry can name is refused with why.
	if _, err := ResolveImageDigest(ctx, (&imageEngine{}).client(t), "ghost:1"); err == nil || !strings.Contains(err.Error(), "registry did not say") {
		t.Errorf("an unknown image: %v", err)
	}
	if _, err := ResolveImageDigest(ctx, (&imageEngine{}).client(t), "alpine@sha256:nope"); err == nil {
		t.Error("a bad digest reference is taken")
	}
}
