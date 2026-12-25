import { describe, expect, it } from "vitest";
import { agentStatus, tasksRunning } from "./agentstatus";

const agent = (over: object = {}) => ({ running: true, state: "running", activity: "idle", waiting: false, status: "reading the code", ...over });

describe("one agent status for every view", () => {
  it("shows the hub's task over the agent's own activity, never both", () => {
    expect(agentStatus(agent({ activity: "stopped", task: { verb: "start", state: "running", step: "create container" } }))).toEqual({
      kind: "starting", label: "starting", title: "create container",
    });
    expect(agentStatus(agent({ waiting: true, task: { verb: "spawn", state: "running" } }))).toMatchObject({ kind: "starting", label: "spawning" });
    expect(agentStatus(agent({ running: false, task: "stop" }))).toMatchObject({ kind: "starting", label: "stopping" });
    expect(agentStatus(agent({ task: "rm" }))).toMatchObject({ kind: "starting", label: "removing" });
  });

  it("keeps a failed task as the agent's error until it is dismissed", () => {
    expect(agentStatus(agent({ task: { verb: "start", state: "failed", error: "no room" } }))).toEqual({
      kind: "error", label: "start failed", title: "no room",
    });
    expect(agentStatus(agent({ task: { verb: "start", state: "interrupted" } }))).toMatchObject({ kind: "error", label: "interrupted" });
  });

  it("lets a finished task fall through to the agent's own state", () => {
    expect(agentStatus(agent({ task: { verb: "start", state: "done" } }))).toMatchObject({ kind: "idle", label: "idle" });
  });

  it("shows waiting and blocked as one waiting state, whatever the activity", () => {
    expect(agentStatus(agent({ activity: "working", waiting: true }))).toMatchObject({ kind: "waiting", label: "waiting for you" });
    expect(agentStatus(agent({ activity: "blocked" }))).toMatchObject({ kind: "waiting", label: "blocked" });
    expect(agentStatus(agent({ running: false, activity: "idle", waiting: true }))).toMatchObject({ kind: "waiting", label: "waiting for you" });
  });

  it("shows a stopped agent as stopped, before its old activity", () => {
    expect(agentStatus(agent({ running: false, activity: "working" }))).toMatchObject({ kind: "stopped", label: "stopped" });
    expect(agentStatus(agent({ running: undefined, state: "exited", activity: "" }))).toMatchObject({ kind: "stopped" });
  });

  it("maps a running agent's activity to its one status", () => {
    expect(agentStatus(agent({ activity: "working" }))).toMatchObject({ kind: "working", label: "working" });
    expect(agentStatus(agent({ activity: "stopped" }))).toMatchObject({ kind: "stopped", label: "stopped" });
    expect(agentStatus(agent({ activity: "error" }))).toMatchObject({ kind: "error", label: "error" });
    expect(agentStatus(agent({ activity: "idle" }))).toMatchObject({ kind: "idle", label: "idle" });
    const backgroundTasks = [{ type: "shell", text: "Run the Docker specs" }, { type: "subagent", text: "Review the parser" }];
    expect(agentStatus(agent({ backgroundTasks }))).toMatchObject({ kind: "idle-tasks", label: "idle" });
    expect(agentStatus(agent({ backgroundTasks: [] }))).toMatchObject({ kind: "idle", label: "idle" });
    expect(tasksRunning(backgroundTasks)).toEqual({ label: "2 tasks running", title: "shell: Run the Docker specs\nsubagent: Review the parser" });
    expect(tasksRunning(backgroundTasks.slice(0, 1))?.label).toBe("1 task running");
    expect([tasksRunning([]), tasksRunning(undefined)]).toEqual([null, null]);
    expect(agentStatus(agent({ activity: "preparing" }))).toMatchObject({ kind: "starting", label: "starting" });
    expect(agentStatus(agent({ activity: "starting" }))).toMatchObject({ kind: "starting", label: "starting" });
    // a running agent whose status cannot be read is just running: never "starting", which it is not known to be
    expect(agentStatus(agent({ activity: "unknown" }))).toMatchObject({ kind: "running", label: "running" });
    expect(agentStatus(agent({ activity: "" }))).toMatchObject({ kind: "running", label: "running" });
    expect(agentStatus(agent({ activity: "something-new" }))).toMatchObject({ kind: "neutral", label: "something-new" });
  });
});
