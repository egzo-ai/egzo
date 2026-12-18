// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"crypto/x509"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPublishNeverWritesTheKey(t *testing.T) {
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	system := filepath.Join(t.TempDir(), "system.crt")
	os.WriteFile(system, []byte("-----SYSTEM ROOTS-----\n"), 0o644)
	pub := t.TempDir()
	if err := ca.Publish(pub, system); err != nil {
		t.Fatal(err)
	}

	entries, _ := os.ReadDir(pub)
	for _, entry := range entries {
		data, _ := os.ReadFile(filepath.Join(pub, entry.Name()))
		if strings.Contains(string(data), "PRIVATE KEY") {
			t.Errorf("%s contains a private key", entry.Name())
		}
	}
	bundle, _ := os.ReadFile(filepath.Join(pub, "ca-bundle.crt"))
	if !strings.Contains(string(bundle), "SYSTEM ROOTS") || !strings.Contains(string(bundle), "BEGIN CERTIFICATE") {
		t.Errorf("bundle should hold the system roots and the project CA:\n%s", bundle)
	}
}

func TestPublishWorksWithoutASystemBundle(t *testing.T) {
	ca, _ := NewCA()
	if err := ca.Publish(t.TempDir(), "/nonexistent/ca-certificates.crt"); err != nil {
		t.Fatal(err)
	}
}

func TestLeafCertificatesVerifyAgainstTheCA(t *testing.T) {
	ca, _ := NewCA()
	minter := NewMinter(ca)
	certificate, err := minter.Certificate("api.example.com")
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	if _, err := certificate.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "api.example.com"}); err != nil {
		t.Errorf("leaf does not verify: %v", err)
	}
	if _, err := certificate.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "other.example.com"}); err == nil {
		t.Error("leaf is valid for a host it was not minted for")
	}
	if lifetime := certificate.Leaf.NotAfter.Sub(certificate.Leaf.NotBefore); lifetime > 25*time.Hour {
		t.Errorf("leaf lifetime = %v, want short-lived", lifetime)
	}
}

func TestLeafCertificatesAreCachedAndRenewed(t *testing.T) {
	ca, _ := NewCA()
	minter := NewMinter(ca)
	first, _ := minter.Certificate("a.example.com")
	again, _ := minter.Certificate("a.example.com")
	if first != again {
		t.Error("certificate was not cached")
	}
	now := time.Now().Add(23*time.Hour + 30*time.Minute)
	minter.now = func() time.Time { return now }
	renewed, _ := minter.Certificate("a.example.com")
	if renewed == first {
		t.Error("a certificate about to expire was reused")
	}
}

func TestPolicyDecisions(t *testing.T) {
	agent := Profile{
		Allow: []string{"*.pypi.org", "example.com"},
		Services: []Service{
			{Name: "anthropic", Hosts: []string{"api.anthropic.com"}, Headers: []string{"x-api-key"}, Secret: "KEY"},
			{Name: "github", Hosts: []string{"api.github.com"}, Headers: []string{"Authorization"}, Paths: []string{"/repos/"}, Secret: "TOK"},
			{Name: "pypi", Hosts: []string{"pypi.org"}},
		},
	}
	if d := agent.Decide("api.anthropic.com"); !d.Allowed || !d.Intercepted() ||
		!reflect.DeepEqual(d.Substitutions, []Substitution{{Service: "anthropic", Secret: "KEY", Headers: []string{"x-api-key"}}}) {
		t.Errorf("anthropic decision = %+v: the stand-in is the agent's, filled in later", d)
	}
	if d := agent.Decide("API.GitHub.com"); !d.Allowed || len(d.Substitutions) != 1 || !slices.Equal(d.Substitutions[0].Paths, []string{"/repos/"}) {
		t.Errorf("github decision = %+v", d)
	}
	if d := agent.Decide("pypi.org"); !d.Allowed || d.Intercepted() {
		t.Errorf("pure allowlist service must not be intercepted: %+v", d)
	}
	if d := agent.Decide("files.pypi.org"); !d.Allowed || d.Intercepted() {
		t.Errorf("allow glob decision = %+v", d)
	}
	if d := agent.Decide("evil.example"); d.Allowed {
		t.Errorf("unlisted host allowed: %+v", d)
	}
	everything := Profile{Allow: []string{"*"}}
	if d := everything.Decide("anything.example"); !d.Allowed || d.Intercepted() {
		t.Errorf("allow * decision = %+v", d)
	}
}

