// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/stack"
)

func TestAStatusLineOfTheControlSidecarIsRead(t *testing.T) {
	line := `{"type":"status","v":1,"time":"2026-10-15T06:17:37.092Z","project":"p","reason":"change","interval":30,` +
		`"agents":[{"id":"01JAB3C4D5E6F7G8H9JKMNPQRS","name":"coder-1","status":"refactoring","activity":"working","open":2,"waiting":true,"updated":"2026-10-15T06:17:36Z"}]}`
	got, ok, err := parseStatusLine([]byte(line))
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got.Reason != "change" || got.Interval != 30*time.Second || got.Time.IsZero() || len(got.Agents) != 1 {
		t.Fatalf("line = %+v", got)
	}
	if a := got.Agents[0]; a.ID != "01JAB3C4D5E6F7G8H9JKMNPQRS" || a.Name != "coder-1" || a.Status != "refactoring" || a.Activity != "working" || a.Open != 2 || !a.Waiting || a.Updated.IsZero() {
		t.Errorf("agent = %+v", a)
	}
}

func TestAStatusLineCarriesTheBackgroundTasksWhereTheSidecarSaysThem(t *testing.T) {
	line := `{"type":"status","v":1,"reason":"change","interval":30,"agents":[` +
		`{"id":"01JAB3C4D5E6F7G8H9JKMNPQRS","name":"coder-1","activity":"idle","background_tasks":[{"type":"shell","text":"make test"}]},` +
		`{"id":"01JAB3C4D5E6F7G8H9JKMNPQRT","name":"coder-2","activity":"idle"}]}`
	got, ok, err := parseStatusLine([]byte(line))
	if err != nil || !ok || len(got.Agents) != 2 {
		t.Fatalf("line = %+v ok=%v err=%v", got, ok, err)
	}
	if tasks := got.Agents[0].BackgroundTasks; len(tasks) != 1 || tasks[0].Type != "shell" || tasks[0].Text != "make test" {
		t.Errorf("tasks = %+v", tasks)
	}
	if tasks := got.Agents[1].BackgroundTasks; tasks != nil {
		t.Errorf("a sidecar that does not say has none: %+v", tasks)
	}
}

func TestAnEmptyListOfAgentsIsAListSoAReaderReplacesWhatItKnew(t *testing.T) {
	got, ok, _ := parseStatusLine([]byte(`{"type":"status","v":1,"reason":"start","interval":30,"agents":[]}`))
	if !ok || got.Agents == nil || len(got.Agents) != 0 {
		t.Errorf("line = %+v ok=%v", got, ok)
	}
	got, ok, _ = parseStatusLine([]byte(`{"type":"status","v":1,"reason":"start","interval":30}`))
	if !ok || got.Agents == nil {
		t.Errorf("a line with no agents field: %+v", got)
	}
}

func TestWhatIsNotAStatusLineIsIgnoredAndANewerFormatIsAnError(t *testing.T) {
	for _, text := range []string{"", "not json", `{"type":"other","v":1}`, `{"msg":"hello"}`, `{"type":"status","v":1`, `[1,2]`} {
		if _, ok, err := parseStatusLine([]byte(text)); ok || err != nil {
			t.Errorf("%q: ok=%v err=%v", text, ok, err)
		}
	}
	_, ok, err := parseStatusLine([]byte(`{"type":"status","v":2,"agents":[]}`))
	var version ErrStatusVersion
	if ok || !errors.As(err, &version) || version.Version != 2 {
		t.Errorf("a format this hub does not read: ok=%v err=%v", ok, err)
	}
}

