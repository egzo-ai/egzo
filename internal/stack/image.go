// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/docker/docker/api/types/image"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/names"
)

// ImageAtDigest is the reference a job runs, from the repository ref normalizes to under Docker's rules, at the digest it
// was pinned by (#362, #364, #459). When the engine's own name for the image differs (a Podman local build is named
// localhost/… for a short ref), pinJobImage uses the repository the engine reports from RepoTags instead.
func ImageAtDigest(ref, digest string) (string, error) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", fmt.Errorf("image %q: %w", ref, err)
	}
	return imageAtRepository(reference.Domain(named)+"/"+reference.Path(named), digest)
}

// imageAtRepository builds repository@digest, checking both parts: the repository is the engine's own name for the image
// (or the normalized ref when the engine reports no matching RepoTag), and the digest is sha256:<64 lowercase hex>.
func imageAtRepository(repository, digest string) (string, error) {
	if !names.Digest(digest) {
		return "", fmt.Errorf("image digest %q is not sha256:<64 lowercase hex>", digest)
	}
	if repository == "" {
		return "", fmt.Errorf("image repository is empty")
	}
	return repository + "@" + digest, nil
}

// hasRegistry reports whether ref names a registry: a first path component with a dot or colon, or localhost. A short ref
// such as egzo-spec-agent:4 names no registry, and Podman may name its local image localhost/egzo-spec-agent:4 while Docker
// names it docker.io/library/egzo-spec-agent:4.
func hasRegistry(ref string) bool {
	first, _, _ := strings.Cut(ref, "/")
	if first == ref {
		return false
	}
	return first == "localhost" || strings.ContainsAny(first, ".:")
}

// trimLibrary drops Docker's implicit library/ prefix so a short ref's normalized path compares equal to a Podman local
// RepoTag's path: egzo-spec-agent:4 and localhost/egzo-spec-agent:4 are the same path, without the registry.
func trimLibrary(path string) string {
	return strings.TrimPrefix(path, "library/")
}

// imageRepository picks the repository the engine reports for ref: the inspected image's RepoTag matching ref. A RepoTag
// matches by exact text, by normalized name, or, for a ref without a registry, by path (without Docker's implicit library/)
// and tag. That last case is how a Podman local build `egzo-spec-agent:4` matches `localhost/egzo-spec-agent:4`. When no
// RepoTag matches, the normalized ref is the fallback.
func imageRepository(inspected image.InspectResponse, ref string) (string, error) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", fmt.Errorf("image %q: %w", ref, err)
	}
	fallback := reference.Domain(named) + "/" + reference.Path(named)
	refTagged, ok := reference.TagNameOnly(named).(reference.NamedTagged)
	if !ok {
		return fallback, nil // a digested ref has no tag to match against RepoTags
	}
	registry := hasRegistry(ref)
	bestScore, best := 0, ""
	for _, repoTag := range inspected.RepoTags {
		tagNamed, err := reference.ParseNormalizedNamed(repoTag)
		if err != nil {
			continue
		}
		tagTagged, ok := reference.TagNameOnly(tagNamed).(reference.NamedTagged)
		if !ok || tagTagged.Tag() != refTagged.Tag() {
			continue
		}
		tagDomain, tagPath := reference.Domain(tagNamed), reference.Path(tagNamed)
		score := 0
		switch {
		case repoTag == ref:
			score = 3
		case tagDomain == reference.Domain(named) && tagPath == reference.Path(named):
			score = 2
		case !registry && trimLibrary(tagPath) == trimLibrary(reference.Path(named)):
			score = 1
		default:
			continue
		}
		repository := tagDomain + "/" + tagPath
		if score > bestScore || (score == bestScore && (best == "" || repository < best)) {
			bestScore, best = score, repository
		}
	}
	if best != "" {
		return best, nil
	}
	return fallback, nil
}

