// The workspace: the open terminals and how they are shown. It lives above the router, so a terminal survives every navigation;
// only closing one destroys it. The list of open terminals is kept in sessionStorage and reattached on a reload.
import type { ActorRef } from "./types";
import { agentName, projectName, toast } from "./app.svelte";
import { PHONE_QUERY, WIDE_QUERY } from "./breakpoints";
import type { TermState } from "./termsession";

export type Layout = 1 | 2 | 4;

export interface Term {
  id: string; // "project/agent id"
  project: string; // its id
  agent: string; // its id
  state: TermState;
  /** Who has it, once it is busy or taken. */
  holder?: ActorRef;
  message: string;
  unread: boolean;
  /** Bumped to make the pane connect again. */
  epoch: number;
  /** The next connection takes the terminal over. */
  takeover: boolean;
  /** When it was last shown, in the order of this page's use: the least recent is closed to make room. */
  used: number;
}

export const MAX_TERMS = 12;
const STORE_KEY = "egzo.terminals";

let uses = 0;

export const termId = (project: string, agent: string) => `${project}/${agent}`;

/** Which terminal sits in each pane: keep the ones already shown, then fill the rest with open terminals that are not. */
export function fillPanes(ids: string[], panes: string[], layout: Layout): string[] {
  const out: string[] = panes.filter((id) => ids.includes(id)).slice(0, layout);
  for (const id of ids) {
    if (out.length >= layout) break;
    if (!out.includes(id)) out.push(id);
  }
  return out;
}

// The agent's details are a column beside the page where there is room for one, and a drawer where there is not: open there by default.
const wideScreen = (): boolean =>
  typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(WIDE_QUERY).matches;
const phoneScreen = (): boolean =>
  typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(PHONE_QUERY).matches;

export const workspace = $state({
  terms: [] as Term[],
  /** The terminal in view, or null when a page is shown. */
  active: null as string | null,
  layout: 1 as Layout,
  panes: [] as string[],
  focusPane: 0,
  fullscreen: false,
  panel: wideScreen(),
  /** A phone: the top bar is the page's header, and the details icon lives there with the search. */
  phone: phoneScreen(),
  navOpen: false,
  /** The project the nav is dedicated to: the one of the terminal in view, else the one of the page. Null on hub pages. */
  scope: null as string | null,
});

// Narrowing the window takes the column away: the details must not turn into a drawer over the page by themselves. Opening it there is
// the header's icon, as it is on a phone.
if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
  window.matchMedia(WIDE_QUERY).addEventListener("change", (e) => {
    if (!e.matches) workspace.panel = false;
  });
  window.matchMedia(PHONE_QUERY).addEventListener("change", (e) => {
    workspace.phone = e.matches;
  });
}

/** The open terminals of the project in scope (all of them when none is). */
export function scopedTerms(project: string | null = workspace.scope): Term[] {
  return project === null ? workspace.terms : workspace.terms.filter((t) => t.project === project);
}

function persist(): void {
  try {
    sessionStorage.setItem(STORE_KEY, JSON.stringify(workspace.terms.map((t) => [t.project, t.agent])));
  } catch {
    /* storage may be unavailable */
  }
}

export function restore(): void {
  try {
    const saved = JSON.parse(sessionStorage.getItem(STORE_KEY) ?? "[]") as [string, string][];
    for (const [project, agent] of saved.slice(0, MAX_TERMS)) add(project, agent);
  } catch {
    /* nothing to restore */
  }
}

function add(project: string, agent: string): Term {
  const id = termId(project, agent);
  let term = workspace.terms.find((t) => t.id === id);
  if (!term) {
    term = { id, project, agent, state: "connecting", message: "", unread: false, epoch: 0, takeover: false, used: ++uses };
    workspace.terms.push(term);
    term = workspace.terms[workspace.terms.length - 1]!; // the reactive proxy
    persist();
  }
  return term;
}

export const termById = (id: string | null) => workspace.terms.find((t) => t.id === id);

/** Open a terminal (or bring the open one forward) and show it. When MAX_TERMS are open already, the one used least recently is
 * closed to make room: it is returned, so the caller can say so. */
export function openTerm(project: string, agent: string): Term | undefined {
  const id = termId(project, agent);
  let closed: Term | undefined;
  if (!workspace.terms.some((t) => t.id === id) && workspace.terms.length >= MAX_TERMS) {
    closed = workspace.terms.reduce((a, b) => (b.used < a.used ? b : a));
    closed = { ...closed };
    closeTerm(closed.id);
  }
  add(project, agent);
  showTerm(id);
  return closed;
}

/** Say which terminal openTerm closed to make room, if it closed one. */
export function roomMade(closed: Term | undefined): void {
  if (closed) toast(`Closed the terminal of ${agentName(closed.project, closed.agent)} (${projectName(closed.project)}), the least recently used: ${MAX_TERMS} stay open at most.`);
}

