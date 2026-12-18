// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"reflect"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
)

func TestJobHashPinsTheCanonicalRequestEncoding(t *testing.T) {
	input := JobHashInput{
		Template: "prod-deploy",
		Image:    "docker.io/library/alpine@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Egress:   "prod",
		Timeout:  "10m",
		Resources: config.Resources{
			CPUs: 1.5, Memory: "512m", Pids: 64,
		},
		Runtime:     "kata",
		Command:     []string{"./deploy.sh", "--force"},
		Files:       map[string]string{"deploy.sh": "#!/bin/sh\necho hi\n", "conf/app.conf": "a=1\n"},
		Secrets:     []string{"env/B", "env/A"},
		Services:    []string{"web", "db"},
		Description: "deploy the release",
	}
	// The same input with its secrets and services named the other way round hashes identically.
	const want = "9d7dc7835cf3227f0bbb13fb522131b04eaa9905494503de830b192d9beabefe"
	if got := JobHash(input); got != want {
		t.Fatalf("JobHash = %s, want the pinned %s", got, want)
	}
	reordered := input
	reordered.Secrets = []string{"env/A", "env/B"}
	reordered.Services = []string{"db", "web"}
	if got := JobHash(reordered); got != want {
		t.Errorf("JobHash with reordered secrets and services = %s, want %s", got, want)
	}
}

// Every field of the shared container core that reaches a job's container must be in the request hash under some field of
// JobHashInput. A new core field fails here until it is covered by the approval (Build is covered by the pinned Image digest).
func TestEveryContainerCoreFieldIsInTheJobRequestHash(t *testing.T) {
	covered := map[string]string{
		"Image": "Image", "Build": "Image", "Runtime": "Runtime", "Egress": "Egress", "Resources": "Resources",
	}
	hashFields := map[string]bool{}
	hashType := reflect.TypeOf(JobHashInput{})
	for i := 0; i < hashType.NumField(); i++ {
		hashFields[hashType.Field(i).Name] = true
	}
	coreType := reflect.TypeOf(config.ResolvedContainer{})
	for i := 0; i < coreType.NumField(); i++ {
		field := coreType.Field(i).Name
		target, ok := covered[field]
		if !ok {
			t.Errorf("ResolvedContainer field %s is not in the job request hash: add it to JobHashInput and its callers", field)
			continue
		}
		if !hashFields[target] {
			t.Errorf("ResolvedContainer field %s is covered by %s, which JobHashInput does not have", field, target)
		}
	}
}
