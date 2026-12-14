// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"reflect"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/engine"
)

func ctr(name, hash string) ContainerSpec {
	return ContainerSpec{Name: name, Identity: engine.Identity{ConfigHash: hash}}
}

func net(name, hash string) NetworkSpec {
	return NetworkSpec{Name: name, Identity: engine.Identity{ConfigHash: hash}}
}

func verbs(plan []Action) []string {
	out := make([]string, len(plan))
	for i, a := range plan {
		out[i] = a.String()
	}
	return out
}

func TestPlanCreatesEverythingOnAFreshEngine(t *testing.T) {
	desired := Desired{
		Attachments: []Attachment{{Container: "p-control-1", Alias: "control", Networks: []string{"p_coder"}}},
		Networks:    []NetworkSpec{net("p_control", "n"), net("p_coder", "n")},
		Volumes:     []VolumeSpec{{Name: "p_control"}},
		Containers:  []ContainerSpec{ctr("p-control-1", "c"), ctr("p-coder-1", "c")},
	}
	got := verbs(BuildPlan(desired, Observed{}, false))
	want := []string{
		"create network p_control", "create network p_coder", "create volume p_control",
		"create container p-control-1", "create container p-coder-1",
		"connect network p_coder to p-control-1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan = %v\nwant   %v", got, want)
	}
}

func TestPlanIsEmptyWhenNothingChanged(t *testing.T) {
	desired := Desired{
		Attachments: []Attachment{{Container: "p-control-1", Alias: "control", Networks: []string{"p_coder"}}},
		Networks:    []NetworkSpec{net("p_control", "n"), net("p_coder", "n")},
		Containers:  []ContainerSpec{ctr("p-control-1", "c")},
	}
	observed := Observed{Resources: []Resource{
		{Type: "network", Name: "p_control", ConfigHash: "n"},
		{Type: "network", Name: "p_coder", ConfigHash: "n"},
		{Type: "container", Name: "p-control-1", ConfigHash: "c", State: "running", Networks: []string{"p_control", "p_coder"}},
	}}
	if plan := BuildPlan(desired, observed, false); len(plan) != 0 {
		t.Errorf("plan = %v, want nothing", verbs(plan))
	}
}

func TestPlanRecreatesOnlyWhatChanged(t *testing.T) {
	desired := Desired{
		Containers: []ContainerSpec{ctr("p-control-1", "same"), ctr("p-coder-1", "new")},
	}
	observed := Observed{Resources: []Resource{
		{Type: "container", Name: "p-control-1", ConfigHash: "same", State: "running"},
		{Type: "container", Name: "p-coder-1", ConfigHash: "old", State: "running", ID: "id1"},
	}}
	got := verbs(BuildPlan(desired, observed, false))
	want := []string{"remove container p-coder-1", "create container p-coder-1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan = %v, want %v", got, want)
	}
}

func TestPlanNeverRemovesVolumes(t *testing.T) {
	observed := Observed{Resources: []Resource{
		{Type: "volume", Name: "p_old-workspace", ID: "v1"},
		{Type: "volume", Name: "p_control", ID: "v2", ConfigHash: "stale"},
	}}
	desired := Desired{Volumes: []VolumeSpec{{Name: "p_control", Identity: engine.Identity{ConfigHash: "different"}}}}
	for _, action := range BuildPlan(desired, observed, false) {
		if action.Type == "volume" {
			t.Errorf("up must not touch existing volumes, got %s", action)
		}
	}
}

func TestPlanDisconnectsControlBeforeRemovingAnAgentNetwork(t *testing.T) {
	desired := Desired{Containers: []ContainerSpec{ctr("p-control-1", "c")}}
	observed := Observed{Resources: []Resource{
		{Type: "container", Name: "p-control-1", ConfigHash: "c", State: "running", Networks: []string{"p_control", "p_gone"}},
		{Type: "network", Name: "p_gone", ID: "n1"},
	}}
	got := verbs(BuildPlan(desired, observed, false))
	want := []string{"disconnect network p_gone from p-control-1", "remove network p_gone"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan = %v, want %v", got, want)
	}
}

