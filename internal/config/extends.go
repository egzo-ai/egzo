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
// The merge: mappings merge key by key, at every depth; a sequence or a scalar replaces what it is over; `key: null` removes a key the
// entry inherits (a null over nothing stays as written). A single parent: extends names one entry, which may extend another.

// extendingSection is a section of the file whose entries may extend each other, and what an entry of it is called in messages.
type extendingSection struct {
	key, noun string
}

var extendingSections = []extendingSection{
	{"workspaces", "workspace"},
	{"agents", "agent"},
	{"jobs", "job"},
}

// extendsKey is the key that names the entry an entry extends.
const extendsKey = "extends"

// resolveExtends resolves extends: in the document, in place, and takes hidden entries out. What is wrong is reported with its place;
// an entry that cannot be resolved is left as written, without its extends:, so the checks after it still read the rest of the file.
func resolveExtends(document *yaml.Node, found *[]located) {
	if document == nil || document.Kind != yaml.MappingNode {
		return
	}
	hidden := map[string][]string{}
	for _, section := range extendingSections {
		entries := mappingValue(document, section.key)
		if entries == nil || entries.Kind != yaml.MappingNode {
			continue
		}
		r := &extendsResolver{section: section, entries: entries, found: found, done: map[string]*yaml.Node{}}
		hidden[section.key] = r.resolveAll()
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

// resolveAll resolves every entry of the section, takes the hidden ones out and returns their names.
func (r *extendsResolver) resolveAll() []string {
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
		r.entries.Content[i+1] = r.resolve(key.Value, nil)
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
			resolved = mergeNodes(deref(base), own)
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

// mergeNodes is top over base: mappings merge key by key, anything else in top replaces what is in base, and a null in top removes the
// key it is over (over nothing, it stays). Neither is changed; the result shares no mapping with them.
func mergeNodes(base, top *yaml.Node) *yaml.Node {
	base, top = deref(base), deref(top)
	if base.Kind != yaml.MappingNode || top.Kind != yaml.MappingNode {
		return top
	}
	merged := &yaml.Node{Kind: yaml.MappingNode, Tag: top.Tag, Style: top.Style, Line: top.Line, Column: top.Column}
	merged.Content = append(merged.Content, base.Content...)
	for i := 0; i+1 < len(top.Content); i += 2 {
		key, value := top.Content[i], top.Content[i+1]
		at := -1
		for j := 0; j+1 < len(merged.Content); j += 2 {
			if merged.Content[j].Value == key.Value {
				at = j
				break
			}
		}
		switch {
		case at < 0:
			merged.Content = append(merged.Content, key, value)
		case isNull(value):
			merged.Content = slices.Delete(slices.Clone(merged.Content), at, at+2)
		default:
			merged.Content = slices.Clone(merged.Content)
			merged.Content[at], merged.Content[at+1] = key, mergeNodes(merged.Content[at+1], value)
		}
	}
	return merged
}

func isNull(node *yaml.Node) bool {
	node = deref(node)
	return node.Kind == yaml.ScalarNode && node.Tag == "!!null"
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
