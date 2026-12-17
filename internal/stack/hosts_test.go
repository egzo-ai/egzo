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

func TestSidecarMACTakesTheTopOfTheSubnetsAddresses(t *testing.T) {
	for address, want := range map[string]string{
		"172.20.255.254": "02:42:ac:14:ff:fe",
		"172.20.255.253": "02:42:ac:14:ff:fd",
		"10.89.3.254":    "02:42:0a:59:03:fe",
		"192.168.31.253": "02:42:c0:a8:1f:fd",
	} {
		got, err := sidecarMAC(address)
		if err != nil || got != want {
			t.Errorf("sidecarMAC(%s) = %q, %v; want %q", address, got, err, want)
		}
	}
	for _, address := range []string{"", "not-an-address", "2001:db8::1"} {
		if got, err := sidecarMAC(address); err == nil {
			t.Errorf("sidecarMAC(%q) = %q, want an error", address, got)
		}
	}
}
