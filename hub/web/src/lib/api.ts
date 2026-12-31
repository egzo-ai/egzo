import type {
  JobDetail, JobView,
  AgentAnswer, AgentResources, AuditEntry, InboxItem, ChatMessage, FileView, Graph, HubAuditEntry, Invite, InvitePreview, Link, LinkCode, Listing, Members, Network, NewInvite, NewLinkCode, Profile, Project, ProjectList, PushDevice, Services, Session, SignInOptions, Task, Template, UserRow, WorkspaceRow,
  RemovedAgent,
} from "./types";

/** An error answer of the hub: {code, message} with a status. */
export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string) {
    super(message);
  }
}

let onUnauthorized: () => void = () => {};
/** The app registers what happens when the session has ended (any call answered 401). */
export function setUnauthorizedHandler(f: () => void): void {
  onUnauthorized = f;
}

async function request<T>(method: string, path: string, body?: unknown, prefix = "/api/v1"): Promise<T> {
  const init: RequestInit = { method, credentials: "same-origin", headers: { Accept: "application/json" } };
  if (method !== "GET") {
    (init.headers as Record<string, string>)["Content-Type"] = "application/json";
    init.body = JSON.stringify(body ?? {});
  }
  let response: Response;
  try {
    response = await fetch(prefix + path, init);
  } catch {
    throw new ApiError(0, "network", "The hub cannot be reached. Check your connection.");
  }
  if (response.status === 401 && prefix === "/api/v1") onUnauthorized();
  const text = await response.text();
  let data: unknown = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    /* not JSON: a proxy's page */
  }
  if (!response.ok) {
    const e = (data ?? {}) as { code?: string; message?: string };
    throw new ApiError(response.status, e.code ?? "error", e.message ?? `The hub answered ${response.status}.`);
  }
  return data as T;
}

const enc = encodeURIComponent;
const project = (id: string) => `/p/${enc(id)}`;
const agent = (id: string, a: string) => `${project(id)}/a/${enc(a)}`;

