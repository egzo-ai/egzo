// Unsent chat drafts, kept only in this page's memory for the life of the tab. They are never sent to the hub, synced to other tabs or
// written to browser storage; the beforeunload guard asks before a full-page navigation loses anything unsent.
const drafts = new Map<string, string>();

const keyOf = (project: string, agent: string) => `${project}\u0000${agent}`;

export function getDraft(project: string, agent: string): string {
  return drafts.get(keyOf(project, agent)) ?? "";
}

export function setDraft(project: string, agent: string, text: string): void {
  const key = keyOf(project, agent);
  if (text === "") drafts.delete(key);
  else drafts.set(key, text);
}

export function clearDraft(project: string, agent: string): void {
  drafts.delete(keyOf(project, agent));
}

export function clearDrafts(): void {
  drafts.clear();
}

/** Whether there is any unsent, non-blank draft open in this tab. */
export function hasDraft(): boolean {
  for (const text of drafts.values()) if (text.trim() !== "") return true;
  return false;
}
