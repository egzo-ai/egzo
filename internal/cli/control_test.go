// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// A request with a length must read exactly that many bytes and send them: it must not wait for the exec stdin to
// close, which a hijacked engine stream does not always signal.
func TestRequestBodyWithALengthDoesNotWaitForStdinToClose(t *testing.T) {
	in, out := io.Pipe()
	t.Cleanup(func() { _ = out.Close(); _ = in.Close() })
	cmd := &cobra.Command{}
	cmd.SetIn(in)
	go func() { _, _ = out.Write([]byte("abc")) }()

	type result struct {
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		body, err := requestBody(cmd, []string{"PUT", "/x", "3"})
		if err != nil {
			done <- result{err: err}
			return
		}
		data, err := io.ReadAll(body)
		done <- result{string(data), err}
	}()
	select {
	case got := <-done:
		if got.err != nil || got.body != "abc" {
			t.Fatalf("requestBody = %q, %v; want abc", got.body, got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("requestBody waited for stdin to close after reading its length")
	}
}

func TestRequestBodyOfLengthZeroReadsNothing(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader("not read"))
	body, err := requestBody(cmd, []string{"GET", "/x", "0"})
	if err != nil || body != nil {
		t.Fatalf("requestBody(0) = %v, %v; want nil, nil", body, err)
	}
}

func TestRequestBodyRefusesANegativeOrUnreadableLength(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader("x"))
	if _, err := requestBody(cmd, []string{"PUT", "/x", "-1"}); err == nil {
		t.Error("a negative length was accepted")
	}
	if _, err := requestBody(cmd, []string{"PUT", "/x", "2"}); err == nil {
		t.Error("a body shorter than its length was accepted")
	}
}
