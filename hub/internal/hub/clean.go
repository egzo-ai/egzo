// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"math"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/gitident"
	"github.com/egzo-ai/egzo/internal/hublink"
	corenames "github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// A link is on somebody's machine, and all it says is data. It reaches the hub's memory, its database and people's screens only through
// here: names egzo could make, and sizes that keep a page small. The browser escapes what it shows; this is what the hub keeps.
const (
	maxAgents    = 1000
	maxTemplates = 256
	maxIgnored   = 32
	maxText      = 2000 // a status line, what claims a project
	maxWord      = 64   // a release, a state, a health, an activity
	maxHost      = 253
	maxActor     = 128
	maxMessage   = 500 // why a project was turned away
	maxExposures = 32  // as control keeps them
)

// exposureID is the form of an exposure's id, which becomes part of a host name.
var exposureID = regexp.MustCompile(`^[a-z2-7]{16}$`)

func word(text string, n int) string { return termsafe.Truncate(termsafe.Line(text), n) }

func validNames(list []string, limit int) []string {
	out := make([]string, 0, min(len(list), limit))
	for _, name := range list {
		if len(out) == limit {
			break
		}
		if corenames.Identifier(name) {
			out = append(out, name)
		}
	}
	return out
}

// cleanHello keeps of what a link says first what is shown to the operators.
func cleanHello(hello links.Hello) links.Hello {
	hello.Host, hello.Release = word(hello.Host, maxHost), word(hello.Release, maxWord)
	hello.Templates = validNames(hello.Templates, maxTemplates)
	return hello
}

// cleanProject keeps what the hub shows of a project.
func cleanProject(p links.Project) links.Project {
	out := links.Project{Up: p.Up}
	for _, s := range p.Services {
		if (s.Name == "control" || s.Name == "proxy") && len(out.Services) < 2 {
			kept := links.Service{Name: s.Name, State: word(s.State, maxWord), Health: word(s.Health, maxWord), ID: word(s.ID, maxWord)}
			if s.Name == "control" {
				kept.Asked, kept.Told, kept.Release, kept.Core = s.Asked, s.Told && s.Asked, word(s.Release, maxWord), max(min(s.Core, 1000), 0)
			}
			out.Services = append(out.Services, kept)
		}
	}
	for _, a := range p.Agents {
		if len(out.Agents) == maxAgents {
			break
		}
		if !corenames.Instance(a.Name) {
			continue
		}
		a.ID, a.Template, a.State, a.Health = word(a.ID, maxWord), word(a.Template, maxWord), word(a.State, maxWord), word(a.Health, maxWord)
		a.Activity, a.Status, a.Actor, a.Principal, a.TemplateHash = word(a.Activity, maxWord), word(a.Status, maxText), word(a.Actor, maxActor), word(a.Principal, maxActor), word(a.TemplateHash, maxWord)
		a.ImageRelease = word(a.ImageRelease, maxWord)
		if a.GitName == "" && a.GitEmail == "" {
			a.GitName, a.GitEmail, a.GitCoAuthor = "", "", false
		} else {
			id := gitident.Identity{Name: word(a.GitName, gitident.MaxName), Email: word(a.GitEmail, gitident.MaxEmail), CoAuthor: a.GitCoAuthor}
			if gitident.Validate(id) != nil {
				a.GitName, a.GitEmail, a.GitCoAuthor = "", "", false
			} else {
				a.GitName, a.GitEmail = id.Name, id.Email
			}
		}
		out.Agents = append(out.Agents, a)
	}
	for _, text := range p.Ignored {
		if len(out.Ignored) == maxIgnored {
			break
		}
		out.Ignored = append(out.Ignored, word(text, maxText))
	}
	return out
}

// cleanExposures keeps the ports that can be what a link says they are.
func cleanExposures(list []links.Exposure) []links.Exposure {
	var out []links.Exposure
	for _, e := range list {
		if len(out) == maxExposures {
			break
		}
		if e.Port < 1 || e.Port > 65535 {
			continue
		}
		e.Name = word(e.Name, maxWord)
		switch {
		case e.Where == hublink.WhereHub && (e.Protocol == hublink.ProtocolHTTP || e.Protocol == hublink.ProtocolTCP) && exposureID.MatchString(e.ID):
			e.Address = "" // the hub makes the address of a preview itself
			out = append(out, e)
		case e.Where == hublink.WhereLocal && localAddress(e.Protocol, e.Address):
			e.ID = "" // no preview, so nothing may be looked up by it
			out = append(out, e)
		}
	}
	return out
}

