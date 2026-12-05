// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"sort"

	"github.com/docker/docker/api/types/network"

	"github.com/egzo-ai/egzo/internal/engine"
)

// sidecarOffsets place control and the proxy on an instance network, counted down from the top of its subnet: the
// engine hands out the lowest free address, so the agent and its relay stay at the bottom. A fixed address does not
// change when `up` recreates a sidecar, where two sidecars recreated in another order could swap automatic ones.
var sidecarOffsets = map[string]uint32{"control": 1, "proxy": 2}

// sidecarAddresses are the addresses control and the proxy have on a network, by alias, in the IPv4 subnet the engine
// gave it (instance networks have no IPv6).
func sidecarAddresses(ctx context.Context, c *engine.Client, name string) (map[string]string, error) {
	inspected, err := c.API.NetworkInspect(ctx, name, network.InspectOptions{})
	if err != nil {
		return nil, err
	}
	for _, config := range inspected.IPAM.Config {
		if subnet, err := netip.ParsePrefix(config.Subnet); err == nil && subnet.Addr().Is4() {
			return addressesIn(subnet), nil
		}
	}
	return nil, fmt.Errorf("network %s has no IPv4 subnet", name)
}

func addressesIn(subnet netip.Prefix) map[string]string {
	base := subnet.Masked().Addr().As4()
	top := binary.BigEndian.Uint32(base[:]) | (1<<(32-subnet.Bits()) - 1) // the broadcast address
	addresses := map[string]string{}
	for alias, offset := range sidecarOffsets {
		var address [4]byte
		binary.BigEndian.PutUint32(address[:], top-offset)
		addresses[alias] = netip.AddrFrom4(address).String()
	}
	return addresses
}

// connectSidecar joins control or the proxy to a network under its alias, at its fixed address there.
func connectSidecar(ctx context.Context, c *engine.Client, net, container, alias string) error {
	addresses, err := sidecarAddresses(ctx, c, net)
	if err != nil {
		return err
	}
	return c.API.NetworkConnect(ctx, net, container, &network.EndpointSettings{
		Aliases: []string{alias}, IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: addresses[alias]},
	})
}

// sidecarHosts are the lines an agent's /etc/hosts gets for control and the proxy: the engine's resolver does not reach
// the guest of a microVM runtime, and one path for every runtime keeps it covered everywhere.
func sidecarHosts(ctx context.Context, c *engine.Client, net string) ([]string, error) {
	addresses, err := sidecarAddresses(ctx, c, net)
	if err != nil {
		return nil, err
	}
	var hosts []string
	for alias, address := range addresses {
		hosts = append(hosts, alias+":"+address)
	}
	sort.Strings(hosts)
	return hosts, nil
}
