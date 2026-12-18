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

// prepareImages is `up`'s one image path, for agents and jobs alike. A template with a build gets its image built when the tag is
// not on the engine; every job template's image, built or named, is then made present (pulled when missing) and published pinned
// to its repository digest, in both project and published, so the proxy's policy, the snapshot and the published templates carry
// it. A template that already names a digest is published as written, once the image is on the engine. Images earlier builds of
// the project left are removed. In a dry run nothing is built or pulled: it only reports what `up` would do. It returns whether
// it built, pulled, pinned or removed anything.
func prepareImages(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, published Published, opts Options, out io.Writer) (bool, error) {
	keep := map[string]bool{}
	changed := false
	for _, t := range templateImages(project) {
		ref := t.Image
		if t.Build != nil {
			tag := published.imageOf(t)
			keep[tag], ref = true, tag
			built, err := buildMissing(ctx, c, project.Name, dir, t, tag, opts, out)
			changed = changed || built
			if err != nil {
				return changed, err
			}
			if built && opts.DryRun {
				continue // nothing to pin yet: the image is not there
			}
		}
		if !t.job {
			continue
		}
		pinned, missing, err := pinImage(ctx, c, ref, !opts.DryRun)
		if err != nil {
			return changed, fmt.Errorf("%s: %w", t.subject, err)
		}
		if missing && t.Build == nil {
			changed = true
			fmt.Fprintf(out, "%s image %s for job %s\n", map[bool]string{true: "would pull", false: "pull"}[opts.DryRun], ref, t.name)
		}
		if job := project.Jobs[t.name]; pinned != "" && pinned != job.Image {
			job.Image = pinned
			project.Jobs[t.name], published.Jobs[t.name] = job, job
		}
	}
	if opts.DryRun {
		return changed, nil
	}
	removed, err := removeBuilds(ctx, c, project.Name, keep, out)
	return changed || removed, err
}

// buildMissing builds a template's image under tag unless the engine has it, and says whether it did (in a dry run, whether it
// would).
func buildMissing(ctx context.Context, c *engine.Client, project, dir string, t templateImage, tag string, opts Options, out io.Writer) (bool, error) {
	if _, err := c.API.ImageInspect(ctx, tag); err == nil {
		return false, nil
	} else if !cerrdefs.IsNotFound(err) {
		return false, err
	}
	if opts.DryRun {
		fmt.Fprintf(out, "would build image %s for %s\n", tag, t.subject)
		return true, nil
	}
	plan, err := planBuild(project, dir, t, opts.HarnessPrefix)
	if err != nil {
		return true, err
	}
	if plan.Tag != tag {
		return true, fmt.Errorf("%s: the build context changed while `up` ran: run it again", t.subject)
	}
	fmt.Fprintf(out, "build image %s for %s\n", tag, t.subject)
	return true, buildImage(ctx, c, plan, out)
}

// pinImage returns the reference a job template is published with for ref: ref as written when it already names a digest, else
// its repository at the chosen repository digest. With pull it first makes sure the image is on the engine; without, it only says
// whether it is missing, and a missing image that names no digest has nothing to pin.
func pinImage(ctx context.Context, c *engine.Client, ref string, pull bool) (pinned string, missing bool, err error) {
	repository, digest, digested := strings.Cut(ref, "@")
	if digested && (repository == "" || !names.Digest(digest)) {
		return "", false, fmt.Errorf("image %q names a digest that is not sha256:<64 lowercase hex>", ref)
	}
	inspected, err := c.API.ImageInspect(ctx, ref)
	if missing = cerrdefs.IsNotFound(err); err != nil && !missing {
		return "", false, err
	}
	if missing && pull {
		if err = ensureImage(ctx, c, ref); err == nil && !digested {
			inspected, err = c.API.ImageInspect(ctx, ref)
		}
		if err != nil {
			return "", true, err
		}
	}
	switch {
	case digested:
		return ref, missing, nil
	case missing && !pull:
		return "", true, nil
	}
	pinned, err = pinnedReference(inspected, ref)
	return pinned, missing, err
}
