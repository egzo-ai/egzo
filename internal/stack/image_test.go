// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/client"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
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

func TestALocallyBuiltImagePinsTheRepositoryTheEngineReports(t *testing.T) {
	// Podman names a short locally built image localhost/egzo-spec-agent:4 and lists its digest under that repository.
	podman := inspectFromJSON(t, `{"RepoTags":["localhost/egzo-spec-agent:4"],
		"RepoDigests":["localhost/egzo-spec-agent@`+imageDigest+`"]}`)
	if got, err := pinnedReference(podman, "egzo-spec-agent:4"); err != nil || got != "localhost/egzo-spec-agent@"+imageDigest {
		t.Errorf("Podman local build = %q %v, want localhost/egzo-spec-agent@%s", got, err, imageDigest)
	}
	if got, err := RepositoryDigest(podman, "egzo-spec-agent:4"); err != nil || got != imageDigest {
		t.Errorf("Podman local build digest = %q %v", got, err)
	}

	// Docker's containerd image store names the same local build docker.io/library/egzo-spec-agent.
	docker := inspectFromJSON(t, `{"RepoTags":["egzo-spec-agent:4"],
		"RepoDigests":["docker.io/library/egzo-spec-agent@`+otherDigest+`"]}`)
	if got, err := pinnedReference(docker, "egzo-spec-agent:4"); err != nil || got != "docker.io/library/egzo-spec-agent@"+otherDigest {
		t.Errorf("Docker local build = %q %v, want docker.io/library/egzo-spec-agent@%s", got, err, otherDigest)
	}

	// A ref that names a registry matches that registry's RepoTag, never a localhost tag of the same path.
	registry := inspectFromJSON(t, `{"RepoTags":["localhost:5000/app:1","localhost/app:1"],
		"RepoDigests":["localhost:5000/app@`+imageDigest+`","localhost/app@`+otherDigest+`"]}`)
	if got, err := pinnedReference(registry, "localhost:5000/app:1"); err != nil || got != "localhost:5000/app@"+imageDigest {
		t.Errorf("explicit registry = %q %v, want localhost:5000/app@%s", got, err, imageDigest)
	}
	// A ref with no registry may name a Docker Hub path whose RepoTag is normalized under docker.io.
	hub := inspectFromJSON(t, `{"RepoTags":["docker.io/library/alpine:3"],
		"RepoDigests":["docker.io/library/alpine@`+imageDigest+`"]}`)
	if got, err := pinnedReference(hub, "alpine:3"); err != nil || got != "docker.io/library/alpine@"+imageDigest {
		t.Errorf("Docker Hub ref = %q %v", got, err)
	}
}

func inspectClient(t *testing.T, status int, body string) *engine.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	api, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	return &engine.Client{API: api}
}

func TestDryRunPinsALocalImageWithoutPulling(t *testing.T) {
	c := inspectClient(t, http.StatusOK, `{"RepoTags":["localhost/egzo-spec-agent:4"],
		"RepoDigests":["localhost/egzo-spec-agent@`+imageDigest+`"]}`)
	var out bytes.Buffer
	pinned, changed, err := pinJobImage(context.Background(), c, "prod-deploy", "egzo-spec-agent:4", true, &out)
	if err != nil || changed || pinned != "localhost/egzo-spec-agent@"+imageDigest || out.Len() != 0 {
		t.Errorf("dry run of a local image = %q changed=%v err=%v out=%q", pinned, changed, err, out.String())
	}

	missing := inspectClient(t, http.StatusNotFound, `{"message":"No such image"}`)
	out.Reset()
	pinned, changed, err = pinJobImage(context.Background(), missing, "prod-deploy", "egzo-spec-agent:4", true, &out)
	if err != nil || !changed || pinned != "" || !strings.Contains(out.String(), "would pull image egzo-spec-agent:4 for job prod-deploy") {
		t.Errorf("dry run of a missing image = %q changed=%v err=%v out=%q", pinned, changed, err, out.String())
	}
}

func TestDryRunReportsAJobImageItWouldBuildAndDoesNotPullIt(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ctx"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ctx", "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	project := &config.Resolved{Name: "proj", Agents: map[string]config.ResolvedAgent{}, Jobs: map[string]config.ResolvedJob{"deploy": {
		ResolvedContainer: config.ResolvedContainer{Build: &config.ResolvedBuild{Context: "ctx", Dockerfile: "Dockerfile"}, Egress: "default"},
		Timeout:           "10m",
	}}}
	published, err := Publish(project, dir, "egzo:1", "", "1000:1000")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	// Every inspect answers 404: the tag is not on the engine, so the dry run only reports that it would build it.
	c := inspectClient(t, http.StatusNotFound, `{"message":"No such image"}`)
	changed, err := upImages(context.Background(), c, project, dir, published, Options{DryRun: true}, &out)
	if err != nil || !changed {
		t.Fatalf("upImages = %v, %v", changed, err)
	}
	want := "would build image " + published.Jobs["deploy"].Image + " for job deploy"
	if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "pull image") {
		t.Errorf("dry run output = %q, want %q and no pull", out.String(), want)
	}
}
