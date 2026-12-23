# The security model

Egzo's bet: **the sandbox, not the harness's permission prompts, is the security boundary.** egzo runs each harness with its
own defaults, and a template's [`settings:`](harnesses.md#settings) can put it in bypass mode, so that it does not stop to ask. This page says what that does and does not protect. The mechanics are in [sandboxing](sandboxing.md), [workspaces](workspaces.md)
and [messaging](messaging.md).

## What egzo enforces

- **A container per agent**, on a network of its own with no route to the outside. It can reach only the proxy and
  the control sidecar: a relay for its local ports turns it away. Agents cannot reach each other or your LAN.
- **The host is not on an agent's network.** On Docker (with or without gVisor or sysbox) egzo creates every internal network with
  `com.docker.network.bridge.gateway_mode_ipv4=isolated`, so the bridge has no address of the host's: a server on the host that
  listens on every address (sshd, a dev server, an engine's TCP socket) does not answer an agent. This needs Docker 28 or later; an older
  Docker ignores the option and `egzo system check` warns about it. On rootless Podman the network's gateway is in Podman's own network
  namespace, not on the host, and an internal network forwards nothing out of it. No egzo network has IPv6, whatever the engine's
  default for new networks. No firewall rule on the host is needed.
- **The only way out is the proxy**, which allows only HTTPS to the hosts of the agent's egress profile, refuses
  private and internal addresses (cloud metadata, your network, other agents' networks), limits connections and
  logs every decision. Nothing is allowed unless the profile says so.
- **No secrets in the agent.** Credentials sit in the proxy, loaded by `egzo project up`. The agent holds a stand-in of its own
  instead, and the proxy swaps it for the secret in requests to the hosts of declared services. Secrets are not in the agent's
  environment, in labels, in `docker inspect` or in any image ([how](#how-secret-injection-works)).
- **ssh without the key.** An agent can ssh only to the servers its egress profile names, through the proxy, which holds the key and checks a pinned
  host key; forwarding is refused and every session and command is audited ([ssh to servers](sandboxing.md#ssh-to-servers)).
- **Hardened containers:** all capabilities dropped, `no-new-privileges`, a process limit, sidecars as a non-root uid with a read-only
  root and IP forwarding off (`net.ipv4.ip_forward=0`): a sidecar on an agent's network and on one of its own does not route an agent's
  packets to the other side, even from an agent that may send raw frames. Memory and CPU are limited only when the template sets
  `resources.memory` and `resources.cpus` ([project file](project-file.md)): without them, one agent can use all of the host's memory.
  Default limits per template are planned after 1.0 ([#260](https://github.com/egzo-ai/egzo/issues/260)). Agents run as your uid and
  gid, not as root, whatever the image's `USER` says; on a rootless engine they run as container root, which is your uid on the host
  ([who owns an agent's files](podman.md#who-owns-an-agents-files)). The engine socket is
  never mounted into an agent. A template with `drop_capabilities: false` keeps the engine's capabilities and runs without
  `no-new-privileges`, so a setuid program in its image (sudo) makes it root in its container: on a rootful engine without
  sysbox, that root is root on the host. It is how an agent runs Docker inside its sandbox on a sysbox engine ([sysbox](sysbox.md#what-an-egzo-agent-gets-and-what-it-does-not)). A template's
  `cap_add:` and `security_opt:` go further, for Docker inside an agent under Kata: capabilities such as `SYS_ADMIN`, `NET_ADMIN` and `SYS_PTRACE`,
  no seccomp or AppArmor profile, no masked or read-only system paths. Under Kata that stays in the agent's VM guest; under runc it is
  root on the host. egzo does not check the runtime ([capabilities](project-file.md#capabilities)).
- **Optional gVisor or sysbox** for the engine: egzo runs containers under the engine's default runtime. gVisor is a stronger kernel
  boundary, so make `runsc` the engine's default ([gVisor](gvisor.md)); sysbox puts every container in a user namespace, so root in a
  container is not root on the host ([sysbox](sysbox.md)). A rootless engine maps ids the same way and needs neither.
- **Optional Kata** for some templates (`runtime: kata`): each agent is a VM with a kernel of its own, behind the hypervisor
  ([Kata](kata.md)).
- **Per-agent identity.** Each instance has its own token, used for the proxy and the control sidecar. A token only
  lets an agent act as itself, and the proxy applies that agent's profile, not another's. The identity is the instance's
  durable id (`ai.egzo.instance-id`), never its name: a later instance of the same name has another id, inherits none of
  the earlier one's work and owns none of its children. Credentials, messages, jobs, audit events and spawn ownership all
  carry the id; names are labels for display and typing only.
- **Nothing from your host is mounted.** Workspaces are engine volumes, so no directory of yours is exposed to an agent;
  files go in and out only through the engine (`docker cp`, [workspaces](workspaces.md)), and the hub only reads them.

## What it does not protect against

Be clear about these before running agents on something you care about.

- **Whatever the agent can reach, it can use.** An agent cannot read the API key, but it can make requests that
  carry it, to the hosts of that service, for as long as it runs. A key with broad rights is used with broad rights.
  Give agents tokens with the narrowest scope the work needs.
- **What the agent does on a server it can ssh to.** The key is safe; the account is not. Give it a low-privilege account or a forced command.
- **Data can leave through allowed hosts.** The agent can push your repository to any host you allow (including
  `github.com` with its GitHub token, to a repository it chooses). `allow: ["*"]` makes this wide open. Keep
  profiles tight, and keep secrets and private data out of workspaces the agent does not need.
- **Prompt injection.** Text the agent reads (an issue, a web page, a file) can steer it. The sandbox limits what
  steering can do; it does not stop the agent from being steered.
- **The workspace is writable.** Agents can delete or corrupt what you mount read-write. Use `:ro` for directories and git for
  code. Every agent has its own worktree, or in clone mode its own clone.
- **The engine is trusted.** Anyone who can reach the engine socket controls the containers. On a rootful engine
  that is root-equivalent. Prefer a rootless engine. [The hub](hub.md) holds no engine access: it can do what the link below lets it, on the projects that linked.
- **A local port is open to whoever can reach `bind`, with no sign-in.** In a project with [`local_ports`](project-file.md#local-ports) an agent can
  open the ports its template declares, and only those, by calling `expose(name, local)`. egzo then publishes them on the machine, through a relay,
  and anything that can connect to `bind` reaches the agent's server: `127.0.0.1` is this machine alone, a LAN address is the LAN. What it serves was
  written by the agent: open it in a browser profile that is not signed in to anything you care about, on a port no other site of yours uses (cookies
  ignore ports). Without `local_ports`, nothing is published. The agent's network stays internal. The relay listens on both its networks, because rootless Podman may deliver to either, and closes whatever comes from the agent's address, so the agent can connect to it and reaches nothing through it. The relay
  asks the control sidecar at each new connection and a closed port refuses at once, while a connection that is open lasts until it ends.
- **A port is open because the agent said so.** [`expose`](messaging.md#ports-an-agent-opens) opens a declared port for the hub or for the machine. The
  agent chooses when, and a prompt-injected agent can open any port its template declares: declare only what an agent should be able to serve, and
  keep `max_exposed` low. The names and the `where` go to everyone who can read the project's status, and each agent sees the others' with `agents`.
- **A preview is the agent's code in somebody's browser.** That is why it never runs on the hub's origin: each [preview](hub.md#previews) has a host of its own,
  on a domain the docs ask to keep apart, it reaches nothing of the hub's session, and a person signs in to each one separately. An app the agent wrote can still
  show whatever it likes to whoever opens it, so a viewer should trust an address as far as they trust the agent behind it. The hub can reach only ports an
  agent exposed, and the link enforces that.
- **The link holds the engine.** A project that names a [hub](managing-projects.md#linking-to-a-hub) runs a sidecar with the engine's socket
  mounted: on a rootful engine it is root-equivalent on its host, like the CLI. Agents do not reach it: it is on a network of its own. A hub that
  is taken over can do what its verbs do on the projects linked to it, which includes attaching to their agents: link only to a hub you trust. A
  project registers with a single-use [link code](hub.md#linking-a-project) that a person allowed to connect a project makes, so nobody who merely reaches the link endpoint can
  put anything on a hub, and whoever holds a live code can: treat one as a password.
- **A `build:` Dockerfile is trusted.** `egzo project up` builds it on the engine, outside the egress proxy, as you would by
  hand ([images](images.md#let-egzo-build-it)).
- **Agents that share a git workspace in worktree mode trust each other.** Each has the base clone's `.git` mounted read-write, so one
  can damage the others' history or plant a git setting that runs in another agent's git, with that agent's stand-ins and proxy token:
  see the [known issues](#known-issues-of-worktree-mode). Worktree mode trades security for speed and disk; for security-sensitive
  work, or agents that do not trust each other, give the workspace `layout: clone` ([clone mode](#clone-mode)).
- **A kernel escape** from a normal container is possible in principle; gVisor reduces that risk, it does not remove it. Sysbox does not
  address it either: a sysbox container still uses the host's kernel, but an escape lands as an unprivileged user id rather than root
  ([sysbox](sysbox.md)).

## The base clone of a git workspace

A git workspace is one base clone (the volume `<project>_ws.<name>.base`) and one worktree per agent. A worktree is private to its
agent, but it is a view of the base: its `.git` is a file that points into the base, so every agent that lists the
workspace has the base's `.git` mounted **read-write** (`/home/agent/workspace/<name>/.base`). Git needs that to commit, create
branches and move the index of a worktree.

Worktree mode is a trade-off: one object store and one fetch for every agent, cheap and fast, against agents that can reach into each
other's git. Use [clone mode](#clone-mode) for security-sensitive work.

### Known issues of worktree mode

What one agent (A) can do to another (B) through the shared base:

- **Plant a git setting that runs in B's own git.** The base's `.git/config` (and any file it includes with `include.path`) is
  B's repository config. A command it names runs when B's git uses it, as B, with B's environment: its
  [stand-ins](#how-secret-injection-works), the proxy token in `HTTPS_PROXY`, its egress. That includes a `credential.helper`
  (which B's `git push` asks before egzo's own helper), `core.sshCommand`, `core.pager`, `core.editor`, `diff.external`,
  `gpg.program`, a `filter.<name>.smudge`, `.clean` or `.process` command with an attribute line in `.git/info/attributes`
  that selects it, and `core.fsmonitor`.
- **Redirect B's git.** `url.<base>.insteadOf` or `pushInsteadOf` sends B's fetch or push to another URL, and
  `protocol.<name>.allow` turns transports back on. A redirect to another allowed host takes B's push there; B's stand-in
  sent along stays useless to A (it works only on B's requests), but what B pushes does not.
- **Plant a hook that runs in B.** Hooks live in the base (`.git/hooks`, or wherever the base's config points
  `core.hooksPath`), so a hook A writes runs in B at its next `git commit`, `checkout`, `merge` or `push`, as B, with its stand-ins,
  proxy token and egress. Nothing stops it: the harness images set no `core.hooksPath`, and egzo's own setting (below) covers only
  the git egzo runs.
- **Run code in the next spawn's prep container.** egzo runs its own git (the prep containers) with `core.hooksPath=/dev/null` and
  `core.fsmonitor=false`, so a hook or a file-system monitor in the base never runs there. It cannot disable every setting
  above: git uses the base's config when egzo makes the next worktree (`git fetch` and `git worktree add`, which checks files
  out), and the planted command runs in the prep container of the **next spawn**, which is on that instance's network, with its
  proxy token, its stand-ins and its egress profile: A's code gets the new instance's identity and credentials for as long as the
  job runs.
- **Tamper with shared objects and refs.** Delete or rewrite the branches `egzo/<B>`, the tags, `refs/stash`, the packed refs or the
  object store, or drop B's objects that no ref holds yet (`git gc --prune=now`). The work B committed lives on its branch in the
  base, so this is also how committed work can be lost, and a rewritten branch is what B builds on next.
- **Tamper with B's worktree state.** B's `HEAD`, index and worktree metadata live in the base (`.git/worktrees/<B>`): A can move
  B's `HEAD`, rewrite its index, or remove or prune the worktree's entry.
- **Fill the shared volume.** The base has no quota of its own: A can fill it, and B's commits fail.

The base lives in an engine volume, so no git of yours ever runs in it on your machine: only the prep containers and
the agents do.

The code that runs is code an agent wrote, so the issue is about agents that do not trust each other, or an agent
that has been steered by a prompt injection and shares a workspace with agents holding more access.

### Why it is accepted

- Sharing the base is what makes worktrees cheap (one object store, one fetch) and keeps the relative links working
  in every container. A private clone per agent costs the disk and the time that worktrees save.
- Agents that list the same git workspace work on the same repository, for the same person: they already share
  what they push.
- The proxy decides what an identity can reach, so the worst case is bounded by the egress profiles of the agents
  that share the workspace, not by anything outside the project.

List a git workspace in worktree mode only for agents that you trust with each other's work and access. For agents that do not,
or that hold more access than the others (a deployment token), give the workspace `layout: clone`
([#155](https://github.com/egzo-ai/egzo/issues/155), [#166](https://github.com/egzo-ai/egzo/issues/166)).

### Clone mode

With `git: {url: ..., layout: clone}` ([workspaces](workspaces.md#clone-mode)) the agents of a workspace share nothing through egzo:

- **Each has a clone of its own**, a directory of its own home, in a volume no other agent mounts. A commit, a branch, a hook or a
  git setting one agent makes in its clone stays there. egzo never reads a clone, fetches from it or merges it into the base.
- **There is no base at all**: each agent clones the remote itself, through the proxy, as itself. No object store, no mount and no
  git directory is shared between agents, so nothing one agent writes can reach another through git.
- **The clone is made inside the agent**, as the agent, by `egzo agent run`, into a git directory it builds from nothing when the
  directory holds no valid repository; egzo's own git runs in no clone at all.

What agents share, they share through the remote, with the access you give each one: the proxy decides who can push where.

## How secret injection works

A secret is read by the CLI on your machine, handed to the proxy, and kept in the proxy's memory. The agent gets a
**stand-in** for it: a value in the variable its client reads its key from (`ANTHROPIC_API_KEY`, `GH_TOKEN`, a service's
`placeholder`). The client sends the stand-in as if it were the key. The proxy swaps it for the secret only:

- in requests to the service's hosts (and under its `paths`, when it has some);
- in the headers and the form or JSON fields the service names, never where a site could echo it back. The stand-in can be
  anywhere in a header (`Bearer <stand-in>`, `token <stand-in>`, the raw key), or it can be the password of an
  `Authorization: Basic` header, which the proxy decodes and encodes again with the secret, as git over HTTPS needs;
- when it is **this agent's** stand-in. Each instance has its own for each service, derived from the project's
  [secret key](project-file.md#the-secret-key), the instance's id and the service. Nothing else can work it out. Another
  agent's stand-in, a stand-in from an earlier instance of the same name, or a constant is sent as it was.

A request without the stand-in goes as it was sent: the proxy adds no credential to it. The secret goes to the service's hosts and
no others.

What this gives you:

- **The agent cannot read the secret.** A prompt-injected agent cannot print it, write it into a file, or send it to a host
  you did not allow, because it never has it. Outside the proxy, the stand-in is worth nothing.
- **Holding the proxy's address is not enough.** Anything that reaches the proxy as the agent gets no credential unless it
  holds the stand-in too. That covers a package's install script, a tool that honours `HTTPS_PROXY`, a page the browser
  loads (which cannot read the agent's environment), and a container the agent starts.
- **One agent's stand-in is useless to another.** It works only on its own agent's requests. Agents that share a git
  workspace in worktree mode are the exception: one can make its code run in another's git, as that agent (see the
  [known issues](#known-issues-of-worktree-mode)). Use clone mode for agents that must not reach each other's credentials.

What it does not give you:

- **The agent can use the secret.** The stand-in is in the agent's environment, and anything the agent runs can read it
  there and pass it on, a prompt-injected agent included. So can a container the agent starts and hands its environment
  to. While the agent runs, it can make any request that the service's hosts accept, and the proxy adds the credential.
  The secret is hidden, the permission is not: a token that may delete repositories lets the agent delete repositories.
  Limit what a secret can do at its source (a fine-grained token, a dedicated account, the least privilege the work
  needs). egzo limits where the secret can be sent and who can see it.
- **Sign-ins are not per agent.** The stand-ins of an [OAuth sign-in](sandboxing.md#oauth-services) belong to the project's
  sign-in and are shared by every agent of the project: one agent's work on another's requests. A request still needs one,
  so code that holds only the proxy's address gets no token.
- **The stand-in lasts as long as the instance.** It changes only when the instance is spawned again, or when the
  secret key changes.

What injection cannot do (signed requests, credentials the client transforms, clients that ignore the proxy or its CA,
big uploads to a host whose service swaps fields) is in [Sandboxing](sandboxing.md#limits-of-secret-injection).

## Jobs

A [job](jobs.md) is a bundle of files and one main command an agent asks a person to run once in a throwaway container. Its trust
model has two parts: **the hub decides approvals, and the proxy bounds them by the project file's allowlist.**

- **The hub decides approvals.** Only a project admin or owner of the hub can approve, deny or kill a job. Agents, users,
  viewers and operators without a project role cannot. A decision is a `user:<id>` bound to the request hash the approver saw;
  a replayed or edited request is refused. The hub keeps the request's names, command, description, bundle, hash, decision,
  denied reason and clipped output. The bundle travels with `job.request` and is verified against the request hash before it is stored, for every
  request including denied, cancelled and killed ones and those that failed to prepare; the hash covers the description too. Before
  the link starts the job's container, it recomputes the request hash from exactly what it will run and refuses to start if it
  does not match the approved hash, so a control sidecar that changed the request after the approval cannot run other code under
  it.
- **The proxy bounds approvals by the project file's allowlist.** `egzo project up` publishes the `jobs:` templates (and any
  egress profile only jobs use) to the proxy. A file edited after `up` adds no job template until `up` runs again. When a
  person approves a request, the proxy mints a proxy identity for that job only, after checking the job template, its egress
  profile, and every secret reference and service name the request asks for against the loaded policy and the template's
  allowlists. The hub's approval cannot get a secret, a service or an egress profile the project file does not allow. The
  credential authorizes the job's egress under that profile and is audited as the job; its stand-ins and service credentials
  are only for the services the request was approved for.
- **The job's credential belongs to one job and lives only for it.** It is bound to the job's id and the approved request
  hash, serves the approved secrets once, and is revoked when the run ends (exit, timeout, kill or a link restart). It also expires at the
  template's `timeout:` plus five minutes if a link dies before revoking it. A revoked or expired id is spent and cannot be
  minted again. The proxy keeps secret values in memory and gives them to the job's container once; the link gets the job's token to
  start its container, and the hub and control sidecar see only references and stand-ins. The hub never holds a value.
- **A job holds real values when it asks for secrets.** The `secrets:` allowlist delivers a secret's value to the job as a file
  in a tmpfs, readable by the job's user; the `services:` allowlist gives only a per-job stand-in the proxy swaps for the
  credential. A job with a real secret can print it, copy it, or send it to a host its egress profile allows, as an agent can
  use its stand-in while it runs. Output comes back **as is**: a job can print a secret to stdout or stderr, and that text
  reaches the agent as a message, the hub's message record, and the hub's job record. The link sends the clipped output (first
  8 KB of each stream) to the hub with the end event; the hub checks it against the output hash when it was not clipped,
  records the clipped flag, keeps the full hash either way, and shows the output only to the project's admins and owners on the
  job's page. It is never in a push notification, inbox preview or event feed other roles read. egzo does not detect or redact
  secrets in it, so a secret a job prints ends up in the hub's database. The approver must read the bundle and command with that
  in mind ([what an approver should check](jobs.md#what-an-approver-should-check)).
- **The container is an agent's with nothing extra.** A job's container uses the same isolation as an agent's: its own internal
  network, only the proxy for egress, the CA read-only, tmpfs `/tmp`, `/var/tmp` and `/run/egzo`, every capability dropped,
  `no-new-privileges`, an init, and a non-zero user on every engine. It has no workspace, no home, no harness, no ports and no
  browser, and its bundle and egzo's helper are copied in root-owned and read-only (`0555`). The extra privileges an agent
  template can be given (`drop_capabilities: false`, `cap_add`, `security_opt`, workspaces, ports, a browser) are refused for
  jobs. Its egress goes through the proxy under its template's profile and is audited. The image's digest is pinned when
  `egzo project up` runs, the approval hash covers that digest, and the job runs exactly that image; the image is therefore code
  the approver trusts as much as the bundle. The container has the same kernel caveats as an agent's (see above), and a job is
  untrusted code inside it.

## The proxy and TLS

For hosts with a credential, the proxy terminates TLS with a CA that egzo generates per project (ECDSA
P-256). The CA private key lives in a volume mounted only into the proxy, encrypted with a key derived from the
project's [secret key](project-file.md#the-secret-key) (XChaCha20-Poly1305), like the proxy's ssh host key: a copy or a
backup of the volume is useless without the vault secret. The proxy is given the secret key with the policy and keeps it
in memory only. The tokens of an [OAuth sign-in](sandboxing.md#oauth-services) are kept the same way, and the agent only
ever holds stand-ins that work through the proxy alone. Agents receive just the certificate, as part of their CA bundle. All other allowed hosts are plain tunnels where the proxy sees only the host name, which it checks
against the TLS server name. A client that sends Encrypted Client Hello (every browser does) is not tunneled, because the
extension can hide the real server name and the proxy cannot tell a harmless one from one that does: the proxy terminates
TLS for it with the project CA instead, checks the site's real certificate itself, and refuses any request for another
host. egzo has no setting that accepts a hello it cannot read or a certificate it cannot verify. `egzo project rotate-ca` replaces
the CA. Clients that pin certificates cannot be intercepted, so they cannot have their stand-ins swapped, and a pinning
client that sends Encrypted Client Hello does not work either.

A secret binds to exact host names, never to a wildcard. A service with a wildcard host cannot have a `placeholder`,
because the secret would go to every subdomain, whoever controls it.

## Messages

A message cannot forge its origin: the terminal only receives a fixed line with a random id, and the text is fetched
by a tool that checks the id belongs to the caller. Ids are unguessable and checked, and there are limits against
loops (20 open requests per recipient and 5 per sender with an agent, 30 messages a minute, 8 levels deep). An agent can
message only agents of the project and the people it knows: `operator`, the people the hub lists, who started an agent, and whoever
it is answering. What is closed leaves the event log after 7 days, or sooner when it fills, so neither the log nor the control
sidecar's memory grows without bound.

## Reporting a problem

`specs/` includes containment specs that assume the agent is hostile and check the intended limits: no egress except
through the proxy, no secrets in the agent, no host access. They test those limits; they
are not a proof. If you find a way around one, that is a bug worth reporting.
