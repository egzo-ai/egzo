// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package engine

import "testing"

func TestAnInternalNetworkHasNoAddressOfTheHostAndNoNetworkHasIPv6(t *testing.T) {
	internal := NetworkOptions(true, map[string]string{"a": "b"})
	if !internal.Internal || internal.Driver != "bridge" || internal.Options[GatewayModeIPv4] != "isolated" || internal.Labels["a"] != "b" {
		t.Fatalf("internal network: %+v", internal)
	}
	outside := NetworkOptions(false, nil)
	if outside.Internal || len(outside.Options) != 0 {
		t.Fatalf("a network with a route out cannot be isolated: %+v", outside)
	}
	if internal.EnableIPv6 == nil || *internal.EnableIPv6 || outside.EnableIPv6 == nil || *outside.EnableIPv6 {
		t.Fatal("IPv6 is off whatever the engine's default")
	}
}
