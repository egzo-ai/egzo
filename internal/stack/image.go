// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	// A local image knows the digest it was pulled as, which the engine's distribution call would ask the registry for again.
	if inspected, err := c.API.ImageInspect(ctx, ref); err == nil {
		for _, repoDigest := range inspected.RepoDigests {
			if _, digest, found := strings.Cut(repoDigest, "@"); found && names.Digest(digest) {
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
