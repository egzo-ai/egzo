package web

import (
	"reflect"
	"testing"
)

func TestTheDetailOfAnAuditEntryHasItsPeopleAsActors(t *testing.T) {
	n := &namer{users: map[string]string{"u0123456789ab": "alice"}}
	alice := actorJSON{Kind: "user", ID: "u0123456789ab", Name: "alice"}
	for text, want := range map[string][]any{
		"":                                  {},
		"template coder":                    {"template coder"},
		"taken over by user:u0123456789ab":  {"taken over by ", alice},
		"user:u0123456789ab: user to admin": {alice, ": user to admin"},
		"u0123456789ab, user:u0123456789":   {"u0123456789ab, user:u0123456789"},
	} {
		if got := n.detail(text); !reflect.DeepEqual(got, want) {
			t.Errorf("detail(%q) = %v, want %v", text, got, want)
		}
	}
}
