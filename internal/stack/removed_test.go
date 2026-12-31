// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/gitprep"
)

func TestRemovedAgentsAreWhatNoInstanceHas(t *testing.T) {
	observed := Observed{Resources: []Resource{
		{Type: "container", Name: "p-live", Instance: "live", Kind: kindAgent},
		{Type: "volume", Name: "p_live-home", Instance: "live", Kind: kindAgent},
		{Type: "network", Name: "p_halfway", Instance: "halfway", Kind: kindAgent}, // still an instance: `agent rm` removes it
		{Type: "volume", Name: "p_halfway-home", Instance: "halfway", Kind: kindAgent},
		{Type: "volume", Name: "p_gone-home", Instance: "gone", Kind: kindAgent, Service: "coder", Actor: "user:u1"},
		{Type: "volume", Name: "p_ws.repo.wt.gone", Instance: "gone", Kind: kindWorkspace, Workspace: "repo", Service: "coder", Actor: "user:u1"},
		{Type: "volume", Name: "p_ws.repo.base", Kind: kindWorkspace, Workspace: "repo"},
		{Type: "volume", Name: "p_ws.notes", Kind: kindWorkspace, Workspace: "notes"},
		{Type: "volume", Name: "p_disks", Kind: kindDisks},
	}}
	when, none, one, two := time.Unix(1000, 0), 0, 1, 2
	contents := VolumeContents{
		Branches: map[string][]gitprep.BranchInfo{"repo": {
			{Name: "egzo/gone", Committed: &when, Unpushed: &two}, {Name: "egzo/live", Committed: &when, Unpushed: &none},
			{Name: "egzo/old", Committed: &when, Unpushed: &one}, {Name: "egzo/not/a-name", Committed: &when, Unpushed: &none},
		}},
		Images: map[string]int64{"p_gone-home.img": 4096, "p_live-home.img": 1, "other_x-home.img": 1, "stray.img": 1},
	}
	var got []string
	for _, left := range removedOf(observed, "p", contents) {
		got = append(got, left.Name+" "+left.Template+" "+left.Actor)
		for _, item := range left.Items {
			got = append(got, "  "+item.Kind+" "+item.Workspace+" "+item.Name)
			if (item.Kind == DataBranch) != (item.Unpushed != nil && item.Committed != nil) || (item.Kind == DataDisk) != (item.Bytes != nil) {
				t.Errorf("%s says what is not its own, or not what is: %+v", item.Name, item)
			}
		}
	}
	want := []string{
		"gone coder user:u1", "  home  p_gone-home", "  worktree repo p_ws.repo.wt.gone", "  disk  p_gone-home.img", "  branch repo egzo/gone",
		"old  ", "  branch repo egzo/old",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("removed agents:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if none := removedOf(Observed{}, "p", VolumeContents{}); none == nil || len(none) != 0 {
		t.Errorf("none = %#v, want an empty list, which is [] in JSON", none)
	}
}
