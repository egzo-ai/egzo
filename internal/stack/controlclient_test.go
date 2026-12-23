// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/client"

	"github.com/egzo-ai/egzo/internal/engine"
)

func TestAnHTTPAnswerFromASidecarIsADefiniteRefusal(t *testing.T) {
	err := sidecarError("control sidecar", "Error: POST /v1/jobs/x/approved: 409 Conflict: job was denied", "POST", "/v1/jobs/x/approved")
	if !IsSidecarRefusal(err) || SidecarStatus(err) != 409 {
		t.Fatalf("409 answer = %v (refusal %v, status %d)", err, IsSidecarRefusal(err), SidecarStatus(err))
	}
	if got := err.Error(); got != "control sidecar: Error: POST /v1/jobs/x/approved: 409 Conflict: job was denied" {
		t.Errorf("error text = %q", got)
	}
	server := sidecarError("proxy sidecar", "Error: POST /jobs: 503 Service Unavailable: busy", "POST", "/jobs")
	if IsSidecarRefusal(server) || SidecarStatus(server) != 503 {
		t.Errorf("503 answer = %v (refusal %v, status %d)", server, IsSidecarRefusal(server), SidecarStatus(server))
	}
	transport := sidecarError("control sidecar", "Error: Post \"http://sidecar/v1/jobs/x/state\": dial unix /state/operator.sock: no such file", "GET", "/v1/jobs/x/state")
	if IsSidecarRefusal(transport) || SidecarStatus(transport) != 0 {
		t.Errorf("transport error = %v (refusal %v, status %d)", transport, IsSidecarRefusal(transport), SidecarStatus(transport))
	}
	var refusal *SidecarError
	if !errors.As(err, &refusal) {
		t.Error("the typed refusal was lost")
	}
}

func TestSidecarRequestTellsAnOlderSidecarToRunProjectUp(t *testing.T) {
	c, fake := newExecEngine(t)
	fake.stderr = []byte("Error: accepts 2 arg(s), received 3\n")
	fake.exit = 1
	_, err := SidecarRequest(context.Background(), c, "proj-proxy-1", "proxy", "PUT", "/policy", []byte("x"))
	if !errors.Is(err, errOlderSidecar) || !strings.Contains(err.Error(), "egzo project up") {
		t.Fatalf("old sidecar error = %v; want the fix named", err)
	}
}

func TestControlAboutMapsATwoArgumentSidecarToNoAbout(t *testing.T) {
	c, fake := newExecEngine(t)
	fake.stderr = []byte("Error: accepts 2 arg(s), received 3\n")
	fake.exit = 1
	if _, err := ControlAbout(context.Background(), c, "proj"); !errors.Is(err, ErrNoAbout) {
		t.Fatalf("ControlAbout of a 2-argument sidecar = %v; want ErrNoAbout", err)
	}
}

func TestControlAboutMapsA404ToNoAbout(t *testing.T) {
	c, fake := newExecEngine(t)
	fake.stderr = []byte("GET /v1/about: 404 Not Found\n")
	fake.exit = 1
	if _, err := ControlAbout(context.Background(), c, "proj"); !errors.Is(err, ErrNoAbout) {
		t.Fatalf("ControlAbout of a 404 = %v; want ErrNoAbout", err)
	}
}

// execEngine is just enough of the Docker API for one exec, recording what Exec was asked to run and attach.
type execEngine struct {
	mu     sync.Mutex
	calls  []execCall
	stdout []byte
	stderr []byte
	exit   int
}

type execCall struct {
	Cmd         []string
	AttachStdin bool
}

func newExecEngine(t *testing.T) (*engine.Client, *execEngine) {
	t.Helper()
	fake := &execEngine{}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	api, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	return &engine.Client{API: api}, fake
}

func (f *execEngine) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1.45")
	switch {
	case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/exec") && r.Method == http.MethodPost:
		var body struct {
			Cmd         []string
			AttachStdin bool
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, execCall{Cmd: body.Cmd, AttachStdin: body.AttachStdin})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "exec-1"})
	case path == "/exec/exec-1/start" && r.Method == http.MethodPost:
		_, _ = io.Copy(io.Discard, r.Body)
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		_ = rw.Flush()
		f.mu.Lock()
		stdout, stderr := append([]byte(nil), f.stdout...), append([]byte(nil), f.stderr...)
		attachedStdin := len(f.calls) > 0 && f.calls[len(f.calls)-1].AttachStdin
		f.mu.Unlock()
		if len(stdout) > 0 {
			_, _ = rw.Write(execFrame(1, stdout))
		}
		if len(stderr) > 0 {
			_, _ = rw.Write(execFrame(2, stderr))
		}
		_ = rw.Flush()
		// Like the engine, read the client's stdin to its end (Exec half-closes the stream once the body is sent)
		// before closing: closing a TCP connection with unread input resets it, and the client would read
		// "connection reset by peer" instead of the end of the output it was given (#561).
		if attachedStdin {
			_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			_, _ = io.Copy(io.Discard, rw)
		}
		_ = conn.Close()
	case path == "/exec/exec-1/json" && r.Method == http.MethodGet:
		f.mu.Lock()
		exit := f.exit
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": exit})
	default:
		http.NotFound(w, r)
	}
}

func execFrame(stream byte, data []byte) []byte {
	frame := make([]byte, 8+len(data))
	frame[0] = stream
	frame[4], frame[5], frame[6], frame[7] = byte(len(data)>>24), byte(len(data)>>16), byte(len(data)>>8), byte(len(data))
	copy(frame[8:], data)
	return frame
}

func TestSidecarRequestWithAnEmptyBodyDoesNotAttachStdinAndPassesZeroLength(t *testing.T) {
	c, fake := newExecEngine(t)
	result, err := SidecarRequest(context.Background(), c, "c1", "control", "GET", "/v1/agents", nil)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("SidecarRequest = %+v, %v", result, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.calls) != 1 {
		t.Fatalf("exec calls = %+v; want one", fake.calls)
	}
	call := fake.calls[0]
	if call.AttachStdin {
		t.Error("an empty body attached stdin")
	}
	want := []string{"/egzo", "control", "request", "GET", "/v1/agents", "0"}
	if !reflect.DeepEqual(call.Cmd, want) {
		t.Errorf("command = %q; want %q", call.Cmd, want)
	}
}
