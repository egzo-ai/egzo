// What an agent is doing, in one place: the hub's task on it, waiting for a person, whether it runs, and the activity its control sidecar
// reports. Every view draws the same status from this, so no agent shows two statuses and the colours and words always agree.

import { taskDoing, taskFailedLabel } from "./format";
import type { BackgroundTask, Task, TaskBrief, TaskVerb } from "./types";

/** The visual families shared by agent status pills and dots (and the generic result/outcome pills). `idle-tasks` is idle with tasks running. */
export type StatusKind = "starting" | "working" | "idle" | "idle-tasks" | "running" | "waiting" | "stopped" | "error" | "warn" | "unreachable" | "done" | "neutral" | "gone";

export interface Status {
  kind: StatusKind;
  label: string;
  /** The free-text status line, task step or error, when there is one, for a tooltip. */
  title?: string;
}

export interface AgentStatusInput {
  running?: boolean;
  state?: string;
  activity?: string;
  waiting?: boolean;
  status?: string;
  backgroundTasks?: BackgroundTask[];
  /** The hub's open task on the agent: its brief from a project list or graph, or the whole task from the agent page. */
  task?: Task | TaskBrief | TaskVerb;
}

/** What an idle agent left running, in a list: how many, and a line for each in the tooltip. null when nothing runs. */
export function tasksRunning(tasks?: BackgroundTask[]): { label: string; title: string } | null {
  if (!tasks?.length) return null;
  return { label: `${tasks.length} ${tasks.length === 1 ? "task" : "tasks"} running`, title: tasks.map((t) => `${t.type}: ${t.text}`).join("\n") };
}

/** The status of one agent: what the hub is doing to it wins over what it is doing, so there is always one status. */
export function agentStatus(a: AgentStatusInput): Status {
  if (a.task) {
    const verb = typeof a.task === "string" ? a.task : a.task.verb;
    const state = typeof a.task === "string" ? "running" : a.task.state;
    if (state === "running") {
      const label = taskDoing(verb);
      const step = typeof a.task === "string" ? "" : a.task.step;
      return { kind: "starting", label, title: step || a.status || label };
    }
    if (state === "failed" || state === "interrupted") {
      const label = taskFailedLabel(verb, state);
      const err = typeof a.task === "string" ? "" : a.task.error;
      return { kind: "error", label, title: err || a.status || label };
    }
    // a task that ended well is no longer a status: the agent itself says what it is doing now
  }
  if (a.state === "removed") return { kind: "gone", label: "removed", title: "the project no longer has it" };
  if (a.waiting) return { kind: "waiting", label: "waiting for you", title: a.status || "waiting for your answer" };
  const running = a.running ?? (a.state ? a.state === "running" : true);
  if (!running) return { kind: "stopped", label: "stopped", title: a.status || undefined };
  switch (a.activity) {
    case "preparing":
    case "starting":
      return { kind: "starting", label: "starting", title: a.status || undefined };
    case "working":
      return { kind: "working", label: "working", title: a.status || undefined };
    case "idle":
      if (a.backgroundTasks?.length) return { kind: "idle-tasks", label: "idle", title: a.status || undefined };
      return { kind: "idle", label: "idle", title: a.status || undefined };
    case "blocked":
      return { kind: "waiting", label: "blocked", title: a.status || undefined };
    case "stopped":
      return { kind: "stopped", label: "stopped", title: a.status || undefined };
    case "error":
      return { kind: "error", label: "error", title: a.status || undefined };
    case "unknown":
    case "":
    case undefined:
      return { kind: "running", label: "running", title: a.status || undefined };
  }
  return { kind: "neutral", label: String(a.activity), title: a.status || undefined };
}
