// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"context"
	"crypto/ed25519"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAPeersFeaturesAreNamesAndSoManyOfThem(t *testing.T) {
	said := []string{"files", "Files", "files", "x y", "", strings.Repeat("a", 33), "files.2", "agents", "-x", "a.b"}
	if got := CleanFeatures(said); !slices.Equal(got, []string{"agents", "files", "files.2"}) {
		t.Errorf("kept %q", got)
	}
	many := make([]string, 100)
	for i := range many {
		many[i] = "f" + strings.Repeat("x", i%30) + string(rune('a'+i%26))
	}
	if got := CleanFeatures(many); len(got) > maxFeatures {
		t.Errorf("kept %d", len(got))
	}
	if !slices.IsSorted(Features) {
		t.Error("Features is sorted")
	}
}

func TestWhatOneSideLacksIsOffAndSaysWhichSideToUpgrade(t *testing.T) {
	off := Off([]string{"agents", "events", "future"}, []string{"agents", "events", "files"})
	if len(off) != 2 || off[0].Feature != "files" || off[0].Side != SideHub || off[1].Feature != "future" || off[1].Side != SideLink {
		t.Fatalf("off %+v", off)
	}
	if !strings.Contains(off[0].Reason, "upgrade the hub") || !strings.Contains(off[1].Reason, "upgrade the project") {
		t.Errorf("reasons %+v", off)
	}
	if got := Common([]string{"agents", "events"}, []string{"events", "files"}); !slices.Equal(got, []string{"events"}) {
		t.Errorf("common %q", got)
	}
}

func TestTheHandshakeGivesWhatIsInUseAndWhatIsOff(t *testing.T) {
	link, hub := pair(t)
	key := newKey(t)
	go func() {
		stream, err := link.OpenStream()
		if err != nil {
			return
		}
		lines := NewLines(stream)
		public := key.Public().(ed25519.PublicKey)
		_ = lines.Write(Hello{Protocol: Version, Project: "web", Key: public, Features: []string{FeatureAgents, FeatureFiles, "newer"}})
		var greeting Greeting
		_ = lines.Read(&greeting)
		_ = lines.Write(Proof{Signature: ed25519.Sign(key, Signed(address, greeting.Nonce, public, ""))})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	peer, err := Greeter{Hub: address, Features: []string{FeatureAgents, FeatureEvents, FeatureFiles}}.Handshake(ctx, hub)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(peer.Features(), []string{FeatureAgents, FeatureFiles}) {
		t.Errorf("in use %q", peer.Features())
	}
	if len(peer.FeaturesOff()) != 2 || peer.FeaturesOff()[0].Feature != FeatureEvents || peer.FeaturesOff()[0].Side != SideLink || peer.FeaturesOff()[1].Feature != "newer" || peer.FeaturesOff()[1].Side != SideHub {
		t.Errorf("off %+v", peer.FeaturesOff())
	}
}

func TestAVerbOfAFeatureNotInUseIsNotAsked(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: []string{FeatureAgents}, off: []FeatureOff{{Feature: FeatureFiles, Side: SideLink}}, session: hub}
	asked := make(chan Request, 4)
	go func() {
		for {
			stream, err := link.AcceptStream()
			if err != nil {
				return
			}
			lines := NewLines(stream)
			var q Request
			_ = lines.Read(&q)
			asked <- q
			_ = lines.Write(Reply{Done: true, Result: []byte(`{}`)})
		}
	}()
	ctx := context.Background()
	var unsupported *Unsupported
	if _, err := peer.Workspaces(ctx); !errors.As(err, &unsupported) || unsupported.Feature != FeatureFiles || unsupported.Side != SideLink ||
		!strings.Contains(err.Error(), "upgrade the project") {
		t.Errorf("workspaces: %v", err)
	}
	if _, err := peer.DialFiles(ctx, "repo", ""); !errors.As(err, &unsupported) {
		t.Errorf("files: %v", err)
	}
	if _, err := peer.Events(ctx, "", 5); !errors.As(err, &unsupported) || unsupported.Side != SideHub {
		t.Errorf("events, which neither has: %v", err)
	}
	if _, err := peer.Spawn(ctx, SpawnRequest{Template: "web", Task: "fix it"}, nil); !errors.As(err, &unsupported) || unsupported.Feature != FeatureTasks {
		t.Errorf("a spawn with a task needs tasks: %v", err)
	}
	if _, err := peer.Spawn(ctx, SpawnRequest{Template: "web", AHP: true}, nil); !errors.As(err, &unsupported) || unsupported.Feature != FeatureAHP {
		t.Errorf("a spawn in AHP mode needs ahp: %v", err)
	}
	if _, err := peer.Project(ctx); err != nil {
		t.Errorf("project: %v", err)
	}
	select {
	case q := <-asked:
		if q.Verb != VerbProject {
			t.Errorf("asked %+v", q)
		}
	case <-time.After(time.Second):
		t.Error("project was not asked")
	}
	select {
	case q := <-asked:
		t.Errorf("asked %+v as well", q)
	default:
	}
}

func TestTheStatusSaysWhatTheHubLacks(t *testing.T) {
	status := Status{State: StateApproved, Hub: "https://hub", Project: "p-1", Owner: "alice", Off: []string{"events", "files"}}
	if got := status.Text(); got != "linked to https://hub as p-1, owned by alice; off: events, files (the hub does not have them: upgrade the hub)" {
		t.Errorf("%q", got)
	}
	status.Off = []string{"files"}
	if got := status.Text(); !strings.HasSuffix(got, "; off: files (the hub does not have it: upgrade the hub)") {
		t.Errorf("%q", got)
	}
}

func TestASpawnNeedsTasksOnlyForATask(t *testing.T) {
	if got := SpawnNeeds(SpawnRequest{Template: "web", StarterName: "Alice"}); len(got) != 0 {
		t.Errorf("a starter's name is no task: %q", got)
	}
	if got := SpawnNeeds(SpawnRequest{Unattended: true, Task: "x"}); !slices.Equal(got, []string{FeatureTasks}) {
		t.Errorf("unattended: %q", got)
	}
}

func TestANewerVersionOfAFeatureIsNotOffWhileBothHaveAnOlderOne(t *testing.T) {
	if off := Off([]string{"agents", "files", "files.2"}, []string{"agents", "files"}); len(off) != 0 {
		t.Errorf("files is in use: %+v", off)
	}
	if off := Off([]string{"agents", "files.2"}, []string{"agents", "files"}); len(off) != 2 {
		t.Errorf("a hub that dropped files and a link without files.2 have none: %+v", off)
	}
}
