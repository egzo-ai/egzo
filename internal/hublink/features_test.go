// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"context"
	"crypto/ed25519"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
)

func TestAPeersFeaturesAreNamesAndSoManyOfThem(t *testing.T) {
	said := []string{"files", "Files", "files", "x y", "", strings.Repeat("a", 33), "files_v2", "core", "-x", "a.b", "files_v", "files-write"}
	if got := CleanFeatures(said); !slices.Equal(got, []string{"core", "files", "files-write", "files_v2"}) {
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

func TestAProjectMayTurnOffEveryFeatureButCore(t *testing.T) {
	want := slices.DeleteFunc(slices.Clone(Features), func(f string) bool { return f == FeatureCore })
	if !slices.Equal(config.Switchable, want) {
		t.Errorf("config.Switchable %q, the features but core %q", config.Switchable, want)
	}
}

func TestVersionsOfAFeature(t *testing.T) {
	features := []string{"core", "core_v2", "files"}
	if FeatureVersion(features, "core") != 2 || FeatureVersion(features, "files") != 1 || FeatureVersion(features, "messages") != 0 {
		t.Error("the newest version of each")
	}
	if !HasFeature(features, "core") || !HasFeature(features, "core_v2") || HasFeature(features, "files_v2") || HasFeature(features, "messages") {
		t.Error("a plain name is any version, a name with _vN that one")
	}
}

func TestWhatOneSideLacksIsOffAndSaysWhichSideToUpgrade(t *testing.T) {
	off := Off([]string{"core", "files", "files-write"}, []string{"core", "files", "terminal"}, nil)
	if len(off) != 2 || off[0].Feature != "files-write" || off[0].Side != SideLink || off[1].Feature != "terminal" || off[1].Side != SideHub {
		t.Fatalf("off %+v", off)
	}
	if !strings.Contains(off[0].Reason, "upgrade the project") || !strings.Contains(off[1].Reason, "upgrade the hub") {
		t.Errorf("reasons %+v", off)
	}
	if got := Common([]string{"core", "files"}, []string{"files", "terminal"}); !slices.Equal(got, []string{"files"}) {
		t.Errorf("common %q", got)
	}
}

func TestWhatTheProjectTurnedOffIsItsChoiceAndNoUpgrade(t *testing.T) {
	off := Off([]string{"core", "files", "previews"}, []string{"core", "previews"}, []string{"files"})
	if len(off) != 1 || off[0].Side != SideProject || !strings.Contains(off[0].Reason, "turned off by this project") || strings.Contains(off[0].Reason, "upgrade") {
		t.Errorf("off %+v", off)
	}
}

func TestANewerVersionOfAFeatureIsNotOffWhileBothHaveAnOlderOne(t *testing.T) {
	if off := Off([]string{"core", "core_v2", "messages", "messages_v2"}, []string{"core", "messages"}, nil); len(off) != 0 {
		t.Errorf("core and messages are in use: %+v", off)
	}
	if off := Off([]string{"core", "files_v2"}, []string{"core", "files"}, nil); len(off) != 2 {
		t.Errorf("a hub that dropped files and a link without files_v2 have none in common: %+v", off)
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
		_ = lines.Write(Hello{Protocol: Version, Project: "web", Key: public, Features: []string{FeatureCore, FeatureFiles, "newer"}, Off: []string{FeatureTerminal}})
		var greeting Greeting
		_ = lines.Read(&greeting)
		_ = lines.Write(Proof{Signature: ed25519.Sign(key, Signed(address, greeting.Nonce, public, ""))})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	peer, err := Greeter{Hub: address, Features: []string{FeatureCore, FeatureFiles, FeatureMessages, FeatureTerminal}}.Handshake(ctx, hub)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(peer.Features(), []string{FeatureCore, FeatureFiles}) {
		t.Errorf("in use %q", peer.Features())
	}
	off := peer.FeaturesOff()
	if len(off) != 3 || off[0].Feature != FeatureMessages || off[0].Side != SideLink || off[1].Feature != "newer" || off[1].Side != SideHub ||
		off[2].Feature != FeatureTerminal || off[2].Side != SideProject {
		t.Errorf("off %+v", off)
	}
}

func TestAVerbOfAFeatureNotInUseIsNotAsked(t *testing.T) {
	link, hub := pair(t)
	peer := &Peer{features: []string{FeatureCore}, off: []FeatureOff{{Feature: FeatureFiles, Side: SideLink}, {Feature: FeatureTerminal, Side: SideProject}}, session: hub}
	asked := make(chan Request, 8)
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
			_ = lines.Write(Reply{Done: true, Result: []byte(`null`)})
		}
	}()
	ctx := context.Background()
	var unsupported *Unsupported
	if _, err := peer.Workspaces(ctx); !errors.As(err, &unsupported) || unsupported.Feature != FeatureFiles || unsupported.Side != SideLink ||
		!strings.Contains(err.Error(), "upgrade the project") {
		t.Errorf("workspaces: %v", err)
	}
	if _, err := peer.Resources(ctx); !errors.As(err, &unsupported) || unsupported.Feature != FeatureResources {
		t.Errorf("resources, which an older link lacks: %v", err)
	}
	if _, err := peer.DialFiles(ctx, "repo", ""); !errors.As(err, &unsupported) {
		t.Errorf("files: %v", err)
	}
	if err := peer.Attach(ctx, "a", Terminal{}); !errors.As(err, &unsupported) || unsupported.Side != SideProject || !strings.Contains(err.Error(), "turned off by this project") {
		t.Errorf("attach, which the project turned off: %v", err)
	}
	if err := peer.People(ctx, nil); !errors.As(err, &unsupported) || unsupported.Feature != FeatureMessages || unsupported.Side != SideHub {
		t.Errorf("people, part of messages, which neither has: %v", err)
	}
	if _, err := peer.Spawn(ctx, SpawnRequest{Template: "web", AHP: true}, nil); !errors.As(err, &unsupported) || unsupported.Feature != FeatureAHPPreview {
		t.Errorf("a spawn in AHP mode needs ahp-preview: %v", err)
	}
	if _, err := peer.Spawn(ctx, SpawnRequest{Template: "web", Name: "web-1", Reuse: true}, nil); !errors.As(err, &unsupported) || unsupported.Feature != FeatureAgentData {
		t.Errorf("a spawn that takes up data needs agent-data: %v", err)
	}
	if err := peer.Remove(ctx, "a", true, nil); !errors.As(err, &unsupported) || unsupported.Feature != FeatureAgentData {
		t.Errorf("an older link would delete the data it is asked to keep: %v", err)
	}
	if _, err := peer.Removed(ctx); !errors.As(err, &unsupported) || unsupported.Feature != FeatureAgentData {
		t.Errorf("removed: %v", err)
	}
	if err := peer.Prune(ctx, "web-1", nil); !errors.As(err, &unsupported) || unsupported.Feature != FeatureAgentData {
		t.Errorf("prune: %v", err)
	}
	if _, err := peer.Spawn(ctx, SpawnRequest{Template: "web", Task: "fix it", Unattended: true, StarterName: "Alice"}, nil); err != nil {
		t.Errorf("a task is core: %v", err)
	}
	if _, err := peer.Events(ctx, "", 5); err != nil {
		t.Errorf("events is core: %v", err)
	}
	if err := peer.Ask(ctx, VerbWorkspaces); err != nil {
		t.Errorf("Ask asks whatever it is told, to see the link refuse it: %v", err)
	}
	var verbs []string
	for len(verbs) < 3 {
		select {
		case q := <-asked:
			verbs = append(verbs, q.Verb)
		case <-time.After(time.Second):
			t.Fatalf("asked %q", verbs)
		}
	}
	select {
	case q := <-asked:
		t.Errorf("asked %+v as well", q)
	default:
	}
	if !slices.Equal(verbs, []string{VerbSpawn, VerbEvents, VerbWorkspaces}) {
		t.Errorf("asked %q", verbs)
	}
}

func TestTheStatusSaysWhatTheHubLacks(t *testing.T) {
	status := Status{State: StateApproved, Hub: "https://hub", Project: "p-1", Owner: "alice", Off: []string{"files", "previews"}}
	if got := status.Text(); got != "linked to https://hub as p-1, owned by alice; off: files, previews (the hub does not have them: upgrade the hub)" {
		t.Errorf("%q", got)
	}
	status.Off = []string{"files"}
	if got := status.Text(); !strings.HasSuffix(got, "; off: files (the hub does not have it: upgrade the hub)") {
		t.Errorf("%q", got)
	}
}

// Every verb belongs to a feature: a verb that belonged to none would be asked of any link, whatever it offers.
func TestEveryVerbBelongsToAFeature(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "protocol.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			for i, name := range spec.(*ast.ValueSpec).Names {
				if !strings.HasPrefix(name.Name, "Verb") {
					continue
				}
				found++
				verb, _ := strconv.Unquote(spec.(*ast.ValueSpec).Values[i].(*ast.BasicLit).Value)
				if VerbFeature(verb) == "" {
					t.Errorf("%s (%q) belongs to no feature", name.Name, verb)
				}
			}
		}
	}
	if found < 15 {
		t.Errorf("found %d verbs: the test reads protocol.go wrong", found)
	}
}

func TestTurningAFeatureOffTurnsOffEveryVersionOfIt(t *testing.T) {
	if !TurnedOff([]string{"messages"}, "messages_v2") || !TurnedOff([]string{"messages_v2"}, "messages") || TurnedOff([]string{"messages"}, "files") {
		t.Error("by name, whatever the version")
	}
	off := Off([]string{"core", "messages", "messages_v2"}, []string{"core"}, []string{"messages"})
	if len(off) != 2 || off[0].Side != SideProject || off[1].Side != SideProject {
		t.Errorf("a hub's messages_v2 is turned off with messages, not to upgrade: %+v", off)
	}
}
