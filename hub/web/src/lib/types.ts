/** Who did something: a person by id (its name is read when the page asks, so a rename follows), an agent of the project by id (with its
 * name, and whether the project no longer has it: its page keeps its history; a spawn that has not made it yet has no id), the CLI,
 * the hub, or a user the hub no longer has. Shown by components/Actor.svelte everywhere, so a person and an agent are never taken for each other. */
export type ActorRef =
  | { kind: "user"; id: string; name: string }
  | { kind: "agent"; id?: string; name: string; removed?: boolean }
  | { kind: "cli" }
  | { kind: "hub" }
  | { kind: "unknown"; id?: string; name?: string };

// The shapes of the hub's JSON API (hub/internal/web/api.go; docs/api.md). Times are RFC 3339 strings.

/** A role that can be granted. */
export type Role = "viewer" | "user" | "admin" | "owner";
/** What a person holds on a project they are shown: a role, or "overseer" for an operator with none. */
export type Held = Role | "overseer";

/** A person: the username the hub chose, then what their login provider says (display only, from their latest sign-in). */
export interface User {
  id: string;
  username: string;
  name: string;
  email: string;
  emailVerified: boolean;
  /** An https address the browser fetches, or "". */
  picture: string;
  isOperator: boolean;
  disabled: boolean;
  /** How many projects they may connect to the hub; an operator is not held to it. */
  projectQuota: number;
}

/** One account at a login provider. `current` is false for an account of a former provider: it cannot sign in. */
export interface Identity {
  id: string;
  issuer: string;
  email: string;
  name: string;
  current: boolean;
  lastLoginAt: string;
}

/** The ways in the sign-in page offers. */
export interface SignInOptions {
  local: boolean;
  /** What the single sign-on button says; "" without single sign-on. */
  sso: string;
}

export interface Session {
  user: User;
  identities: Identity[];
  /** Signs in with a password (the starter account, while local login is on). */
  hasPassword: boolean;
  /** What single sign-on is called; "" without it. */
  sso: string;
  issuer: string;
  /** The address projects name in `hub:`. */
  hub: string;
  /** They may make a link code now: an operator, or somebody with room in their quota. */
  canLink: boolean;
  connectedProjects: number;
  /** The hub's build version: the release tag, or "dev". Only signed-in people are told it. */
  version: string;
  /** How many items wait for the user's attention in their inbox. */
  inboxOpen: number;
}

/** An inbox message to the user: a request or question an agent sent them, an agent's reply or update on their own request, or a
 * chat/job card; in the archive, with how it was resolved or when it was archived. */
export interface InboxItem {
  id: string;
  project: string;
  projectName: string;
  /** The agent's id, and its name. */
  agent: string;
  agentName: string;
  activity?: string;
  status?: string;
  /** chat: the agent waits on the user in its chat (it is blocked) since time; job: a job request waits for an admin's or owner's
   * decision, with its Job; reply and update: an agent's resolution or progress note on the user's own request. chat and job have
   * no archive entry. */
  kind: "request" | "question" | "reply" | "update" | "chat" | "job";
  subject: string;
  text: string;
  choices?: string[];
  time: string;
  /** The subject of the user's own request it is part of. */
  re?: string;
  resolved?: string;
  outcome?: string;
  answer?: string;
  answeredBy?: ActorRef;
  /** When a person archived it: a reply or update, or a request/question archived without answering the agent. */
  archived?: string;
  /** The job request a kind "job" card waits on. */
  job?: JobView;
}

/** The effective limits of a job container (#363, #367), including the default process count: CPU and memory when the template
 * sets them, and pids (4096 when the template sets none). */
export interface JobResources {
  cpus?: number;
  memory?: string;
  pids?: number;
}

/** A job request an agent made for a person to approve (#367, #463), as the hub's lists show it: names, command, hash and
 * reason; the bundle and output are on JobDetail only. */
