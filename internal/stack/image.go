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

// prepareImages makes the image of every template ready, through one path for agents and jobs alike: it builds the image of a
// template with a build, pulls a job's image when it is missing, then pins each job template to its image's digest, and finally
// removes the images earlier builds of the project left. An agent's pulled image waits for its spawn, as it always has. The
// pinned image is written into both project and published, so the proxy's policy, the snapshot and the published templates all
// carry it; the published job keeps no build, since the image it pins is what the build made. In a dry run nothing is built or
// pulled: `up` only says what it would do. It returns whether it built, pulled or removed anything.
func prepareImages(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, published Published, opts Options, out io.Writer) (bool, error) {
	keep := map[string]bool{}
	changed := false
	for _, template := range project.Containers() {
		image := published.Templates[template.Name].Image
		if template.Kind == "job" {
			image = published.Jobs[template.Name].Image
		}
		if template.Build != nil {
			keep[image] = true
			built, err := buildTemplate(ctx, c, project, dir, template, image, opts, out)
			changed = changed || built
			if err != nil {
				return changed, err
			}
		}
		if template.Kind != "job" {
			continue
		}
		pinned, pulled, err := pinImage(ctx, c, template, image, opts.DryRun, out)
		changed = changed || pulled
		if err != nil {
			return changed, fmt.Errorf("%s: %w", template.Subject(), err)
		}
		if pinned != "" {
			job := project.Jobs[template.Name]
			job.Image = pinned
			project.Jobs[template.Name] = job
			job.Build = nil
			published.Jobs[template.Name] = job
		}
	}
	if opts.DryRun {
		return changed, nil
	}
	removed, err := removeBuilds(ctx, c, project.Name, keep, out)
	return changed || removed, err
}

// pinImage makes sure a job's image is on the engine, pulling it when it is missing (as agents do), and returns the reference
// the job template is published with: ref as written when it already names a digest; for an image `up` built, its repository at
// the image's own digest (its ID), since a local build has no repository digest; else its repository at the chosen repository
// digest. In a dry run a missing image is only reported, and pinned is "" unless ref names its digest.
func pinImage(ctx context.Context, c *engine.Client, template config.TemplateContainer, ref string, dryRun bool, out io.Writer) (pinned string, pulled bool, err error) {
	repository, digest, atDigest := strings.Cut(ref, "@")
	if atDigest && (repository == "" || !names.Digest(digest)) {
		return "", false, fmt.Errorf("image %q names a digest that is not sha256:<64 lowercase hex>", ref)
	}
	inspected, err := c.API.ImageInspect(ctx, ref)
	if cerrdefs.IsNotFound(err) {
		switch {
		case template.Build != nil && dryRun: // `up` said it would build it
			return "", false, nil
		case dryRun:
			fmt.Fprintf(out, "would pull image %s for job %s\n", ref, template.Name)
			if atDigest {
				return ref, true, nil
			}
			return "", true, nil
		}
		if err := ensureImage(ctx, c, ref); err != nil {
			return "", false, err
		}
		fmt.Fprintf(out, "pull image %s for job %s\n", ref, template.Name)
		pulled = true
		inspected, err = c.API.ImageInspect(ctx, ref)
	}
	if err != nil {
		return "", pulled, fmt.Errorf("inspect image %q: %w", ref, err)
	}
	switch {
	case atDigest:
		return ref, pulled, nil
	case template.Build != nil:
		pinned, err = imageAtRepository(ref[:strings.LastIndex(ref, ":")], inspected.ID) // the tag `up` gave it
	default:
		pinned, err = pinnedReference(inspected, ref)
	}
	return pinned, pulled, err
}
