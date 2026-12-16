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

// ImageAtDigest is the reference a job runs: the repository of ref, by the digest it was pinned at, so a tag that moved since
// runs nothing but the image the person saw (#362, #364, #459).
func ImageAtDigest(ref, digest string) (string, error) {
	if !names.Digest(digest) {
		return "", fmt.Errorf("image digest %q is not sha256:<64 lowercase hex>", digest)
	}
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", fmt.Errorf("image %q: %w", ref, err)
	}
	return reference.Domain(named) + "/" + reference.Path(named) + "@" + digest, nil
}

// RepositoryDigest chooses the repository digest an image will be pinned to, from the repository digests the engine knows for
// it. Only digests of ref's own repository count: a tag retagged from another repository does not lend it that repository's
// digest. A multi-architecture image lists both its manifest-list digest and the platform image's digest under the same
// repository on engines such as Podman; the image's Descriptor (when the engine provides one, as Docker does) names the
// manifest-list digest, which is preferred. Without it, the choice is deterministic: the first digest in lexical order.
func RepositoryDigest(inspected image.InspectResponse, ref string) (string, error) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", fmt.Errorf("image %q: %w", ref, err)
	}
	repository := reference.Domain(named) + "/" + reference.Path(named)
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
		return "", fmt.Errorf("image %q has no repository digest for %s: it may have been built or loaded locally; push it to a registry, or name it as repository@sha256:<digest>", ref, repository)
	}
	if inspected.Descriptor != nil {
		if digest := inspected.Descriptor.Digest.String(); names.Digest(digest) && candidates[digest] {
			return digest, nil
		}
	}
	return slices.Sorted(maps.Keys(candidates))[0], nil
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
	digest, err := RepositoryDigest(inspected, ref)
	if err != nil {
		return "", pulled, err
	}
	pinned, err = ImageAtDigest(ref, digest)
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
	digest, err := RepositoryDigest(inspected, ref)
	if err != nil {
		return "", false, err
	}
	pinned, err = ImageAtDigest(ref, digest)
	return pinned, false, err
}