export interface JobView {
  id: string;
  project?: string;
  projectName?: string;
  /** The id of the agent that asked, and its name. */
  agent: string;
  agentName: string;
  template: string;
  image: string;
  digest?: string;
  /** The repository at the digest: repo@sha256:... */
  reference?: string;
  /** The sha256 of the request the approval covers. */
  request?: string;
  egress: string;
  timeout?: string;
  runtime?: string;
  /** The job's effective resource limits, including the default pids when the template sets none. */
  resources?: JobResources;
  command: string[];
  files: string[];
  secrets?: string[];
  services?: string[];
  state: "pending" | "approving" | "approved" | "running" | "done" | "denied" | "cancelled" | "killed" | string;
  /** Non-denial end reason: a killed run's timeout/killer, or why a done job did not run. */
  reason?: string;
  /** The approver's or egzo's reason when the request was denied. */
  deniedReason?: string;
  /** The agent's description of what the job does and why (#463). */
  description?: string;
  /** Who approved, denied or cancelled it: user:<id> (or egzo/agent:<name>), and their name. */
  actor?: string;
  actorName?: string;
  decidedAt?: string;
  /** Who or what stopped a killed run: `timeout` or user:<id>, their name when they are a person, and when. */
  killedBy?: string;
  killedByName?: string;
  killedAt?: string;
  exit?: number;
  outputHash?: string;
  created: string;
  updated: string;
  activity?: string;
  status?: string;
  canDecide?: boolean;
  canKill?: boolean;
}

/** One job with what its approval view and audit page show: the bundle kept for the record, the descriptions and hosts from
 * the project's spec, the requesting agent's recent requests, and the clipped output kept for admins and owners. */
export interface JobDetail extends JobView {
  /** path -> contents, kept for every request once verified against the request hash. */
  bundle?: Record<string, string>;
  specError?: string;
  secretDescriptions: Record<string, string>;
  serviceDescriptions: Record<string, string>;
  /** Every host the job's egress profile reaches: its allow list, SSH servers and services' hosts, deduped. */
  allowedHosts: string[];
  /** For each service of the egress profile, the hosts it grants (each is also in allowedHosts). */
  serviceHosts: Record<string, string[]>;
  /** The ssh servers of the egress profile a job may run ssh to, by the name it types and the account@host it reaches. */
  sshServers: SSHServerView[];
  /** The clipped output kept for admins and owners: stdout, stderr, and both in engine order. A job can print a secret into it. */
  stdout?: string;
  stderr?: string;
  output?: string;
  /** A stream was cut past its limit; the hub keeps the hash of all the output. */
  outputClipped?: boolean;
  recentJobs: JobView[];
}

/** One ssh server of a job's egress profile as the approval view shows it. */
export interface SSHServerView {
  name: string;
  user: string;
  host: string;
  port?: number;
}

/** What the project list and graph know of the hub's open task on an agent: running, or a failure not dismissed. */
export interface TaskBrief {
  verb: TaskVerb;
  state: Task["state"];
  step?: string;
  error?: string;
}

/** One agent, as the project list and the sidebar know it (from what its link pushed). */
export interface AgentBrief {
  id: string;
  name: string;
  template: string;
  running: boolean;
  activity: string;
  status: string;
  waiting: boolean;
  backgroundTasks?: BackgroundTask[];
  /** The hub's open task on it, running or a failure not dismissed. */
  task?: TaskBrief;
}

/** Work an idle agent left running, as its harness reports it. */
export interface BackgroundTask {
  /** What the harness calls it: shell, subagent, monitor. */
  type: string;
  /** Its description, or its command. */
  text: string;
}

/** How far the agents' activity can be trusted: the status the control sidecar logs, followed by the hub. */
export interface Feed {
  state: "live" | "connecting" | "stale" | "unavailable";
  message?: string;
}

export interface ProjectBrief {
  id: string;
  name: string;
  host: string;
  role: Held;
  /** Nobody who can sign in owns it. Told to operators only. */
  ownerless?: boolean;
  /** When its link went away; null while it is connected. */
  offlineSince: string | null;
  /** The egzo the project said it runs, at its latest connection. */
  release: string;
  /** Why its latest connection was refused, while that lasts. */
  refused?: Refusal;
  feed: Feed;
  up: boolean;
  templates: string[];
  agents: AgentBrief[];
  /** Hosts the proxy refused its agents (those the user sees the network of) in the last hour, not reached since. */
  denied: number;
}

/** A connection refused at the handshake: the hub, or the project's link (`by`), does not support the other's protocol. A refused project
 * dials again once a minute, and this lasts until one of its connections is held. */
export interface Refusal {
  reason: string;
  by: "hub" | "link";
  /** The link's protocol version. */
  protocol: number;
  at: string;
}

export interface ProjectList {
  projects: ProjectBrief[];
}

