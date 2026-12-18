// What the whole app shares: who is signed in, the projects the sidebar and the home page list, the toasts, and the preferences.
import { ApiError, api, setUnauthorizedHandler } from "./api";
import { clearDrafts } from "./drafts";
import { currentPushSubscription, pushSupported } from "./pwa";
import { agentView } from "./agentview.svelte";
import { navigate, nav } from "./router.svelte";
import type { Identity, ProjectBrief, ProjectList, User } from "./types";

export const app = $state({
  ready: false,
  user: null as User | null,
  /** How the signed-in user signs in: their accounts at login providers, a password, and what single sign-on is called. */
  account: { identities: [] as Identity[], hasPassword: false, sso: "", issuer: "", hub: "", canLink: false, connectedProjects: 0, version: "" },
  projects: [] as ProjectBrief[],
  projectsLoaded: false,
  /** How many requests and questions wait in the user's inbox: the Sidebar's badge. */
  inboxOpen: 0,
  offline: false,
  theme: "system" as "system" | "dark" | "light",
  singleKeys: true,
  renderer: "auto" as "auto" | "dom",
  keyref: false,
  palette: false,
});

/** A toast: "busy" while something it follows runs (it stays), "ok" goes away by itself, "error" stays until it is closed. */
export interface Toast {
  id: number;
  text: string;
  tone: "ok" | "error" | "busy";
  /** Where the toast leads: the agent a task was for. */
  link?: string;
}

export const toasts = $state<Toast[]>([]);
let toastId = 0;

export function toast(text: string, tone: Toast["tone"] = "ok", link?: string): number {
  const id = ++toastId;
  toasts.push({ id, text, tone, link });
  if (tone === "ok") setTimeout(() => dismissToast(id), 5000);
  return id;
}

/** Changes what a toast says, as a task it follows goes on; one that is gone is shown again. */
export function updateToast(id: number, text: string, tone: Toast["tone"], link?: string): number {
  const t = toasts.find((x) => x.id === id);
  if (!t) return toast(text, tone, link);
  const settles = t.tone !== "ok" && tone === "ok";
  Object.assign(t, { text, tone, link });
  if (settles) setTimeout(() => dismissToast(id), 5000);
  return id;
}

export function dismissToast(id: number): void {
  const i = toasts.findIndex((t) => t.id === id);
  if (i >= 0) toasts.splice(i, 1);
}

export function errorText(e: unknown): string {
  return e instanceof ApiError ? e.message : e instanceof Error ? e.message : String(e);
}

/** The name of a project, for what holds only its id. */
export const projectName = (id: string) => app.projects.find((p) => p.id === id)?.name ?? id;

/** The name of an agent, for what holds only its id: the project's agents, or the page that shows it (a removed agent keeps its page). */
export const agentName = (project: string, id: string) =>
  app.projects.find((p) => p.id === project)?.agents.find((a) => a.id === id)?.name ??
  (agentView.project === project && agentView.agent === id ? agentView.data?.agent.name : undefined) ?? id;

function applyProjects(list: ProjectList): void {
  app.projects = list.projects;
  app.projectsLoaded = true;
}

let polling = 0;

export async function refreshProjects(): Promise<void> {
  if (!app.user) return;
  try {
    applyProjects(await api.projects());
    app.offline = false;
  } catch (e) {
    if (e instanceof ApiError && e.status === 0) app.offline = true;
  }
}

export async function refreshSession(): Promise<void> {
  const s = await api.session();
  const before = app.user?.id;
  app.user = s.user;
  // another tab signed out and another person in on the same cookies: the drafts in this page belong to the previous user
  if (before !== undefined && before !== s.user?.id) clearDrafts();
  app.inboxOpen = s.inboxOpen;
  app.account = { identities: s.identities, hasPassword: s.hasPassword, sso: s.sso, issuer: s.issuer, hub: s.hub, canLink: s.canLink, connectedProjects: s.connectedProjects, version: s.version };
}

function applyTheme(): void {
  const root = document.documentElement;
  if (app.theme === "system") root.removeAttribute("data-theme");
  else root.dataset.theme = app.theme;
}

export function setTheme(theme: "system" | "dark" | "light"): void {
  app.theme = theme;
  applyTheme();
  try {
    localStorage.setItem("egzo.theme", theme);
  } catch {
    /* ignore */
  }
}

export function toggleTheme(): void {
  const dark = app.theme === "system" ? matchMedia("(prefers-color-scheme: dark)").matches : app.theme === "dark";
  setTheme(dark ? "light" : "dark");
}

export function setSingleKeys(on: boolean): void {
  app.singleKeys = on;
  try {
    localStorage.setItem("egzo.singlekeys", on ? "1" : "0");
  } catch {
    /* ignore */
  }
}

/** The terminal renderer: "auto" is WebGL where the browser has it, "dom" never uses it. */
export function setRenderer(r: "auto" | "dom"): void {
  app.renderer = r;
  try {
    localStorage.setItem("egzo.renderer", r);
  } catch {
    /* ignore */
  }
}

/** Where the login sends the browser back to. */
export function toLogin(): void {
  // an invite is for somebody who is not signed in yet
  if (nav.route.name === "login" || nav.route.name === "invite") return;

  navigate("/login?next=" + encodeURIComponent(nav.path), true);
}

/** The links of the hub are theirs to see who may connect a project at all, even with no room left. */
export const seesLinks = (): boolean => !!app.user && (app.user.isOperator || app.user.projectQuota > 0);

/** Load the session, start following the projects, and send an anonymous visitor to the sign-in screen. */
export async function boot(): Promise<void> {
  try {
    const t = localStorage.getItem("egzo.theme");
    if (t === "dark" || t === "light") app.theme = t;
    app.singleKeys = localStorage.getItem("egzo.singlekeys") !== "0";
    if (localStorage.getItem("egzo.renderer") === "dom") app.renderer = "dom";
  } catch {
    /* ignore */
  }
  applyTheme();
  setUnauthorizedHandler(() => {
    app.user = null;
    clearDrafts();
    toLogin();
  });
  try {
    await refreshSession();
    await refreshProjects();
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 401)) app.offline = true;
  }
  app.ready = true;
  if (!app.user) toLogin();
  else void syncPushSubscription();
  if (!polling) {
    polling = window.setInterval(() => {
      if (document.hidden || !app.user) return;
      void refreshProjects();
      void refreshSession().catch(() => {});
    }, 3000);
  }
}

/** If this browser's push subscription is unknown to the hub (a device was removed or pruned for this user), unsubscribe it
 * locally. A subscription belonging to another user on this browser is left alone. Runs after ready, never blocking it. */
async function syncPushSubscription(): Promise<void> {
  if (!pushSupported()) return;
  try {
    const sub = await currentPushSubscription();
    if (!sub) return;
    const { ownership } = await api.pushStatus(sub.endpoint);
    if (ownership === "none") await sub.unsubscribe();
  } catch {
    /* notifications are optional; the rest of the hub works without them */
  }
}

export async function signedIn(): Promise<void> {
  await refreshSession();
  await refreshProjects();
}

export async function signOut(): Promise<void> {
  let endpoint: string | undefined;
  try {
    if (pushSupported()) {
      const sub = await currentPushSubscription();
      if (sub) {
        endpoint = sub.endpoint;
        await sub.unsubscribe();
      }
    }
  } catch {
    /* a browser that will not release the subscription must still sign out */
  }
  try {
    await api.logout(endpoint);
  } finally {
    app.user = null;
    app.projects = [];
    app.projectsLoaded = false;
    clearDrafts();
    navigate("/login", true);
  }
}
