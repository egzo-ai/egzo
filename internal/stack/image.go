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

// ensureImages makes sure every template's image is on the engine, through the one path agents and jobs share, and
// publishes each job template pinned to its repository digest: an agent's build is built, as is a job's, and a job's
// image (built or named) is then pinned to its digest exactly as a pulled image was — the approval binds that digest and
// the link checks it is on the engine before a run. A job template that already names a digest is published as written,
// once the image is on the engine. The pinned image is written into both project and published, so the proxy's policy, the
// snapshot and the published templates all carry it, and a built job's build is spent (cleared): nothing rebuilds it
// later, the digest is what runs. In a dry run nothing is pulled or built: a missing image only reports that `up` would
// pull or build it. It returns whether anything changed, and removes the build tags earlier builds of the project left.
func ensureImages(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, published Published, opts Options, out io.Writer) (bool, error) {
	keep := map[string]bool{}
	changed := false
	for _, name := range sortedKeys(project.Agents) {
		agent := project.Agents[name]
		if agent.Build == nil {
			continue
		}
		tag := published.Templates[name].Image
		keep[tag] = true
		built, err := ensureBuiltImage(ctx, c, tag, fmt.Sprintf("agent %q", name), func() (*buildPlan, error) {
			return planBuild(project.Name, dir, fmt.Sprintf("agent %q", name), name, agent.Build, agent.Harness, opts.HarnessPrefix)
		}, opts, out)
		if err != nil {
			return changed, err
		}
		changed = changed || built
	}
	for _, name := range sortedKeys(project.Jobs) {
		job := project.Jobs[name]
		if job.Build != nil {
			tag := job.Image // Publish set it to the tag the build is made under
			keep[tag] = true
			built, err := ensureBuiltImage(ctx, c, tag, fmt.Sprintf("job %q", name), func() (*buildPlan, error) {
				return planBuild(project.Name, dir, fmt.Sprintf("job %q", name), "job-"+name, job.Build, "", opts.HarnessPrefix)
			}, opts, out)
			if err != nil {
				return changed, err
			}
			changed = changed || built
			if opts.DryRun {
				continue
			}
			pinned, err := pinBuiltImage(ctx, c, tag)
			if err != nil {
				return changed, fmt.Errorf("job %q: %w", name, err)
			}
			job.Image, job.Build = pinned, nil
			project.Jobs[name] = job
			if published.Jobs != nil {
				published.Jobs[name] = job
			}
			continue
		}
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
	if opts.DryRun {
		return changed, nil
	}
	removed, err := removeBuilds(ctx, c, project.Name, keep, out)
	return changed || removed, err
}

// pinBuiltImage returns the reference a job template built by `up` is pinned to, from the image on the engine under its
// build tag: its repository at the digest the engine reports for it, as for a pulled image.
func pinBuiltImage(ctx context.Context, c *engine.Client, ref string) (string, error) {
	inspected, err := c.API.ImageInspect(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("inspect image %q: %w", ref, err)
	}
	return pinnedBuiltReference(inspected, ref)
}

// pinnedBuiltReference pins a locally built image: by its repository digest when the engine reports one, else by the
// image's own digest (its Id), which is how the engine knows a local build that no registry digest names. Such an image
// must stay on the engine: it cannot be pulled back if it is removed or pruned.
func pinnedBuiltReference(inspected image.InspectResponse, ref string) (string, error) {
	if pinned, err := pinnedReference(inspected, ref); err == nil {
		return pinned, nil
	}
	repository, err := imageRepository(inspected, ref)
	if err != nil {
		return "", err
	}
	return imageAtRepository(repository, inspected.ID)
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
