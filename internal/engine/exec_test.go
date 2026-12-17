// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/client"
)

// A command whose engine stream never ends must still return at the caller's deadline: the exec stream is a
// hijacked connection, and only closing it ends the read in Exec.
func TestExecReturnsAtItsDeadlineWhenTheStreamNeverEnds(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var hijacked net.Conn
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.45")
		switch {
		case path == "/containers/c1/exec":
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "exec-1"})
		case path == "/exec/exec-1/start":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			mu.Lock()
			hijacked = conn
			mu.Unlock()
			_, _ = conn.Write([]byte("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"))
			<-release // the stream never ends and never sends anything
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		close(release)
		mu.Lock()
		if hijacked != nil {
			_ = hijacked.Close()
		}
		mu.Unlock()
		server.Close()
	})
	api, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{API: api}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	type outcome struct {
		err error
	}
	done := make(chan outcome, 1)
	started := time.Now()
	go func() {
		_, err := c.Exec(ctx, "c1", []string{"sh", "-c", "sleep 1000"}, nil)
		done <- outcome{err}
	}()
	select {
	case got := <-done:
		elapsed := time.Since(started)
		if got.err == nil {
			t.Fatal("Exec returned no error for a stream that never ended")
		}
		if !errors.Is(got.err, context.DeadlineExceeded) {
			t.Errorf("Exec error = %v, want context.DeadlineExceeded", got.err)
		}
		if elapsed > 3*time.Second {
			t.Errorf("Exec returned after %s, not at its 200ms deadline", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Exec did not return at its deadline: the stream is not closed when the context ends")
	}
}