func TestAuthenticateNeedsTheRightTokenForTheRightAgent(t *testing.T) {
	server := NewServer(nil, NewAudit(io.Discard))
	policy := &Policy{Hash: "h", Profiles: map[string]Profile{"p": {Allow: []string{"example.com"}}}}
	server.SetPolicy(policy)
	for name, token := range map[string]string{"coder": "tc", "reviewer": "tr"} {
		if err := server.BindAgent(testAgentID(name), Binding{Token: token, Profile: "p"}); err != nil {
			t.Fatal(err)
		}
	}
	if first(server.authenticate(policy, testAgentID("coder"), "tc")) == nil {
		t.Error("valid credentials refused")
	}
	if first(server.authenticate(policy, testAgentID("coder"), "tr")) != nil {
		t.Error("another agent's token accepted")
	}
	if first(server.authenticate(policy, testAgentID("ghost"), "tc")) != nil {
		t.Error("unknown agent accepted")
	}
	if first(server.authenticate(policy, testAgentID("coder"), "")) != nil {
		t.Error("an empty token accepted")
	}
	if err := server.BindAgent(testAgentID("nobody"), Binding{Profile: "p"}); err == nil {
		t.Error("a binding without a token was accepted")
	}
}

func TestBindingsNeedALoadedProfileAndFollowItsChanges(t *testing.T) {
	server := NewServer(nil, NewAudit(io.Discard))
	if err := server.BindAgent(testAgentID("coder"), Binding{Token: "t", Profile: "p"}); err == nil {
		t.Error("an agent was bound before any policy was loaded")
	}
	initial := &Policy{Hash: "1", Profiles: map[string]Profile{"p": {Allow: []string{"a.example"}}}}
	server.SetPolicy(initial)
	if err := server.BindAgent(testAgentID("coder"), Binding{Token: "t", Profile: "missing"}); err == nil {
		t.Error("an agent was bound to a profile that does not exist")
	}
	if err := server.BindAgent(testAgentID("coder"), Binding{Token: "t", Profile: "p"}); err != nil {
		t.Fatal(err)
	}
	// Loading a new policy keeps the binding and gives the agent the new profile at once.
	second := &Policy{Hash: "2", Profiles: map[string]Profile{"p": {Allow: []string{"b.example"}}}}
	server.SetPolicy(second)
	profile := first(server.authenticate(second, testAgentID("coder"), "t"))
	if profile == nil || !profile.Decide("b.example").Allowed || profile.Decide("a.example").Allowed {
		t.Errorf("profile after the change = %+v", profile)
	}
	// A policy without the profile leaves the agent bound but denied.
	third := &Policy{Hash: "3", Profiles: map[string]Profile{}}
	server.SetPolicy(third)
	if first(server.authenticate(third, testAgentID("coder"), "t")) != nil {
		t.Error("an agent kept a profile that was removed")
	}
	server.UnbindAgent(testAgentID("coder"))
	server.UnbindAgent(testAgentID("never-bound"))
	if len(server.BoundAgents()) != 0 {
		t.Errorf("bound agents = %v", server.BoundAgents())
	}
}

func TestTheMinterSignsWithTheNewCAAfterARotationAndForgetsTheOldLeaves(t *testing.T) {
	old, _ := NewCA()
	minter := NewMinter(old)
	before, err := minter.Certificate("example.test")
	if err != nil {
		t.Fatal(err)
	}
	rotated, _ := NewCA()
	minter.SetCA(rotated)
	after, err := minter.Certificate("example.test")
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatal("the cached certificate of the old CA was reused")
	}
	pool := x509.NewCertPool()
	pool.AddCert(rotated.Cert)
	if _, err := after.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "example.test"}); err != nil {
		t.Errorf("the new leaf does not verify against the new CA: %v", err)
	}
}
