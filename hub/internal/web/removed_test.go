// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func TestTheDataOfRemovedAgentsIsListedKeptReusedAndDeleted(t *testing.T) {
	r := newRig(t)
	f := r.link("web", "coder")
	f.SetAgent(links.Agent{Name: "coder-1", Template: "coder", State: "running", Actor: "operator"})
	b := r.browser()
	b.signIn("admin")
	project := "/p/" + r.id("web")
	bytes, unpushed, committed := int64(5<<20), 2, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.SetRemoved(links.RemovedAgent{Name: "old", Template: "coder", Actor: "user:" + r.userID("admin"), Items: []links.AgentData{
		{Kind: hublink.DataDisk, Name: "web_old-home.img\x1b[31m", Bytes: &bytes},
		{Kind: hublink.DataBranch, Workspace: "repo", Name: "egzo/old", Unpushed: &unpushed, Committed: &committed},
	}}, links.RemovedAgent{Name: "bare", Items: []links.AgentData{{Kind: hublink.DataBranch, Workspace: "repo", Name: "egzo/bare"}}})

	code, out := b.get(project + "/removed")
	rows := list(out, "removed")
	if code != http.StatusOK || len(rows) != 2 {
		t.Fatalf("%d %v", code, out)
	}
	items := list(rows[0], "items")
	if rows[0]["name"] != "old" || rows[0]["template"] != "coder" || !isActor(rows[0]["creator"], "user", "admin") || len(items) != 2 ||
		items[0]["bytes"] != float64(bytes) || items[0]["name"] == "web_old-home.img\x1b[31m" || items[1]["unpushed"] != float64(2) ||
		items[1]["workspace"] != "repo" || items[1]["committed"] != "2026-12-01T10:00:00Z" {
		t.Errorf("a removed agent: %v", rows[0])
	}
	if _, ok := rows[1]["creator"]; ok {
		t.Errorf("a branch alone does not say who: %v", rows[1])
	}

	if code, out := b.del(project + "/removed/old"); code != http.StatusAccepted || at(out, "task", "verb") != "prune" {
		t.Errorf("clean up: %d %v", code, out)
	}
	r.hub.WaitForTasks()
	r.waitFor("the agent", func() bool { _, page := b.get(project); return len(list(page, "agents")) == 1 })
	if code, out := b.post(project+"/a/"+fake.IDOf("coder-1")+"/rm", json_{"keepData": true}); code != http.StatusAccepted {
		t.Errorf("remove and keep: %d %v", code, out)
	}
	r.hub.WaitForTasks()
	if _, out := b.get(project + "/removed"); len(list(out, "removed")) != 2 || list(out, "removed")[1]["name"] != "coder-1" {
		t.Errorf("after both: %v", out)
	}
	if code, out := b.post(project+"/spawn", json_{"template": "coder", "name": "coder-1", "reuse": true}); code != http.StatusAccepted {
		t.Errorf("reuse: %d %v", code, out)
	}
	r.hub.WaitForTasks()
	if calls := f.Calls(); !slices.Contains(calls, "prune old") || !slices.Contains(calls, "rm coder-1 keep-data") || !f.Spawns()[0].Reuse {
		t.Errorf("calls %q, spawns %+v", calls, f.Spawns())
	}
}