func TestAContainersHealthIsReadFromItsListedStatus(t *testing.T) {
	for status, want := range map[string]string{
		"Up 5 minutes (healthy)": "healthy", "Up 5 seconds (health: starting)": "starting", "Up 2 hours (unhealthy)": "unhealthy",
		"Up 5 minutes": "", "Exited (0) 3 minutes ago": "", "": "",
	} {
		if got := healthOf(status); got != want {
			t.Errorf("healthOf(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestOnlyContainersThatAreNotRunningAreStoppedInAListing(t *testing.T) {
	if activityOf("exited") != "stopped" || activityOf("created") != "stopped" {
		t.Error("a container that is not running is stopped")
	}
	if activityOf("running") != "" {
		t.Error("a listing cannot say what a running agent is doing, and must not invent it")
	}
}

func TestAStatusLineCarriesTheExposures(t *testing.T) {
	line, ok, err := parseStatusLine([]byte(`{"type":"status","v":1,"agents":[{"id":"01JAB3C4D5E6F7G8H9JKMNPQRS","name":"web","exposed":[{"port":3000,"name":"shop","protocol":"http","where":"hub","id":"abc","address":"https://abc.example.net/"}]}]}`))
	if err != nil || !ok || len(line.Agents) != 1 {
		t.Fatalf("%+v %v %v", line, ok, err)
	}
	if got := line.Agents[0].Exposed; len(got) != 1 || got[0].Port != 3000 || got[0].Name != "shop" || got[0].Protocol != "http" || got[0].Where != "hub" || got[0].ID != "abc" {
		t.Errorf("%+v", got)
	}
}

func TestATemplateTheSidecarWouldRefuseIsNoTemplate(t *testing.T) {
	for template, want := range map[string]string{
		"":                       "",
		"https://%s.example.net": "https://%s.example.net",
		"https://example.net/%s": "",
		"nonsense":               "",
	} {
		if got := usableTemplate(template); got != want {
			t.Errorf("%q: %q", template, got)
		}
	}
}

func TestOnlyAPortOpenForTheHubIsRememberedForForwarding(t *testing.T) {
	l := New(Options{Project: "web", Hub: "https://hub", Dir: t.TempDir()})
	line, ok, err := parseStatusLine([]byte(`{"type":"status","v":1,"agents":[{"id":"coder-1","name":"coder-1","exposed":[` +
		`{"port":3000,"name":"app","protocol":"http","where":"hub","id":"abc"},` +
		`{"port":5432,"name":"db","protocol":"tcp","where":"local","address":"box.lan:20002"},` +
		`{"port":8080,"name":"dev","protocol":"http","where":"local","address":"http://box.lan:20003/"}]}]}`))
	if err != nil || !ok {
		t.Fatal(line, ok, err)
	}
	l.noteExposures(line)
	if _, ok := l.exposure("coder-1", 3000); !ok {
		t.Error("a preview is forwarded")
	}
	for _, port := range []int{5432, 8080} {
		if _, ok := l.exposure("coder-1", port); ok {
			t.Errorf("port %d is open for the local machine and must never be forwarded to the hub", port)
		}
	}
}

func TestTheEventsFeedKeepsWhatEveryMessageSaysAndTheWebUIsEventsNothing(t *testing.T) {
	line := func(actor, to string) []byte {
		return []byte(fmt.Sprintf(`{"seq":9,"type":"message","agent_id":"coder","agent_name":"coder","actor":%q,"id":"m1","text":"the text","data":{"to":%q,"kind":"question","subject":"Re: a subject","re":"m0","choices":["a"]}}`, actor, to))
	}
	for _, c := range []struct {
		actor, to string
		feed      bool
	}{
		{"user:7", "agent:coder", true},
		{"agent:coder", "user:7", true},
		{"agent:coder", "agent:peer", true},
		{"agent:coder", "operator", true},
		{"operator", "agent:coder", true},
		{"egzo", "agent:coder", true},
		{"agent:coder", "user:7", false}, // the events verb, for the web UI
	} {
		event, seq, ok := parseEvent(line(c.actor, c.to), c.feed)
		says := event.Text == "the text" && event.Subject == "Re: a subject" && len(event.Choices) == 1
		if !ok || seq != 9 || event.To != c.to || event.Kind != "question" || event.Re != "m0" || event.ID != "m1" || says != c.feed ||
			!c.feed && (event.Text != "" || event.Subject != "" || event.Choices != nil) {
			t.Errorf("%s -> %s (feed %v): %+v", c.actor, c.to, c.feed, event)
		}
	}
	if _, seq, ok := parseEvent([]byte(`{"seq":10,"type":"state","agent_id":"coder","agent_name":"coder","text":"screen"}`), true); ok || seq != 10 {
		t.Errorf("a state event is not worth sending, but its seq is read: %v %d", ok, seq)
	}
	if event, _, _ := parseEvent([]byte(`{"seq":11,"type":"resolved","agent_id":"coder","agent_name":"coder","actor":"user:7","id":"m1","text":"the answer","data":{"outcome":"done"}}`), true); event.Text != "" || event.Outcome != "done" {
		t.Errorf("a resolved event says the outcome and leaves the text to its resolution message: %+v", event)
	}
}

func TestAJobEventCarriesItsResourceLimits(t *testing.T) {
	line := []byte(`{"seq":9,"type":"job.request","agent_id":"coder-1","agent_name":"coder-1","actor":"agent:coder-1","id":"j1","text":"prod-deploy ./run.sh",` +
		` "data":{"template":"prod-deploy","image":"alpine:3","resources":{"cpus":1.5,"memory":"512m","pids":64}}}`)
	event, seq, ok := parseEvent(line, true)
	if !ok || seq != 9 || event.Job == nil {
		t.Fatalf("ok=%v seq=%d event=%+v", ok, seq, event)
	}
	if event.Job.Resources != (config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) {
		t.Errorf("resources = %+v", event.Job.Resources)
	}
}

func TestTheHubIsNotToldOfALocalPortTheRelayDoesNotPublish(t *testing.T) {
	line, ok, err := parseStatusLine([]byte(`{"type":"status","v":1,"agents":[` +
		`{"id":"i-1","name":"coder-1","exposed":[{"port":3000,"name":"app","protocol":"http","where":"hub","id":"abc"},` +
		`{"port":5432,"name":"db","protocol":"tcp","where":"local","address":"box.lan:20002"},` +
		`{"port":8080,"name":"web","protocol":"http","where":"local","address":"http://box.lan:20003/"}]},` +
		`{"id":"i-2","name":"coder-2","exposed":[{"port":5432,"name":"db","protocol":"tcp","where":"local","address":"box.lan:20004"}]}]}`))
	if err != nil || !ok || !hasLocalExposure(line) {
		t.Fatal(line, ok, err)
	}
	// coder-1's relay publishes web but not db
	got := withoutUnpublished(line, stack.Unpublished{"coder-1": {{Port: 5432, Protocol: "tcp", HostPort: 20002}}})
	var names []string
	for _, e := range got.Agents[0].Exposed {
		names = append(names, e.Name)
	}
	if fmt.Sprint(names) != "[app web]" {
		t.Errorf("coder-1 keeps its preview and the local port its relay publishes, got %v", names)
	}
	if e := got.Agents[1].Exposed; len(e) != 1 || e[0].Port != 5432 {
		t.Errorf("coder-2's relay publishes: its local port stays, got %+v", e)
	}
	if len(line.Agents[0].Exposed) != 3 {
		t.Error("the line read is left as it was")
	}
}

func TestTheLinesOfATailShareOneReadingOfTheRelays(t *testing.T) {
	reads := 0
	r := relayReading{read: func() (stack.RelayHealth, error) { reads++; return stack.RelayHealth{}, nil }}
	now := time.Now()
	for i := range 100 {
		if _, err := r.get(now.Add(time.Duration(i) * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 1 {
		t.Errorf("100 lines at once read the relays %d times", reads)
	}
	r.get(now.Add(relayFreshness + time.Second))
	if reads != 2 {
		t.Error("a line that comes later reads them again")
	}
	failing := relayReading{read: func() (stack.RelayHealth, error) { reads++; return stack.RelayHealth{}, errors.New("engine away") }}
	reads = 0
	for i := range 100 {
		if _, err := failing.get(now.Add(time.Duration(i) * time.Millisecond)); err == nil {
			t.Fatal("the error is kept")
		}
	}
	if reads != 1 {
		t.Errorf("a reading that failed is tried again %d times by one tail", reads)
	}
}
