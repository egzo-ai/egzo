// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"fmt"
	"strings"

	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// jobDenied tells the agent that its request was denied, and why.
func (s *server) jobDenied(record *jobRecord) {
	reason := record.Reason
	if reason == "" {
		reason = "no reason was given"
	}
	subject := "Job denied: " + record.Template
	text := fmt.Sprintf("Your %s job %s was denied: %s. Nothing ran. run_job starts a new request.", record.Template, record.ID, reason)
	_, _, _ = s.send(sendRequest{From: egzoSender, To: "agent:" + record.Agent, Subject: termsafe.ClipRunes(subject, maxSubject), Text: termsafe.ClipRunes(text, maxTextSize),
		Key: "job:" + record.ID, Notice: noticeJob})
}

// jobResult tells the agent how its job ended: the exit code, both streams and the hash of the first 8 MB of output. The streams
// are budgeted to fit maxTextSize with the headers and the truncation note, so both reach the agent even when each is at the
// link's per-stream cap.
func (s *server) jobResult(record *jobRecord, end hublink.JobEnd) {
	var head strings.Builder
	if end.State == hublink.JobKilled {
		switch {
		case record.KilledBy == "timeout":
			if record.Reason != "" {
				fmt.Fprintf(&head, "Your %s job %s was killed: %s. Nothing else runs.\n", record.Template, record.ID, record.Reason)
			} else {
				fmt.Fprintf(&head, "Your %s job %s was killed: timeout. Nothing else runs.\n", record.Template, record.ID)
			}
		case record.KilledBy == "egzo" && record.Reason != "":
			fmt.Fprintf(&head, "Your %s job %s was killed: %s. Nothing else runs.\n", record.Template, record.ID, record.Reason)
		case record.KilledBy != "":
			fmt.Fprintf(&head, "Your %s job %s was killed by %s. Nothing else runs.\n", record.Template, record.ID, record.KilledBy)
		case record.Reason != "":
			fmt.Fprintf(&head, "Your %s job %s was killed: %s.\n", record.Template, record.ID, record.Reason)
		default:
			fmt.Fprintf(&head, "Your %s job %s was killed.\n", record.Template, record.ID)
		}
	} else {
		fmt.Fprintf(&head, "Your %s job %s ended.\n", record.Template, record.ID)
	}
	if end.Error != "" {
		fmt.Fprintf(&head, "It did not run: %s\n", end.Error)
	}
	fmt.Fprintf(&head, "Exit code: %d.\n", end.Exit)
	if end.Hash != "" {
		fmt.Fprintf(&head, "Output sha256: %s.\n", end.Hash)
	}
	const (
		stdoutHead = "\n--- stdout ---\n"
		stderrHead = "\n--- stderr ---\n"
		streamEnd  = "\n"
		outputNote = "\n(The output was too long: each stream is cut to what a message carries; the hash covers the first 8 MB streamed.)\n"
	)
	stdout, stderr := end.Stdout, end.Stderr
	overhead := head.Len() + len(outputNote) // the note may be needed after clipping, so always keep room for it
	if stdout != "" {
		overhead += len(stdoutHead) + len(streamEnd)
	}
	if stderr != "" {
		overhead += len(stderrHead) + len(streamEnd)
	}
	budget := max(0, maxTextSize-overhead)
	clipped := false
	switch {
	case stdout != "" && stderr != "":
		half := budget / 2
		switch {
		case len(stdout) <= half:
			cut := termsafe.ClipBytes(stderr, budget-len(stdout))
			clipped = cut != stderr
			stderr = cut
		case len(stderr) <= half:
			cut := termsafe.ClipBytes(stdout, budget-len(stderr))
			clipped = cut != stdout
			stdout = cut
		default:
			out, errOut := termsafe.ClipBytes(stdout, half), termsafe.ClipBytes(stderr, budget-half)
			clipped = out != stdout || errOut != stderr
			stdout, stderr = out, errOut
		}
	case stdout != "":
		cut := termsafe.ClipBytes(stdout, budget)
		clipped = cut != stdout
		stdout = cut
	case stderr != "":
		cut := termsafe.ClipBytes(stderr, budget)
		clipped = cut != stderr
		stderr = cut
	}
	var text strings.Builder
	text.WriteString(head.String())
	if stdout != "" {
		text.WriteString(stdoutHead)
		text.WriteString(stdout)
		text.WriteString(streamEnd)
	}
	if stderr != "" {
		text.WriteString(stderrHead)
		text.WriteString(stderr)
		text.WriteString(streamEnd)
	}
	if end.Truncated || clipped {
		text.WriteString(outputNote)
	}
	subject := "Job done: " + record.Template
	if end.State == hublink.JobKilled {
		subject = "Job killed: " + record.Template
	}
	if end.Error != "" {
		subject = "Job failed: " + record.Template
	}
	final := termsafe.ClipBytes(text.String(), maxTextSize)
	if _, _, err := s.send(sendRequest{From: egzoSender, To: "agent:" + record.Agent, Subject: termsafe.ClipRunes(subject, maxSubject), Text: final,
		Key: "job:" + record.ID, Notice: noticeJob}); err != nil {
		logger.Error("tell the agent how its job ended", "job", record.ID, "err", err)
	}
}
