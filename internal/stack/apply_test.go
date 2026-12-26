// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"

	"github.com/egzo-ai/egzo/internal/engine"
)

func TestRemoveContainerTreatsNotFoundAsAlreadyRemovedAndStillFailsOtherErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		want   bool
	}{
		{"not found", http.StatusNotFound, false},
		{"conflict", http.StatusConflict, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop") {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/containers/id") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(c.status)
					_ = json.NewEncoder(w).Encode(map[string]string{"message": "engine said no"})
					return
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"not faked"}`))
			}))
			t.Cleanup(server.Close)
			api, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.45"))
			if err != nil {
				t.Fatal(err)
			}
			err = removeContainer(context.Background(), &engine.Client{API: api}, "id")
			if (err != nil) != c.want {
				t.Errorf("removeContainer error = %v, want error %v", err, c.want)
			}
		})
	}
}

func TestCreateVolumeOnAnExistingVolumeWithoutEgzosLabelsFailsAndTouchesNothing(t *testing.T) {
	c, fake := newHelperEngine(t)
	fake.volumes["demo_control"] = map[string]string{} // an existing volume of the user's, with no egzo labels
	desired := Desired{Volumes: []VolumeSpec{{
		Name:     "demo_control",
		Identity: engine.Identity{Project: "demo", Service: controlService, Kind: kindControl},
	}}}
	err := run(context.Background(), c, desired, Action{Verb: "create", Type: "volume", Name: "demo_control"})
	if err == nil || !strings.Contains(err.Error(), "does not belong to project") {
		t.Fatalf("err = %v, want the existing volume refused", err)
	}
	if _, ok := fake.volumes["demo_control"]; !ok {
		t.Error("the existing volume was removed")
	}
	if len(fake.containers) != 0 {
		t.Errorf("containers = %d: the volume was chowned or prepared", len(fake.containers))
	}
	if len(fake.removed) != 0 {
		t.Errorf("removed = %v, want nothing", fake.removed)
	}
}
