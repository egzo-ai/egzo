// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"net/netip"
	"testing"
)

func TestSidecarsSitAtTheTopOfTheSubnet(t *testing.T) {
	for subnet, want := range map[string]map[string]string{
		"172.20.0.0/16":   {"control": "172.20.255.254", "proxy": "172.20.255.253"},
		"10.89.3.0/24":    {"control": "10.89.3.254", "proxy": "10.89.3.253"},
		"192.168.16.0/20": {"control": "192.168.31.254", "proxy": "192.168.31.253"},
	} {
		got := addressesIn(netip.MustParsePrefix(subnet))
		if len(got) != len(want) || got["control"] != want["control"] || got["proxy"] != want["proxy"] {
			t.Errorf("%s: %v, want %v", subnet, got, want)
		}
	}
}
