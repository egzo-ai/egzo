// Unsent chat drafts, kept only in this page's memory for the life of the tab. They are never sent to the hub, synced to other tabs or
// written to browser storage; a beforeunload guard is registered only while a non-blank draft exists and asks before a full-page
// navigation loses it.
const drafts = new Map<string, string>();
let guarded = false;

const keyOf = (project: string, agent: string) => `${project}\u0000${agent}`;

function guard(e: BeforeUnloadEvent): void {
  if (!hasDraft()) return;
  e.preventDefault();
  e.returnValue = "You have an unsent message.";
}

function syncGuard(): void {
  if (typeof window === "undefined") return;
  const want = hasDraft();
  if (want && !guarded) {
    window.addEventListener("beforeunload", guard);
    guarded = true;
  } else if (!want && guarded) {
    window.removeEventListener("beforeunload", guard);
    guarded = false;
  }
}

export function getDraft(project: string, agent: string): string {
  return drafts.get(keyOf(project, agent)) ?? "";
}

export function setDraft(project: string, agent: string, text: string): void {
  const key = keyOf(project, agent);
  if (text === "") drafts.delete(key);
  else drafts.set(key, text);
  syncGuard();
}

export function clearDraft(project: string, agent: string): void {
  drafts.delete(keyOf(project, agent));
  syncGuard();
}

export function clearDrafts(): void {
  drafts.clear();
  syncGuard();
}

/** Whether there is any unsent, non-blank draft open in this tab. */
export function hasDraft(): boolean {
  for (const text of drafts.values()) if (text.trim() !== "") return true;
  return false;
}
