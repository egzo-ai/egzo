// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package engine

import "github.com/docker/docker/api/types/network"

// GatewayModeIPv4 is the Docker bridge option that decides what the host is on a network. "isolated", allowed on an internal network
// only (Docker 28 and later), gives the bridge no address: the host is not on the network at all, so a container there cannot reach a
// server that listens on every address of the host (sshd, a dev server, an engine's TCP socket) through the network's gateway.
// Containers still reach each other, by address and by name. Podman does not know the option and ignores it: its rootless networks
// live in a namespace of their own, where the gateway is not the host, and its internal networks forward nothing out of it.
const GatewayModeIPv4 = "com.docker.network.bridge.gateway_mode_ipv4"

// NetworkOptions is how egzo creates a bridge network. An internal one has no route out and no address of the host's on it: what is on
// it reaches only what else is on it. No egzo network has IPv6, whatever the engine's default for new networks says.
func NetworkOptions(internal bool, labels map[string]string) network.CreateOptions {
	ipv6 := false
	options := network.CreateOptions{Driver: "bridge", Internal: internal, EnableIPv6: &ipv6, Labels: labels}
	if internal {
		options.Options = map[string]string{GatewayModeIPv4: "isolated"}
	}
	return options
}
