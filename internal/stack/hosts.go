// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"

	"github.com/docker/docker/api/types/network"

	"github.com/egzo-ai/egzo/internal/engine"
)

// sidecarAddresses are the addresses control and the proxy have on a network, in the IPv4 subnet the engine gave it
// (instance networks have no IPv6).
func sidecarAddresses(ctx context.Context, c *engine.Client, name string) (control, proxy string, err error) {
	inspected, err := c.API.NetworkInspect(ctx, name, network.InspectOptions{})
	if err != nil {
		return "", "", err
	}
	for _, config := range inspected.IPAM.Config {
		if subnet, err := netip.ParsePrefix(config.Subnet); err == nil && subnet.Addr().Is4() {
			control, proxy = addressesIn(subnet)
			return control, proxy, nil
		}
	}
	return "", "", fmt.Errorf("network %s has no IPv4 subnet", name)
}

// addressesIn places control and the proxy just below the broadcast address of a subnet: the engine hands out the lowest
// free address, so the agent and its relay stay at the bottom. A fixed address does not change when `up` recreates a
// sidecar, where two sidecars recreated in another order could swap automatic ones.
func addressesIn(subnet netip.Prefix) (control, proxy string) {
	base := subnet.Masked().Addr().As4()
	top := binary.BigEndian.Uint32(base[:]) | (1<<(32-subnet.Bits()) - 1) // the broadcast address
	below := func(offset uint32) string {
		var address [4]byte
		binary.BigEndian.PutUint32(address[:], top-offset)
		return netip.AddrFrom4(address).String()
	}
	return below(1), below(2)
}

// connectSidecar joins control or the proxy to a network under its alias, at its fixed address there.
func connectSidecar(ctx context.Context, c *engine.Client, net, container, alias string) error {
	control, proxy, err := sidecarAddresses(ctx, c, net)
	if err != nil {
		return err
	}
	address := control
	if alias == "proxy" {
		address = proxy
	}
	return c.API.NetworkConnect(ctx, net, container, &network.EndpointSettings{
		Aliases: []string{alias}, IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: address},
	})
}

// sidecarHosts are the lines an agent's /etc/hosts gets for control and the proxy: the engine's resolver does not reach
// the guest of a microVM runtime, and one path for every runtime keeps it covered everywhere.
func sidecarHosts(ctx context.Context, c *engine.Client, net string) ([]string, error) {
	control, proxy, err := sidecarAddresses(ctx, c, net)
	if err != nil {
		return nil, err
	}
	return []string{"control:" + control, "proxy:" + proxy}, nil
}
