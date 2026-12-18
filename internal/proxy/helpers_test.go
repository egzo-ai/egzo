// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// testAgentID is the instance id of a test agent named name: a deterministic ULID-shaped string, or name itself when it
// already has the form of an instance id.
func testAgentID(name string) string {
	if len(name) == 26 {
		all := true
		for _, c := range name {
			if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z') || strings.ContainsRune("ILOU", c) {
				all = false
				break
			}
		}
		if all {
			return name
		}
	}
	sum := sha256.Sum256([]byte(name))
	return strings.ToUpper(hex.EncodeToString(sum[:]))[:26]
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !condition() {
		t.Fatal("condition never held")
	}
}

func certPool(ca *CA) *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(ca.Cert)
	return pool
}

// testUpstreamCA is the pool that trusts the rig's upstream server.
func testUpstreamCA(r *rig) *CA { return &CA{Cert: r.upstream.Certificate()} }
