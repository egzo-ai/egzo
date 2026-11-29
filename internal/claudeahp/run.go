// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package claudeahp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/session"
)

// Options is what Run serves.
type Options struct {
	// Session is the main session's id, and Transcript where Claude Code keeps it (it may not be there yet).
	Session    string
	Transcript string
	// Listen is the address to serve AHP on (the container's loopback), Path its WebSocket's, Token what clients present.
	Listen string
	Path   string
	Token  string
	// ModSocket is the Unix socket egzo's mod reaches the adapter on.
	ModSocket string
	// Socket is the session holder's, for the TUI's keys.
	Socket       string
	InterruptKey string
	Version      string
}

// Run serves the main session's chat until ctx ends.
func Run(ctx context.Context, o Options) error {
	tui := &TUI{Socket: o.Socket, InterruptKey: o.InterruptKey}
	defer tui.Close()
	host := New(Config{Session: o.Session, Typer: tui, Version: o.Version})
	follow := &Tail{Path: o.Transcript, Apply: host.Apply}
	follow.Drain() // the chat so far, before anybody sees it

	if err := os.MkdirAll(filepath.Dir(o.ModSocket), 0o700); err != nil {
		return err
	}
	_ = os.Remove(o.ModSocket) // an earlier adapter's
	modListener, err := net.Listen("unix", o.ModSocket)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", o.ModSocket, err)
	}
	_ = os.Chmod(o.ModSocket, 0o600)
	listener, err := net.Listen("tcp", o.Listen)
	if err != nil {
		_ = modListener.Close() // best effort: a failed close changes nothing
		return fmt.Errorf("listen on %s: %w", o.Listen, err)
	}
	server := &http.Server{Handler: host.Handler(o.Token, o.Path), ReadHeaderTimeout: 10 * time.Second}
	modServer := &http.Server{Handler: host.ModHandler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = modServer.Serve(modListener) }()
	go func() {
		// the transcript is followed for the session's title (the rest comes from the mod)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				_ = server.Close()    // best effort: a failed close changes nothing
				_ = modServer.Close() // best effort: a failed close changes nothing
				return
			case <-ticker.C:
				follow.Drain()
			}
		}
	}()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Tail follows a transcript: Drain reads what was added since, and applies each complete line.
type Tail struct {
	Path  string
	Apply func(line []byte)

	mu      sync.Mutex
	offset  int64
	partial []byte
}

// Drain reads the transcript to its end.
func (t *Tail) Drain() {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, err := os.Open(t.Path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }() // read only
	if info, err := f.Stat(); err == nil && info.Size() < t.offset {
		// replaced or cut: start over (the chat keeps what it had, and the turns it reads again are new ones)
		t.offset, t.partial = 0, nil
	}
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<20))
	if err != nil || len(data) == 0 {
		return
	}
	t.offset += int64(len(data))
	data = append(t.partial, data...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimSpace(data[:i])
		data = data[i+1:]
		if len(line) > 0 {
			t.Apply(line)
		}
	}
	t.partial = append([]byte{}, data...)
}

// TUI presses keys in Claude Code's terminal through the session holder, as a person would.
type TUI struct {
	Socket       string
	InterruptKey string

	mu     sync.Mutex
	remote *session.Remote
}

func (t *TUI) dial() (*session.Remote, error) {
	if t.remote != nil && t.remote.Alive() {
		return t.remote, nil
	}
	if t.remote != nil {
		_ = t.remote.Close() // best effort: a failed close changes nothing
	}
	r, err := session.DialRemote(t.Socket, 5*time.Second)
	if err != nil {
		return nil, err
	}
	t.remote = r
	return r, nil
}

func (t *TUI) press(key string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.dial()
	if err != nil {
		return err
	}
	return r.Write([]byte(key))
}

// Enter presses Enter: Claude Code submits its prompt box.
func (t *TUI) Enter() error { return t.press("\r") }

// Interrupt presses Esc.
func (t *TUI) Interrupt() error {
	key := t.InterruptKey
	if key == "" {
		key = "\x1b"
	}
	return t.press(key)
}

// Close disconnects from the holder.
func (t *TUI) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.remote != nil {
		_ = t.remote.Close() // best effort: a failed close changes nothing
	}
}
