// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/egzo-ai/egzo/internal/engine"
)

// ControlRequest sends one request to the control sidecar's operator API through exec and returns the
// response body. It is how the CLI, and later the hub, talk to the control sidecar.
func ControlRequest(ctx context.Context, c *engine.Client, project, method, path string, body []byte) ([]byte, error) {
	return sidecarRequest(ctx, c, project+"-control-1", "control", "control sidecar", method, path, body)
}

// SidecarRequest runs the request command of a sidecar (control, proxy or link) in its container and returns what
// it printed. The body goes through exec stdin with its length: the command reads exactly that many bytes and sends
// them as a body of known length, so it never waits for stdin's EOF (which a hijacked exec stream may not deliver).
func SidecarRequest(ctx context.Context, c *engine.Client, container, program, method, path string, body []byte) (engine.ExecResult, error) {
	var stdin io.Reader
	if len(body) > 0 {
		stdin = bytes.NewReader(body)
	}
	result, err := c.Exec(ctx, container, []string{"/egzo", program, "request", method, path, strconv.Itoa(len(body))}, stdin)
	if err != nil {
		return result, err
	}
	if result.ExitCode != 0 {
		message := strings.TrimSpace(string(result.Stderr))
		if message == "" {
			message = strings.TrimSpace(string(result.Stdout))
		}
		if isOlderSidecarMessage(message) {
			return result, fmt.Errorf("%s sidecar: %w: %s; run `egzo project up` to update it", program, errOlderSidecar, message)
		}
	}
	return result, nil
}

// isOlderSidecarMessage reports whether message is the refusal of a sidecar whose `request` takes exactly 2 arguments.
func isOlderSidecarMessage(message string) bool {
	text := strings.TrimSpace(message)
	text = strings.TrimPrefix(text, "Error: ")
	return strings.Contains(text, "accepts 2 arg(s), received 3")
}

// sidecarRequest sends one request to a sidecar's operator API through exec: program is the sidecar's subcommand
// (control or proxy), and name is how its errors call it.
func sidecarRequest(ctx context.Context, c *engine.Client, container, program, name, method, path string, body []byte) ([]byte, error) {
	result, err := SidecarRequest(ctx, c, container, program, method, path, body)
	if err != nil {
		if errors.Is(err, errOlderSidecar) {
			return nil, err
		}
		return nil, fmt.Errorf("%s: %w (is the project up?)", name, err)
	}
	if result.ExitCode != 0 {
		message := strings.TrimSpace(string(result.Stderr))
		if message == "" {
			message = strings.TrimSpace(string(result.Stdout))
		}
		return nil, sidecarError(name, message, method, path)
	}
	return result.Stdout, nil
}

// SidecarError is an answer a sidecar's operator API gave with a non-2xx HTTP status. A transport error, or an answer whose
// status cannot be read, is a plain error: a caller that must distinguish a definite refusal from a lost answer asks Refused.
type SidecarError struct {
	Sidecar string
	Status  int
	Message string
}

func (e *SidecarError) Error() string { return e.Sidecar + ": " + e.Message }

// Refused reports whether the sidecar definitely refused the request (an HTTP 4xx answer), as opposed to failing temporarily
// or never answering.
func (e *SidecarError) Refused() bool { return e.Status >= 400 && e.Status < 500 }

// errOlderSidecar marks a sidecar whose `request` command predates the body length and takes exactly 2 arguments.
var errOlderSidecar = errors.New("older than this egzo")

// sidecarError reads the HTTP status out of the error `egzo control request` (or `proxy request`) printed for non-2xx. The
// operator client formats it as "<METHOD> <PATH>: <STATUS> <TEXT>...", after main's "Error: " prefix.
func sidecarError(name, message, method, path string) error {
	text := strings.TrimSpace(message)
	text = strings.TrimPrefix(text, "Error: ")
	prefix := method + " " + path + ": "
	if strings.HasPrefix(text, prefix) {
		rest := strings.TrimPrefix(text, prefix)
		status, _, _ := strings.Cut(rest, " ")
		if code, err := strconv.Atoi(status); err == nil && code >= 100 && code <= 599 {
			return &SidecarError{Sidecar: name, Status: code, Message: message}
		}
	}
	return fmt.Errorf("%s: %s", name, message)
}

// IsSidecarRefusal reports whether err is a definite HTTP 4xx refusal by a sidecar.
func IsSidecarRefusal(err error) bool {
	var refusal *SidecarError
	return errors.As(err, &refusal) && refusal.Refused()
}

// SidecarStatus returns the HTTP status a sidecar answered with, or 0 when it did not answer with one.
func SidecarStatus(err error) int {
	var sidecar *SidecarError
	if errors.As(err, &sidecar) {
		return sidecar.Status
	}
	return 0
}

// ControlStream runs a streaming request in the control sidecar and copies its output to out.
func ControlStream(ctx context.Context, c *engine.Client, project, method, path string, out, errOut io.Writer) error {
	code, err := c.ExecStream(ctx, project+"-control-1", []string{"/egzo", "control", "stream", method, path},
		engine.Stream{Out: out, Err: errOut}, nil)
	if err != nil {
		return fmt.Errorf("control sidecar: %w (is the project up?)", err)
	}
	if code != 0 {
		return fmt.Errorf("control sidecar: stream ended with code %d", code)
	}
	return nil
}

// ProxyRequest sends a request to the running proxy's operator API, the socket the sidecars reach only through `engine exec`.
func ProxyRequest(ctx context.Context, c *engine.Client, project, method, path string, body []byte) ([]byte, error) {
	return sidecarRequest(ctx, c, project+"-proxy-1", "proxy", "proxy sidecar", method, path, body)
}
