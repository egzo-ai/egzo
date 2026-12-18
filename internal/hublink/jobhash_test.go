// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"reflect"
	"slices"
	"strings"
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

// coreLeaves lists every leaf field of t by its path (Runtime.Name), following structs and pointers to them.
func coreLeaves(t reflect.Type, prefix string) []string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return []string{prefix}
	}
	var out []string
	for i := 0; i < t.NumField(); i++ {
		path := t.Field(i).Name
		if prefix != "" {
			path = prefix + "." + path
		}
		out = append(out, coreLeaves(t.Field(i).Type, path)...)
	}
	return out
}

// leaf walks v to the field at path, making the structs on the way when make is set; ok is false past a nil pointer.
func leaf(v reflect.Value, path string, make bool) (reflect.Value, bool) {
	for _, name := range strings.Split(path, ".") {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				if !make {
					return reflect.Value{}, false
				}
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.FieldByName(name)
	}
	return v, true
}

// Every field of the core a job's container gets is in the request hash and reaches the container from the approved request:
// set any one of them, and the hash moves and the container has it. A field added to config.ResolvedContainer fails here until
// JobContainerOf, the hash and Container carry it, so nothing reaches a job that a person did not approve.
func TestEveryFieldOfTheCoreIsInTheJobHashAndReachesTheContainer(t *testing.T) {
	// The fields that never reach a job's container, each refused before a request is made (with the test that checks it).
	refused := map[string]string{
		"Build":        "control refuses a published job with a build: up pins the image it built (control: TestABuildThatUpDidNotPinIsRefused)",
		"Runtime.Disk": "a job template with a runtime disk is refused when the file is read (config: TestAJobTemplateRefusesWhatCannotWork)",
	}
	base := config.ResolvedContainer{Image: "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64), Egress: "default"}
	baseHash := JobEventHash(JobEvent{JobContainer: JobContainerOf(base)}, nil)
	leaves := coreLeaves(reflect.TypeOf(base), "")
	for path := range refused {
		if !slices.ContainsFunc(leaves, func(l string) bool { return l == path || strings.HasPrefix(l, path+".") }) {
			t.Errorf("%s is listed as refused but is no field of the core", path)
		}
	}
	for _, path := range leaves {
		if _, ok := refused[strings.SplitN(path, ".", 2)[0]]; ok || refused[path] != "" {
			continue
		}
		t.Run(path, func(t *testing.T) {
			changed := base
			field, _ := leaf(reflect.ValueOf(&changed).Elem(), path, true)
			switch field.Kind() {
			case reflect.String:
				field.SetString(field.String() + "-changed")
			case reflect.Float32, reflect.Float64:
				field.SetFloat(1.5)
			case reflect.Int, reflect.Int64, reflect.Int32:
				field.SetInt(7)
			case reflect.Bool:
				field.SetBool(true)
			default:
				t.Fatalf("a %s field: teach this test to change it", field.Kind())
			}
			event := JobEvent{JobContainer: JobContainerOf(changed)}
			if JobEventHash(event, nil) == baseHash {
				t.Errorf("changing %s leaves the job request hash as it was: it would reach the container unapproved", path)
			}
			got, ok := leaf(reflect.ValueOf(event.Container()), path, false)
			if !ok || !reflect.DeepEqual(got.Interface(), field.Interface()) {
				t.Errorf("the approved job's container lost %s: got %v, want %v", path, got, field)
			}
		})
	}
}
