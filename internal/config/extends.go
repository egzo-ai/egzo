// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/names"
)

// Template inheritance (#559): an entry of a named section may say `extends: <name>`, another entry of the same section, and is that
// entry with its own keys over it. It is resolved on the document, before anything reads the file, so everything after Parse sees each
// entry whole and nothing of extends: the merged entry is checked as if it had been written out, and an entry whose name starts with a
// dot (`.base`) is hidden: a template for others to extend, gone once they are resolved.
//
// The merge is Docker Compose's (https://docs.docker.com/reference/compose-file/merge/): mappings merge key by key, at every depth;
// lists combine, the parent's entries then the child's, without duplicates (compared by their whole value); scalars replace. A value
// tagged !override replaces what it inherits instead of merging with it, and a key tagged !reset is removed. Both tags are only for a
// key an entry inherits through extends:; any other use, and any other tag of egzo's own, is an error. A single parent: extends names
// one entry, which may extend another.

// extendingSection is a section of the file whose entries may extend each other, and what an entry of it is called in messages.
type extendingSection struct {
	key, noun string
}

var extendingSections = []extendingSection{
	{"egress", "egress profile"},
	{"workspaces", "workspace"},
	{"agents", "agent"},
	{"jobs", "job"},
}

// extendsKey is the key that names the entry an entry extends.
const extendsKey = "extends"

// The tags of Compose's merge: a value that replaces what it inherits, and a key that removes it.
const (
	overrideTag = "!override"
	resetTag    = "!reset"
)

// resolveExtends resolves extends: in the document, in place, and takes hidden entries out. What is wrong is reported with its place;
// an entry that cannot be resolved is left as written, without its extends:, so the checks after it still read the rest of the file.
func resolveExtends(document *yaml.Node, found *[]located) {
	if document == nil || document.Kind != yaml.MappingNode {
		return
	}
	var resolvers []*extendsResolver
	for _, section := range extendingSections {
		entries := mappingValue(document, section.key)
		if entries == nil || entries.Kind != yaml.MappingNode {
			continue
		}
		r := &extendsResolver{section: section, entries: entries, found: found, done: map[string]*yaml.Node{}}
		r.resolveAll()
		resolvers = append(resolvers, r)
	}
	// A tag the merge used is gone; one left was somewhere the merge does not look.
	checkTags(document, "", found)
	hidden := map[string][]string{}
	for _, r := range resolvers {
		hidden[r.section.key] = r.removeHidden()
	}
	checkHiddenReferences(document, hidden, found)
}

type extendsResolver struct {
	section extendingSection
	entries *yaml.Node
	found   *[]located
	// done is each entry resolved: its keys merged over its parent's, without extends.
	done map[string]*yaml.Node
}

func (r *extendsResolver) report(at *yaml.Node, format string, args ...any) {
	*r.found = append(*r.found, located{at.Line, at.Column, fmt.Sprintf(format, args...)})
}

// entry finds an entry of the section by name: its key node and its value.
func (r *extendsResolver) entry(name string) (key, value *yaml.Node) {
	for i := 0; i+1 < len(r.entries.Content); i += 2 {
		if r.entries.Content[i].Value == name {
			return r.entries.Content[i], r.entries.Content[i+1]
		}
	}
	return nil, nil
}

// resolveAll resolves every entry of the section in place.
func (r *extendsResolver) resolveAll() {
	for i := 0; i+1 < len(r.entries.Content); i += 2 {
		r.entries.Content[i+1] = r.resolve(r.entries.Content[i].Value, nil)
	}
}

// removeHidden checks the hidden entries of the section, takes them out and returns their names.
func (r *extendsResolver) removeHidden() []string {
	var hidden []int
	var hiddenNames []string
	for i := 0; i+1 < len(r.entries.Content); i += 2 {
		key := r.entries.Content[i]
		if strings.HasPrefix(key.Value, ".") {
			if !names.Identifier(key.Value[1:]) {
				r.report(key, "%s: %q: a hidden %s is a dot and a name, and a name is %s", r.section.key, key.Value, r.section.noun, names.IdentifierRule)
			}
			hidden = append(hidden, i)
			hiddenNames = append(hiddenNames, key.Value)
		}
	}
	// Hidden entries exist only to be extended: nothing after the file is resolved sees them. Each is checked first, as far as an entry
	// that need not be whole can be: its keys and the types of its values.
	element := keysOf(reflect.TypeOf(File{}))[r.section.key].Elem()
	for _, i := range slices.Backward(hidden) {
		path := r.section.key + "." + r.entries.Content[i].Value
		value := r.entries.Content[i+1]
		unknownKeys(value, element, path, r.found)
		if err := value.Decode(reflect.New(element).Interface()); err != nil {
			*r.found = append(*r.found, decodeProblems(err)...)
		}
	}
	for _, i := range slices.Backward(hidden) {
		r.entries.Content = slices.Delete(r.entries.Content, i, i+2)
	}
	return hiddenNames
}

