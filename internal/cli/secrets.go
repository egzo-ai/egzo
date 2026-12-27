// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"sort"
)

func sortedSecretRefs(p *project) []string {
	refs := make([]string, 0, len(p.Resolved.Secrets))
	for ref := range p.Resolved.Secrets {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	return refs
}