// localAddress says whether an address can be what a relay publishes for a protocol: `http://host:port/`, or `host:port`. A link says it and a
// page shows it, so anything else goes, whatever it holds.
func localAddress(protocol, address string) bool {
	text := address
	switch protocol {
	case hublink.ProtocolHTTP:
		var scheme, slash bool
		text, scheme = strings.CutPrefix(text, "http://")
		text, slash = strings.CutSuffix(text, "/")
		if !scheme || !slash {
			return false
		}
	case hublink.ProtocolTCP, hublink.ProtocolUDP:
	default:
		return false
	}
	host, port, err := net.SplitHostPort(text)
	if err != nil || host == "" || len(text) > maxHost {
		return false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return false
	}
	return !strings.ContainsFunc(host, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == ':')
	})
}

// cleanStatus keeps what the hub shows of what the agents are doing.
func cleanStatus(line links.StatusLine) links.StatusLine {
	agents := make([]links.AgentStatus, 0, min(len(line.Agents), maxAgents))
	for _, a := range line.Agents {
		if len(agents) == maxAgents {
			break
		}
		if corenames.InstanceID(a.ID) && corenames.Instance(a.Name) {
			a.Status, a.Activity, a.Exposed = word(a.Status, maxText), word(a.Activity, maxWord), cleanExposures(a.Exposed)
			a.BackgroundTasks = hublink.CleanBackgroundTasks(a.BackgroundTasks)
			agents = append(agents, a)
		}
	}
	line.Agents = agents
	return line
}

// maxMessageText is the longest text of a message an agent sends, as control limits it; maxSubject, its subject (control allows 120
// characters: this is in bytes); maxChoices and maxChoice, its quick answers.
const (
	maxMessageText = 16 << 10
	maxSubject     = 512
	maxChoices     = 10
	maxChoice      = 64
	maxMessageID   = 64
)

// cleanEvent keeps of an event what the hub relays: a message's text keeps its line breaks, its subject is one line, everything else is a
// word.
func cleanEvent(e links.Event) links.Event {
	out := links.Event{Seq: e.Seq, Time: e.Time, Type: word(e.Type, maxWord), Actor: word(e.Actor, maxActor), To: word(e.To, maxActor),
		Kind: word(e.Kind, maxWord), ID: word(e.ID, maxMessageID), Re: word(e.Re, maxMessageID), Outcome: word(e.Outcome, maxWord)}
	if corenames.InstanceID(e.AgentID) {
		out.AgentID, out.AgentName = e.AgentID, word(e.AgentName, maxActor)
	}
	if e.Type == "message" {
		out.Subject = termsafe.Truncate(termsafe.Line(e.Subject), maxSubject)
		out.Text = termsafe.Truncate(termsafe.Block(e.Text), maxMessageText)
	} else {
		out.Text = word(e.Text, maxText)
	}
	for _, choice := range e.Choices {
		if len(out.Choices) == maxChoices {
			break
		}
		out.Choices = append(out.Choices, word(choice, maxChoice))
	}
	if e.Job != nil {
		out.Job = cleanJobEvent(*e.Job)
	}
	return out
}

// maxJobField bounds a string a job.* event can put on a page; the list limits are hublink's, the same control checks.
const maxJobField = 512

// cleanList keeps text of each list element, at most limit elements, one line of at most size bytes.
func cleanList(list []string, limit, size int) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(list), limit))
	for _, item := range list {
		if len(out) == limit {
			break
		}
		out = append(out, word(item, size))
	}
	return out
}