// resolve returns the entry with its parents merged under it. chain is the entries being resolved, for a cycle.
func (r *extendsResolver) resolve(name string, chain []string) *yaml.Node {
	if resolved, ok := r.done[name]; ok {
		return resolved
	}
	_, value := r.entry(name)
	node := deref(value)
	if node == nil || node.Kind != yaml.MappingNode {
		return value // not an entry extends can be read from: the decoder says what is wrong with it
	}
	parentKey, parentNode := mappingEntry(node, extendsKey)
	if parentKey == nil {
		r.done[name] = node
		return node
	}
	own := withoutKey(node, extendsKey)
	resolved := own
	path := r.section.key + "." + name
	parent := deref(parentNode)
	switch {
	case parent.Kind != yaml.ScalarNode || parent.Tag != "!!str" || parent.Value == "":
		r.report(parentNode, "%s: extends names another %s of %s", path, r.section.noun, r.section.key)
	case slices.Contains(chain, parent.Value) || parent.Value == name:
		cycle := append(slices.Clone(chain[slices.Index(append(chain, name), parent.Value):]), name, parent.Value)
		r.report(parentNode, "%s: extends makes a cycle: %s", path, strings.Join(cycle, " -> "))
	default:
		if _, exists := r.entry(parent.Value); exists == nil {
			r.report(parentNode, "%s: extends %q, which is not %s %s%s", path, parent.Value, article(r.section.noun), r.section.noun,
				r.didYouMean(parent.Value))
			break
		}
		if base := r.resolve(parent.Value, append(chain, name)); base != nil && deref(base).Kind == yaml.MappingNode {
			resolved = r.merge(deref(base), own, path)
		}
	}
	r.done[name] = resolved
	return resolved
}

func (r *extendsResolver) didYouMean(name string) string {
	var known []string
	for i := 0; i+1 < len(r.entries.Content); i += 2 {
		known = append(known, r.entries.Content[i].Value)
	}
	if guess := suggest(name, known); guess != "" {
		return fmt.Sprintf(" (did you mean %q?)", guess)
	}
	return ""
}

func article(noun string) string {
	if strings.IndexAny(noun[:1], "aeiou") == 0 {
		return "an"
	}
	return "a"
}

// merge is top over base, by Compose's rules, at path. Neither is changed: the result shares no mapping or list with them that it
// changed.
func (r *extendsResolver) merge(base, top *yaml.Node, path string) *yaml.Node {
	base, top = deref(base), deref(top)
	if top.Tag == overrideTag {
		return untagged(top)
	}
	switch {
	case base.Kind == yaml.MappingNode && top.Kind == yaml.MappingNode:
		merged := &yaml.Node{Kind: yaml.MappingNode, Tag: top.Tag, Style: top.Style, Line: top.Line, Column: top.Column}
		merged.Content = slices.Clone(base.Content)
		for i := 0; i+1 < len(top.Content); i += 2 {
			key, value := top.Content[i], top.Content[i+1]
			_, inherited := mappingEntry(merged, key.Value)
			at := slices.Index(merged.Content, inherited) - 1
			switch {
			case inherited == nil:
				merged.Content = append(merged.Content, key, value) // a tag in it inherits nothing: checkTags reports it
			case deref(value).Tag == resetTag:
				merged.Content = slices.Delete(merged.Content, at, at+2)
			default:
				merged.Content[at], merged.Content[at+1] = key, r.merge(inherited, value, join(path, key.Value))
			}
		}
		return merged
	case base.Kind == yaml.SequenceNode && top.Kind == yaml.SequenceNode:
		combined := &yaml.Node{Kind: yaml.SequenceNode, Tag: top.Tag, Style: top.Style, Line: top.Line, Column: top.Column}
		for _, item := range append(slices.Clone(base.Content), top.Content...) {
			if !slices.ContainsFunc(combined.Content, func(seen *yaml.Node) bool { return sameValue(seen, item) }) {
				combined.Content = append(combined.Content, item)
			}
		}
		return combined
	case base.Kind == yaml.ScalarNode && top.Kind == yaml.ScalarNode:
		return top
	}
	hint := ""
	if top.Kind == yaml.ScalarNode && base.Kind == yaml.MappingNode && servicePath(path) {
		hint = fmt.Sprintf(", or { credential: %s } to change only its credential", top.Value)
	}
	r.report(top, "%s: %s cannot merge with the %s it inherits: write !override before it to replace it%s", path, kindName(top, true),
		kindName(base, false), hint)
	return base
}

// servicePath reports whether path is a service of an egress profile: egress.<profile>.services.<service>.
func servicePath(path string) bool {
	parts := strings.Split(path, ".")
	return len(parts) == 4 && parts[0] == "egress" && parts[2] == "services"
}

