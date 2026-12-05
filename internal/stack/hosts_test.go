// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"net/netip"
	"testing"
)

func TestSidecarsSitAtTheTopOfTheSubnet(t *testing.T) {
	for subnet, want := range map[string][2]string{
		"172.20.0.0/16":   {"172.20.255.254", "172.20.255.253"},
		"10.89.3.0/24":    {"10.89.3.254", "10.89.3.253"},
		"192.168.16.0/20": {"192.168.31.254", "192.168.31.253"},
	} {
		if control, proxy := addressesIn(netip.MustParsePrefix(subnet)); control != want[0] || proxy != want[1] {
			t.Errorf("%s: control %s, proxy %s, want %v", subnet, control, proxy, want)
		}
	}
}
