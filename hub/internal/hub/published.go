package hub

import "github.com/egzo-ai/egzo/hub/internal/links"

// maxTemplateHash bounds what the hub keeps of a template's hash: a sha256 in hex is 64.
const maxTemplateHash = 128

// withTemplates fills in the templates of a project, the hash of each, and which of its instances are stale, from what the link pushed
// with it. A link that never read them says nothing: its agents are not stale for that.
func withTemplates(p links.Project, published links.Published) links.Project {
	if published.Templates == nil {
		return p
	}
	p.Templates = validNames(published.Names(), maxTemplates)
	p.AHP = nil
	p.TemplateHashes = map[string]string{}
	for _, name := range p.Templates {
		if hash := published.Templates[name]; len(hash) <= maxTemplateHash {
			p.TemplateHashes[name] = hash
		}
		if mode, ok := published.AHP[name]; ok {
			if p.AHP == nil {
				p.AHP = map[string]links.AHPMode{}
			}
			p.AHP[name] = mode
		}
	}
	agents := make([]links.Agent, len(p.Agents))
	for i, a := range p.Agents {
		agents[i] = a
		if a.TemplateHash != "" {
			hash, found := published.Templates[a.Template]
			agents[i].Stale = !found || hash != a.TemplateHash
		}
	}
	p.Agents = agents
	return p
}
