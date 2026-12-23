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
// lists combine, the parent's entries then the child's, without duplicates (compared by their whole value); scalars replace. A key
// whose value is tagged !override replaces what it inherits instead of merging with it, and one tagged !reset is removed. Both are only
// for a key an entry inherits through extends:; any other use, and any tag but YAML's core ones, is an error. A single parent: extends
// names one entry, which may extend another.

// extendingNouns are the sections whose entries may extend each other, with what an entry of each is called in messages.
var extendingNouns = map[string]struct{ article, noun string }{
	"egress": {"an", "egress profile"}, "workspaces": {"a", "workspace"}, "agents": {"an", "agent"}, "jobs": {"a", "job"},
}

const (
	extendsKey  = "extends"
	overrideTag = "!override"
	resetTag    = "!reset"
)

// coreTags are the tags a file may write explicitly: YAML's own.
var coreTags = []string{"!!str", "!!int", "!!float", "!!bool", "!!null", "!!seq", "!!map", "!!timestamp", "!!binary"}

// hiddenReferences are the places that use an entry, which cannot name a hidden one: the section and key, and the section it names.
var hiddenReferences = []struct {
	section, key, target string
	list                 bool
}{
	{"agents", "egress", "egress", false},
	{"agents", "workspaces", "workspaces", true},
	{"agents", "spawns", "agents", true},
	{"agents", "jobs", "jobs", true},
	{"jobs", "egress", "egress", false},
}

// resolveExtends resolves extends: in the document, in place, and takes hidden entries out. What is wrong is reported with its place;
// an entry that cannot be resolved is left as written, without its extends:, so the checks after it still read the rest of the file.
func resolveExtends(document *yaml.Node, found *[]located) {
	if document == nil || document.Kind != yaml.MappingNode {
		return
	}
	var resolvers []*extendsResolver
	for _, section := range []string{"egress", "workspaces", "agents", "jobs"} {
		if entries := mappingValue(document, section); entries != nil && entries.Kind == yaml.MappingNode {
			r := &extendsResolver{section: section, entries: entries, found: found, byName: map[string]*yaml.Node{}, done: map[string]*yaml.Node{}}
			r.resolveAll()
			resolvers = append(resolvers, r)
		}
	}
	// A tag the merge used is gone; one left was somewhere the merge does not look.
	checkTags(document, "", found)
	hidden := map[string][]string{}
	for _, r := range resolvers {
		hidden[r.section] = r.removeHidden()
	}
	checkHiddenReferences(document, hidden, found)
}

type extendsResolver struct {
	section string
	entries *yaml.Node
	found   *[]located
	names   []string
	byName  map[string]*yaml.Node
	// done is each entry resolved: its keys merged over its parent's, without extends.
	done map[string]*yaml.Node
}

func (r *extendsResolver) report(at *yaml.Node, format string, args ...any) {
	*r.found = append(*r.found, located{at.Line, at.Column, fmt.Sprintf(format, args...)})
}

// resolveAll resolves every entry of the section in place.
func (r *extendsResolver) resolveAll() {
	for i := 0; i+1 < len(r.entries.Content); i += 2 {
		name := r.entries.Content[i].Value
		r.names = append(r.names, name)
		if first, twice := r.byName[name]; !twice {
			r.byName[name] = r.entries.Content[i+1]
		} else if strings.HasPrefix(name, ".") { // the decoder reports a concrete name written twice; a hidden one is gone before it reads
			r.report(r.entries.Content[i], "%s: mapping key %q already defined at line %d", r.section, name, r.entries.Content[slices.Index(r.entries.Content, first)-1].Line)
		}
	}
	for i := 0; i+1 < len(r.entries.Content); i += 2 {
		r.entries.Content[i+1] = r.resolve(r.entries.Content[i].Value, nil)
	}
}

