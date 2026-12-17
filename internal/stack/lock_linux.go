// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

//go:build linux

package stack

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/egzo-ai/egzo/internal/engine"
)

// selfLockLabels is the machine-readable identity of this process, written on a lease so a command on the same
// boot and pid namespace can tell whether the holder's process is still there or the pid was reused.
func selfLockLabels() map[string]string {
	bootID, err := readBootID()
	if err != nil {
		return nil
	}
	pidNS, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return nil
	}
	pid := os.Getpid()
	start, err := processStart(pid)
	if err != nil {
		return nil
	}
	return map[string]string{
		engine.LabelLockBootID: bootID,
		engine.LabelLockPIDNS:  pidNS,
		engine.LabelLockPID:    strconv.Itoa(pid),
		engine.LabelLockStart:  start,
	}
}

// holderGone reports whether the lease's machine-readable labels prove its holder's process is gone: the lease was
// taken on this boot and in this pid namespace, and its pid is absent or now names a process with another start time.
// A lease from another boot or pid namespace, or one whose labels cannot be read, is believed until it expires.
func holderGone(labels map[string]string) bool {
	bootID, pidNS := labels[engine.LabelLockBootID], labels[engine.LabelLockPIDNS]
	pidText, start := labels[engine.LabelLockPID], labels[engine.LabelLockStart]
	if bootID == "" || pidNS == "" || pidText == "" || start == "" || start == "0" {
		return false
	}
	hereBootID, err := readBootID()
	if err != nil || hereBootID != bootID {
		return false
	}
	herePIDNS, err := os.Readlink("/proc/self/ns/pid")
	if err != nil || herePIDNS != pidNS {
		return false
	}
	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 0 {
		return false
	}
	if _, err := strconv.ParseUint(start, 10, 64); err != nil {
		return false
	}
	if !processAlive(pid) {
		return true
	}
	current, err := processStart(pid)
	if err != nil {
		return false // cannot read it: do not guess
	}
	return current != start
}

func readBootID() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", errors.New("empty boot id")
	}
	return id, nil
}

// processStart reads field 22 (start time in clock ticks since boot) of /proc/<pid>/stat. The comm field (2) is in
// parentheses and may contain spaces and parentheses, so the fields are counted from the last ')'.
func processStart(pid int) (string, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	text := string(data)
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return "", errors.New("malformed /proc stat: no comm")
	}
	fields := strings.Fields(text[end+1:])
	// fields[0] is field 3 (state), so field 22 is fields[19].
	if len(fields) < 20 {
		return "", errors.New("malformed /proc stat: too few fields")
	}
	return fields[19], nil
}

// processAlive reports whether pid names a running process. EPERM means it exists and belongs to someone else.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
