// A small router over the History API. The hub serves index.html for every address, so these paths survive a reload.

export type ProjectTab = "agents" | "jobs" | "graph" | "files" | "network" | "services" | "spec" | "audit" | "members" | "advanced";
export const projectTabs: ProjectTab[] = ["agents", "jobs", "graph", "files", "network", "services", "spec", "audit", "members", "advanced"];

export type AgentTab = "overview" | "activity" | "chat" | "network" | "logs";

export type SettingsTab = "links" | "invites" | "users" | "audit";
export const settingsTabs: SettingsTab[] = ["links", "invites", "users", "audit"];

export type Route =
  | { name: "home" }
  | { name: "login" }
  | { name: "invite" }
  /** Set up a first project: its files, and its link code. */
  | { name: "new" }
  | { name: "settings"; tab: SettingsTab }
  | { name: "inbox"; archived: boolean }
  | { name: "user"; user: string }
  | { name: "account" }
  | { name: "project"; project: string; tab: ProjectTab; template?: string }
  | { name: "job"; project: string; job: string }
  /** The form that spawns an agent, of the template it names if any. */
  | { name: "spawn"; project: string; template?: string }
  | { name: "agent"; project: string; agent: string; tab: AgentTab }
  | { name: "notfound" };

const dec = (s: string) => {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
};

export function parse(pathname: string): Route {
  const parts = pathname.split("/").filter(Boolean).map(dec);
  if (parts.length === 0) return { name: "home" };
  if (parts[0] === "login" && parts.length === 1) return { name: "login" };
  if (parts[0] === "invite" && parts.length === 1) return { name: "invite" };
  if (parts[0] === "new" && parts.length === 1) return { name: "new" };
  if (parts[0] === "u" && parts.length === 2 && parts[1]) return { name: "user", user: parts[1] };
  // your own profile, by an address that does not need your id: the provider and the notifications send you back here
  if (parts[0] === "settings" && parts.length === 2 && parts[1] === "account") return { name: "account" };
  if (parts[0] === "inbox" && parts.length === 1) return { name: "inbox", archived: false };
  if (parts[0] === "inbox" && parts.length === 2 && parts[1] === "archive") return { name: "inbox", archived: true };
  // /settings alone lands on the first tab
  if (parts[0] === "settings" && parts.length === 1) return { name: "settings", tab: "links" };
  if (parts[0] === "settings" && parts.length === 2 && (settingsTabs as string[]).includes(parts[1]!)) return { name: "settings", tab: parts[1] as SettingsTab };
  if (parts[0] === "p" && parts[1]) {
    const [, project, ...rest] = parts as [string, string, ...string[]];
    // the templates had a page of their own: the Agents page has them now, with their agents;
    // the project's Activity page is gone: what the hub did is on each agent, and in the Audit log
    if (rest.length === 0 || (rest.length === 1 && (rest[0] === "templates" || rest[0] === "activity"))) return { name: "project", project, tab: "agents" };
    if (rest.length === 1 && (projectTabs as string[]).includes(rest[0]!) && rest[0] !== "agents") {
      return { name: "project", project, tab: rest[0] as ProjectTab };
    }
    // the Jobs tab was Approvals: its old addresses still open it, and its jobs
    if (rest.length === 1 && rest[0] === "approvals") return { name: "project", project, tab: "jobs" };
    if (rest.length === 2 && (rest[0] === "jobs" || rest[0] === "approvals") && rest[1]) return { name: "job", project, job: rest[1] };
    if (rest.length === 1 && rest[0] === "spawn") return { name: "spawn", project };
    if (rest.length === 3 && rest[0] === "t" && rest[1] && rest[2] === "spawn") return { name: "spawn", project, template: rest[1] };
    // a template's page is part of the Agents tab
    if (rest.length === 2 && rest[0] === "t" && rest[1]) return { name: "project", project, tab: "agents", template: rest[1] };
    if (rest[0] === "a" && rest[1]) {
      if (rest.length === 2) return { name: "agent", project, agent: rest[1], tab: "overview" };
      if (rest.length === 3 && (rest[2] === "logs" || rest[2] === "network" || rest[2] === "activity" || rest[2] === "chat")) return { name: "agent", project, agent: rest[1], tab: rest[2] };
    }
  }
  return { name: "notfound" };
}