export function showTerm(id: string): void {
  if (!workspace.terms.some((t) => t.id === id)) return;
  workspace.active = id;
  workspace.navOpen = false;
  // panes only ever show terminals of one project
  const project = termById(id)!.project;
  workspace.panes = workspace.panes.filter((p) => termById(p)?.project === project);
  const at = workspace.panes.indexOf(id);
  if (at >= 0) {
    workspace.focusPane = at;
  } else {
    const panes = fillPanes(scopedTerms(project).map((t) => t.id), workspace.panes, workspace.layout);
    if (panes.length < workspace.layout) {
      panes.push(id);
    } else {
      panes[Math.min(workspace.focusPane, panes.length - 1)] = id;
    }
    workspace.panes = panes;
    workspace.focusPane = panes.indexOf(id);
  }
  const term = termById(id);
  if (term) {
    term.unread = false;
    term.used = ++uses;
  }
}

/** Show the page again; the terminals stay open and mounted. */
function leaveTerminal(): void {
  workspace.active = null;
  workspace.fullscreen = false;
  // the details are a drawer on a phone: it closes with the page it was opened on, while the column of a wide screen stays
  if (!wideScreen()) workspace.panel = false;
}

export function showPage(): void {
  leaveTerminal();
  // on a phone the pages are behind the drawer: a menu item closes it, so the page it opened is what you see
  workspace.navOpen = false;
}

/** Show the page and keep the phone drawer open, for a step within the top-level menu (a project back to Projects). */
export function showPageKeepNav(): void {
  leaveTerminal();
}

export function closeTerm(id: string): void {
  const index = workspace.terms.findIndex((t) => t.id === id);
  if (index < 0) return;
  workspace.terms.splice(index, 1);
  persist();
  const ids = scopedTerms().map((t) => t.id);
  workspace.panes = fillPanes(ids, workspace.panes.filter((p) => p !== id), workspace.layout);
  if (workspace.active === id) {
    const next = workspace.panes[Math.min(workspace.focusPane, workspace.panes.length - 1)] ?? ids[0] ?? null;
    workspace.active = next ?? null;
  }
  if (workspace.active === null) workspace.fullscreen = false;
  workspace.focusPane = Math.max(0, workspace.panes.indexOf(workspace.active ?? ""));
}

/** The terminal after (or before) the one in view, going through the page as one more stop. */
export function stepTerm(delta: 1 | -1): void {
  const stops: (string | null)[] = [null, ...scopedTerms().map((t) => t.id)];
  const i = stops.indexOf(workspace.active);
  const next = stops[(i + delta + stops.length) % stops.length] ?? null;
  if (next === null) showPage();
  else showTerm(next);
}

export function goTerm(n: number): void {
  const term = scopedTerms()[n - 1];
  if (term) showTerm(term.id);
}

export function setLayout(layout: Layout): void {
  workspace.layout = layout;
  const ids = scopedTerms().map((t) => t.id);
  if (workspace.active === null && ids.length) workspace.active = ids[0]!;
  workspace.panes = fillPanes(ids, workspace.panes, layout);
  workspace.focusPane = Math.max(0, workspace.panes.indexOf(workspace.active ?? ""));
}

export function cycleLayout(): void {
  setLayout(workspace.layout === 1 ? 2 : workspace.layout === 2 ? 4 : 1);
}

export function focusOtherPane(): void {
  if (workspace.panes.length < 2) return;
  workspace.focusPane = (workspace.focusPane + 1) % workspace.panes.length;
  workspace.active = workspace.panes[workspace.focusPane] ?? workspace.active;
  const term = termById(workspace.active);
  if (term) term.unread = false;
}

export function focusPane(index: number): void {
  const id = workspace.panes[index];
  if (!id) return;
  workspace.focusPane = index;
  workspace.active = id;
  const term = termById(id);
  if (term) term.unread = false;
}

/** What a pane tells the workspace. */
export function setTermState(id: string, state: TermState, info: { holder?: ActorRef; message?: string } = {}): void {
  const term = termById(id);
  if (!term) return;
  term.state = state;
  term.holder = info.holder;
  term.message = info.message ?? "";
}

export function noteOutput(id: string): void {
  const term = termById(id);
  if (!term) return;
  const shown = workspace.active !== null && workspace.panes.includes(id);
  if (!shown) term.unread = true;
}

/** Connect a terminal again; with takeover, ending the other person's. */
export function reconnect(id: string, takeover = false): void {
  const term = termById(id);
  if (!term) return;
  term.takeover = takeover;
  term.epoch++;
}

export function reset(): void {
  workspace.terms.splice(0);
  workspace.panes = [];
  workspace.active = null;
  workspace.layout = 1;
  workspace.focusPane = 0;
  workspace.fullscreen = false;
  workspace.panel = wideScreen();
}