export interface Agent {
  /** What every link and reference of it is; its name is for people, and another agent may have it after it is removed. */
  id: string;
  name: string;
  template: string;
  state: string;
  running: boolean;
  activity: string;
  status: string;
  waiting: boolean;
  backgroundTasks?: BackgroundTask[];
  stale: boolean;
  creator: ActorRef;
  createdAt: string;
  canOperate: boolean;
  /** Who holds its terminal, null when nobody. */
  holder: ActorRef | null;
  /** When the project removed it: its page shows its history. */
  removedAt?: string;
  /** Hosts the proxy refused the agent in the last hour, and that it has not reached since. */
  denied: number;
  /** The ports it has open: a preview to open, or an address on the project's machine. */
  previews: Preview[];
  /** Spawned with the Rich UI: its chat opens on the Chat tab. */
  richUI?: boolean;
  /** The commit identity fixed at spawn, for the agent or only for those it spawns: read-only. */
  gitIdentity?: { name: string; email: string; coAuthor: boolean };
  /** The egzo release that built its image, when the image says: one that is not the project's is pointed out. */
  imageRelease?: string;
  /** What the hub does on it, or the failure of what it did that nobody dismissed. With no `state`, the project does not have the
   * agent: a spawn that runs or failed, or a removal that is ending. */
  task?: Task;
}

export interface Preview {
  port: number;
  name: string;
  protocol: string;
  /** `hub`: a preview to open. `local`: a port on the project's machine, to copy. */
  where: string;
  address: string;
}

export type TaskVerb = "spawn" | "start" | "stop" | "rm" | "prune";

/** One action of the hub on a project. `interrupted`: the hub stopped, or the link dropped, while it ran. */
export interface Task {
  id: string;
  verb: TaskVerb;
  /** A spawn that has not made the agent yet, and a prune, have its name and no id. */
  agent: ActorRef;
  template?: string;
  /** Who asked. */
  creator: ActorRef;
  state: "running" | "done" | "failed" | "interrupted";
  /** What it does now, or did last. */
  step?: string;
  error?: string;
  startedAt: string;
  endedAt?: string;
  /** The user may take an ended one off its agent. */
  canDismiss: boolean;
}

/** An agent that is gone and left data in the project: a spawn under its name takes it up, or waits for it to be deleted. */
export interface RemovedAgent {
  name: string;
  /** What its data says of it; a branch or a disk image alone says neither. */
  template?: string;
  creator?: ActorRef;
  items: LeftItem[];
  /** The deletion that runs, or the one that failed. */
  task?: Task;
}

export interface LeftItem {
  kind: "home" | "disk" | "worktree" | "branch";
  /** The git workspace of a worktree or a branch. */
  workspace?: string;
  /** The volume, the file or the branch. */
  name: string;
  /** What a disk image takes on the project's machine. */
  bytes?: number;
  /** A branch's commits that were not pushed, and when its last one was made. */
  unpushed?: number;
  committed?: string;
}

export interface Service {
  name: string;
  state: string;
  health?: string;
}

export interface Project {
  id: string;
  name: string;
  host: string;
  role: Held;
  /** Nobody who can sign in owns it. Told to operators only. */
  ownerless?: boolean;
  /** When its link went away; null while it is connected. */
  offlineSince: string | null;
  /** The egzo the project said it runs, at its latest connection. */
  release: string;
  /** Why its latest connection was refused, while that lasts. */
  refused?: Refusal;
  /** What is off between this hub and the project's link, while it is connected. */
  featuresOff?: FeatureOff[];
  /** What the hub and the project's link both have, while it is connected; null while it is not. */
  features?: string[] | null;
  feed: Feed;
  up: boolean;
  templates: string[];
  /** The hash of the spec snapshot the latest `egzo project up` stored: when it changes, what is read from it is read again. */
  specHash?: string;
  /** The templates that can be spawned with the Rich UI, and whether their agents keep a terminal then. */
  richUI?: Record<string, { terminal: boolean }>;
  services: Service[];
  agents: Agent[] | null;
  /** The sum of the agents' denied. */
  denied: number;
  canSpawn: boolean;
  /** May grant roles and invite. */
  canManage: boolean;
  canUnlink: boolean;
  /** May see who holds what: an owner, or an operator. */
  canMembers: boolean;
  canAudit: boolean;
}

