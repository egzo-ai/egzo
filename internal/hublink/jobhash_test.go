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

// TestEveryCoreFieldTheContainerGetsChangesTheHash: a person approves exactly what runs, so every field of the shared
// container core (config.ResolvedContainer) that reaches a job's container must be in the request hash — directly, or,
// for build, through the digest `up` pins the built image to (the event's Reference). The fields are walked by
// reflection: a core field added later has no case here and fails this test until it is hashed and shown to the approver.
func TestEveryCoreFieldTheContainerGetsChangesTheHash(t *testing.T) {
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	base := JobEvent{Template: "deploy", Reference: "docker.io/library/alpine@" + digest, Egress: "prod", Timeout: "5m",
		Resources: config.Resources{CPUs: 1, Memory: "1g", Pids: 64}, Runtime: "kata",
		Command: []string{"./run.sh"}, Description: "deploy"}
	files := map[string]string{"run.sh": "x"}
	hash := base.RequestHash(files)
	changed := func(name string, mutate func(*JobEvent)) {
		event := base
		mutate(&event)
		if event.RequestHash(files) == hash {
			t.Errorf("changing the core's %s does not change the request hash: it would run unapproved", name)
		}
	}
	core := reflect.TypeOf(config.ResolvedContainer{})
	for i := 0; i < core.NumField(); i++ {
		switch field := core.Field(i).Name; field {
		case "Image":
			changed(field, func(e *JobEvent) { e.Reference = "docker.io/library/other@" + digest })
		case "Build": // a build reaches the container only as the digest `up` pinned its image to
			changed(field, func(e *JobEvent) { e.Reference = "localhost/egzo-build/shop-job-deploy@" + digest })
		case "Runtime": // the runtime's name; its disk is refused for jobs at resolve
			changed(field, func(e *JobEvent) { e.Runtime = "runc" })
		case "Egress":
			changed(field, func(e *JobEvent) { e.Egress = "default" })
		case "Resources":
			resources := reflect.TypeOf(config.Resources{})
			for j := 0; j < resources.NumField(); j++ {
				name := resources.Field(j).Name
				changed("Resources."+name, func(e *JobEvent) {
					value := reflect.ValueOf(&e.Resources).Elem().FieldByName(name)
					switch value.Kind() {
					case reflect.Float64:
						value.SetFloat(2)
					case reflect.String:
						value.SetString("2g")
					case reflect.Int64:
						value.SetInt(128)
					}
				})
			}
		default:
			t.Errorf("core field %s has no case in this test: hash it in JobEvent.RequestHash and show it to the approver, or this test would let it slip past approval", field)
		}
	}
}
