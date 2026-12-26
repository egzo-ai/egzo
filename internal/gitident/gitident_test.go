// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package gitident

import (
	"errors"
	"strings"
	"testing"
)

func TestAnIdentityIsBothANameAndAnAddressOrNothing(t *testing.T) {
	if err := Validate(Identity{}); err != nil {
		t.Errorf("no identity: %v", err)
	}
	if err := Validate(Identity{Name: "Ada Lovelace", Email: "ada@example.com"}); err != nil {
		t.Errorf("a valid identity: %v", err)
	}
	if !errors.Is(Validate(Identity{Name: "Ada"}), ErrEmptyIdentity) || !errors.Is(Validate(Identity{Email: "ada@example.com"}), ErrEmptyIdentity) {
		t.Error("one half of an identity is not an identity")
	}
}

func TestANameIsOneLineOfSaneLength(t *testing.T) {
	for _, bad := range []string{
		strings.Repeat("a", MaxName+1),
		"Ada\nLovelace",
		"Ada\rLovelace",
		"Ada\tLovelace",
		"Ada\x1b[31mLovelace",
		" Ada",
		"Ada ",
		"\xff\xfe",
	} {
		if err := Validate(Identity{Name: bad, Email: "ada@example.com"}); !errors.Is(err, ErrBadName) {
			t.Errorf("name %q: %v, want ErrBadName", bad, err)
		}
	}
}

func TestAnEmailHasABasicAddressShape(t *testing.T) {
	for _, good := range []string{"ada@example.com", "a.b+tag@sub.example.co.uk", "ada_lovelace@example-site.org"} {
		if err := Validate(Identity{Name: "Ada", Email: good}); err != nil {
			t.Errorf("email %q: %v", good, err)
		}
	}
	for _, bad := range []string{
		"ada", "ada@", "@example.com", "ada@localhost", "ada@@example.com", "ada@exa mple.com",
		"ada\n@example.com", ".ada@example.com", "ada.@example.com", "a..da@example.com",
		"ada@-example.com", "ada@example-.com", "ada@example..com", strings.Repeat("a", MaxLocal+1) + "@example.com",
		"a@" + strings.Repeat("b", MaxEmail) + ".com", "\xff@example.com",
	} {
		if err := Validate(Identity{Name: "Ada", Email: bad}); !errors.Is(err, ErrBadEmail) {
			t.Errorf("email %q: %v, want ErrBadEmail", bad, err)
		}
	}
}

func TestEnvAddsUserConfigBesideTheCredentialHelpers(t *testing.T) {
	env := map[string]string{
		"GIT_CONFIG_COUNT":   "2",
		"GIT_CONFIG_KEY_0":   "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_0": "helper",
		"GIT_CONFIG_KEY_1":   "credential.https://api.github.com.helper",
		"GIT_CONFIG_VALUE_1": "helper",
	}
	Env(env, Identity{Name: "Ada Lovelace", Email: "ada@example.com"})
	want := map[string]string{
		"GIT_CONFIG_COUNT":   "4",
		"GIT_CONFIG_KEY_2":   "user.name",
		"GIT_CONFIG_VALUE_2": "Ada Lovelace",
		"GIT_CONFIG_KEY_3":   "user.email",
		"GIT_CONFIG_VALUE_3": "ada@example.com",
	}
	for key, value := range want {
		if env[key] != value {
			t.Errorf("%s = %q, want %q (env %v)", key, env[key], value, env)
		}
	}
	if env["GIT_CONFIG_KEY_0"] != "credential.https://github.com.helper" {
		t.Error("the existing git configuration was replaced")
	}

	empty := map[string]string{}
	Env(empty, Identity{})
	if len(empty) != 0 {
		t.Errorf("no identity changed the environment: %v", empty)
	}
}

func TestAnIdentityIsWantedByATemplateWithGitOrOneThatCanSpawnIt(t *testing.T) {
	git := map[string]bool{"coder": true, "self": true} // a template may be named self: no spawns: can name it
	spawns := map[string][]string{
		"coder":   {"self", "notes"},
		"planner": {"notes", "coder"},
		"lead":    {"planner"},
		"notes":   {"self", "writer"},
		"writer":  {"notes", "gone"}, // a circle, and a template that is not there
	}
	for template, want := range map[string]bool{"coder": true, "planner": true, "lead": true, "notes": false, "writer": false, "gone": false, "self": true} {
		got := Wanted(template, func(n string) bool { return git[n] }, func(n string) []string { return spawns[n] })
		if got != want {
			t.Errorf("Wanted(%s) = %v, want %v", template, got, want)
		}
	}
}
