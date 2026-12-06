// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"encoding/hex"

	"github.com/egzo-ai/egzo/internal/seal"
)

// standInPrefix starts every stand-in of a placeholder service.
const standInPrefix = "egzo-ph-"

// StandIn is the stand-in of an instance for a service: what the agent holds in the service's variable and sends where its
// client sends the key, and what the proxy swaps for the secret on that agent's requests alone. It is derived from the
// project's secret key, the instance's id and the service's name, so nothing keeps it: a proxy started again knows it as
// soon as it is given the policy, another instance's differs, and nobody without the secret key can compute it.
func StandIn(keys *seal.Keys, instance, service string) string {
	sum := keys.Sum(seal.UseStandIn, []byte(instance+"\x00"+service))
	return standInPrefix + hex.EncodeToString(sum[:16])
}

// withStandIns gives each substitution the stand-in of instance. Without the secret key there is none, and nothing is swapped.
func (s *Server) withStandIns(subs []Substitution, instance string) []Substitution {
	keys := s.keys.Load()
	if keys == nil || instance == "" {
		return nil
	}
	out := make([]Substitution, 0, len(subs))
	for _, sub := range subs {
		sub.Placeholder = StandIn(keys, instance, sub.Service)
		out = append(out, sub)
	}
	return out
}

// StandInsOf maps each placeholder service of a bound agent's profile to the agent's stand-in for it: what spawn gives the
// agent. ok is false for an agent that is not bound, or before a policy with the secret key is loaded.
func (s *Server) StandInsOf(agent string) (standIns map[string]string, ok bool) {
	current, policy, keys := s.agents.Load(), s.policy.Load(), s.keys.Load()
	if current == nil || policy == nil || keys == nil {
		return nil, false
	}
	binding, bound := (*current)[agent]
	if !bound {
		return nil, false
	}
	standIns = map[string]string{}
	for _, service := range policy.Profiles[binding.Profile].Services {
		if service.swaps() {
			standIns[service.Name] = StandIn(keys, binding.Instance, service.Name)
		}
	}
	return standIns, true
}