func TestPlanStartsAStoppedContainer(t *testing.T) {
	desired := Desired{Containers: []ContainerSpec{ctr("p-control-1", "c")}}
	observed := Observed{Resources: []Resource{
		{Type: "container", Name: "p-control-1", ConfigHash: "c", State: "exited", ID: "id"},
	}}
	got := verbs(BuildPlan(desired, observed, false))
	if !reflect.DeepEqual(got, []string{"start container p-control-1"}) {
		t.Errorf("plan = %v", got)
	}
}

func TestPlanRecreateFlagRecreatesContainersOnly(t *testing.T) {
	desired := Desired{
		Networks:   []NetworkSpec{net("p_control", "n")},
		Containers: []ContainerSpec{ctr("p-control-1", "c")},
	}
	observed := Observed{Resources: []Resource{
		{Type: "network", Name: "p_control", ConfigHash: "n"},
		{Type: "container", Name: "p-control-1", ConfigHash: "c", State: "running", ID: "id", Networks: []string{"p_control"}},
	}}
	got := verbs(BuildPlan(desired, observed, true))
	want := []string{"remove container p-control-1", "create container p-control-1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan = %v, want %v", got, want)
	}
}

func TestPlanAttachesEverySidecarAndDetachesThemFromRemovedNetworks(t *testing.T) {
	desired := Desired{
		Attachments: []Attachment{
			{Container: "p-control-1", Alias: "control", Networks: []string{"p_coder"}},
			{Container: "p-proxy-1", Alias: "proxy", Networks: []string{"p_coder"}},
		},
		Networks:   []NetworkSpec{net("p_coder", "n")},
		Containers: []ContainerSpec{ctr("p-control-1", "c"), ctr("p-proxy-1", "c")},
	}
	observed := Observed{Resources: []Resource{
		{Type: "network", Name: "p_coder", ConfigHash: "n"},
		{Type: "network", Name: "p_gone", ID: "n1"},
		{Type: "container", Name: "p-control-1", ConfigHash: "c", State: "running", Networks: []string{"p_coder", "p_gone"}},
		{Type: "container", Name: "p-proxy-1", ConfigHash: "c", State: "running", Networks: []string{"p_gone"}},
	}}
	got := verbs(BuildPlan(desired, observed, false))
	want := []string{
		"disconnect network p_gone from p-control-1", "disconnect network p_gone from p-proxy-1",
		"remove network p_gone",
		"connect network p_coder to p-proxy-1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan = %v\nwant   %v", got, want)
	}
}

func TestOwnershipRefusesAnotherDirectory(t *testing.T) {
	observed := Observed{Resources: []Resource{{Type: "container", Name: "x", ProjectDir: "/other"}}}
	if err := CheckOwnership(observed, "p", "/here"); err == nil {
		t.Fatal("same name from another directory was accepted")
	}
	if err := CheckOwnership(observed, "p", "/other"); err != nil {
		t.Fatalf("same directory refused: %v", err)
	}
	if err := CheckOwnership(Observed{}, "p", "/here"); err != nil {
		t.Fatalf("empty project refused: %v", err)
	}
}

func TestActionString(t *testing.T) {
	cases := []struct {
		action Action
		want   string
	}{
		{Action{Verb: "create", Type: "container", Name: "p-a-1"}, "create container p-a-1"},
		{Action{Verb: "remove", Type: "network", Name: "p_a", ID: "n1"}, "remove network p_a"},
		{Action{Verb: "connect", Type: "network", Name: "p_a", Peer: "p-control-1"}, "connect network p_a to p-control-1"},
		{Action{Verb: "disconnect", Type: "network", Name: "p_a", Peer: "p-control-1"}, "disconnect network p_a from p-control-1"},
	}
	for _, c := range cases {
		if got := c.action.String(); got != c.want {
			t.Errorf("String() = %q, want %q", got, c.want)
		}
	}
}