// repositoryDigest chooses the repository digest an image will be pinned to, for a repository the engine reports. Only
// digests of that repository count: a tag retagged from another repository does not lend it that repository's digest. A
// multi-architecture image lists both its manifest-list digest and the platform image's digest under the same repository on
// engines such as Podman; the image's Descriptor (when the engine provides one, as Docker does) names the manifest-list
// digest, which is preferred. Without it, the choice is deterministic: the first digest in lexical order.
func repositoryDigest(inspected image.InspectResponse, repository string) (string, error) {
	candidates := map[string]bool{}
	for _, repoDigest := range inspected.RepoDigests {
		repo, digest, found := strings.Cut(repoDigest, "@")
		if !found || !names.Digest(digest) {
			continue
		}
		namedRepo, err := reference.ParseNormalizedNamed(repo)
		if err != nil {
			continue
		}
		if reference.Domain(namedRepo)+"/"+reference.Path(namedRepo) == repository {
			candidates[digest] = true
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("image has no repository digest for %s: the engine reported no digest to pin (an image loaded from an archive, for example); push it to a registry and pull it, or name it as repository@sha256:<digest>", repository)
	}
	if inspected.Descriptor != nil {
		if digest := inspected.Descriptor.Digest.String(); names.Digest(digest) && candidates[digest] {
			return digest, nil
		}
	}
	return slices.Sorted(maps.Keys(candidates))[0], nil
}

// RepositoryDigest chooses the repository digest an image will be pinned to, matching digest repositories against the
// repository the engine reports for ref (see imageRepository).
func RepositoryDigest(inspected image.InspectResponse, ref string) (string, error) {
	repository, err := imageRepository(inspected, ref)
	if err != nil {
		return "", err
	}
	return repositoryDigest(inspected, repository)
}

// pinnedReference is the reference a job template is published with: the repository the engine reports for ref, at the
// chosen repository digest.
func pinnedReference(inspected image.InspectResponse, ref string) (string, error) {
	repository, err := imageRepository(inspected, ref)
	if err != nil {
		return "", err
	}
	digest, err := repositoryDigest(inspected, repository)
	if err != nil {
		return "", err
	}
	return imageAtRepository(repository, digest)
}

// pinJobImages makes sure every job template's image is on the engine (pulling it when it is missing, as agents do) and
// publishes each job template pinned to its repository digest. A template that already names a digest is published as written,
// once the image is on the engine. The pinned image is written into both project and published, so the proxy's policy, the
// snapshot and the published templates all carry it. In a dry run nothing is pulled: a missing image only reports that `up`
// would pull it.
func pinJobImages(ctx context.Context, c *engine.Client, project *config.Resolved, published Published, opts Options, out io.Writer) (bool, error) {
	changed := false
	for _, name := range sortedKeys(project.Jobs) {
		job := project.Jobs[name]
		if opts.DryRun {
			pinned, wouldChange, err := pinJobImageDryRun(ctx, c, name, job.Image, out)
			if err != nil {
				return changed, fmt.Errorf("job %q: %w", name, err)
			}
			if wouldChange {
				changed = true
			}
			if pinned != "" {
				job.Image = pinned
				project.Jobs[name] = job
				if published.Jobs != nil {
					published.Jobs[name] = job
				}
			}
			continue
		}
		pinned, pulled, err := pinJobImage(ctx, c, job.Image)
		if err != nil {
			return changed, fmt.Errorf("job %q: %w", name, err)
		}
		if pulled {
			fmt.Fprintf(out, "pull image %s for job %s\n", job.Image, name)
			changed = true
		}
		if pinned != job.Image {
			job.Image = pinned
			project.Jobs[name] = job
			if published.Jobs != nil {
				published.Jobs[name] = job
			}
		}
	}
	return changed, nil
}

// pinJobImage ensures ref is on the engine and returns the reference a job template is published with: ref as written when
// it already names a digest, else its repository at the chosen repository digest.
func pinJobImage(ctx context.Context, c *engine.Client, ref string) (pinned string, pulled bool, err error) {
	if repository, digest, found := strings.Cut(ref, "@"); found {
		if repository == "" || !names.Digest(digest) {
			return "", false, fmt.Errorf("image %q names a digest that is not sha256:<64 lowercase hex>", ref)
		}
		if _, err := c.API.ImageInspect(ctx, ref); cerrdefs.IsNotFound(err) {
			pulled = true
		} else if err != nil {
			return "", false, err
		}
		if err := ensureImage(ctx, c, ref); err != nil {
			return "", pulled, err
		}
		return ref, pulled, nil
	}
	if _, err := c.API.ImageInspect(ctx, ref); cerrdefs.IsNotFound(err) {
		pulled = true
	} else if err != nil {
		return "", false, err
	}
	if err := ensureImage(ctx, c, ref); err != nil {
		return "", pulled, err
	}
	inspected, err := c.API.ImageInspect(ctx, ref)
	if err != nil {
		return "", pulled, fmt.Errorf("inspect image %q: %w", ref, err)
	}
	pinned, err = pinnedReference(inspected, ref)
	if err != nil {
		return "", pulled, err
	}
	return pinned, pulled, nil
}

// pinJobImageDryRun says what `up` would pin a job's image to without pulling anything. A missing image is reported as one
// `up` would pull; a local image names the digest it would pin.
func pinJobImageDryRun(ctx context.Context, c *engine.Client, name, ref string, out io.Writer) (pinned string, changed bool, err error) {
	if repository, digest, found := strings.Cut(ref, "@"); found {
		if repository == "" || !names.Digest(digest) {
			return "", false, fmt.Errorf("image %q names a digest that is not sha256:<64 lowercase hex>", ref)
		}
		if _, err := c.API.ImageInspect(ctx, ref); cerrdefs.IsNotFound(err) {
			fmt.Fprintf(out, "would pull image %s for job %s\n", ref, name)
			return ref, true, nil
		} else if err != nil {
			return "", false, err
		}
		return ref, false, nil
	}
	inspected, err := c.API.ImageInspect(ctx, ref)
	if cerrdefs.IsNotFound(err) {
		fmt.Fprintf(out, "would pull image %s for job %s\n", ref, name)
		return "", true, nil
	} else if err != nil {
		return "", false, err
	}
	pinned, err = pinnedReference(inspected, ref)
	return pinned, false, err
}
