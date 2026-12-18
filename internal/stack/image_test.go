// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestABuiltImagePinsByItsDigestWhenTheEngineReportsNone(t *testing.T) {
	// A local build may have no repository digest (Docker's classic store): the image's own digest is what the engine
	// knows it by, under the repository its tag names.
	built := inspectFromJSON(t, `{"Id":"`+imageDigest+`","RepoTags":["localhost/egzo-build/shop-job-deploy:0123456789abcdef"]}`)
	if got, err := pinnedBuiltReference(built, "localhost/egzo-build/shop-job-deploy:0123456789abcdef"); err != nil ||
		got != "localhost/egzo-build/shop-job-deploy@"+imageDigest {
		t.Errorf("built pin = %q %v, want localhost/egzo-build/shop-job-deploy@%s", got, err, imageDigest)
	}
	// With a repository digest the engine reports, that digest wins, as for a pulled image.
	pulled := inspectFromJSON(t, `{"Id":"`+otherDigest+`","RepoTags":["localhost/egzo-build/shop-job-deploy:0123456789abcdef"],
		"RepoDigests":["localhost/egzo-build/shop-job-deploy@`+imageDigest+`"]}`)
	if got, err := pinnedBuiltReference(pulled, "localhost/egzo-build/shop-job-deploy:0123456789abcdef"); err != nil ||
		got != "localhost/egzo-build/shop-job-deploy@"+imageDigest {
		t.Errorf("built pin with a repository digest = %q %v, want the repository digest", got, err)
	}
	if _, err := pinnedBuiltReference(image.InspectResponse{}, "localhost/egzo-build/shop-job-deploy:0123456789abcdef"); err == nil {
		t.Error("a built image with no digest at all was pinned")
	}
}

// builtJobProject is a project with one job template that builds its image, published: its image is the build tag.
func builtJobProject(t *testing.T) (*config.Resolved, Published, string) {
	t.Helper()
	dir := t.TempDir()
	writeTree(t, filepath.Join(dir, "jobctx"), map[string]string{"Dockerfile": "FROM alpine\n"})
	project := &config.Resolved{
		Name:   "shop",
		Egress: map[string]*config.ResolvedProfile{"default": {}},
		Jobs: map[string]config.ResolvedJob{"deploy": {
			Timeout: "5m",
			ResolvedContainer: config.ResolvedContainer{
				Build:  &config.ResolvedBuild{Context: "jobctx", Dockerfile: "Dockerfile"},
				Egress: "default",
			},
		}},
	}
	published := publish(t, project, dir)
	return project, published, dir
}

// inspectEngine serves image inspect from inspect body (or 404 when empty) and an empty image list.
func inspectEngine(t *testing.T, inspect string) *engine.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/images/json"):
			_, _ = w.Write([]byte("[]"))
		case inspect == "":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"No such image"}`))
		default:
			_, _ = w.Write([]byte(inspect))
		}
	}))
	t.Cleanup(server.Close)
	api, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	return &engine.Client{API: api}
}

func TestEnsureImagesPinsABuiltJobToTheBuiltDigest(t *testing.T) {
	project, published, dir := builtJobProject(t)
	tag := published.Jobs["deploy"].Image
	if !strings.HasPrefix(tag, BuildRepository+"shop-job-deploy:") {
		t.Fatalf("published built job image = %q, want its build tag", tag)
	}
	// The tag is already on the engine (built by an earlier `up` that failed before pinning): no build, just the pin.
	c := inspectEngine(t, `{"Id":"`+imageDigest+`","RepoTags":["`+tag+`"]}`)
	var out bytes.Buffer
	if _, err := ensureImages(context.Background(), c, project, dir, published, Options{}, &out); err != nil {
		t.Fatal(err)
	}
	want := "localhost/egzo-build/shop-job-deploy@" + imageDigest
	if job := project.Jobs["deploy"]; job.Image != want || job.Build != nil {
		t.Errorf("project job after pinning = image %q build %+v, want pinned to %q with the build spent", job.Image, job.Build, want)
	}
	if job := published.Jobs["deploy"]; job.Image != want || job.Build != nil {
		t.Errorf("published job after pinning = image %q build %+v, want the same pin", job.Image, job.Build)
	}
}

func TestEnsureImagesDryRunReportsAJobBuildWithoutBuilding(t *testing.T) {
	project, published, dir := builtJobProject(t)
	tag := published.Jobs["deploy"].Image
	c := inspectEngine(t, "")
	var out bytes.Buffer
	changed, err := ensureImages(context.Background(), c, project, dir, published, Options{DryRun: true}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || !strings.Contains(out.String(), "would build image "+tag+` for job "deploy"`) {
		t.Errorf("dry run = changed %v out %q, want a would-build for job deploy", changed, out.String())
	}
	if job := project.Jobs["deploy"]; job.Build == nil || job.Image != tag {
		t.Errorf("a dry run pinned the job: %+v", job.ResolvedContainer)
	}
}

func TestDryRunPinsALocalImageWithoutPulling(t *testing.T) {
	c := inspectClient(t, http.StatusOK, `{"RepoTags":["localhost/egzo-spec-agent:4"],
		"RepoDigests":["localhost/egzo-spec-agent@`+imageDigest+`"]}`)
	var out bytes.Buffer
	pinned, changed, err := pinJobImageDryRun(context.Background(), c, "prod-deploy", "egzo-spec-agent:4", &out)
	if err != nil || changed || pinned != "localhost/egzo-spec-agent@"+imageDigest || out.Len() != 0 {
		t.Errorf("dry run of a local image = %q changed=%v err=%v out=%q", pinned, changed, err, out.String())
	}

	missing := inspectClient(t, http.StatusNotFound, `{"message":"No such image"}`)
	out.Reset()
	pinned, changed, err = pinJobImageDryRun(context.Background(), missing, "prod-deploy", "egzo-spec-agent:4", &out)
	if err != nil || !changed || pinned != "" || !strings.Contains(out.String(), "would pull image egzo-spec-agent:4 for job prod-deploy") {
		t.Errorf("dry run of a missing image = %q changed=%v err=%v out=%q", pinned, changed, err, out.String())
	}
}