func TestObservedFind(t *testing.T) {
	observed := Observed{Resources: []Resource{
		{Type: "network", Name: "same", ID: "n"},
		{Type: "container", Name: "same", ID: "c"},
	}}
	if r := observed.find("container", "same"); r == nil || r.ID != "c" {
		t.Errorf("find(container) = %+v", r)
	}
	if r := observed.find("volume", "same"); r != nil {
		t.Errorf("find(volume) = %+v, want nil", r)
	}
}

func TestResourceFromReadsTheLabels(t *testing.T) {
	hash := strings.Repeat("a", 64)
	r, err := resourceFrom("container", "id1", "p-a-1", map[string]string{
		engine.LabelProject: "p", engine.LabelKind: "agent", engine.LabelService: "a", engine.LabelConfigHash: hash, engine.LabelProjectDir: "/d",
	})
	want := Resource{Type: "container", ID: "id1", Name: "p-a-1", Service: "a", Kind: "agent", ConfigHash: hash, ProjectDir: "/d"}
	if err != nil || !reflect.DeepEqual(r, want) {
		t.Errorf("resourceFrom = %+v, %v, want %+v", r, err, want)
	}
	if _, err := resourceFrom("container", "id2", "x", map[string]string{engine.LabelProject: "p", engine.LabelKind: "agent", engine.LabelInstance: "Not Egzo's"}); err == nil {
		t.Error("labels egzo never writes are read")
	}
}

func TestOwnershipAllowsTheSameDirectoryAndUnlabelledResources(t *testing.T) {
	observed := Observed{Resources: []Resource{{Name: "a", ProjectDir: "/here"}, {Name: "b"}}}
	if err := CheckOwnership(observed, "p", "/here"); err != nil {
		t.Errorf("err = %v", err)
	}
	if err := CheckOwnership(Observed{}, "p", "/here"); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestPlanRecreatesASidecarWhoseImageNameNowStandsForAnotherImage(t *testing.T) {
	control, proxy := ctr("p-control-1", "same"), ctr("p-proxy-1", "same")
	control.Image, proxy.Image = "egzo:dev", "egzo:dev"
	proxy.Image = "proxy:1"
	desired := Desired{Containers: []ContainerSpec{control, proxy}, ImageIDs: map[string]string{"egzo:dev": "sha256:new", "proxy:1": ""}}
	observed := Observed{Resources: []Resource{
		{Type: "container", Name: "p-control-1", ConfigHash: "same", State: "running", ID: "c1", ImageID: "sha256:old"},
		{Type: "container", Name: "p-proxy-1", ConfigHash: "same", State: "running", ID: "p1", ImageID: "sha256:old"},
	}}
	got := verbs(BuildPlan(desired, observed, false))
	want := []string{"remove container p-control-1", "create container p-control-1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan = %v, want %v: an image the engine does not have is no reason", got, want)
	}
	observed.Resources[0].ImageID = "new"
	if plan := BuildPlan(desired, observed, false); len(plan) != 0 {
		t.Errorf("the same image, however its id is written: %v", verbs(plan))
	}
}

func TestPlanRemovesALeftoverJobContainerAndNetwork(t *testing.T) {
	desired := Desired{Containers: []ContainerSpec{ctr("p-control-1", "c")}}
	observed := Observed{Resources: []Resource{
		{Type: "container", Name: "p-control-1", ConfigHash: "c", State: "running", Networks: []string{"p_control", "p_job_x"}},
		{Type: "container", Name: "p-job-x", ID: "j1", Kind: kindJob, InstanceID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", State: "running", Networks: []string{"p_job_x"}},
		{Type: "network", Name: "p_job_x", ID: "n1", Kind: kindJob, InstanceID: "01ARZ3NDEKTSV4RRFFQ69G5FAV"},
	}}
	got := verbs(BuildPlan(desired, observed, false))
	want := []string{
		"remove container p-job-x",
		"disconnect network p_job_x from p-control-1",
		"remove network p_job_x",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan = %v, want %v", got, want)
	}
}