func kindName(node *yaml.Node, article bool) string {
	name := "value"
	switch node.Kind {
	case yaml.MappingNode:
		name = "mapping"
	case yaml.SequenceNode:
		name = "list"
	}
	if article {
		if name == "value" {
			return "a single value"
		}
		return "a " + name
	}
	return name
}

// untagged is a copy of a node without its tag, which is then the one YAML gives it untagged.
func untagged(node *yaml.Node) *yaml.Node {
	copied := *node
	copied.Tag = ""
	copied.Style &^= yaml.TaggedStyle
	copied.Tag = copied.ShortTag()
	return &copied
}

// sameValue reports whether two nodes are the same value: a list keeps one of them.
func sameValue(a, b *yaml.Node) bool {
	a, b = deref(a), deref(b)
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case yaml.ScalarNode:
		return a.ShortTag() == b.ShortTag() && a.Value == b.Value
	case yaml.SequenceNode:
		return slices.EqualFunc(a.Content, b.Content, sameValue)
	case yaml.MappingNode:
		if len(a.Content) != len(b.Content) {
			return false
		}
		for i := 0; i+1 < len(a.Content); i += 2 {
			if _, other := mappingEntry(b, a.Content[i].Value); other == nil || !sameValue(a.Content[i+1], other) {
				return false
			}
		}
		return true
	}
	return false
}

// checkTags reports every tag of egzo's own left in the document: !override and !reset where the merge does not use them (in an entry
// without extends:, on a key it does not inherit), and any other. YAML's own tags (!!str) are fine.
func checkTags(node *yaml.Node, path string, found *[]located) {
	if node == nil || node.Kind == yaml.AliasNode {
		return
	}
	if strings.HasPrefix(node.Tag, "!") && !strings.HasPrefix(node.Tag, "!!") {
		where := path
		if where != "" {
			where += ": "
		}
		text := fmt.Sprintf("%s%s is only for a key an entry inherits through extends:", where, node.Tag)
		if node.Tag != overrideTag && node.Tag != resetTag {
			text = fmt.Sprintf("%sunknown tag %s: the file takes only !override and !reset, on a key an entry inherits through extends:", where, node.Tag)
		}
		*found = append(*found, located{node.Line, node.Column, text})
	}
	for i, child := range node.Content {
		childPath := path
		if node.Kind == yaml.MappingNode {
			if i%2 == 0 {
				checkTags(child, path, found)
				continue
			}
			childPath = join(path, node.Content[i-1].Value)
		}
		checkTags(child, childPath, found)
	}
}

// deref is the node an alias stands for.
func deref(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

// mappingEntry finds a key of a mapping: its key node and its value.
func mappingEntry(mapping *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i], mapping.Content[i+1]
		}
	}
	return nil, nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	_, value := mappingEntry(mapping, key)
	return deref(value)
}

// withoutKey is a copy of a mapping without one of its keys.
func withoutKey(mapping *yaml.Node, key string) *yaml.Node {
	copied := *mapping
	copied.Content = nil
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value != key {
			copied.Content = append(copied.Content, mapping.Content[i], mapping.Content[i+1])
		}
	}
	return &copied
}

// checkHiddenReferences reports a hidden entry named where an entry is used: an agent's egress, workspaces, spawns and jobs, and a
// job's egress. A hidden entry is a template for others to extend, never used itself.
func checkHiddenReferences(document *yaml.Node, hidden map[string][]string, found *[]located) {
	check := func(at *yaml.Node, path, section, noun string) {
		node := deref(at)
		if node == nil || node.Kind != yaml.ScalarNode {
			return
		}
		name := node.Value
		if section == "workspaces" {
			name, _, _ = strings.Cut(name, ":") // a workspace is named with its mode: .base:ro
		}
		if !slices.Contains(hidden[section], name) {
			return
		}
		*found = append(*found, located{node.Line, node.Column,
			fmt.Sprintf("%s: %q is a hidden %s: it can only be extended, and is never used itself", path, name, noun)})
	}
	list := func(at *yaml.Node, path, section, noun string) {
		node := deref(at)
		if node == nil || node.Kind != yaml.SequenceNode {
			return
		}
		for _, item := range node.Content {
			check(item, path, section, noun)
		}
	}
	for _, section := range []string{"agents", "jobs"} {
		entries := mappingValue(document, section)
		if entries == nil || entries.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(entries.Content); i += 2 {
			entry := deref(entries.Content[i+1])
			if entry == nil || entry.Kind != yaml.MappingNode {
				continue
			}
			path := section + "." + entries.Content[i].Value
			_, egress := mappingEntry(entry, "egress")
			check(egress, path+".egress", "egress", "egress profile")
			if section == "agents" {
				_, workspaces := mappingEntry(entry, "workspaces")
				list(workspaces, path+".workspaces", "workspaces", "workspace")
				_, spawns := mappingEntry(entry, "spawns")
				list(spawns, path+".spawns", "agents", "agent")
				_, jobs := mappingEntry(entry, "jobs")
				list(jobs, path+".jobs", "jobs", "job")
			}
		}
	}
}
