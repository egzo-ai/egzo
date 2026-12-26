// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// AHP mode: the agent's harness serves the Agent Host Protocol (https://github.com/microsoft/agent-host-protocol) inside its own container,
// on its loopback, and `egzo agent ahp` carries it over stdin and stdout for the project's link. AHP carries the chat of the agent's main
// session, nothing else: egzo's own verbs (attach, messages, ports) are unchanged. It is chosen when the agent is spawned and kept for the
// instance's life.

// AHP is an integration that has an AHP mode.
type AHP interface {
	AHP() AHPMode
}

// AHPMode is what a harness's AHP mode keeps of the agent.
type AHPMode struct {
	// Terminal says the agent's terminal is still there in AHP mode: false for a harness that has to give its terminal up for AHP (one
	// dropped to ACP, which a single client owns over stdio).
	Terminal bool
}

// AHPModeOf says whether a harness has an AHP mode, and which.
func AHPModeOf(name string) (AHPMode, bool) {
	integration, ok := For(name)
	if !ok {
		return AHPMode{}, false
	}
	a, ok := integration.(AHP)
	if !ok {
		return AHPMode{}, false
	}
	return a.AHP(), true
}

// AHPEnv is "1" in the container of an agent spawned in AHP mode.
const AHPEnv = "EGZO_AHP"

// AHPEndpointFile is where, under the agent's home, an integration in AHP mode writes how to reach its AHP server: what `egzo agent ahp`
// reads. Only the agent can read it.
const AHPEndpointFile = ".egzo/ahp.json"

// AHPEndpoint is how to reach the AHP server of an agent, inside its container.
type AHPEndpoint struct {
	// URL is the server's WebSocket address, on the container's loopback.
	URL string `json:"url"`
	// Token is the credential the server asks of its clients, made anew each time the harness starts.
	Token string `json:"token"`
	// MainSession is the file the harness's state plugin writes the agent's main session to, once it has one: the first session it
	// creates. egzo shows that session and no other.
	MainSession string `json:"main_session,omitempty"`
}

// ReadAHPEndpoint reads what an integration wrote under home.
func ReadAHPEndpoint(home string) (AHPEndpoint, error) {
	data, err := os.ReadFile(filepath.Join(home, AHPEndpointFile))
	if os.IsNotExist(err) {
		return AHPEndpoint{}, fmt.Errorf("this agent is not in AHP mode: it was spawned without it, or its image has no AHP server")
	}
	if err != nil {
		return AHPEndpoint{}, err
	}
	var endpoint AHPEndpoint
	if err := json.Unmarshal(data, &endpoint); err != nil || endpoint.URL == "" {
		return AHPEndpoint{}, fmt.Errorf("%s is not what egzo wrote", AHPEndpointFile)
	}
	return endpoint, nil
}

// WaitAHPEndpoint is ReadAHPEndpoint for an agent spawned in AHP mode, which may have just started: the endpoint is written once the
// agent is prepared (its clones, its certificates), so it waits for it.
func WaitAHPEndpoint(ctx context.Context, home string, wait time.Duration) (AHPEndpoint, error) {
	deadline := time.Now().Add(wait)
	for {
		endpoint, err := ReadAHPEndpoint(home)
		if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
			return endpoint, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ForgetAHPEndpoint removes what an earlier boot wrote: its token is not this boot's.
func ForgetAHPEndpoint(home string) { _ = os.Remove(filepath.Join(home, AHPEndpointFile)) }

// newAHPToken makes the credential of one run of an AHP server.
func newAHPToken() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// WithAHP lists the harnesses that have an AHP mode, sorted.
func WithAHP() []string {
	var names []string
	for _, name := range Names() {
		if _, ok := AHPModeOf(name); ok {
			names = append(names, name)
		}
	}
	return names
}

// AHPExtensionSocket is the Unix socket a harness's AHP extension reaches the AHP helper on, inside the container. It is in a directory
// of its own in the temporary directory, named after the home, not in the home: an extension whose runtime refuses a socket with more
// than one link ("where it leads cannot be told"), which is what gVisor says of a socket on a bind mount, as the home is, can reach
// it. The container's temporary directory is its own, like the home, and the directory is the agent's alone (0700).
func AHPExtensionSocket(home string) string {
	sum := sha256.Sum256([]byte(home))
	return filepath.Join(os.TempDir(), "egzo-ahp-helper-"+hex.EncodeToString(sum[:6]), "extension.sock")
}

// AHPStatePath is where the AHP helper keeps the chat's finished turns and title across a restart, in the agent's home.
func AHPStatePath(home string) string { return filepath.Join(home, ".egzo", "ahp-state.json") }