/** What a template gives an agent, read from the project's spec snapshot. */
export interface Template {
  name: string;
  harness: string;
  image: string;
  built: boolean;
  model: string;
  /** The template's settings: block, as its harness gets it; empty for the harness's own defaults. */
  settings: Record<string, unknown>;
  /** The engine's OCI runtime its agents run under (kata, runsc, ...); empty for the engine's default. */
  runtime: string;
  /** The workspaces it mounts; a git one says its repository (with no user or password in its address), branch and layout. */
  workspaces: { name: string; mount: string; mode: string; git?: { url: string; branch?: string; layout: string } }[];
  egress: { profile: string; allow: string[]; services: string[]; ssh: string[] };
  ports: { name: string; port: number; protocol: string }[];
  /** A spawn takes a commit identity: the template has a git workspace, or can spawn one that has. */
  gitIdentity: boolean;
}

/** One service of the project's egress profiles: the credential it uses by name, never its value, and whether it works (docs/hub.md, "Services"). */
export interface CredentialService {
  name: string;
  hosts: string[];
  paths: string[];
  kind: "oauth" | "placeholder" | "none";
  secret?: string;
  placeholder?: string;
  profiles: string[];
  templates: string[];
  signIn?: { state: string; ended?: string; expires?: string };
  use?: { lastUsed?: string; lastOk?: string; lastRejected?: string; rejectedStatus?: number };
  state: "ok" | "used" | "rejected" | "unused" | "live" | "signed-out" | "ended" | "unknown" | "none";
}

/** What a template reaches services with: its profile's services, its model credential, and a sign-in of it that is not live. */
export interface TemplateServices {
  name: string;
  profile: string;
  services: string[];
  model: string[];
  signIn?: "signed-out" | "ended";
}

/** What an agent may use and, while it runs, uses, as the project's link reads it from the engine (docs/hub.md, "Resources"). */
export interface AgentResources {
  /** The agent's id. */
  agent: string;
  /** engine/runtime: docker/runc, docker/kata; podman alone when the engine names no runtime */
  runtime: string;
  /** limits: 0 is none */
  memory: number;
  cpus: number;
  /** null when it does not run, or the link could not tell; cpus null when the engine does not say (Podman) */
  usage: { memory: number; cpus: number | null } | null;
}

export interface Services {
  services: CredentialService[];
  templates: TemplateServices[];
  signInError?: string;
}

export interface AgentAnswer {
  project: Project;
  agent: Agent;
}

export interface Member {
  user: User;
  role: Role;
  /** How many browsers get this member's notifications; staff views only. */
  pushDevices: number;
}

/** A person who has signed in, as the Users page lists them. */
export interface UserRow extends User {
  createdAt: string;
  lastLoginAt: string | null;
  hasPassword: boolean;
  identities: Identity[];
  /** The projects they connected, which their quota is measured against. */
  projects: number;
  /** The role they hold on each connected project, by project name. An operator oversees every project besides. */
  roles: HeldRole[];
  /** How many browsers get this person's notifications. */
  pushDevices: number;
}

/** A person's page, as the signed-in user may see it: nothing they do not see elsewhere (docs/hub-access.md, "Profiles"). */
export interface Profile {
  /** `email` is "" where the signed-in user may not see it; `projectQuota` 0 unless `full`; `isOperator` and `disabled` false where they
   * share no project. */
  user: User;
  self: boolean;
  /** Their own profile, or an operator's view of anyone's: the account, and an operator's controls. */
  full: boolean;
  /** The projects the signed-in user sees that the person is part of: a role there, or an agent that works for them. */
  projects: ProfileProject[];
  /** What the person did, newest first, where the signed-in user may read it; null where they may read it nowhere. */
  activity: HubAuditEntry[] | null;
  account?: ProfileAccount;
}

export interface ProfileProject {
  id: string;
  name: string;
  host: string;
  /** Absent where the signed-in user does not see who holds what. */
  role?: Role;
}

export interface ProfileAccount {
  createdAt: string;
  lastLoginAt: string | null;
  hasPassword: boolean;
  identities: Identity[];
  /** The projects they connected, which their quota is measured against. */
  projects: number;
  pushDevices: number;
  /** For an operator: how many operators the hub has. The last one cannot be removed. */
  operators?: number;
}

/** One device subscribed to a person's notifications, as the Account page lists it. */
export interface PushDevice {
  id: string;
  /** A friendly name from the browser's User-Agent, such as "Chrome on Android". */
  name: string;
  subscribedAt: string;
  lastSuccessAt?: string;
  lastFailureAt?: string;
  lastFailureStatus: number;
  thisBrowser: boolean;
}

