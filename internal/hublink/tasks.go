// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import "github.com/egzo-ai/egzo/internal/termsafe"

// BackgroundTask is work an agent started that still runs once its turn is over, as its harness reports it (#550). Text is the task's
// description, or its command when it has none.
type BackgroundTask struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// What is kept of an agent's background tasks: they go out in every status line.
const (
	MaxBackgroundTasks    = 32
	maxBackgroundTaskType = 32
	maxBackgroundTaskText = 200
)

// CleanBackgroundTasks keeps the first MaxBackgroundTasks tasks, each a type and a text of one short line. No task is nil.
func CleanBackgroundTasks(said []BackgroundTask) []BackgroundTask {
	var kept []BackgroundTask
	for _, task := range said[:min(len(said), MaxBackgroundTasks)] {
		kept = append(kept, BackgroundTask{Type: termsafe.ClipRunes(termsafe.Line(task.Type), maxBackgroundTaskType),
			Text: termsafe.ClipRunes(termsafe.Line(task.Text), maxBackgroundTaskText)})
	}
	return kept
}
