// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vault

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func readPassBackend(_ Settings, name, _ string, whole bool) (string, error) {
	return readPass(name, whole)
}

// readPass runs `pass show <name>` with the environment, stdin and terminal of egzo untouched (so gpg-agent can
// prompt) and returns the first line of its output; the other lines are notes. There is no timeout: a pinentry
// prompt may wait for the user.
func readPass(name string, whole bool) (string, error) {
	path, err := exec.LookPath("pass")
	if err != nil {
		message := fmt.Sprintf("`pass` was not found on PATH: %v", err)
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Global: true, Err: ErrUnavailable}
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(path, "show", name)
	cmd.Stdin = os.Stdin
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			message := fmt.Sprintf("cannot run `pass`: %v", err)
			return "", &Error{State: StateUnreadable, Reason: message, Message: message, Global: true, Err: ErrUnavailable}
		}
		message := strings.TrimSpace(stderr.String())
		message, _, _ = strings.Cut(message, "\n")
		if message == "" {
			message = exit.Error()
		}
		state, cause := StateUnreadable, ErrUnreadable
		if strings.Contains(strings.ToLower(message), "not in the password store") {
			state, cause = StateMissing, ErrNotFound
		}
		return "", &Error{State: state, Reason: message, Message: "pass: " + message, Err: cause}
	}
	if isPassTree(stdout.String()) {
		reason := fmt.Sprintf("%v: %s is a directory in the password store, not a secret", ErrNotASecret, name)
		return "", &Error{State: StateMissing, Reason: reason, Message: reason, Err: ErrNotASecret}
	}
	if whole {
		text := strings.TrimRight(stdout.String(), "\r\n")
		if text == "" {
			message := fmt.Sprintf("%v: pass entry %s is empty", ErrEmpty, name)
			return "", &Error{State: StateEmpty, Message: message, Err: ErrEmpty}
		}
		return text + "\n", nil
	}
	first, _, _ := strings.Cut(stdout.String(), "\n")
	first = strings.TrimRight(first, "\r")
	if first == "" {
		message := fmt.Sprintf("%v: pass entry %s has an empty first line", ErrEmpty, name)
		return "", &Error{State: StateEmpty, Message: message, Err: ErrEmpty}
	}
	return first, nil
}

// isPassTree recognizes what `pass show` prints for a directory: the name, then a tree. Names cannot start
// with '-' (checked when the configuration is loaded), so pass never reads one as an option.
func isPassTree(output string) bool {
	lines := strings.Split(output, "\n")
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "├── ") || strings.HasPrefix(line, "└── ") {
			return true
		}
	}
	return false
}
