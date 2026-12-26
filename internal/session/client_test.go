// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package session

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAClientWaitsForTheSessionOfAStartingAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.sock")
	// the socket an earlier boot left: nobody listens on it
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	_ = old.Close()
	listening := make(chan net.Listener, 1)
	time.AfterFunc(200*time.Millisecond, func() {
		_ = os.Remove(path)
		time.Sleep(200 * time.Millisecond)
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Error(err)
		}
		listening <- l
	})
	var shown bytes.Buffer
	conn, err := dialSession(path, &shown)
	if err != nil {
		t.Fatal(err)
	}
	if shown.String() != waitingNotice+clearNotice {
		t.Errorf("shown = %q", shown.String())
	}
	_ = conn.Close()
	_ = (<-listening).Close()
}

func TestAClientGivesUpOnAContainerWithoutASession(t *testing.T) {
	saved := startWait
	startWait = 50 * time.Millisecond
	defer func() { startWait = saved }()
	if _, err := dialSession(filepath.Join(t.TempDir(), "agent.sock"), nil); err == nil {
		t.Error("connected to nothing")
	}
}
