package hub

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func without(features []string, gone ...string) []string {
	return slices.DeleteFunc(slices.Clone(features), func(f string) bool { return slices.Contains(gone, f) })
}

func TestALinkThatLacksAFeatureHasThatFeatureOffAndTheRestWorks(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder", "oc")
	f.SetFeatures(append(without(hublink.Features, hublink.FeatureAHPPreview, hublink.FeatureMessages), "newer"))
	web := r.adopt(f)
	web.SetPublished(richPublished())
	op := r.operator()
	eventually(t, "the templates to arrive", func() bool { p, _ := r.hub.knownProject(r.id("web")); return len(p.Templates) == 2 })

	view, err := r.hub.Project(ctx, op, r.id("web"))
	if err != nil {
		t.Fatal(err)
	}
	var off []string
	for _, o := range view.FeaturesOff {
		off = append(off, o.Feature+" "+o.Side)
	}
	if !slices.Equal(off, []string{"ahp-preview link", "messages link", "newer hub"}) {
		t.Errorf("off %q", off)
	}
	if view.Project.AHP != nil {
		t.Errorf("no Rich UI is offered of a link without ahp-preview: %+v", view.Project.AHP)
	}
	var unsupported *hublink.Unsupported
	if _, err := r.hub.StartSpawn(ctx, op, r.id("web"), Spawning{Template: "oc", Name: "rich", RichUI: true}); !errors.As(err, &unsupported) || unsupported.Feature != hublink.FeatureAHPPreview {
		t.Errorf("a Rich UI spawn says why: %v", err)
	}
	started, err := r.hub.StartSpawn(ctx, op, r.id("web"), Spawning{Template: "coder", Name: "plain", Task: "fix it"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.hub.waitTask(ctx, started.ID); err != nil {
		t.Errorf("the rest works, a task too, which is core: %v", err)
	}
	r.hub.tellPeople(r.id("web"))
	if said := web.PeopleSaid(); len(said) != 0 {
		t.Errorf("a link without messages is not told who started its agents: %+v", said)
	}

	list, err := r.hub.Links(ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || len(list[0].FeaturesOff) != 3 || slices.Contains(list[0].Features, hublink.FeatureMessages) {
		t.Errorf("Settings, Links: %+v", list)
	}
	if verdicts := web.Verdicts(); len(verdicts) == 0 || !slices.Equal(verdicts[len(verdicts)-1].Features, hublink.Features) {
		t.Errorf("the verdict that approves says the hub's features: %+v", verdicts)
	}
}

func TestAFeatureTheProjectTurnedOffIsItsChoiceNotAnUpgrade(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeaturesOff([]string{hublink.FeatureFiles})
	r.adopt(f)
	op := r.operator()
	view, err := r.hub.Project(ctx, op, r.id("web"))
	if err != nil {
		t.Fatal(err)
	}
	if len(view.FeaturesOff) != 1 || view.FeaturesOff[0].Side != hublink.SideProject || view.FeaturesOff[0].Reason != hublink.Lacks(hublink.FeatureFiles, hublink.SideProject) {
		t.Errorf("off %+v", view.FeaturesOff)
	}
	var unsupported *hublink.Unsupported
	if _, err := r.hub.Workspaces(ctx, op, r.id("web")); !errors.As(err, &unsupported) || unsupported.Side != hublink.SideProject {
		t.Errorf("workspaces: %v", err)
	}
}

func TestALinkWithEveryFeatureHasNothingOff(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	view, err := r.hub.Project(ctx, r.operator(), r.id("web"))
	if err != nil || len(view.FeaturesOff) != 0 || !slices.Equal(view.Features, hublink.Features) {
		t.Errorf("off %+v, in use %q, err %v", view.FeaturesOff, view.Features, err)
	}
}

func TestALinkWithoutPreviewsIsGivenNoPreviewAddress(t *testing.T) {
	r := newRig(t)
	r.hub.ServePreviews("https", "egzo-preview.example.net")
	f := fake.New("web", "laptop", "coder")
	f.SetFeaturesOff([]string{hublink.FeaturePreviews})
	r.adopt(f)
	if got := last(f).Preview; got != "" {
		t.Errorf("a project that turned previews off was given %q", got)
	}
	g := fake.New("api", "laptop", "coder")
	g.SetFeatures(without(hublink.Features, hublink.FeaturePreviews))
	r.adopt(g)
	if got := last(g).Preview; got != "" {
		t.Errorf("a link without previews was given %q", got)
	}
}

func TestWhatAnAgentSaysToAUserWithoutMessagesIsKept(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeaturesOff([]string{hublink.FeatureMessages})
	web := r.adopt(f)
	id := r.id("web")
	bob := r.login("bob")
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: "user:" + bob.ID, Kind: "question", Text: "where?", ID: "m1"})
	eventually(t, "the message to be kept as the record", func() bool {
		kept, _ := r.store.MessagesOf(ctx, id, "agent:"+fake.IDOf("coder-1"), time.Now().Add(time.Minute), 10)
		return len(kept) == 1
	})
	for _, c := range web.Calls() {
		if strings.HasPrefix(c, "undelivered") {
			t.Errorf("nothing is told back to a link without messages: %q", c)
		}
	}
}

func TestAGitIdentityNeedsTheGitIdentityFeature(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeatures(without(hublink.Features, hublink.FeatureGitIdentity))
	web := r.adopt(f)
	op := r.operator()
	var unsupported *hublink.Unsupported
	if _, err := r.hub.StartSpawn(ctx, op, r.id("web"), Spawning{Template: "coder", Name: "ada",
		GitName: "Ada Lovelace", GitEmail: "ada@example.com"}); !errors.As(err, &unsupported) || unsupported.Feature != hublink.FeatureGitIdentity {
		t.Errorf("a spawn with an identity on an old link: %v", err)
	}
	if len(web.Spawns()) != 0 {
		t.Errorf("a refused spawn reached the project: %+v", web.Spawns())
	}
	started, err := r.hub.StartSpawn(ctx, op, r.id("web"), Spawning{Template: "coder", Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.hub.waitTask(ctx, started.ID); err != nil {
		t.Errorf("a spawn without an identity does not need the feature: %v", err)
	}
}
