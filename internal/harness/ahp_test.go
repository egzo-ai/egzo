// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTheChatOfAStartingAgentWaitsForThisBootsEndpoint(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, AHPEndpointFile)
	write := func(token string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(path, []byte(`{"url":"ws://127.0.0.1:1/","token":"`+token+`"}`), 0o600); err != nil {
			t.Error(err)
		}
	}
	write("earlier boot")
	ForgetAHPEndpoint(home)
	if _, err := WaitAHPEndpoint(context.Background(), home, 0); err == nil {
		t.Fatal("the endpoint of an earlier boot was kept")
	}
	time.AfterFunc(200*time.Millisecond, func() { write("this boot") })
	endpoint, err := WaitAHPEndpoint(context.Background(), home, 10*time.Second)
	if err != nil || endpoint.Token != "this boot" {
		t.Errorf("endpoint = %+v, %v", endpoint, err)
	}
}
