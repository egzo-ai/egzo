// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/harness"
)

// Settings is a template's settings: block, for the harness's own configuration, with the keys as that harness documents them. egzo
// does not translate or validate them: it reads them as JSON values (objects with string keys, lists, strings, numbers, booleans and
// null) and hands them over.
type Settings map[string]any

// UnmarshalYAML reads the block as JSON values: every key is a string, a number stays an integer or a float as written (Number), a timestamp or any other
// scalar YAML would turn into something else stays the string it was written as.
func (s *Settings) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		*s = nil
		return nil
	}
	if node.Kind != yaml.MappingNode && !(node.Kind == yaml.AliasNode && node.Alias != nil && node.Alias.Kind == yaml.MappingNode) {
		return fmt.Errorf("line %d: settings must be a mapping of the harness's own settings", node.Line)
	}
	value, err := settingsValue(node)
	if err != nil {
		return err
	}
	*s = value.(map[string]any)
	return nil
}

func settingsValue(node *yaml.Node) (any, error) {
	switch node.Kind {
	case yaml.AliasNode:
		if node.Alias == nil {
			return nil, fmt.Errorf("line %d: settings: an alias to nothing", node.Line)
		}
		return settingsValue(node.Alias)
	case yaml.MappingNode:
		object := map[string]any{}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if key.Kind == yaml.ScalarNode && key.Tag == "!!merge" {
				return nil, fmt.Errorf("line %d: settings: a merge key (<<) is not a setting: write the keys", key.Line)
			}
			if key.Kind != yaml.ScalarNode {
				return nil, fmt.Errorf("line %d: settings: a key must be a string", key.Line)
			}
			if key.Tag != "!!str" {
				// YAML reads 1:, true: and null: as a number, a boolean and null; a harness's keys are strings
				return nil, fmt.Errorf("line %d: settings: key %s is not a string: quote it (%q)", key.Line, key.Value, key.Value)
			}
			if _, twice := object[key.Value]; twice {
				return nil, fmt.Errorf("line %d: settings: key %q is set twice", key.Line, key.Value)
			}
			decoded, err := settingsValue(value)
			if err != nil {
				return nil, err
			}
			object[key.Value] = decoded
		}
		return object, nil
	case yaml.SequenceNode:
		list := make([]any, 0, len(node.Content))
		for _, item := range node.Content {
			decoded, err := settingsValue(item)
			if err != nil {
				return nil, err
			}
			list = append(list, decoded)
		}
		return list, nil
	case yaml.ScalarNode:
		switch node.Tag {
		case "!!null":
			return nil, nil
		case "!!bool":
			var b bool
			if err := node.Decode(&b); err != nil {
				return nil, err
			}
			return b, nil
		case "!!int":
			var i int64
			if err := node.Decode(&i); err != nil {
				return nil, fmt.Errorf("line %d: settings: %s is not an integer a harness can read", node.Line, node.Value)
			}
			return Number(strconv.FormatInt(i, 10)), nil
		case "!!float":
			var f float64
			if err := node.Decode(&f); err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
				return nil, fmt.Errorf("line %d: settings: %s is not a number JSON can hold", node.Line, node.Value)
			}
			return floatNumber(f), nil
		}
		return node.Value, nil
	}
	return nil, fmt.Errorf("line %d: settings: not a value", node.Line)
}

// Number is a number of a settings: block, as JSON writes it, which keeps a float a float: 1.0 stays 1.0, never the integer 1 that a
// float64 would be written as (Codex's TOML tells the two apart).
type Number string

// floatNumber writes f as JSON and TOML read a float: with a fraction or an exponent.
func floatNumber(f float64) Number {
	text := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(text, ".eE") {
		text += ".0"
	}
	return Number(text)
}

// IsFloat says whether n is a float rather than an integer.
func (n Number) IsFloat() bool { return strings.ContainsAny(string(n), ".eE") }

// MarshalJSON writes n as the number it is.
func (n Number) MarshalJSON() ([]byte, error) { return []byte(n), nil }

// MarshalYAML writes n as a number (the snapshot), not as the string it is held in.
func (n Number) MarshalYAML() (any, error) {
	tag := "!!int"
	if n.IsFloat() {
		tag = "!!float"
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: string(n)}, nil
}

// checkSettings checks a template's settings: for its harness (harness.CheckSettings: a harness that takes some, no key egzo owns, a
// value its format holds), and that no value looks like a secret, the way env: does: settings travel in the container's environment and
// the published template.
func checkSettings(agent, harnessName string, settings Settings, p *problems) {
	if _, known := harnesses[harnessName]; !known {
		return // the harness is the problem, reported already
	}
	for _, problem := range harness.CheckSettings(harnessName, settings) {
		p.addf("agent %q: %s", agent, problem)
	}
	// a block of the harness's own that sets the environment of the harness or of what it runs takes no variable env: may not set
	if block, ok := settingsEnvBlocks[harnessName]; ok {
		if vars, ok := lookupObject(settings, strings.Split(block, ".")); ok {
			names := make([]string, 0, len(vars))
			for name := range vars {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				if reservedEnvName(name) {
					p.addf("agent %q: settings: %s.%s is set by egzo to wire the agent to its sidecars and cannot be overridden", agent, block, name)
				}
			}
		}
	}
	var secrets []string
	walkStrings(map[string]any(settings), "", func(key, last, value string) {
		looksSecret := sensitiveKey.MatchString(last) && opaqueValue.MatchString(value)
		for _, pattern := range secretValuePatterns {
			looksSecret = looksSecret || pattern.MatchString(value)
		}
		if looksSecret {
			secrets = append(secrets, key)
		}
	})
	sort.Strings(secrets)
	for _, key := range secrets {
		p.addf("agent %q: settings: %s looks like a secret; put it in a vault and bind it through an egress profile", agent, key)
	}
}

// settingsEnvBlocks are the keys of a harness's settings that set environment variables: Claude Code's env (for the TUI and its tools)
// and Codex's shell_environment_policy.set (for the commands it runs). OpenCode's config has none.
var settingsEnvBlocks = map[string]string{"claude-code": "env", "codex": "shell_environment_policy.set"}

// lookupObject is the object at path in settings, if there is one.
func lookupObject(settings map[string]any, path []string) (map[string]any, bool) {
	object := settings
	for _, key := range path {
		inner, ok := object[key].(map[string]any)
		if !ok {
			return nil, false
		}
		object = inner
	}
	return object, true
}

// walkStrings calls fn on every string in value, with its dotted key and the last key on the way to it (a list's own key for its items).
func walkStrings(value any, key string, fn func(key, last, value string)) {
	walk(value, key, "", fn)
}

func walk(value any, key, last string, fn func(key, last, value string)) {
	switch v := value.(type) {
	case map[string]any:
		for name, item := range v {
			path := name
			if key != "" {
				path = key + "." + name
			}
			walk(item, path, name, fn)
		}
	case []any:
		for i, item := range v {
			walk(item, key+"["+strconv.Itoa(i)+"]", last, fn)
		}
	case string:
		fn(key, last, v)
	}
}
