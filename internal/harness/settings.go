// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// SettingsEnv carries a template's settings: block into its agents, as JSON: what the harness's own configuration is given verbatim.
const SettingsEnv = "EGZO_SETTINGS"

// ParseSettings reads the value of EGZO_SETTINGS. An empty one is no settings. Numbers are kept as written (json.Number).
func ParseSettings(value string) (map[string]any, error) {
	if value == "" {
		return nil, nil
	}
	var settings map[string]any
	if err := decodeExact([]byte(value), &settings); err != nil {
		return nil, fmt.Errorf("%s is not readable: %w", SettingsEnv, err)
	}
	return settings, nil
}

// OwnedSetting is a key of a harness's configuration that egzo writes itself, so a template's settings: may not set it: Key is the
// key as the harness's documentation writes it (dotted), and Instead says what to use instead, or why egzo keeps it.
type OwnedSetting struct {
	Key     string
	Instead string
}

// TakesSettings is an integration that takes a template's settings: block: its keys are the harness's own, written into its own
// configuration (SettingsTarget says where, for messages), and they win over egzo's values for every key but the ones it owns.
type TakesSettings interface {
	SettingsTarget() string
	OwnedSettings() []OwnedSetting
}

// settingsValues is an integration whose configuration cannot hold every JSON value (TOML has no null): it says what is wrong with
// one, or nothing.
type settingsValues interface {
	checkSettingValue(key string, value any) string
}

// CheckSettings says what is wrong with a template's settings: block for its harness: a harness egzo does not configure takes none,
// a key egzo owns may not be set (nor an object above it replaced by something else), and a value the harness's format cannot hold is
// refused. Each problem is one sentence, without the agent's name.
func CheckSettings(harnessName string, settings map[string]any) []string {
	if len(settings) == 0 {
		return nil
	}
	integration, ok := For(harnessName)
	takes, configurable := integration.(TakesSettings)
	if !ok || !configurable {
		return []string{fmt.Sprintf("settings: is for the harnesses egzo configures (%s); the %s harness takes none",
			strings.Join(settingsHarnesses(), ", "), harnessName)}
	}
	var problems []string
	for _, owned := range takes.OwnedSettings() {
		if key, set := setsOwned(settings, strings.Split(owned.Key, ".")); set {
			problems = append(problems, fmt.Sprintf("settings: %s is set by egzo and cannot be overridden: %s", key, owned.Instead))
		}
	}
	if check, ok := integration.(settingsValues); ok {
		walkSettings(settings, "", func(key string, value any) {
			if problem := check.checkSettingValue(key, value); problem != "" {
				problems = append(problems, "settings: "+key+": "+problem)
			}
		})
	}
	return problems
}

func settingsHarnesses() []string {
	var names []string
	for _, name := range Names() {
		if _, ok := integrations[name].(TakesSettings); ok {
			names = append(names, name)
		}
	}
	return names
}

// setsOwned says whether settings set the key at path, or replace an object on the way to it with another value (null, a list, a
// string...), and names the key it found.
func setsOwned(settings map[string]any, path []string) (string, bool) {
	object := settings
	for i, key := range path {
		value, ok := object[key]
		if !ok {
			return "", false
		}
		inner, isObject := value.(map[string]any)
		if i == len(path)-1 || !isObject {
			return strings.Join(path[:i+1], "."), true
		}
		object = inner
	}
	return "", false
}

// walkSettings calls fn on every value that is neither an object nor a list, with its dotted key; the items of a list are walked under
// the list's key.
func walkSettings(value any, key string, fn func(key string, value any)) {
	switch v := value.(type) {
	case map[string]any:
		for _, name := range sortedNames(v) {
			walkSettings(v[name], joinKey(key, name), fn)
		}
	case []any:
		for _, item := range v {
			walkSettings(item, key, fn)
		}
	default:
		fn(key, v)
	}
}

func joinKey(key, name string) string {
	if key == "" {
		return name
	}
	return key + "." + name
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// hasSetting says whether settings set the key at path, an object above it with another value, or an object under it: whatever makes
// a value of egzo's own at path not the one the harness reads.
func hasSetting(settings map[string]any, path []string) bool {
	object := settings
	for _, key := range path {
		value, ok := object[key]
		if !ok {
			return false
		}
		inner, isObject := value.(map[string]any)
		if !isObject {
			return true
		}
		object = inner
	}
	return true
}

// encodeSettings is the settings as one JSON object.
func encodeSettings(settings map[string]any) []byte {
	out, _ := json.MarshalIndent(settings, "", "  ")
	return out
}

// tomlBareKey is a TOML key that needs no quotes.
var tomlBareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func tomlKey(key string) string {
	if tomlBareKey.MatchString(key) {
		return key
	}
	return tomlString(key)
}

// tomlValue writes a settings value as TOML: a string, a number as written, a boolean, a list as an array, an object as an inline
// table. TOML has no null: CheckSettings refuses one before it gets here.
func tomlValue(value any) (string, error) {
	switch v := value.(type) {
	case string:
		return tomlString(v), nil
	case bool:
		if v {
			return "true", nil
		}
		return "false", nil
	case json.Number:
		return v.String(), nil
	case float64:
		// a float stays a float: TOML reads 1 as an integer, and Codex refuses an integer where it wants a float
		text := strconv.FormatFloat(v, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return text, nil
	case int, int64:
		return fmt.Sprint(v), nil
	case []any:
		items := make([]string, 0, len(v))
		for _, item := range v {
			encoded, err := tomlValue(item)
			if err != nil {
				return "", err
			}
			items = append(items, encoded)
		}
		return "[" + strings.Join(items, ",") + "]", nil
	case map[string]any:
		fields := make([]string, 0, len(v))
		for _, name := range sortedNames(v) {
			encoded, err := tomlValue(v[name])
			if err != nil {
				return "", err
			}
			fields = append(fields, tomlKey(name)+"="+encoded)
		}
		return "{" + strings.Join(fields, ",") + "}", nil
	case nil:
		return "", fmt.Errorf("TOML has no null")
	}
	return "", fmt.Errorf("a %T is not a TOML value", value)
}

// tomlOverrides turns settings into `-c` overrides, one for each value that is not an object, by its dotted key: a key of an object is
// set without replacing the rest of the table in config.toml. An empty object is an empty table.
func tomlOverrides(settings map[string]any, prefix string) ([]string, error) {
	var out []string
	for _, name := range sortedNames(settings) {
		key := tomlKey(name)
		if prefix != "" {
			key = prefix + "." + key
		}
		if object, ok := settings[name].(map[string]any); ok && len(object) > 0 {
			inner, err := tomlOverrides(object, key)
			if err != nil {
				return nil, err
			}
			out = append(out, inner...)
			continue
		}
		value, err := tomlValue(settings[name])
		if err != nil {
			return nil, fmt.Errorf("settings: %s: %w", key, err)
		}
		out = append(out, key+"="+value)
	}
	return out, nil
}
