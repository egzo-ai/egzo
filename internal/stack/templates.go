// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"sort"
	"strings"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
)

// publishedVersion is bumped when what Published holds changes in a way an older spawn cannot read. Version 2 adds the job
// templates (`Jobs`) and the profiles only they use (`JobProfiles`): a version 1 payload cannot say whether it had no jobs or was
// written before jobs existed, so nothing may fall back to the project file for them.
const publishedVersion = 2

// Template is one agent of the file as a spawn instantiates it: everything that decides what the
// instance is, resolved by `up`, so that a spawn needs neither the file nor any secret.
type Template struct {
	Agent      config.ResolvedAgent
	Profile    *config.ResolvedProfile
	Workspaces map[string]config.ResolvedWorkspace // the declared workspaces its mounts name
	// PromptText is the text of the agent's prompt file, read when `up` ran: an instance needs nothing on the host.
	PromptText string
	// Image is the harness image, resolved when `up` ran, or the image it built.
	Image string
	// LocalPorts and Hub are what the project says about where a declared port can open, for a template that declares ports: the instance is
	// told them, and a change of either makes its instances stale. A template without ports does not depend on them.
	LocalPorts *config.ResolvedLocalPorts `json:",omitempty"`
	Hub        bool                       `json:",omitempty"`
	// Hash fingerprints what goes into an instance of the template: an instance carries the hash of the
	// template it was spawned from, and when it moves, the instance is stale. Of the egress profile it
	// covers only what the agent container gets from it (agentFacing): the rest of the profile is the
	// proxy's policy, which `up` reloads without touching the instances.
	Hash string
}

// agentFacing is what an instance takes from its egress profile, which only a new container can change: the placeholder
// variables and the services they belong to (the instance's stand-in for each is derived from its id and the service's name,
// not from the secret), the hosts of git's credential helper, and the OAuth services whose stand-ins spawn gives the client. Whatever
// agentContainer or a spawn reads from the profile belongs here, and nothing else: hosts, allow, paths, inspect and
// ssh servers are the proxy's, and a new value of a secret reaches the proxy alone.
type agentFacing struct {
	Placeholders map[string]string `json:",omitempty"` // variable -> service
	SignIns      []string          `json:",omitempty"`
}

func agentFacingOf(profile *config.ResolvedProfile, agent config.ResolvedAgent) agentFacing {
	facing := agentFacing{}
	if profile == nil {
		return facing
	}
	for name, service := range profile.Services {
		if service.Placeholder != "" && service.SecretRef() != "" {
			if facing.Placeholders == nil {
				facing.Placeholders = map[string]string{}
			}
			facing.Placeholders[service.Placeholder] = name
			if helper := service.GitCredentialHelper; helper != nil {
				facing.Placeholders[service.Placeholder] += " " + helper.Username + "@" + strings.Join(service.Hosts, " ") // git's credential helper
			}
		}
	}
	facing.SignIns = SignInServices(profile, agent.Harness)
	return facing
}

// Published is what `up` leaves in the control sidecar for spawn: the templates, and what is needed to
// run an instance as `up` would have run it.
type Published struct {
	Version int
	Project string
	Dir     string
	// Image is the all-in-one egzo image: the prep containers use it.
	Image string
	// User is the "uid:gid" instances run as: the user who ran `up`.
	User      string
	Templates map[string]Template
	// Jobs are the job templates `up` published, so a proxy restarted without `up` still knows which job templates exist and what
	// a request of one may name. They are not templates an instance can be made of.
	Jobs map[string]config.ResolvedJob `json:",omitempty"`
	// JobProfiles are the egress profiles those job templates run under, by name: a profile only jobs use is in no agent's
	// template, so it would be lost by a proxy that reloads the policy from the published templates.
	JobProfiles map[string]*config.ResolvedProfile `json:",omitempty"`
	// Spec is the hash of the spec snapshot `up` stored with these templates: it changes with any change to the project, also one no
	// template hash covers (a profile's allow list), so whoever shows what the snapshot says knows to read it again.
	Spec string `json:",omitempty"`
	// FeaturesOff is what the project turned off (features.off), as `up` resolved it: the control sidecar refuses the tools of a
	// feature that is off before a person is asked to do anything about a request it could never carry out (#366).
	FeaturesOff []string `json:",omitempty"`
}

