// What removed agents left in a project (docs/hub.md, "Removed agents"), and its deletion.
import { api } from "./api";
import { errorText, toast } from "./app.svelte";
import { ask, type ConfirmLine } from "./confirm.svelte";
import { ago } from "./format";
import { memoryAmount } from "./resources";
import { followTask } from "./tasks";
import type { ActorRef, LeftItem, RemovedAgent } from "./types";

/** One thing an agent left, in few words: "home", "worktree repo", "branch repo", "disk 1.2GiB". */
export function itemName(item: LeftItem): string {
  const text = item.workspace ? `${item.kind} ${item.workspace}` : item.kind;
  return item.kind === "disk" && item.bytes !== undefined ? `${text} ${memoryAmount(item.bytes)}` : text;
}

/** Git could not say how much of a branch was pushed. */
const unknown = (item: LeftItem) => item.kind === "branch" && item.unpushed === undefined;

/** The same with what was not pushed: "branch repo, 2 unpushed". */
export function itemText(item: LeftItem): string {
  if (unknown(item)) return `${itemName(item)}, unpushed unknown`;
  return item.unpushed ? `${itemName(item)}, ${item.unpushed} unpushed` : itemName(item);
}

/** What its text leaves out, for a tooltip: the volume, the file or the branch, and the age of a branch's last commit. */
export function itemTitle(item: LeftItem): string {
  return item.committed ? `${item.name}, last commit ${ago(item.committed)}` : item.name;
}

/** The commits of its branches that were not pushed, which a deletion loses for good: "2", "unknown", "2 + unknown", or nothing. */
export function unpushed(left: RemovedAgent): string {
  const known = left.items.reduce((sum, item) => sum + (item.unpushed ?? 0), 0);
  return [known || "", left.items.some(unknown) ? "unknown" : ""].filter(Boolean).join(" + ");
}

/** The person who made the agent, when it was not `me`. */
export function otherOwner(left: RemovedAgent, me: string | undefined): ActorRef | undefined {
  return left.creator?.kind === "user" && left.creator.id !== me ? left.creator : undefined;
}

/** What deleting it all means, a line each. */
export function deletionLines(all: RemovedAgent[], me: string | undefined): ConfirmLine[] {
  const lines = all.map((left) => {
    const owner = otherOwner(left, me);
    const items = left.items.map(itemText).join(", ");
    return owner ? [`${left.name} (made by `, owner, `): ${items}`] : `${left.name}: ${items}`;
  });
  return [...lines, "This cannot be undone."];
}

/** Asks, then deletes what these agents left. `changed` is called once the deletions are asked for, and as each ends. */
export async function deleteData(project: string, all: RemovedAgent[], me: string | undefined, changed: () => void): Promise<void> {
  const title = all.length === 1 ? `Delete the data of ${all[0]!.name}?` : `Delete the data of ${all.length} agents?`;
  if (!(await ask({ title, lines: deletionLines(all, me), confirm: "Delete" }))) return;
  for (const left of all) {
    try {
      followTask(project, await api.prune(project, left.name), changed);
    } catch (e) {
      toast(errorText(e), "error");
    }
  }
  changed();
}