const enc = encodeURIComponent;
export const href = {
  home: () => "/",
  newProject: () => "/new",
  /** The inbox, or its archive, filtered to a project's messages, or to one agent's of a project. */
  inbox: (archived = false, filter: { project?: string; agent?: string } = {}) => {
    const query = new URLSearchParams(Object.entries(filter).filter(([, v]) => v) as [string, string][]).toString();
    return (archived ? "/inbox/archive" : "/inbox") + (query ? "?" + query : "");
  },
  settings: (tab: SettingsTab = "links") => `/settings/${tab}`,
  links: () => "/settings/links",
  invites: () => "/settings/invites",
  users: () => "/settings/users",
  /** Your own profile, where you also change how you sign in and your notifications: it opens /u/{your id}. */
  account: () => "/settings/account",
  /** A person's profile, by their id. */
  user: (id: string) => `/u/${enc(id)}`,
  project: (project: string, tab: ProjectTab = "agents") => `/p/${enc(project)}${tab === "agents" ? "" : "/" + tab}`,
  /** A template of a project: what it gives an agent, and the agents made from it. */
  template: (project: string, template: string) => `/p/${enc(project)}/t/${enc(template)}`,
  /** The spawn form, with the template chosen if one is given. */
  spawn: (project: string, template?: string) => (template ? `/p/${enc(project)}/t/${enc(template)}/spawn` : `/p/${enc(project)}/spawn`),
  job: (project: string, job: string) => `/p/${enc(project)}/jobs/${enc(job)}`,
  // an agent's link opens its chat, wherever it is: the chat says so when the agent has none
  agent: (project: string, agent: string, tab: AgentTab = "chat") =>
    `/p/${enc(project)}/a/${enc(agent)}${tab === "overview" ? "" : "/" + tab}`,
};

export const nav = $state({ path: "/", route: { name: "home" } as Route, previous: "/" });

/** The address a route is known by, for the ones that have shorter or older ones. */
export function canonical(route: Route, pathname = ""): string | null {
  if (route.name === "settings") return href.settings(route.tab);
  if (route.name === "project" && /\/(activity|templates)\/?$/.test(pathname)) return href.project(route.project);
  if (route.name === "project" && /\/approvals\/?$/.test(pathname)) return href.project(route.project, "jobs");
  if (route.name === "job" && /\/approvals\//.test(pathname)) return href.job(route.project, route.job);
  return null;
}

function sync() {
  const route = parse(location.pathname);
  const canon = canonical(route, location.pathname);
  if (canon && location.pathname !== canon) history.replaceState(null, "", canon + location.search);
  nav.path = location.pathname + location.search;
  nav.route = route;
}

/** Go to an address of the app. */
export function navigate(to: string, replace = false): void {
  if (to === nav.path) return;
  nav.previous = nav.path;
  if (replace) history.replaceState(null, "", to);
  else history.pushState(null, "", to);
  sync();
  window.dispatchEvent(new CustomEvent("egzo:navigate"));
}

/** Start following the address bar, and turn clicks on in-app links into navigation. */
export function startRouter(): void {
  sync();
  window.addEventListener("popstate", () => {
    nav.previous = nav.path;
    sync();
    window.dispatchEvent(new CustomEvent("egzo:navigate"));
  });
  document.addEventListener("click", (event) => {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    // read as attributes: a link in an SVG has objects for its properties
    const link = (event.target as Element | null)?.closest?.("a[href]") as HTMLAnchorElement | SVGAElement | null;
    if (!link || link.getAttribute("target") || link.hasAttribute("download") || link.dataset.external !== undefined) return;
    const url = new URL(link.getAttribute("href")!, location.href);
    if (url.origin !== location.origin) return;
    event.preventDefault();
    navigate(url.pathname + url.search);
  });
}