// Publish resolves the templates of a project. It reads the prompt files: the text travels in the template, so a
// spawn needs no file, and a changed prompt makes its instances stale.
func Publish(project *config.Resolved, dir, image, harnessPrefix, user string) (Published, error) {
	prompts, err := ReadPrompts(project, dir)
	if err != nil {
		return Published{}, err
	}
	published := Published{Version: publishedVersion, Project: project.Name, Dir: dir, Image: image, User: user, Templates: map[string]Template{},
		Jobs: maps.Clone(project.Jobs), JobProfiles: map[string]*config.ResolvedProfile{}, FeaturesOff: project.FeaturesOff}
	for _, container := range project.Containers() {
		// the image as `up` publishes it: for a build, the tag `up` builds, which covers the context, so a changed file changes it
		image, err := templateImage(project, dir, container, harnessPrefix)
		if err != nil {
			return Published{}, err
		}
		name := container.Name
		if container.Kind == "job" {
			job := published.Jobs[name]
			job.Image = image // pinned to its digest once the image is ready (prepareImages)
			published.Jobs[name] = job
			if profile := project.Egress[job.Egress]; profile != nil {
				published.JobProfiles[job.Egress] = profile
			}
			continue
		}
		agent := project.Agents[name]
		template := Template{
			Agent:      agent,
			Profile:    project.Egress[agent.Egress],
			Workspaces: map[string]config.ResolvedWorkspace{},
			PromptText: prompts[name],
			Image:      image,
		}
		if len(agent.Ports) > 0 {
			template.LocalPorts, template.Hub = project.LocalPorts, project.Hub != nil
		}
		template.Agent.Prompt = "" // the text is in PromptText: the path means nothing to a spawn
		for _, mount := range agent.Workspaces {
			template.Workspaces[mount.Name] = project.Workspaces[mount.Name]
		}
		template.Hash = templateHash(template)
		published.Templates[name] = template
	}
	return published, nil
}

// templateImage is the image a template's container runs, as `up` publishes it: the tag of its build, its image, or for an agent
// without either its harness's stock image.
func templateImage(project *config.Resolved, dir string, template config.TemplateContainer, harnessPrefix string) (string, error) {
	harness := harnessOf(project, template)
	switch {
	case template.Build != nil:
		plan, err := planBuild(project.Name, dir, template, harness, harnessPrefix)
		if err != nil {
			return "", err
		}
		return plan.Tag, nil
	case template.Kind == "agent":
		return agentImage(project.Agents[template.Name], harnessPrefix), nil
	}
	return template.Image, nil
}

// harnessOf is the harness of an agent template; a job has none.
func harnessOf(project *config.Resolved, template config.TemplateContainer) string {
	if template.Kind == "agent" {
		return project.Agents[template.Name].Harness
	}
	return ""
}

func templateHash(template Template) string {
	facing := agentFacingOf(template.Profile, template.Agent)
	template.Hash = ""
	template.Profile = nil      // the proxy's: only what the agent takes from it counts
	template.Agent.Spawns = nil // the control sidecar's policy, read at each spawn: nothing of the container
	template.Agent.Jobs = nil   // likewise, read at each job request
	return hash(struct {
		Template Template
		Egress   agentFacing
	}{template, facing})
}

// Names lists the templates, sorted.
func (p Published) Names() []string { return sortedKeys(p.Templates) }

// Marshal is the form the templates are stored in.
func (p Published) Marshal() ([]byte, error) { return json.Marshal(p) }

// ParsePublished reads what Marshal wrote.
func ParsePublished(data []byte) (Published, error) {
	var p Published
	if err := json.Unmarshal(data, &p); err != nil {
		return Published{}, fmt.Errorf("the published templates are unreadable: %w", err)
	}
	if p.Version != publishedVersion {
		return Published{}, fmt.Errorf("the published templates are version %d, this egzo reads version %d: run `egzo project up` with this version", p.Version, publishedVersion)
	}
	return p, nil
}

