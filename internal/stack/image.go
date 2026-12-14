// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/distribution/reference"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/names"
)

// ResolveImageDigest resolves an image reference to the digest it stands for now: the manifest digest the engine knows for a
// local image, or the one the registry gives it, without pulling the image. A job's check resolves the tag it runs with this, so
// the approval covers exactly one image and the job runs exactly that digest (#362, #364). A reference that already names a
// digest is checked and returned.
func ResolveImageDigest(ctx context.Context, c *engine.Client, ref string) (string, error) {
	if _, digest, found := strings.Cut(ref, "@"); found {
		if !names.Digest(digest) {
			return "", fmt.Errorf("image %q names a digest that is not sha256:<64 lowercase hex>", ref)
		}
		return digest, nil
	}
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", fmt.Errorf("image %q: %w", ref, err)
	}
	repository := reference.Domain(named) + "/" + reference.Path(named)
	// A local image knows the digests it was pulled as, but only the one of this reference's repository counts: a tag can have been
	// retagged from another repository, and its digest would be one that repository never served for this name.
	if inspected, err := c.API.ImageInspect(ctx, ref); err == nil {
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
				return digest, nil
			}
		}
	}
	auth := ""
	if data, err := os.ReadFile(filepath.Join(dockerConfigDir(), "config.json")); err == nil {
		auth = registryAuth(ref, data)
	}
	inspected, err := c.API.DistributionInspect(ctx, ref, auth)
	if err != nil {
		return "", fmt.Errorf("the image %q is not here, and its registry did not say which digest it stands for: %w", ref, err)
	}
	digest := inspected.Descriptor.Digest.String()
	if !names.Digest(digest) {
		return "", fmt.Errorf("the registry gave %q digest %q, which is not sha256", ref, digest)
	}
	return digest, nil
}

// ImageAtDigest is the reference an approval shows and a run uses: the repository of ref, by the digest it was resolved to, so a
// tag that moved since the check cannot make the job run another image (#362, #364).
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