export const api = {
  session: () => request<Session>("GET", "/session"),
  logout: (endpoint?: string) => request<{ ok: true }>("POST", "/logout", endpoint ? { endpoint } : {}),
  signInOptions: () => request<SignInOptions>("GET", "/signin"),
  passwordLogin: (username: string, password: string) => request<{ ok: true }>("POST", "/login", { username, password }, "/auth"),
  /** Starts linking an account at the login provider; the answer is where to send the browser. */
  link: () => request<{ url: string }>("POST", "/me/link"),
  unlink: (identity: string) => request<{ ok: true }>("DELETE", `/me/identities/${enc(identity)}`),
  /** The VAPID public key for PushManager.subscribe, and how many browsers this user subscribed. */
  pushOptions: () => request<{ publicKey: string; subscriptions: number }>("GET", "/me/push"),
  /** Whether a browser endpoint belongs to this user (me), another user on this browser (other), or nobody (none). */
  pushStatus: (endpoint: string) => request<{ ownership: "me" | "other" | "none" }>("POST", "/me/push/status", { endpoint }),
  /** Opts this browser in for Web Push notifications. */
  subscribePush: (sub: { endpoint: string; keys: { p256dh: string; auth: string } }) => request<{ ok: true }>("POST", "/me/push", sub),
  /** Turns notifications off for this browser (or every browser when endpoint is empty). */
  unsubscribePush: (endpoint?: string) => request<{ ok: true }>("DELETE", "/me/push", { endpoint: endpoint ?? "" }),
  /** The signed-in user's subscribed devices; the endpoint (in a POST body, never the query) marks this browser's own. */
  pushDevices: (endpoint?: string) =>
    (endpoint
      ? request<{ devices: PushDevice[] }>("POST", "/me/push/devices", { endpoint })
      : request<{ devices: PushDevice[] }>("GET", "/me/push/devices")
    ).then((r) => r.devices),
  /** Removes one of the signed-in user's subscribed devices by id. */
  deletePushDevice: (id: string) => request<{ ok: true }>("DELETE", `/me/push/devices/${enc(id)}`),
  /** Sends a test notification to one of the signed-in user's devices. */
  testPushDevice: (id: string) => request<{ ok: true }>("POST", `/me/push/devices/${enc(id)}/test`),
  projects: () => request<ProjectList>("GET", "/projects"),
  /** What agents asked the user and is open, or what was resolved: across every project. */
  inbox: (archived = false) => request<{ items: InboxItem[] }>("GET", `/inbox${archived ? "?archived=1" : ""}`).then((r) => r.items),
  /** Answers one: a text and an outcome, or one of its choices. */
  answer: (id: string, message: string, body: { text?: string; outcome?: string; choice?: string }) =>
    request<{ ok: true }>("POST", `/inbox/${enc(id)}/${enc(message)}`, body),
  /** Takes an inbox message out of the inbox and into the archive, without answering the agent. */
  archiveInbox: (id: string, message: string) => request<{ ok: true }>("POST", `/inbox/${enc(id)}/${enc(message)}/archive`, {}),

  /** Every registration, whatever its state: operators. */
  links: () => request<{ links: Link[] }>("GET", "/links").then((r) => r.links),
  revokeLink: (id: string, message: string) => request<{ ok: true }>("POST", `/links/${enc(id)}/revoke`, { message }),
  forgetLink: (id: string) => request<{ ok: true }>("DELETE", `/links/${enc(id)}`),
  /** Makes a code that registers one project. The answer is the only time the code is seen. */
  createLinkCode: () => request<NewLinkCode>("POST", "/links/codes"),
  /** The codes that are still good, without their values: everyone's for an operator, one's own otherwise. */
  linkCodes: () => request<{ codes: LinkCode[] }>("GET", "/links/codes").then((r) => r.codes),
  /** The project a code registered, "" until then. A code that expired or was cancelled is a 404. */
  linkCodeProject: (id: string) => request<{ project: string }>("GET", `/links/codes/${enc(id)}`).then((r) => r.project),
  cancelLinkCode: (id: string) => request<{ ok: true }>("DELETE", `/links/codes/${enc(id)}`),

  profile: (id: string) => request<Profile>("GET", `/users/${enc(id)}`),
  users: () => request<{ users: UserRow[]; me: string }>("GET", "/users"),
  setOperator: (id: string, isOperator: boolean) => request<{ ok: true }>("PUT", `/users/${enc(id)}`, { isOperator }),
  setDisabled: (id: string, disabled: boolean) => request<{ ok: true }>("PUT", `/users/${enc(id)}`, { disabled }),
  setProjectQuota: (id: string, projectQuota: number) => request<{ ok: true }>("PUT", `/users/${enc(id)}`, { projectQuota }),
  removeIdentity: (user: string, identity: string) => request<{ ok: true }>("DELETE", `/users/${enc(user)}/identities/${enc(identity)}`),

  /** Every invite that is still good: operators. */
  invites: () => request<{ invites: Invite[] }>("GET", "/invites").then((r) => r.invites),
  /** An invite to the flags. The answer is the only time its link is seen: operators. */
  createInvite: (operator: boolean, projectQuota: number) => request<NewInvite>("POST", "/invites", { operator, projectQuota }),
  revokeInvite: (id: string) => request<{ ok: true }>("DELETE", `/invites/${enc(id)}`),
  // the code goes in a body: a code in an address ends up in the logs of whatever is in the way
  peekInvite: (code: string) => request<InvitePreview>("POST", "/invites/peek", { code }),
  acceptInvite: (code: string) => request<{ invite: Invite }>("POST", "/invites/accept", { code }).then((r) => r.invite),
  registerInvite: (code: string, username: string, password: string) => request<{ ok: true }>("POST", "/invites/register", { code, username, password }),
  /** Starts a sign-in at the login provider with a code; the answer is where to send the browser. */
  inviteSSO: (code: string) => request<{ url: string }>("POST", "/invites/sso", { code }),

  project: (id: string) => request<Project>("GET", project(id)),
  /** Answered at once: the hub runs the spawn as a task, and the agent is in the project from then on. */
  /** task is what the agent starts on: typed as its first prompt, or, unattended, sent to it as a request from the user.
   * git is the commit identity for a template that takes one (Template.gitIdentity). reuse takes up what a removed agent left under the name. */
  spawn: (id: string, template: string, agentName: string, task = "", unattended = false, richUI = false, git?: { name: string; email: string; coAuthor: boolean }, reuse = false) =>
    request<{ task: Task }>("POST", `${project(id)}/spawn`, {
      template, name: agentName, task, unattended, richUI,
      gitName: git?.name ?? "", gitEmail: git?.email ?? "", gitCoAuthor: git?.coAuthor ?? false, reuse,
    }).then((r) => r.task),
  /** The project's activity, or one agent's: the latest tasks, newest first. */
  tasks: (id: string, agentName = "") =>
    request<{ tasks: Task[] }>("GET", `${project(id)}/tasks${agentName ? "?agent=" + enc(agentName) : ""}`).then((r) => r.tasks),
  task: (id: string, task: string) => request<{ task: Task }>("GET", `${project(id)}/tasks/${enc(task)}`).then((r) => r.task),
  /** Takes an ended task off its agent. */
  dismissTask: (id: string, task: string) => request<{ ok: true }>("DELETE", `${project(id)}/tasks/${enc(task)}`),
  templates: (id: string) => request<{ templates: Template[] }>("GET", `${project(id)}/templates`).then((r) => r.templates),
  spec: (id: string) => request<{ text: string }>("GET", `${project(id)}/spec`).then((r) => r.text),
  members: (id: string) => request<Members>("GET", `${project(id)}/members`),
  setRole: (id: string, user: string, role: string) =>
    request<{ ok: true }>("POST", `${project(id)}/members`, { user, role }),
  projectInvites: (id: string) => request<{ invites: Invite[] }>("GET", `${project(id)}/invites`).then((r) => r.invites),
  createProjectInvite: (id: string, role: string) => request<NewInvite>("POST", `${project(id)}/invites`, { role }),
  /** The hub forgets the project; it keeps running on its machine. */
  unlinkProject: (id: string) => request<{ ok: true }>("POST", `${project(id)}/unlink`),
  audit: (id: string) => request<{ entries: AuditEntry[] }>("GET", `${project(id)}/audit`).then((r) => r.entries),
  hubAudit: (before?: number) => request<{ entries: HubAuditEntry[] }>("GET", `/audit${before ? `?before=${before}` : ""}`).then((r) => r.entries),
  services: (id: string) => request<Services>("GET", `${project(id)}/services`),
  /** Each agent's runtime, its memory and CPU limits, and while it runs what it uses, as the project's link reads them now. */
  resources: (id: string) => request<{ resources: AgentResources[] }>("GET", `${project(id)}/resources`).then((r) => r.resources),
  network: (id: string, agentName = "") =>
    request<Network>("GET", `${project(id)}/network${agentName ? "?agent=" + enc(agentName) : ""}`),

  agent: (id: string, a: string) => request<AgentAnswer>("GET", agent(id, a)),
  /** Answered at once: the hub runs it as a task, shown on the agent. keepData: a removal leaves the agent's data. */
  operate: (id: string, a: string, verb: "start" | "stop" | "rm", keepData = false) =>
    request<{ task: Task }>("POST", `${agent(id, a)}/${verb}`, keepData ? { keepData } : undefined).then((r) => r.task),
  /** What agents that are gone left, as the project's link reads it now. */
  removed: (id: string) => request<{ removed: RemovedAgent[] }>("GET", `${project(id)}/removed`).then((r) => r.removed),
  /** Deletes what a removed agent left. Answered at once, as a task. */
  prune: (id: string, name: string) => request<{ task: Task }>("DELETE", `${project(id)}/removed/${enc(name)}`).then((r) => r.task),
  /** A message a person sent the agent, which egzo's line in its chat announces: whoever may watch the chat. */
  chatMessage: (id: string, a: string, message: string) => request<ChatMessage>("GET", `${agent(id, a)}/messages/${enc(message)}`),
  /** The project as the Graph tab draws it: people, agents, message counts and hosts. */
  graph: (id: string) => request<Graph>("GET", `${project(id)}/graph`),
  /** The project's job requests, newest first: admins and owners only. */
  jobs: (id: string) => request<{ jobs: JobView[] }>("GET", `${project(id)}/jobs`).then((r) => r.jobs),
  /** One job with its bundle, descriptions, egress hosts and the requesting agent's recent requests. */
  job: (id: string, job: string) => request<{ job: JobDetail }>("GET", `${project(id)}/jobs/${enc(job)}`).then((r) => r.job),
  /** Approves a pending request, bound to the request hash the person saw. */
  approveJob: (id: string, job: string, requestHash: string) =>
    request<{ ok: true }>("POST", `${project(id)}/jobs/${enc(job)}/approve`, { request: requestHash }),
  /** Denies a pending request, with an optional denied_reason that goes back to the agent. */
  denyJob: (id: string, job: string, requestHash: string, deniedReason = "") =>
    request<{ ok: true }>("POST", `${project(id)}/jobs/${enc(job)}/deny`, { request: requestHash, denied_reason: deniedReason }),
  /** Stops a running job, bound to the request hash it was approved with. */
  killJob: (id: string, job: string, requestHash: string) =>
    request<{ ok: true }>("POST", `${project(id)}/jobs/${enc(job)}/kill`, { request: requestHash }),
  /** What an agent sent and was sent, newest first: its activity. */
  agentMessages: (id: string, a: string) => request<{ messages: ChatMessage[] }>("GET", `${agent(id, a)}/messages`).then((r) => r.messages),
  logs: (id: string, a: string) => request<{ text: string }>("GET", `${agent(id, a)}/logs`).then((r) => r.text),

  /** The project's workspace volumes: directories, and git workspaces with the worktrees their agents left. */
  workspaces: (id: string) => request<{ workspaces: WorkspaceRow[] }>("GET", `${project(id)}/workspaces`).then((r) => r.workspaces),
  /** A directory of a workspace, or of an instance's worktree: dir is "" for the root, else ends with a slash. */
  listing: (id: string, workspace: string, instance: string, dir: string) => request<Listing>("GET", filesPath(id, workspace, instance, dir)),
  /** The start of a file as text, if its bytes are text. */
  view: (id: string, workspace: string, instance: string, path: string) => request<FileView>("GET", filesPath(id, workspace, instance, path) + "?view"),
};

/** The address of a path in a workspace: a directory's listing when it ends with a slash, a file's download otherwise. */
export function filesURL(id: string, workspace: string, instance: string, path: string): string {
  return "/api/v1" + filesPath(id, workspace, instance, path);
}

function filesPath(id: string, workspace: string, instance: string, path: string): string {
  const where = instance ? `${project(id)}/worktrees/${enc(workspace)}/${enc(instance)}/` : `${project(id)}/files/${enc(workspace)}/`;
  return where + path.split("/").map(enc).join("/");
}

/** The websocket address of an agent's terminal. */
/** The Rich UI chat of an agent spawned with it: AHP's JSON-RPC, one message per text frame. */
export function chatURL(id: string, a: string): string {
  const scheme = location.protocol === "https:" ? "wss://" : "ws://";
  return `${scheme}${location.host}/api/v1${agent(id, a)}/chat`;
}

export function terminalURL(id: string, a: string, takeover: boolean): string {
  const scheme = location.protocol === "https:" ? "wss://" : "ws://";
  return `${scheme}${location.host}/api/v1${agent(id, a)}/terminal${takeover ? "?takeover=1" : ""}`;
}
