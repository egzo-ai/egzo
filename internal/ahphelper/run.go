// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package ahphelper

import (
	"context"
	"errors"
	"fmt"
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
	// Session is the main session's id.
	Session string
	// Listen is the address to serve AHP on (the container's loopback), Path its WebSocket's, Token what clients present.
	Listen string
	Path   string
	Token  string
	// ExtensionSocket is the Unix socket the harness's extension reaches the helper on.
	ExtensionSocket string
	// Socket is the session holder's socket, for terminal keys an extension asks for; empty serves AHP only.
	Socket string
	// Version is the helper's, for initialize.
	Version string
	// StatePath is where finished chat turns and the title are kept across restarts; empty keeps nothing.
	StatePath string
}

// Run serves the main session's chat until ctx ends.
func Run(ctx context.Context, o Options) error {
	var keys Keys
	var tui *TUI
	if o.Socket != "" {
		tui = &TUI{Socket: o.Socket}
		defer tui.Close()
		keys = tui
	}
	host := New(Config{Session: o.Session, Keys: keys, Version: o.Version, StatePath: o.StatePath})

	if err := os.MkdirAll(filepath.Dir(o.ExtensionSocket), 0o700); err != nil {
		return err
	}
	_ = os.Remove(o.ExtensionSocket) // an earlier helper's
	extListener, err := net.Listen("unix", o.ExtensionSocket)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", o.ExtensionSocket, err)
	}
	_ = os.Chmod(o.ExtensionSocket, 0o600)
	listener, err := net.Listen("tcp", o.Listen)
	if err != nil {
		_ = extListener.Close() // best effort: a failed close changes nothing
		return fmt.Errorf("listen on %s: %w", o.Listen, err)
	}
	server := &http.Server{Handler: host.Handler(o.Token, o.Path), ReadHeaderTimeout: 10 * time.Second}
	extServer := &http.Server{Handler: host.ExtensionHandler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = extServer.Serve(extListener) }()
	go func() {
		<-ctx.Done()
		_ = server.Close()    // best effort: a failed close changes nothing
		_ = extServer.Close() // best effort: a failed close changes nothing
	}()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// TUI sends keys to the harness's terminal through the session holder, as a person would.
type TUI struct {
	Socket string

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

// Press sends key to the terminal: the exact bytes the terminal expects.
func (t *TUI) Press(key string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.dial()
	if err != nil {
		return err
	}
	return r.Write([]byte(key))
}

// Close disconnects from the holder.
func (t *TUI) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.remote != nil {
		_ = t.remote.Close() // best effort: a failed close changes nothing
	}
}
