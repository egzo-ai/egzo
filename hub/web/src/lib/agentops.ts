import { api } from "./api";
import { agentName, errorText, refreshProjects, toast } from "./app.svelte";
import { ask } from "./confirm.svelte";
import { followTask } from "./tasks";
import type { Task } from "./types";
import { closeTerm, termId, workspace } from "./workspace.svelte";

/** Start, stop or remove an agent, asking first when it cannot be undone. The hub answers at once with the task, which the agent
 * shows while it runs; returns it, or null when nothing was started. `keepOff` says why a removal cannot keep the agent's data
 * here, and `onEnd` is called when it has ended. */
export async function operate(project: string, agent: string, verb: "start" | "stop" | "rm", { keepOff = "", onEnd }: { keepOff?: string; onEnd?: (task: Task) => void } = {}): Promise<Task | null> {
  let keepData = false;
  if (verb === "rm") {
    const ok = await ask({
      title: `Remove ${agentName(project, agent)}?`,
      lines: ["Its container, home, worktrees and branches are deleted.", "A terminal open on it is closed.", "This cannot be undone."],
      confirm: "Remove",
      option: {
        label: "Keep data", off: keepOff, set: (on) => (keepData = on),
        lines: ["Its container is deleted.", "A terminal open on it is closed.", "Its home, worktrees and branches stay, for an agent of the same name."],
      },
    });
    if (!ok) return null;
  }
  let task: Task;
  try {
    task = await api.operate(project, agent, verb, keepData);
  } catch (e) {
    toast(errorText(e), "error");
    return null;
  }
  followTask(project, task, (ended) => {
    const id = termId(project, agent);
    if (verb === "rm" && ended.state === "done" && workspace.terms.some((t) => t.id === id)) closeTerm(id);
    onEnd?.(ended);
  });
  void refreshProjects();
  return task;
}
