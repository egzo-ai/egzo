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

// upImages makes every template's image present on the engine and pins each job template's image to its repository digest:
// it builds the images of agent and job templates with a build whose tag is not on the engine, ensures each job template's
// image is on the engine (pulling it when missing, as for agents), then pins it to that digest. A dry run builds and pulls
// nothing: it reports what `up` would do, and pins a local image it can inspect. It removes the images earlier builds of the
// project left. It returns whether it built, pulled or removed anything.
func upImages(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, published Published, opts Options, out io.Writer) (bool, error) {
	changed, keep := false, map[string]bool{}
	type imageBuild struct {
		kind, name, tag, harness string
		build                    *config.ResolvedBuild
	}
	var builds []imageBuild
	for _, name := range sortedKeys(project.Agents) {
		if agent := project.Agents[name]; agent.Build != nil {
			builds = append(builds, imageBuild{"agent", name, published.Templates[name].Image, agent.Harness, agent.Build})
		}
	}
	for _, name := range sortedKeys(published.Jobs) {
		if job := published.Jobs[name]; job.Build != nil {
			builds = append(builds, imageBuild{"job", name, job.Image, "", job.Build})
		}
	}
	for _, b := range builds {
		keep[b.tag] = true
		if _, err := c.API.ImageInspect(ctx, b.tag); err == nil {
			continue
		} else if !cerrdefs.IsNotFound(err) {
			return changed, err
		}
		changed = true
		if opts.DryRun {
			fmt.Fprintf(out, "would build image %s for %s %s\n", b.tag, b.kind, b.name)
			continue
		}
		plan, err := planBuild(project.Name, dir, b.kind, b.name, b.build, b.harness, opts.HarnessPrefix)
		if err != nil {
			return changed, err
		}
		if plan.Tag != b.tag {
			return changed, fmt.Errorf("%s %q: the build context changed while `up` ran: run it again", b.kind, b.name)
		}
		fmt.Fprintf(out, "build image %s for %s %s\n", b.tag, b.kind, b.name)
		if err := buildImage(ctx, c, plan, out); err != nil {
			return changed, err
		}
	}
	for _, name := range sortedKeys(published.Jobs) {
		job := published.Jobs[name]
		if opts.DryRun && job.Build != nil {
			if _, err := c.API.ImageInspect(ctx, job.Image); cerrdefs.IsNotFound(err) {
				continue // reported above: nothing to pin until it is built
			} else if err != nil {
				return changed, fmt.Errorf("job %q: %w", name, err)
			}
		}
		pinned, pulled, err := pinJobImage(ctx, c, name, job.Image, opts.DryRun, out)
		if err != nil {
			return changed, fmt.Errorf("job %q: %w", name, err)
		}
		if pulled && !opts.DryRun {
			fmt.Fprintf(out, "pull image %s for job %s\n", job.Image, name)
		}
		changed = changed || pulled
		if pinned != "" && pinned != job.Image {
			job.Image = pinned
			project.Jobs[name] = job
			published.Jobs[name] = job
		}
	}
	if opts.DryRun {
		return changed, nil
	}
	removed, err := removeBuilds(ctx, c, project.Name, keep, out)
	return changed || removed, err
}

// pinJobImage ensures ref is on the engine and returns the reference a job template is published with: ref as written when
// it already names a digest, else its repository at the chosen repository digest. A dry run pulls nothing: a missing image
// is reported as one `up` would pull, and a local image names the digest it would pin.
func pinJobImage(ctx context.Context, c *engine.Client, name, ref string, dryRun bool, out io.Writer) (string, bool, error) {
	repository, digest, digestRef := strings.Cut(ref, "@")
	if digestRef && (repository == "" || !names.Digest(digest)) {
		return "", false, fmt.Errorf("image %q names a digest that is not sha256:<64 lowercase hex>", ref)
	}
	inspected, err := c.API.ImageInspect(ctx, ref)
	missing := cerrdefs.IsNotFound(err)
	if err != nil && !missing {
		return "", false, err
	}
	if missing {
		if dryRun {
			fmt.Fprintf(out, "would pull image %s for job %s\n", ref, name)
			if digestRef {
				return ref, true, nil
			}
			return "", true, nil
		}
		if err := ensureImage(ctx, c, ref); err != nil {
			return "", false, err
		}
		if digestRef {
			return ref, true, nil
		}
		if inspected, err = c.API.ImageInspect(ctx, ref); err != nil {
			return "", false, fmt.Errorf("inspect image %q: %w", ref, err)
		}
	} else if !dryRun {
		if err := ensureImage(ctx, c, ref); err != nil {
			return "", false, err
		}
	}
	if digestRef {
		return ref, missing, nil
	}
	pinned, err := pinnedReference(inspected, ref)
	return pinned, missing, err
}