// View is the project as one or more instances see it: the agents are the given instances (name to
// template), each a copy of its template under its own name, with the image resolved. The functions that compute an agent's resources work on it unchanged.
func (p Published) View(instances map[string]string) *config.Resolved {
	view := &config.Resolved{
		Name:       p.Project,
		Workspaces: map[string]config.ResolvedWorkspace{},
		Agents:     map[string]config.ResolvedAgent{},
		Egress:     map[string]*config.ResolvedProfile{},
	}
	for name, templateName := range instances {
		template, ok := p.Templates[templateName]
		if !ok {
			continue
		}
		agent := template.Agent
		agent.Image = template.Image
		view.Agents[name] = agent
		if template.LocalPorts != nil {
			view.LocalPorts = template.LocalPorts
		}
		if template.Hub {
			view.Hub = &config.ResolvedHub{} // only to say that a hub is named: an instance has no use for its address
		}
		for key, ws := range template.Workspaces {
			view.Workspaces[key] = ws
		}
		if template.Profile != nil {
			view.Egress[agent.Egress] = template.Profile
		}
	}
	for name, profile := range p.JobProfiles {
		view.Egress[name] = profile
	}
	return view
}

// AsProject is the project as the published templates describe it, each template an agent under its own
// name: what restarting the proxy builds its policy from, so a file edited since `up` changes nothing.
// The secrets and the secret key are the file's (nil for none), since the templates hold references and never where a
// secret lives. The jobs are the published ones alone: the format version says whether `up` published them, so a file
// edited since can neither add a job template nor a profile only jobs use on a proxy restart.
func (p Published) AsProject(file *config.Resolved) *config.Resolved {
	instances := map[string]string{}
	for name := range p.Templates {
		instances[name] = name
	}
	view := p.View(instances)
	view.Hub, view.LocalPorts = nil, nil
	view.Jobs = p.Jobs
	if file != nil {
		view.Secrets, view.SecretKey = file.Secrets, file.SecretKey
		if file.Proxy != nil && file.Proxy.Upstream != nil {
			view.Proxy = &config.ResolvedProxy{Upstream: file.Proxy.Upstream} // for the policy: the image is not the view's
		}
	}
	return view
}

// prompts maps instances to the prompt text of their template.
func (p Published) prompts(instances map[string]string) map[string]string {
	out := map[string]string{}
	for name, templateName := range instances {
		if text := p.Templates[templateName].PromptText; text != "" {
			out[name] = text
		}
	}
	return out
}

// inputs is what DesireInstance needs besides the view.
func (p Published) inputs(instances map[string]string, tokens map[string]string, existing []string) Inputs {
	return Inputs{Image: p.Image, Tokens: tokens, User: p.User, Prompts: p.prompts(instances), Instances: existing}
}

// ErrNotPublished means `up` has not published templates yet.
var ErrNotPublished = errors.New("no templates are published: run `egzo project up` first")

// ReadPublished asks the control sidecar for the templates `up` last published.
func ReadPublished(ctx context.Context, c *engine.Client, project string) (Published, error) {
	data, err := ControlRequest(ctx, c, project, "GET", "/v1/templates", nil)
	if err != nil {
		if strings.Contains(err.Error(), "no templates published") {
			return Published{}, ErrNotPublished
		}
		return Published{}, err
	}
	return ParsePublished(data)
}

// publishTemplates stores the templates in the control sidecar unless it already holds exactly these.
func publishTemplates(ctx context.Context, c *engine.Client, p Published, controlName string, fresh bool, out io.Writer) (bool, error) {
	data, err := p.Marshal()
	if err != nil {
		return false, err
	}
	if !fresh {
		current, err := SidecarRequest(ctx, c, controlName, "control", "GET", "/v1/templates", nil)
		if err != nil {
			return false, fmt.Errorf("check the published templates: %w", err)
		}
		if current.ExitCode == 0 && bytes.Equal(bytes.TrimSpace(current.Stdout), data) {
			return false, nil
		}
	}
	result, err := SidecarRequest(ctx, c, controlName, "control", "PUT", "/v1/templates", data)
	if err != nil {
		return false, fmt.Errorf("publish the templates: %w", err)
	}
	if result.ExitCode != 0 {
		return false, fmt.Errorf("publish the templates: %s", strings.TrimSpace(string(result.Stderr)))
	}
	fmt.Fprintf(out, "publish templates %s\n", strings.Join(p.Names(), ", "))
	return true, nil
}

// templateNamesList is for messages.
func templateNamesList(p Published) string {
	names := p.Names()
	if len(names) == 0 {
		return "none"
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