/** A role a person holds on a project, as the Users page lists it. Two projects may have the same name: the host tells them apart. */
export interface HeldRole {
  project: string;
  name: string;
  host: string;
  role: Role;
}

export interface Members {
  members: Member[];
  candidates: User[];
  roles: Role[];
  me: string;
}

export interface AuditEntry {
  at: string;
  actor: ActorRef;
  action: string;
  /** null when it is about no agent. */
  agent: ActorRef | null;
  /** Text, and the people in it, which link to their pages. */
  detail: (string | ActorRef)[];
  allowed: boolean;
  client?: string;
}

/** An entry of the hub's own log, which spans the projects: `projectName` is empty for a project that is gone. */
export interface HubAuditEntry extends AuditEntry {
  id: number;
  project?: string;
  projectName?: string;
}

/** Why the proxy decided what it did: a code from a fixed list (docs/sandboxing.md, "Reason codes"), and a text for people. */
export interface NetworkReason {
  code: string;
  text: string;
}

/** One event of a proxy's audit trail: a step of one connection. */
export interface NetworkEvent {
  time: string;
  conn: string;
  protocol: "https" | "ssh";
  event: string;
  decision?: "allow" | "deny" | "error" | "challenge";
  mode?: "tunnel" | "inject" | "inspect" | "intercept";
  /** Who, once the proxy checked the credentials (for ssh, the key's signature); never set otherwise. */
  agent?: ActorRef;
  profile?: string;
  /** The agent the client named in its proxy credentials, right or wrong (https only). */
  claimedAgent?: ActorRef;
  /** The address the connection came from. */
  client?: string;
  /** What the client says it is: a hint, never proof. */
  userAgent?: string;
  host?: string;
  /** The service of the profile that covers the host, on an allowed connect. */
  service?: string;
  server?: string;
  method?: string;
  /** Decoded, as the agent wrote it; rawPath is how it went on the wire, when its escapes make it differ. */
  path?: string;
  rawPath?: string;
  status?: number;
  /** On a request: the service whose credential the proxy set, and those whose placeholder it swapped for the secret. */
  injected?: string;
  substituted?: string[];
  command?: string;
  reason?: NetworkReason;
  bytesUp?: number;
  bytesDown?: number;
  durationMs?: number;
}

/** What the proxy refused, or failed at, for one instance, one host and one reason, however many times. */
export interface Denial {
  /** Proved by the credentials; null when the proxy could not tell. */
  agent: ActorRef | null;
  /** The agent the client's proxy credentials named, proved or not: part of the group. */
  claimedAgent?: ActorRef;
  /** The address of the latest one, and what its client said it was. */
  client?: string;
  userAgent?: string;
  creator: ActorRef;
  protocol: "https" | "ssh";
  host: string;
  server?: string;
  code: string;
  event: string;
  decision: "deny" | "error";
  profile: string;
  text: string;
  count: number;
  first: string;
  last: string;
  /** When the same agent reached the host afterwards; null while it has not. */
  fixed: string | null;
}

export interface Network {
  feed: Feed;
  /** The most recently seen first. */
  denials: Denial[];
  /** The latest events the hub heard, newest first. */
  events: NetworkEvent[];
}

/** What one address sent another, of one kind (docs/hub.md, "Graph"): weight counts recent messages more. */
export interface GraphTraffic {
  from: string;
  to: string;
  kind: string;
  count: number;
  weight: number;
  last: string;
}

/** A project as the Graph tab draws it: counts, never what was said. People's ids are user:<id> or operator; agents' addresses are agent:<id>, and spawnedBy is an address too. An agent's status is its
 * status line; waitingOnYou counts its requests and questions to the signed-in user that are not resolved, and one more when it waits on
 * them in its chat (waitsInChat). */
export interface Graph {
  people: { id: string; name: string; role?: string }[];
  agents: { id: string; name: string; template: string; state: string; activity: string; status?: string; waiting?: boolean; backgroundTasks?: BackgroundTask[]; task?: TaskBrief; waitingOnYou?: number; waitingOnJob?: number; waitsInChat?: boolean; spawnedBy: string; principal?: string }[];
  messages: GraphTraffic[];
  /** agent: the agent's id */
  hosts: { agent: string; host: string; conns: number; denied: number }[];
}

