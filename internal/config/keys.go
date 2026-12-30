// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/vaultspec"
)

// Errors is every problem found in a project file, in file order. Each one reads
// `egzo.yaml:LINE:COL: path: message`, so an editor or a person can go straight to it.
type Errors []string

func (e Errors) Error() string { return strings.Join(e, "\n") }

// located is one problem with the place it was found, so the list can be put in file order.
type located struct {
	line, column int
	text         string
}

func (l located) String() string {
	if l.line == 0 {
		return fmt.Sprintf("%s: %s", FileName, l.text)
	}
	if l.column == 0 {
		return fmt.Sprintf("%s:%d: %s", FileName, l.line, l.text)
	}
	return fmt.Sprintf("%s:%d:%d: %s", FileName, l.line, l.column, l.text)
}

var (
	serviceEntryType = reflect.TypeOf(ServiceEntry{})
	vaultType        = reflect.TypeOf(Vault{})
	workspaceType    = reflect.TypeOf(Workspace{})
)

// unknownKeys walks the document against the types of the file and reports every key no type has, with the
// path to the mapping that holds it and, for a typo, the key that was meant.
func unknownKeys(node *yaml.Node, t reflect.Type, path string, found *[]located) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == serviceEntryType {
		t = reflect.TypeOf(ServiceDef{}) // a service is a secret reference or a definition; only a definition has keys
	}
	switch {
	case node.Kind == yaml.AliasNode && node.Alias != nil:
		unknownKeys(node.Alias, t, path, found)
	case node.Kind == yaml.MappingNode && t == vaultType:
		checkVaultNode(node, path, found)
	case node.Kind == yaml.MappingNode && t.Kind() == reflect.Struct:
		fields := keysOf(t)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			field, ok := fields[key.Value]
			if !ok {
				*found = append(*found, located{key.Line, key.Column, unknownKeyMessage(path, key.Value, fields)})
				continue
			}
			if t == workspaceType && key.Value == "volume" && value.Kind == yaml.ScalarNode && (value.ShortTag() == "!!null" || value.Value == "") {
				// left alone, it would be an empty workspace of egzo's own
				*found = append(*found, located{key.Line, key.Column, path + ": volume has no value: write a path or the name of an engine volume " +
					"(a bare ~ is null in YAML: write ~/ for your home)"})
				continue
			}
			unknownKeys(value, field, join(path, key.Value), found)
		}
	case node.Kind == yaml.MappingNode && t.Kind() == reflect.Map:
		for i := 0; i+1 < len(node.Content); i += 2 {
			unknownKeys(node.Content[i+1], t.Elem(), join(path, node.Content[i].Value), found)
		}
	case node.Kind == yaml.SequenceNode && t.Kind() == reflect.Slice:
		for i, item := range node.Content {
			unknownKeys(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i), found)
		}
	}
}

// checkVaultNode checks a vault mapping against backend plus the options its backend allows. It reports duplicate
// keys, unknown keys (with a suggestion) and non-string option values with the same place and path as every other key.
func checkVaultNode(node *yaml.Node, path string, found *[]located) {
	seen := map[string]*yaml.Node{}
	backend := ""
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, raw := node.Content[i], node.Content[i+1]
		value := unalias(raw)
		if previous, ok := seen[key.Value]; ok {
			message := fmt.Sprintf("%s: mapping key %q already defined at line %d", path, key.Value, previous.Line)
			*found = append(*found, located{key.Line, key.Column, message})
			continue
		}
		seen[key.Value] = key
		if key.Value == "backend" && value.Kind == yaml.ScalarNode && value.Tag == "!!str" {
			backend = value.Value
		}
	}
	valid := map[string]reflect.Type{"backend": reflect.TypeOf("")}
	if spec, ok := vaultspec.Lookup(backend); ok {
		for _, option := range spec.OptionNames() {
			valid[option] = reflect.TypeOf("")
		}
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, raw := node.Content[i], node.Content[i+1]
		value := unalias(raw)
		if key.Value == "backend" {
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				*found = append(*found, located{value.Line, value.Column, join(path, key.Value) + ": must be a string"})
			}
			continue
		}
		if _, ok := valid[key.Value]; !ok {
			*found = append(*found, located{key.Line, key.Column, unknownKeyMessage(path, key.Value, valid)})
			continue
		}
		if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
			*found = append(*found, located{value.Line, value.Column, join(path, key.Value) + ": must be a string"})
		}
	}
}

// unalias resolves YAML aliases to their target node.
func unalias(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// keysOf maps each yaml key of a struct to the type of its value.
func keysOf(t reflect.Type) map[string]reflect.Type {
	keys := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			keys[name] = t.Field(i).Type
		}
	}
	return keys
}

func unknownKeyMessage(path, key string, valid map[string]reflect.Type) string {
	prefix := ""
	if path != "" {
		prefix = path + ": "
	}
	names := make([]string, 0, len(valid))
	for name := range valid {
		names = append(names, name)
	}
	sort.Strings(names)
	if removed := removedKeyMessage(path, key); removed != "" {
		return prefix + removed
	}
	if hint := removedKeyHint(path, key); hint != "" {
		return fmt.Sprintf("%sunknown key %q: %s (valid keys: %s)", prefix, key, hint, strings.Join(names, ", "))
	}
	if guess := suggest(key, names); guess != "" {
		return fmt.Sprintf("%sunknown key %q, did you mean %q?", prefix, key, guess)
	}
	if len(names) == 0 {
		return fmt.Sprintf("%sunknown key %q (this section has no keys)", prefix, key)
	}
	return fmt.Sprintf("%sunknown key %q (valid keys: %s)", prefix, key, strings.Join(names, ", "))
}

// removedKeyMessage is the whole message for a key that egzo removed and whose replacement is not a key of the same place's list.
func removedKeyMessage(path, key string) string {
	if key == "permissions" && strings.HasPrefix(path, "agents.") && strings.Count(path, ".") == 1 {
		return "permissions: was removed. Each harness runs with its own defaults; set the harness's own permission settings under " +
			"settings: (docs/harnesses.md#settings)"
	}
	if key == "extend" {
		return `extend: was renamed extends: write extends: with the same value (docs/project-file.md#extends)`
	}
	return ""
}

// removedKeyHint says what to do instead for a key that egzo no longer has and that people will still write.
func removedKeyHint(path, key string) string {
	if key == "path" && strings.HasPrefix(path, "workspaces.") && strings.Count(path, ".") == 1 {
		name := strings.TrimPrefix(path, "workspaces.")
		return fmt.Sprintf("a directory of the host is given to volume:, as a path that starts with '.', '/' or '~', for example "+
			"`%s: {volume: ./%s}` (docs/workspaces.md#directories-of-the-host)", name, name)
	}
	if path == "jobs" || strings.HasPrefix(path, "jobs.") {
		// The settings that give an agent extra privileges are not for jobs: a job always runs with nothing extra.
		switch key {
		case "drop_capabilities":
			return "a job always drops every capability and sets no-new-privileges: the extra privileges an agent can be given are not for jobs"
		case "cap_add", "security_opt":
			return "a job is not given capabilities or security options: they weaken isolation, and a job is untrusted"
		case "workspaces":
			return "a job has no workspace: only its bundle, mounted read-only"
		case "ports":
			return "a job serves no ports: it runs one command and ends"
		case "browser":
			return "a job has no browser: it runs one command in its image"
		}
	}
	return ""
}
