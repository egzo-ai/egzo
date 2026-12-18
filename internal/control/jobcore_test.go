// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"reflect"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
)

// Every field of the container core a job template carries reaches its container, so a person must approve it: changing it must
// change the request hash, and the event the hub shows. A field added to config.ResolvedContainer that jobEvent leaves out fails
// here, so it cannot slip past approval.
func TestTheApprovalHashCoversTheWholeCore(t *testing.T) {
	// Not in the hash, with the reason: Build makes the image, and the hash covers the digest of what it made (Image); a job
	// refuses a runtime disk (it has no volumes).
	exempt := map[string]bool{"Build": true, "Runtime.Disk": true}
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	base := config.ResolvedJob{Timeout: "10m", ResolvedContainer: config.ResolvedContainer{Image: "alpine@" + digest, Egress: "default"}}
	hashOf := func(job config.ResolvedJob) string {
		record := &jobRecord{JobEvent: jobEvent("deploy", job, job.Image, digest)}
		record.Command = []string{"true"}
		return jobHash(record)
	}
	want := hashOf(base)

	// mutate sets one leaf of v to a value it does not have yet, and fails on a kind this test does not know how to change.
	var mutate func(path string, v reflect.Value)
	mutate = func(path string, v reflect.Value) {
		switch v.Kind() {
		case reflect.String:
			v.SetString(v.String() + "x")
		case reflect.Int64:
			v.SetInt(v.Int() + 7)
		case reflect.Float64:
			v.SetFloat(v.Float() + 1.5)
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
			mutate(path, v)
		default:
			t.Fatalf("%s is a %s: teach this test to change it, and put it in the job's approval hash (jobEvent)", path, v.Kind())
		}
	}
	core := reflect.TypeOf(config.ResolvedContainer{})
	for i := 0; i < core.NumField(); i++ {
		name := core.Field(i).Name
		var leaves []string // the paths of the field's own fields when it is a struct, or the field
		target := func(job *config.ResolvedJob) reflect.Value {
			return reflect.ValueOf(&job.ResolvedContainer).Elem().Field(i)
		}
		inner := core.Field(i).Type
		if inner.Kind() == reflect.Pointer {
			inner = inner.Elem()
		}
		if inner.Kind() == reflect.Struct && !exempt[name] {
			for j := 0; j < inner.NumField(); j++ {
				leaves = append(leaves, name+"."+inner.Field(j).Name)
			}
		} else {
			leaves = append(leaves, name)
		}
		for _, leaf := range leaves {
			if exempt[leaf] {
				continue
			}
			job := base
			value := target(&job)
			if value.Kind() == reflect.Pointer {
				value.Set(reflect.New(value.Type().Elem()))
				value = value.Elem()
			}
			if value.Kind() == reflect.Struct {
				value = value.FieldByName(leaf[len(name)+1:])
			}
			mutate(leaf, value)
			if got := hashOf(job); got == want {
				t.Errorf("changing %s leaves the approval hash as it was: a person would approve a request without seeing it", leaf)
			}
		}
	}
}