// removeHidden checks the hidden entries of the section, takes them out and returns their names. Hidden entries exist only to be
// extended: nothing after the file is resolved sees them. Each is checked first, as far as an entry that need not be whole can be: its
// keys and the types of its values.
func (r *extendsResolver) removeHidden() []string {
	var hidden []string
	element := keysOf(reflect.TypeOf(File{}))[r.section].Elem()
	for i := len(r.entries.Content) - 2; i >= 0; i -= 2 {
		key, value := r.entries.Content[i], r.entries.Content[i+1]
		if !strings.HasPrefix(key.Value, ".") {
			continue
		}
		if !names.Identifier(key.Value[1:]) {
			r.report(key, "%s: %q: a hidden %s is a dot and a name, and a name is %s", r.section, key.Value, extendingNouns[r.section].noun,
				names.IdentifierRule)
		}
		unknownKeys(value, element, r.section+"."+key.Value, r.found)
		if err := value.Decode(reflect.New(element).Interface()); err != nil {
			*r.found = append(*r.found, decodeProblems(err)...)
		}
		hidden = append(hidden, key.Value)
		r.entries.Content = slices.Delete(r.entries.Content, i, i+2)
	}
	return hidden
}

// resolve returns the entry with its parents merged under it. chain is the entries being resolved, for a cycle.
func (r *extendsResolver) resolve(name string, chain []string) *yaml.Node {
	if resolved, ok := r.done[name]; ok {
		return resolved
	}
	value := r.byName[name]
	node := deref(value)
	parentKey, parentNode := mappingEntry(node, extendsKey)
	if parentKey == nil {
		return value // nothing to resolve; not a mapping, the decoder says what is wrong with it
	}
	path := r.section + "." + name
	r.duplicateKeys(node, path)
	own := *node
	own.Content = nil
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value != extendsKey { // a second extends: was reported as written twice
			own.Content = append(own.Content, node.Content[i], node.Content[i+1])
		}
	}
	resolved := &own
	parent := deref(parentNode)
	noun := extendingNouns[r.section]
	switch _, exists := r.byName[parent.Value]; {
	case parent.Kind != yaml.ScalarNode || parent.Tag != "!!str" || parent.Value == "":
		r.report(parentNode, "%s: extends names another %s of %s", path, noun.noun, r.section)
	case slices.Contains(chain, parent.Value) || parent.Value == name:
		cycle := append(slices.Clone(chain[slices.Index(append(chain, name), parent.Value):]), name, parent.Value)
		r.report(parentNode, "%s: extends makes a cycle: %s", path, strings.Join(cycle, " -> "))
	case !exists:
		hint := ""
		if guess := suggest(parent.Value, r.names); guess != "" {
			hint = fmt.Sprintf(" (did you mean %q?)", guess)
		}
		r.report(parentNode, "%s: extends %q, which is not %s %s%s", path, parent.Value, noun.article, noun.noun, hint)
	default:
		if base := deref(r.resolve(parent.Value, append(chain, name))); base.Kind == yaml.MappingNode {
			resolved = r.merge(base, &own, path)
		}
	}
	r.done[name] = resolved
	return resolved
}

// duplicateKeys reports a key written twice in a mapping that is merged, which the decoder never sees as written.
func (r *extendsResolver) duplicateKeys(mapping *yaml.Node, path string) {
	for i := 2; i+1 < len(mapping.Content); i += 2 {
		key := mapping.Content[i]
		if first, _ := mappingEntry(&yaml.Node{Kind: yaml.MappingNode, Content: mapping.Content[:i]}, key.Value); first != nil {
			r.report(key, "%s: mapping key %q already defined at line %d", path, key.Value, first.Line)
		}
	}
}

