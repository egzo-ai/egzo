package hub

import (
	"errors"
	"slices"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func without(features []string, gone ...string) []string {
	return slices.DeleteFunc(slices.Clone(features), func(f string) bool { return slices.Contains(gone, f) })
}

func TestALinkThatLacksAFeatureHasThatFeatureOffAndTheRestWorks(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder", "oc")
	f.SetFeatures(append(without(hublink.Features, hublink.FeatureAHP, hublink.FeaturePeople), "newer"))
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
	if !slices.Equal(off, []string{"ahp link", "newer hub", "people link"}) {
		t.Errorf("off %q", off)
	}
	if view.Project.AHP != nil {
		t.Errorf("no Rich UI is offered of a link without ahp: %+v", view.Project.AHP)
	}
	if _, err := r.hub.StartSpawn(ctx, op, r.id("web"), Spawning{Template: "oc", Name: "rich", RichUI: true}); !errors.Is(err, ErrNoRichUI) {
		t.Errorf("a Rich UI spawn: %v", err)
	}
	started, err := r.hub.StartSpawn(ctx, op, r.id("web"), Spawning{Template: "coder", Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.hub.waitTask(ctx, started.ID); err != nil {
		t.Errorf("the rest works: %v", err)
	}
	r.hub.tellPeople(r.id("web"))
	if said := web.PeopleSaid(); len(said) != 0 {
		t.Errorf("a link without people is not told: %+v", said)
	}

	links, err := r.hub.Links(ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || len(links[0].FeaturesOff) != 3 {
		t.Errorf("Settings, Links: %+v", links)
	}
	if verdicts := web.Verdicts(); len(verdicts) == 0 || !slices.Equal(verdicts[len(verdicts)-1].Features, hublink.Features) {
		t.Errorf("the verdict that approves says the hub's features: %+v", verdicts)
	}
}

func TestALinkWithEveryFeatureHasNothingOff(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	view, err := r.hub.Project(ctx, r.operator(), r.id("web"))
	if err != nil || len(view.FeaturesOff) != 0 {
		t.Errorf("off %+v, err %v", view.FeaturesOff, err)
	}
}

func TestALinkWithoutTasksSpawnsAndATaskIsRefusedAtOnce(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeatures(without(hublink.Features, hublink.FeatureTasks))
	web := r.adopt(f)
	op := r.operator()
	started, err := r.hub.StartSpawn(ctx, op, r.id("web"), Spawning{Template: "coder", Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.hub.waitTask(ctx, started.ID); err != nil {
		t.Errorf("a spawn names its starter, which needs no tasks: %v", err)
	}
	var unsupported *hublink.Unsupported
	if _, err := r.hub.StartSpawn(ctx, op, r.id("web"), Spawning{Template: "coder", Name: "tasked", Task: "fix it"}); !errors.As(err, &unsupported) ||
		unsupported.Feature != hublink.FeatureTasks || unsupported.Side != hublink.SideLink {
		t.Errorf("a spawn with a task: %v", err)
	}
	if got := web.Spawns(); len(got) != 1 || got[0].Name != "plain" {
		t.Errorf("spawns %+v", got)
	}
}

func TestALinkWithoutStatusIsUnavailableAndSaysWhy(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeatures(without(hublink.Features, hublink.FeatureStatus))
	f.SetAgent(running("coder-1", "working"))
	r.adopt(f)
	_, feed := r.agentOf(r.operator(), r.id("web"), "coder-1")
	if feed.State != FeedUnavailable || feed.Message != hublink.Lacks(hublink.FeatureStatus, hublink.SideLink) {
		t.Errorf("feed %+v", feed)
	}
}