/** A registration: a project that presented a link code, and goes by its key from then on. */
export interface Link {
  id: string;
  name: string;
  host: string;
  release: string;
  templates: string[];
  state: "approved" | "revoked";
  /** Who connected it. */
  owner?: ActorRef;
  /** Who can answer for it now: none, on an approved project, is for the operators to deal with. */
  owners: ActorRef[];
  message?: string;
  createdAt: string;
  /** When its link went away; null while it is connected. */
  offlineSince: string | null;
  /** Why its latest connection was refused, while that lasts. */
  refused?: Refusal;
  /** What is off between this hub and the project's link, while it is connected. */
  featuresOff?: FeatureOff[];
  /** What the hub and the project's link both have, while it is connected; null while it is not. */
  features?: string[] | null;
}

/** A feature of the link's protocol that one side has and the other lacks (`side`): it is off, and nothing else is
 * (docs/reference/hub-link.md, "Features"). */
export interface FeatureOff {
  feature: string;
  /** The side that lacks it, or the project that turned it off (`features.off`), which is its choice and no upgrade. */
  side: "hub" | "link" | "project";
  reason: string;
}

/** A link code as it is listed: the code itself is shown once, when it is made. */
export interface LinkCode {
  id: string;
  createdBy: ActorRef;
  createdAt: string;
  expiresAt: string;
}

/** A link code that was just made. */
export interface NewLinkCode {
  id: string;
  code: string;
  expiresAt: string;
  /** The address the project names in `hub:`. */
  hub: string;
}

/** An invite as it is listed: its link is shown once, when it is made. With a project it grants a role, without one the flags on a user. */
export interface Invite {
  id: string;
  createdBy: ActorRef;
  createdAt: string;
  expiresAt: string;
  project?: string;
  projectName?: string;
  role?: Role;
  operator: boolean;
  projectQuota: number;
}

/** An invite that was just made. */
export interface NewInvite {
  id: string;
  url: string;
  expiresAt: string;
}

/** What a code grants and the ways to take it, for whoever holds the code. */
export interface InvitePreview {
  invite: Invite;
  local: boolean;
  sso: string;
}

/** The control frames of the terminal websocket (text frames; binary frames are the terminal's bytes). */
export type ControlFrame =
  | { type: "busy"; holder: ActorRef }
  | { type: "taken"; holder: ActorRef }
  | { type: "error"; message: string };

/** A workspace volume of a project. A directory's files open; a git workspace's base clone has none checked out, its worktrees do. */
export interface WorkspaceRow {
  name: string;
  kind: "directory" | "git";
  /** clone: the instance's own clone, in a workspace in clone mode, which egzo does not read: it does not open. */
  /** instance: the agent's id, which a worktree's address takes; name: its name. */
  worktrees: { instance: string; name: string; state: "running" | "stopped" | "removed"; creator: ActorRef; clone?: boolean }[];
  /** A git workspace's remote (https, no credential) and branch, as the project was last brought up; absent when the link cannot tell. */
  remote?: string;
  branch?: string;
}

/** What a directory of a workspace holds, sorted by name; truncated when it holds more than the hub lists. */
export interface Listing {
  entries: { name: string; type: "dir" | "file" | "symlink"; size?: number; modified: string }[];
  truncated: boolean;
}

/** A file shown in the hub: its start as text, or why it is not text. The text is shown as text, never as a page. */
export interface FileView {
  size: number;
  kind: "text" | "binary";
  text: string;
  /** Why it is not text: the format its bytes say (image/png), or what they are not. */
  binary?: string;
  /** The file goes on past the text the hub shows. */
  truncated: boolean;
  cutLines: number;
  bidi: number;
}

/** A message a person sent an agent, as its Rich UI chat shows it in place of egzo's line announcing it. */
export interface ChatMessage {
  id: string;
  /** Who sent it, in words: a person's name on the hub, an agent's, "operator" or "egzo". */
  from: string;
  /** The id of the agent that sent it. */
  fromAgent?: string;
  /** The sender's user id, when a person sent it. */
  fromUser?: string;
  /** Who it went to, in the same words. */
  to: string;
  toAgent?: string;
  toUser?: string;
  kind: "request" | "question" | "resolution" | "update" | string;
  /** One short line: what it is about. */
  subject: string;
  text: string;
  /** What it answers or is part of: the message's id. */
  re?: string;
  choices?: string[];
  /** A resolution's outcome, or how a request or question was resolved. */
  outcome?: string;
  /** A request or question that was resolved. */
  resolved?: boolean;
  /** The user archived it from their inbox. */
  archived?: boolean;
  time: string;
}