// merge is top over base, by Compose's rules, at path. Neither is changed: the result shares no mapping or list with them that it
// changed.
func (r *extendsResolver) merge(base, top *yaml.Node, path string) *yaml.Node {
	base, top = deref(base), deref(top)
	switch {
	case base.Kind == yaml.MappingNode && top.Kind == yaml.MappingNode:
		merged := &yaml.Node{Kind: yaml.MappingNode, Tag: top.Tag, Style: top.Style, Line: top.Line, Column: top.Column}
		merged.Content = slices.Clone(base.Content)
		for i := 0; i+1 < len(top.Content); i += 2 {
			key, value := top.Content[i], deref(top.Content[i+1])
			_, inherited := mappingEntry(merged, key.Value)
			at := slices.Index(merged.Content, inherited) - 1
			switch {
			case inherited == nil:
				merged.Content = append(merged.Content, key, top.Content[i+1]) // a tag in it inherits nothing: checkTags reports it
			case value.Tag == resetTag:
				merged.Content = slices.Delete(merged.Content, at, at+2)
			case value.Tag == overrideTag:
				merged.Content[at], merged.Content[at+1] = key, untagged(value)
			default:
				if value.Kind == yaml.MappingNode {
					r.duplicateKeys(value, join(path, key.Value))
				}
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
	kind := map[yaml.Kind]string{yaml.MappingNode: "mapping", yaml.SequenceNode: "list", yaml.ScalarNode: "single value"}
	hint := ""
	if parts := strings.Split(path, "."); top.Kind == yaml.ScalarNode && len(parts) == 4 && parts[0] == "egress" && parts[2] == "services" {
		hint = fmt.Sprintf(", or { credential: %s } to change only its credential", top.Value)
	}
	r.report(top, "%s: a %s cannot merge with the %s it inherits: write !override before it to replace it%s", path, kind[top.Kind],
		kind[base.Kind], hint)
	checkTags(top, path, r.found) // it is left out: what is wrong in it is said now
	return base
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
	if a.Kind != b.Kind || len(a.Content) != len(b.Content) {
		return false
	}
	switch a.Kind {
	case yaml.ScalarNode:
		return a.ShortTag() == b.ShortTag() && a.Value == b.Value
	case yaml.MappingNode:
		for i := 0; i+1 < len(a.Content); i += 2 {
			if _, other := mappingEntry(b, a.Content[i].Value); other == nil || !sameValue(a.Content[i+1], other) {
				return false
			}
		}
		return true
	}
	return slices.EqualFunc(a.Content, b.Content, sameValue)
}

// checkTags reports every tag written in the document that is not one of YAML's core tags: !override and !reset where the merge does
// not use them (on an entry itself, in an entry without extends:, on a key it does not inherit), and any other.
func checkTags(node *yaml.Node, path string, found *[]located) {
	if node == nil || node.Kind == yaml.AliasNode {
		return
	}
	if node.Style&yaml.TaggedStyle != 0 && !slices.Contains(coreTags, node.Tag) {
		text := fmt.Sprintf("%s is only for a key an entry inherits through extends:", node.Tag)
		if node.Tag != overrideTag && node.Tag != resetTag {
			text = fmt.Sprintf("unknown tag %s: the file takes only !override and !reset, on a key an entry inherits through extends:", node.Tag)
		}
		if path != "" {
			text = path + ": " + text
		}
		*found = append(*found, located{node.Line, node.Column, text})
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 1 {
			checkTags(child, join(path, node.Content[i-1].Value), found)
		} else {
			checkTags(child, path, found)
		}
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
	for i := 0; mapping != nil && mapping.Kind == yaml.MappingNode && i+1 < len(mapping.Content); i += 2 {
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

// checkHiddenReferences reports a hidden entry named where an entry is used (hiddenReferences). A hidden entry is a template for others
// to extend, never used itself.
func checkHiddenReferences(document *yaml.Node, hidden map[string][]string, found *[]located) {
	for _, ref := range hiddenReferences {
		entries := mappingValue(document, ref.section)
		for i := 0; entries != nil && entries.Kind == yaml.MappingNode && i+1 < len(entries.Content); i += 2 {
			value := mappingValue(deref(entries.Content[i+1]), ref.key)
			var items []*yaml.Node
			switch {
			case !ref.list:
				items = []*yaml.Node{value}
			case value != nil && value.Kind == yaml.SequenceNode:
				items = value.Content
			}
			for _, item := range items {
				item = deref(item)
				if item == nil || item.Kind != yaml.ScalarNode {
					continue
				}
				name := item.Value
				if ref.target == "workspaces" {
					name, _, _ = strings.Cut(name, ":") // a workspace is named with its mode: .w:ro
				}
				if slices.Contains(hidden[ref.target], name) {
					*found = append(*found, located{item.Line, item.Column, fmt.Sprintf("%s.%s.%s: %q is a hidden %s: it can only be extended, "+
						"and is never used itself", ref.section, entries.Content[i].Value, ref.key, name, extendingNouns[ref.target].noun)})
				}
			}
		}
	}
}
