// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/engine"
)

func TestCreateVolumeOnAnExistingVolumeWithoutEgzosLabelsFailsAndTouchesNothing(t *testing.T) {
	c, fake := newHelperEngine(t)
	fake.volumes["demo_control"] = map[string]string{} // an existing volume of the user's, with no egzo labels
	desired := Desired{Volumes: []VolumeSpec{{
		Name:     "demo_control",
		Identity: engine.Identity{Project: "demo", Service: controlService, Kind: kindControl},
	}}}
	err := run(context.Background(), c, desired, Action{Verb: "create", Type: "volume", Name: "demo_control"})
	if err == nil || !strings.Contains(err.Error(), "does not belong to project") {
		t.Fatalf("err = %v, want the existing volume refused", err)
	}
	if _, ok := fake.volumes["demo_control"]; !ok {
		t.Error("the existing volume was removed")
	}
	if len(fake.containers) != 0 {
		t.Errorf("containers = %d: the volume was chowned or prepared", len(fake.containers))
	}
	if len(fake.removed) != 0 {
		t.Errorf("removed = %v, want nothing", fake.removed)
	}
}