// cleanJobEvent keeps of a job event what the hub keeps and the approval view shows: names, the command, the description, any
// denial or end reason, the bundle's file names and (on a request) its contents when they match the request hash, and the clipped output
// with its hash. A secret's value is never a field of the event; the output can still hold one the job printed, so it is kept only
// for the project's admins and owners to see.
func cleanJobEvent(j hublink.JobEvent) *hublink.JobEvent {
	deniedReason := word(j.DeniedReason, hublink.MaxJobReason)
	reason := word(j.Reason, maxText)
	if j.State == hublink.JobDenied {
		reason = ""
	}
	out := hublink.JobEvent{Template: word(j.Template, maxJobField), Image: word(j.Image, maxJobField), Digest: word(j.Digest, maxJobField),
		Reference: word(j.Reference, maxJobField), Request: word(j.Request, maxJobField), Egress: word(j.Egress, maxJobField), Timeout: word(j.Timeout, maxJobField),
		Runtime: word(j.Runtime, maxJobField), Resources: cleanJobResources(j.Resources), Reason: reason, State: word(j.State, maxWord),
		Description:  termsafe.Truncate(termsafe.Block(j.Description), hublink.MaxJobReason),
		DeniedReason: deniedReason,
		KilledBy:     word(j.KilledBy, maxJobField), OutputHash: word(j.OutputHash, maxJobField), Exit: j.Exit, OutputClipped: j.OutputClipped,
		Stdout: cleanJobOutput(j.Stdout, hublink.MaxJobOutputBytes), Stderr: cleanJobOutput(j.Stderr, hublink.MaxJobOutputBytes),
		Output: cleanJobOutput(j.Output, hublink.MaxJobOutputTotal)}
	out.Command = cleanList(j.Command, hublink.MaxJobCommandArgs, hublink.MaxJobArgBytes)
	out.Files = cleanList(j.Files, hublink.MaxJobFiles, maxJobField)
	out.Secrets = cleanList(j.Secrets, hublink.MaxJobAllowList, maxJobField)
	out.Services = cleanList(j.Services, hublink.MaxJobAllowList, maxJobField)
	// The request hash covers what the link sent, so it is checked before cleaning, which may collapse an argument's whitespace.
	if bundle := cleanJobBundle(j.Bundle); bundle != nil && jobUncut(j, out) && hublink.JobEventHash(j, bundle) == j.Request {
		out.Bundle = bundle
	}
	return &out
}

// jobUncut says whether cleaning cut nothing of what the request hash covers, besides the files: every list whole, every text at its full
// length, the limits as they were. Collapsed whitespace and stripped control characters are no cut. An approver would see only part of a
// request that was cut, so its files are not kept and it cannot be approved.
func jobUncut(j, cleaned hublink.JobEvent) bool {
	line := func(kept, sent string) bool { return kept == termsafe.Line(sent) }
	return line(cleaned.Template, j.Template) && line(cleaned.Reference, j.Reference) && line(cleaned.Egress, j.Egress) &&
		line(cleaned.Timeout, j.Timeout) && line(cleaned.Runtime, j.Runtime) && line(cleaned.Resources.Memory, j.Resources.Memory) &&
		cleaned.Resources.CPUs == j.Resources.CPUs && cleaned.Resources.Pids == j.Resources.Pids &&
		cleaned.Description == termsafe.Block(j.Description) && slices.EqualFunc(cleaned.Command, j.Command, line) &&
		slices.EqualFunc(cleaned.Secrets, j.Secrets, line) && slices.EqualFunc(cleaned.Services, j.Services, line)
}

// cleanJobOutput keeps a job's clipped output as it came when it is within its limit; a peer's overlong output is clipped to fit.
func cleanJobOutput(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return termsafe.ClipBytes(text, limit)
}

// cleanJobBundle keeps a bundle only if it is one a request may carry: paths inside the bundle, UTF-8 contents, and the limits
// control checks. A missing or invalid bundle is nil.
func cleanJobBundle(bundle map[string]string) map[string]string {
	if len(bundle) == 0 || len(bundle) > hublink.MaxJobFiles {
		return nil
	}
	out := make(map[string]string, len(bundle))
	total := 0
	for path, content := range bundle {
		if corenames.BundlePath(path) != "" || len(content) > hublink.MaxJobFileBytes || !utf8.ValidString(content) {
			return nil
		}
		total += len(content)
		if total > hublink.MaxJobBundleBytes {
			return nil
		}
		out[path] = content
	}
	return out
}

// cleanJobResources keeps the job template's limits as the link says them: a negative or non-finite number is no limit, and memory
// is one word. The approval view then shows the effective limits with effectiveJobResources.
func cleanJobResources(r config.Resources) config.Resources {
	if !(r.CPUs > 0) || math.IsInf(r.CPUs, 0) {
		r.CPUs = 0
	}
	r.Memory = word(r.Memory, maxWord)
	if r.Pids < 0 {
		r.Pids = 0
	}
	return r
}

// effectiveJobResources is what the approval view shows: the stored limits cleaned, with the default process limit control
// resolves into every approved job when its template set none. A sparse event never makes the API say "no pids limit".
func effectiveJobResources(r config.Resources) config.Resources {
	r = cleanJobResources(r)
	if r.Pids <= 0 {
		r.Pids = config.DefaultPids
	}
	return r
}
