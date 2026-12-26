# Reference: how a project links to a hub

How a project and a hub talk: the model, registering, the link sidecar, the connection, versions, and the roles and invites the
hub keeps. For running a hub, see [The hub](../hub.md) and [Hub access](../hub-access.md); for the API the web app uses,
[the hub API](../hub-api.md). Moved from the design page `roadmap/hub-link.md` when the roadmap moved to GitHub issues.

## Why

The hub used to connect to engines (a unix socket, tcp+TLS, ssh) and pull everything through the engine API. That model cracked:

- **The hub holds root-equivalent access to every engine**: a socket, a TLS client certificate, an ssh key. A compromised hub owns
  every host behind it.
- **The hub must reach every engine.** A laptop, a box behind NAT or a company network cannot be added.
- **The hub sees everything on an engine**: every project with egzo labels, whether its owner wants it shown or not.
- **The hub pushes its settings into projects**: the preview domain of [agent-ports.md](../hub.md#previews) had to be written into
  the control sidecar by `engine exec`, and two hubs on one engine fight over it.
- **Every feed is a long pull across the distance**: the engine's events, the status log, the audit log, the exec streams.

## The model

A project names its hub, and connects to it:

```yaml
hub: https://my-egzo.example.org
```

- **One hub per project.** The project file is the only place that says so; removing the key and running `egzo project up`
  unlinks it.
- **The project dials out.** `egzo project up` starts a **link** sidecar (the same binary, role `egzo link`, like control and the
  proxy). The link holds one outbound HTTPS connection to the hub on port 443, which NAT and company proxies pass. Nothing on the
  project's host listens on anything.
- **The hub asks, the link does.** Down the connection the hub sends egzo's verbs: list, spawn, start, stop, remove, attach, open a
  preview stream, send a message for one of its users and answer one, list its services. The link runs them on its own engine with the core packages (`stack.Spawn`,
  `RemoveInstances`, `Observe`, `ExecStream`). Up the connection the link pushes the project as it changes, the agents' status
  feed, the proxy's audit trail and the control sidecar's events (see [Messages](#messages)).
- **The link exposes egzo's verbs and nothing else.** The hub cannot run a container, mount a path or exec a command of its
  choosing: it spawns from the project's own templates and attaches to the agents' sessions. The project file and the CLI stay
  the only way to change a project.
- **The hub holds no engine credentials.** It needs neither the Docker socket nor an ssh key, and its compose file mounts nothing
  of the host.

| | Before (the hub pulls) | After (projects link) |
|---|---|---|
| A compromised hub | root on every engine host | egzo's verbs on the linked projects: spawn from their templates, attach to their agents, talk to them as any of its users |
| Reachability | the hub reaches each engine | each project reaches the hub, outbound 443 |
| What the hub shows | everything on its engines | the projects whose owners linked them |
| Who decides | the hub's operator | the project's owner, in the project file |
| Secrets in the hub's database | engine credentials | none from projects (the public key of each link) |

## Registering

A signed-in person makes a code, and the project presents it. The link never registers itself: a stranger who reaches the endpoint has no way
to make the hub store anything.

```console
$ egzo project up
...
link: not registered: run `egzo project register`
$ egzo project register
Link code:
link: linked to https://my-egzo.example.org (egzo 0.5.0) as p1a2b3c4d5e6, owned by alice
```

- A person who may create a project clicks **Link a project** in Settings, Links ("Roles and invites", below). The hub shows a code once. It is 128
  random bits, starts `egzo-link-` so that secret scanners find one that was committed, is good once, for 15 minutes, can be cancelled, and is kept as a
  SHA-256 only.
- The link makes an Ed25519 key pair. The private key stays on the link's volume, sealed with the
  [project secret key](../project-file.md#the-secret-key); the hub keeps the public key with the registration.
- `egzo project register` asks for the code without echo, or reads it from stdin, and hands it to the link through `engine exec` stdin, like the secret
  key. There is no flag for it, and it is never in the project file: a file can be committed, and flags reach a shell's history and `ps`.
- The link puts the code in its proof, covered by the signature, after the protocol check: it cannot be moved to another key. The hub spends the code
  and makes the project in one transaction, approved, owned by whoever made the code.
- What the hub does with a connection:

  | Key | Code | Result | Stored |
  |---|---|---|---|
  | Unknown | none | `unregistered`, closed | nothing |
  | Unknown | wrong, expired or used | `unregistered`, closed: one answer, so that a failure says nothing | nothing |
  | Unknown | good | the code is spent, `approved`, served | the project, an audit entry |
  | Approved | any | the code is ignored and stays good, `approved`, served | nothing new |
  | Revoked | any | `revoked`, closed, the code stays good | nothing new |
  | Forgotten after a revocation | good | an unknown key: a new project with no roles | the project, an audit entry |

- `up` never prompts and never waits: the project runs without the hub until it is registered. A link the hub turned away stops dialing, until
  `register` or `up` wakes it. `egzo project check` and `egzo ps` say whether it is linked (and to which egzo release of the hub), not registered,
  revoked, incompatible or unreachable.
- There is no preview: the operator does not see the name or the host before the project is in. The short life, the single use, the audit entries and
  Revoke limit what a leaked code can do, and do not remove it.
- Each connection afterwards proves the key (a signature over a challenge from the hub). The hub is authenticated by TLS with
  the system's roots, or the CA the project names for it.
- **Unlinking:** removing `hub:` and running `up`, or `egzo project down`, removes the link and tells the hub, which forgets the
  project. The hub's operator can also revoke a project; its link is then refused, and `up` says so. A revoked project cannot unlink: its record stays
  until an operator forgets it. A project registered again is a new project on the hub, with no roles.

## The link sidecar

- On a network of its own, with a route out to the hub. Never on an agent's network: the agents do not reach it, and it does not
  reach them except through the engine, like the CLI.
- It reaches its engine through the engine's socket, mounted by `up`: it is root-equivalent on its host, like the CLI that
  created it. Rootless Podman keeps that to the user's account.
- It runs as the sidecars' user with the socket's group as its primary group. Only the engine's host knows that group and the CLI may
  be elsewhere, so `up` reads it with a throwaway container that mounts the socket. The socket's path is the one the CLI dials when
  that is a unix socket, and `/var/run/docker.sock` otherwise.
- The secret key and any `HTTPS_PROXY` reach it through `engine exec`, on stdin, so they are never in `inspect`, and it holds them in memory.
- **After a restart, `egzo project up` is required**, and resumes the project with the same key and registration. Whether something runs it
  unattended is outside egzo: a person, or a host's own boot script. egzo stores nothing to resume by itself. The link has a restart policy so
  that it is there to say `locked`, but it cannot connect until `up`: the hub shows the project offline.
- It follows the engine's events and the control sidecar's and the proxy's logs itself (the code of the hub's `docker_feed.go`
  moves here) and pushes what changed: the hub runs nothing on the engine to keep up.
- **gVisor**: a container under gVisor probably cannot connect to a host unix socket through a bind mount (DESIGN.md, "Control
  plane", to verify). egzo refuses nothing in advance: `up` starts the link as anywhere else, and if the engine stops it, the
  link fails with the engine's own error and `egzo ps` shows it. The specs run on gVisor like on every reference platform, and
  the docs say what works there. The hub is optional: a project that needs gVisor's isolation and cannot link runs unlinked.
  **sysbox** needs the same check, from the other side: it idmapped-mounts the socket so it keeps the host's owner and group
  inside the container, which is what the link's `65532:<socket group>` needs, but only on a kernel with idmapped mounts
  ([docs/sysbox.md](../sysbox.md#requirements)); through shiftfs the mount is refused and the link says so.
- One link per project, created and removed with it, recreated by `up` when its image changes.

## The connection

- **A WebSocket carrying yamux** ([chosen in the spike](#what-was-tested)): it passes reverse proxies and company proxies that an
  HTTP/2 stream to a backend does not. One stream per verb, per terminal and per preview connection; the feeds have one each.
- **A versioned protocol.** Link and hub are separate releases on separate machines: see [Versions and features](#versions-and-features).
- **The protocol lives in core** (`internal/hublink`: the messages and the hub's side, with no engine in it; `internal/link`: the link's
  side), and the hub imports `hublink`, so core still never imports the hub. The hub stops importing `stack`, `engine` and their
  dependencies (compose-go, the Docker client).
- **Nothing runs before an approval.** The link accepts no stream and pushes no feed until the hub says the project is approved, and stops
  both the moment that ends. The proof signs the hub's address too, so a hub cannot replay a challenge of another hub to its links.
- **Reconnecting** with a growing delay, from one second to a minute. A dropped connection ends the terminals and previews that
  ran over it; a task that ran is `interrupted`, as at a hub restart. The project shows as **offline since 14:02** on the hub.
- **The hub must be reachable by the projects**, which turns its posture around: today it is "meant for a private network".
  Only the link endpoint has to be: it can be its own listener (`EGZO_LINK_LISTEN`) and host name, accepting registered keys
  and links that present a code only. The UI stays where it is.
- **What a link says is untrusted.** A linked project speaks for itself only; its names, status lines and audit events are data,
  shown escaped, limited in size and rate.
- **The project feed** pushes the project with what its control sidecar publishes: the templates by name and hash, and `Spec`, the hash
  of the spec snapshot the latest `up` stored with them. Any change to the project changes `Spec`, also one no template hash covers (a
  profile's allow list), so the hub reads what it shows from the snapshot again. The field is additive: from an older link it is empty.

## Messages

The hub relays what its users say to agents, from the inbox and the chat. It never speaks as the operator.

- **`send`** is a message from a hub user to an agent: `Agent` (the agent's instance id), `Actor` (`user:<id>`, nothing else), `Text`, an optional `Subject` (none takes the start of the text's first line), `Interrupt`, and a `Key`,
  the client's id for the message. The key is required: the same key from the same user is the same message, so a retry after a
  dropped connection sends nothing twice. The same key with another text or agent is an error. It answers the message's id. While the project is offline there is no link to ask, and nothing
  queues: the hub drops the message.
- **`resolve`** is a hub user answering a question, or closing a request, addressed to them: `Message`, `Actor`, `Text`, `Outcome`, and
  `Key`, the client's id for the answer. A user answers only what is addressed to that user; the operator, at the CLI, answers
  anything. It answers `{ID, Already}`: the resolution's id, the same for a retry with the same key. An answer is final: a user who
  answers again what they resolved changes nothing, and gets their first resolution with `Already` true. The same key with another answer
  is an error, and so is answering what someone else resolved.
- **`spawn`** takes, besides `Template` and `Name`, `Actor`, who the agent is told started it, `StarterName`, their name, and `Task`, what
  it starts on: typed once as its first prompt, or with `Unattended` sent as a request from the actor, and the agent told the person indicated
  they will not attend the session directly. `Unattended` needs a `Task`. The task's text goes to the project only. `Actor` is `operator` or
  `user:<id>`: an agent's spawn never comes from the hub, the link carries it out for the control sidecar. With the `git-identity` feature,
  `GitName`, `GitEmail` and `GitCoAuthor` give an agent whose template has a git workspace, or can spawn one that has, its fixed commit identity (`user.name` and
  `user.email` through `GIT_CONFIG_COUNT`) and whether its instructions may add a `Co-authored-by:` trailer; a link without the feature is
  not asked. An agent's child inherits its parent's identity and choice on the control sidecar's operation, with no fields on the hub's side.
- **`people`** is the hub saying the names of the users who started the project's agents: `People`, by `user:<id>`, each with a `Name`.
  It is the whole list each time, sent when the project's agents change. A hub user is always reachable (their inbox), so it says nothing
  of whether they can be reached.
- **`undelivered`** is the hub saying that it kept an agent's message from one of its users, who may not hear from the project (disabled,
  or no role on it): `Message`, and `Text`, why, in words the hub chose for the agent. The agent gets a notice from `egzo` that names the message, its start and the reason, and says how to send
  it again. A question or request is closed as `failed`; a result stays as the agent closed the request; an update gets no notice. Told
  twice, it is one notice. Only an agent's message to a `user:` can be reported.
- **The `events` feed** follows the control sidecar's event stream. It begins after `FeedStart.After`, the sequence number of the last
  event the hub has, so a link that was away resumes where the hub is and loses nothing. A hub that never read the feed says -1: only the
  events to come, and the first is a `start` event whose `Seq` says where that is, which the hub keeps like any other, so a feed opened
  again before anything else came misses nothing either. A hub that cannot tell where it is ends the feed rather than guess. An event of a
  log that began again (the control volume made anew) has a smaller number than the hub's: the link sends the whole new log.
- **What the feed carries.** Every event worth showing (no `state`). A message says who it went from and to (`Actor`, `To`),
  its kind, what it is about (`Re`), and its `Subject`, text and choices, **whoever sent it**: what agents say to each other and
  to the operator goes to the hub too, which keeps every message of the project as its record of who asked what
  ([the hub](../hub.md#the-record-of-messages)). `AgentID` and `AgentName` name the agent involved (the id is the reference;
  the name is for display only), and every agent address (`Actor`, `To`) is `agent:<instance id>`, `user:<id>`, `operator`
  or `egzo`. The `events` verb, which the web UI's timelines ask, carries no message text at all. What an agent did to an
  agent it spawned is an event `agent.spawn` (its `Text` the template), `agent.start`, `agent.stop` or `agent.rm`, with the
  `AgentID` it is about, its `AgentName` for display, and the `Actor` `agent:<parent instance id>`: the hub keeps it in its
  audit log.
- **Agents in the `project` feed** carry `ID` (the instance id), `Name` for display, `Actor`, who spawned each (`agent:<parent
  instance id>` for an agent's child), and `Principal`, who it works for in the end (`ai.egzo.principal`): for an agent an agent
  spawned, its parent's principal. Permissions go by the principal. Every operation, message, job event and denial in the
  protocol carries the agent's instance id; names travel beside them for display only.

## Jobs

A job is one bundle an agent asks a person to approve, once (#362, #364). The hub decides who approves it (#367), and the
link carries the decision:

- **`approve_job`** carries `Job`, the request's `Request` (the sha256 the person approved) and `Actor` (`user:<id>`). The link
  asks the control sidecar, which refuses a hash that is not that request's and marks the decision **approving** while the link
  mints the job's proxy credential (#422); the decision is **approved** only once the mint succeeded. While approving, the agent
  cannot cancel and nobody else can decide, and a mint that succeeds but cannot be recorded is revoked at the proxy. One approval
  covers exactly one run.
- **`deny_job`** carries the same, and `DeniedReason`, an optional why that reaches the agent as a message.
- **`kill_job`** carries `Job`, `Request` and `Actor`: a person stopping a job that is running (#366). Control checks that the
  request is the one they approved and that the job is running; the link kills the container, and the agent gets a message saying so.
- **The requests reach the hub** as `job.request`, `job.approved`, `job.denied` and `job.cancelled` events on the `events` feed
  (core). Each carries the requesting agent's `AgentID` and `AgentName` and a `Job`: the job template, the image pinned to its
  digest at `project up` (`reference`, the repository at the digest), the request hash, the timeout, the resource limits and the runtime, the main command, the bundle's file names, the
  secret references and service names, `description` (the agent's description of what the job does and why, on every event),
  `denied_reason` (the approver's or egzo's reason on `job.denied`), and `reason` (the non-denial end reason: why a killed run
  stopped or why a done job did not run). `job.request` carries `bundle` (`Files` contents), and the hub verifies it against
  `request` before storing it. The hash covers the template, the reference, the egress profile, the timeout, the resource limits
  (`cpus`, `memory`, `pids`, effective: a template without `pids` carries the default 4096), the runtime, the command, the files,
  the secrets, the services and the description. No secret value is ever a field. A run adds `job.running`, then `job.done` or
  `job.killed`, with the command's `exit` code, `output_hash` (sha256 of all its output), `stdout`, `stderr`, `output` (the first
  8 KB of each stream in engine order) and `output_clipped` when a stream was cut. The hub checks an unclipped output against
  `output_hash`, stores the output, and shows it only to the project's admins and owners; it is not in a push notification, inbox
  preview or event feed other roles read.

## Services

**`services`** answers what the project's agents reach services with ([the hub](../hub.md#services)), read from the spec snapshot `up`
stored and from the proxy: `Services`, each service of the egress profiles with its `Hosts`, `Paths`, `Kind` (`oauth`, `header`,
`placeholder` or `none`), `Secret` (the vault secret's reference, never its value), `Header` or `Placeholder`, the `Profiles` that have it,
and an OAuth service's `SignIn` as the proxy keeps it (`state` none, live or ended, `ended`, `expires`). A name two profiles define
differently is there once per definition. `Templates` says by template its `Profile`, the `Services` of that profile and `Model`, the
service its harness uses for the model: the sign-in its client keeps (`stack.SignInServices`, the one spawn gives), or else the services
that cover a host its harness calls its model on with a credential (`stack.ModelServices`). `SignInError` says why the proxy could not
tell the sign-ins' states. Names and states only: nothing of a token or a secret's value crosses the link. It is part of `core`
([Features](#features)).

## Resources

**`resources`** says, for each of the project's agents, `AgentID` (the instance id) and `AgentName` (for display), `Runtime` as
`engine/runtime` (`docker/runc`, `docker/kata`: the
container's `HostConfig.Runtime`, or the engine's `DefaultRuntime` when it names none), and the limits from the container: `Memory` in bytes
and `CPUs`, absent when there is none. Podman's Docker API says `HostConfig.Runtime: "oci"` for a container under its default, which the
link takes as `DefaultRuntime`; it says the engine alone when neither names one. A container's runtime and limits never change: the link
inspects each container once and keeps them while it is listed. A running agent has `Usage`, from one reading of `GET /containers/{id}/stats?stream=false`,
counted as `docker stats` counts it: `Memory` less the inactive files (cgroup v1's `total_inactive_file`, v2's `inactive_file`), and
`CPUs`, the CPUs used between that reading and the one before it. Docker sends that earlier reading (`precpu_stats`) with a single one.
Podman (5.x) does not: it fills `precpu_stats` only for a stream, so a reading has no `CPUs`; its `memory_stats` has no `stats`, as
its `usage` already leaves out the inactive files. The agents are read in parallel, eight at a time, and one whose stats take over five
seconds has no `Usage`. It is the feature `resources` ([Features](#features)).

## AHP mode

An agent spawned in AHP mode (`egzo agent spawn --ahp`, or **Rich UI** in the hub; [#227](https://github.com/egzo-ai/egzo/issues/227))
serves the chat of its main session over the [Agent Host Protocol](https://github.com/microsoft/agent-host-protocol), inside its own
container, on its loopback. The link carries it to the hub; AHP carries chat only, and egzo's verbs stay as they are.

- **`published`** says, in `AHP`, which templates' harnesses have an AHP mode, and whether the terminal stays in it (`{"oc":
  {"Terminal": true}, "cc": {"Terminal": true}, "pi": {"Terminal": true}}`). Only these take `AHP` on **`spawn`**. A spawn in AHP mode gives the instance `EGZO_AHP=1` and the label
  `ai.egzo.agent.ahp`, and the project's agents say `AHP`.
- **`ahp`** (`Agent`, `ReadOnly`) runs `egzo agent ahp` in the agent's container, as `attach` runs `egzo agent attach`: no new port,
  no new path into the container. After the `Done`, the stream is lines of JSON both ways: AHP's JSON-RPC 2.0 messages, and egzo's
  notification of the main session, `x-egzo/mainSession` (`{"session", "chat"}`), sent once the agent's AHP server lists it (so it can be
  subscribed to at once) and whenever it changes.
- **The filter.** The link lets through only what concerns the main session's chat: `initialize`, `ping`, `subscribe` and
  `unsubscribe` of the root channel and of the main session and its chat, `reconnect` naming only those channels, `listSessions` (its answer cut to the main session),
  `fetchTurns` of the main chat, and `dispatchAction` in the main chat of a prompt (`chat/turnStarted`), a cancel (`chat/turnCancelled`),
  a pending message, an approval of a tool call (`chat/toolCallConfirmed`) or an answer to what the agent asks (`chat/inputCompleted`). Anything else (`resource*`, which reads files, terminals, changesets, creating or disposing sessions and chats) is
  answered by the link with an `egzo:` error and never reaches the agent. With `ReadOnly`, nothing is dispatched. What the server says
  about another session does not reach the hub, nor does an answer whose id matches no request the hub has pending (never asked, or
  answered already), which the link drops and logs.
- **The feature** is `ahp-preview` ([Features](#features)), experimental: a hub offers AHP mode, and asks `ahp`, only of a link that has
  it, and `Published.AHP` then says which templates have it.

## Versions and features

Link and hub are released apart and run on different machines; the CLI, the control sidecar and an agent's image can be of different
releases too, until `egzo project up` and a new spawn bring them together. Each side says out loud what it supports, and nothing is
decided by a release number.

### Features

**A feature is a named piece of the protocol.** Each side announces the features it supports, and a feature is used only when both sides
have it. A feature one side lacks turns off that feature, with a reason that names the side to upgrade, and nothing else: the connection,
the project and every other feature go on. **`core` is the one every connection needs**: a hub and a link with no version of `core` in
common refuse each other at the handshake, and say which side to upgrade.

**The features of 1.0** (`hublink.Features`; a plain name is version 1):

| Feature       | What it is                                                                                                       |
|---------------|------------------------------------------------------------------------------------------------------------------|
| `core`        | the `project`, `status`, `audit` and `events` feeds; `project`, `published`, `spec`, `logs`, `spawn` (with its task, `Unattended` and the starter's name), `start`, `stop`, `remove`, `events`, `services`. Required |
| `messages`    | `send`, `resolve`, `undelivered`, and `people`                                                                   |
| `files`       | `workspaces` and `files`                                                                                         |
| `terminal`    | `attach`                                                                                                         |
| `previews`    | `forward`, and the preview address in the verdict                                                                |
| `resources`   | `resources` ([Resources](#resources))                                                                            |
| `jobs`        | `approve_job`, `deny_job`, `kill_job`; `job.request` carries the description and bundle, end events carry the clipped output, and the hub keeps the audit record ([Jobs](#jobs)) |
| `git-identity` | a spawn's `GitName`, `GitEmail` and `GitCoAuthor`: the commit identity fixed at spawn for a template with a git workspace, or that can spawn one that has |
| `ahp-preview` | `ahp`, a spawn's `AHP`, and `Published.AHP` ([AHP mode](#ahp-mode)). Experimental: no promise between releases. AHP's own version is agreed inside AHP's `initialize`, and is not in the name |

- **Who says what.** The link says its features in its `Hello` (`Hello.Features`), less what the project turned off, which it names in
  `Hello.Off`. The hub says its own in the verdict that approves the project (`Verdict.Features`), like its release, and in no other: a
  stranger, or a link the hub turned away, does not learn them.
- **What is in use** is the features both have (`hublink.Common`), and of a feature with versions the newest both have
  (`hublink.FeatureVersion`). The hub decides by `Peer.Features()` and `Peer.FeaturesOff()`, and by nothing it works out again from the
  Hello; the link by what it heard in the verdict.
- **The hub** asks a verb only of a feature in use: a `Peer` method of a feature that is not fails at once with `hublink.Unsupported`, and
  opens no stream. The hub keeps what is off for each connected project (`hublink.Off`) and shows it: a **Features off** banner on the
  project's page, **N off** on Settings, Links, `featuresOff` (`[{"feature", "side", "reason"}]`) and `features` (what is in use) in the
  API, 409 `feature_off` for what needs one. The web app disables what needs a feature that is off, with the reason in its tooltip (no Rich
  UI without `ahp-preview`, no files without `files`, no terminal without `terminal`, no preview link without `previews`, no git identity without `git-identity`). A link without
  `messages` is not told who started its agents.
- **The link** pushes only the feeds in use (all of them are `core`), and keeps what the hub lacks in its status: `egzo ps` and
  `egzo project check` say `linked to https://hub (egzo 1.1.0) as …; off: files (the hub does not have it: upgrade the hub)`, or
  `off: files, previews (the hub does not have them: upgrade the hub)`. What the link lacks (a newer hub's feature) is shown on the hub
  only. A link answers whatever it knows; a hub that asks for a verb of a feature not in use breaks the rule, and gets `no verb`, or the
  project's refusal (below).
- **Names** are lower case, `[a-z][a-z0-9-]*`, with an optional `_vN` for the Nth version of one feature (`messages_v2`). A peer's list is
  untrusted: at most 64 names of at most 32 bytes are taken, and a name that is not one is dropped.

### A project turns a feature off

A project can turn off any feature but `core`, in its file:

```yaml
features:
  off: [files, previews]
```

`egzo project check` refuses `core` and a name that is no feature. The link does not offer what is turned off (it names it in
`Hello.Off`), and **refuses its verbs whatever the hub asks**: `files is turned off by this project (features.off in its egzo.yaml)`. The
hub shows that reason, with the side `project`, on the controls it disables, and on Settings, Links as **files turned off**; it is the
project's choice, so the **Features off** banner, which is about what an upgrade would bring, leaves it out, and so does the link's status.
`egzo project up` passes the list to the link (it is part of the link's configuration, so a change recreates it).

### The rule for a change

- **A breaking change bumps that feature only**, with a `_vN` suffix: `messages_v2`, `core_v2`. Turning a feature off in `features.off`
  turns off every version of it. Each side announces the versions it keeps
  (a hub with `core` and `core_v2` takes links of either), and uses the newest both have. A version one side lacks is not off while both
  have another version of the feature (`core_v2` is covered by the `core` both have); once no version is common, the feature is off, or for
  `core`, the connection is refused. An old version goes at a later release, which is a removal.
- **An extension someone may want off is a feature of its own**: `files-write`, `previews-share`. It can be off on one side, or turned off
  by a project, and the base feature goes on.
- **A field that is harmless when ignored needs no feature**: a hint, something only shown, rides along with the feature it belongs to.
- **Removing a feature** is no longer announcing it: a peer that still has it sees it off, with the reason.
- **The protocol version is only the frame of the handshake** (`Hello`, `Greeting`, `Proof`, `Verdict`): what two releases need to find
  out what each supports. A hub and a link of another version do not talk (`hublink.Supported`), and say which side to upgrade. Which
  releases talk is which have a `core` in common.

| A change | What it takes |
|---|---|
| `resolve` answers differently (a resolution can be changed) | `messages_v2`; a hub keeps `messages` for older links |
| writing files from the hub | `files-write`, a feature of its own a project may turn off |
| paged listings of workspaces and files | `files_v2` |
| a terminal with another frame format | `terminal_v2` |
| events with another schema | `core_v2`; a hub keeps `core` until no link it takes is that old |
| schedules, a new subsystem | `schedules`, a new feature |
| approving a denied host from the hub | `network-approve`, a new feature |
| a job's description, bundle and output kept by the hub | `jobs`; the job protocol carries them, changed in place before 1.0 with no new feature |
| AHP itself moves to a new upstream version | nothing: AHP agrees on its version in its own `initialize`, inside `ahp-preview` |

### The control sidecar and the CLI

The CLI talks to a project's control sidecar, which `egzo project up` made, perhaps with an older egzo. The link and the control sidecar
come from one image, made by one `up`.

- **The control sidecar says what it is**: `GET /v1/about` on its operator API answers `{"Release", "Core"}`, its egzo release and the
  version of its core (`internal/control/about`): what every client of it stands on, its operator API and its status log, which a breaking
  change bumps. It has no feature list. A sidecar that answers `404` is of a release from before it said so.
- **`egzo ps`** shows it on the control sidecar's row, when it differs from this egzo: ``egzo 0.9.0, older than this egzo (1.0.0): run
  `egzo project up` ``, with its core when that differs (``; its core is version 1, this egzo's 2``). **`egzo system check`** looks at the
  control sidecar of every project on the engine and warns for each one that is not this egzo's, with the project's directory and the fix,
  and for one it could not ask (not answering in 10 seconds).
- **The link** asks the control sidecar the same, once per sidecar, and says it with the project: the control service's `Asked`, `Told`,
  `Release` and `Core`. The hub uses it to tell an **outdated control sidecar** from a broken log: a project whose control sidecar writes
  no status is `unavailable` after 90 seconds, with why: a sidecar that does not say what it is is older, so `egzo project up`; one that
  says writes status, and its log cannot be read, so the engine's log driver (`egzo system check` on the project's machine).
- A status line carries its format, `v`. A line of another format is an error that says to update the hub.

### Images

- **`up` recreates a sidecar whose image was rebuilt** under the same tag: the plan compares the image a sidecar runs with the one its
  tag names on the engine now, not only the tag, so a rebuilt `egzo:dev` or a re-pulled tag reaches the sidecars at the next `up`.
- **Every egzo image says the release that built it**, in the label `ai.egzo.release`: the egzo image and the harness images (the harness
  base sets it, and an image `FROM` one of them inherits it). `egzo ps` points out an agent whose image was built by another egzo than this
  one, in its status (`image of egzo 0.9.0; this egzo is 1.0.0`), and so does the hub on the agent (`imageRelease`). It is a hint: the agent
  runs, and a new spawn of a newer image is the fix. `Stale` stays what it was: the template changed.

### Releases

Each side's release is for people, and nothing is decided by it:

- The link says its own in `Hello.Release`. The hub shows each project's release and marks one older than its own.
- The hub says its own in `Verdict.Release`, only in a verdict that approves the project: after the link proved its key, and never to a link it
  turned away or refused. Anyone who opens `/link/v1` reads a `Greeting`, so it says the hub's protocol version and not its release or its
  features. The link keeps the release in its status, `linked to https://hub (egzo 0.5.0) as …`, and logs it when it changes.

### Refusing

- **A hub refuses a link with no `core` in common**, and says which side to upgrade: "the hub has core_v2 and the link core, and they have no
  core in common: upgrade the project (a newer egzo, then `egzo project up`)"; the side whose newest core is the older is the one to upgrade.
- **Both sides refuse a peer of another protocol version** (`hublink.Supported`): "this hub speaks protocol 3 and the link speaks 2: upgrade the
  project …". A link refuses a hub of another version even if the hub would take it: "the hub speaks protocol 3 and this link speaks 2: upgrade
  the project …", and says so in its proof (`Proof.Refused`). Protocol version 2 is the breaking change in which every agent reference
  (project records, operations, messages, jobs, denials, audit) is the instance id, with the name beside it only for display; a link or
  hub of version 1 is refused. A link that hears an approving verdict with no `core` in common refuses too.
- **The handshake keeps its shape** from one protocol version to the next (Hello, Greeting, Proof): it is how two versions find out that they differ.
  A hub that refuses a link still sends its challenge, and a link that refuses, or is refused, proves its key without a code. The hub then knows
  which project it is: it lists it as **incompatible**, with the reason and the release it said it runs, until one of its connections is held. A
  stranger's refusal leaves nothing, and a link of an older egzo that hangs up at the refusal is only refused.
- A refused link is `incompatible` in `egzo ps` and `egzo project check` (which fails), with the reason and no release of the hub's:
  `incompatible with https://hub: the hub has core_v2 and the link core, and they have no core in common: upgrade the project …`. It dials again once a minute, so that an
  upgraded hub is found by itself; `egzo project up` makes it dial at once. Nothing it asks runs, and it pushes nothing.
- A project that writes no status is `unavailable` after 90 seconds, and its running agents show as running, never "starting". That covers the symptom that started
  this: the hub once showed an agent as **Starting** for ever, because an older control sidecar answered `404` and the error was swallowed.

The hub does not talk to a control sidecar. The link does, and `up` makes both from one image, so they are one release; what the hub sees of the
control sidecar is what the link says of it, above.


## Roles and invites

Built, as [hub-access.md](../hub-access.md) describes. What the text below left open:

- An invite lives 7 days. A link code that finds its maker's quota used up is refused and stays good, like one of a key already registered.
- An owner's unlink forgets the project outright, so its key is unknown and the link hears it is not registered. Revoke, which keeps the record and refuses
  the key, stays the operators'.
- An operator with no role sees the project page and its Members, and nothing else: not the timeline, the tasks or the spec either. They grant themselves a
  role, and can make somebody the owner only of a project with none: for anything else they are an owner first.
- A viewer's role is not shown to them: the project is not found, as for a stranger.
- What a quota counts is who connected a project, not who owns it now.
- A local account signs in with `EGZO_LOCAL_LOGIN` on, and there is no password reset.

**Signing in is not enough: an invite is required.** With a company-wide provider, an account for everyone who signs in would be everyone in
the company. So a person needs a sign-in **and** a valid invite, and an account without one is refused.

- An invite is a link with a one-time code: single use, expiring, revocable. It carries what it grants: a role on a project (sent
  by the project's owner), or the flags below (sent by an operator).
- It is redeemed by whoever signs in with it, by password or single sign-on. Nothing is matched by email
  ([hub-access.md](../hub-access.md)).
- A person from outside (the viewer of a preview) needs an account: the invite is also how they get one, as a local account made from it.

Roles are assigned on projects:

- **owner**: can destroy the project, which on the hub is **unlink only**: the hub forgets it and refuses its link. The project
  keeps running on its machine until someone runs `egzo project down` there; the hub never does. Can grant (invite). A project
  keeps at least one owner; an owner cannot remove or lower themselves.
- **admin**: access all agents (operate, attach, logs, network, the audit log), the CLI's included.
- **user**: can spawn their own agents, operate and attach to them, and view their logs and network.
- **viewer**: the web proxy only: a preview of any agent of the project, opened with its link. The link is not guessable but
  shareable ([agent-ports.md](../hub.md#previews)): the agent or a member hands it over. A viewer sees nothing else of the project,
  not even a list of its previews.

Flags on users:

- **operator**: oversees the hub and all its resources: every project, its owners, its agents and their state, the links, the
  users. Manages users, invites, quotas, and revokes any project. To go further (a terminal, logs, a project's network), an
  operator grants themselves a role on the project, audited and shown on its Members tab like any grant. The starter account
  `admin` is an operator.
- **project quota**: how many projects the person may connect to the hub. 0 cannot create. Operators bypass it. It can be
  over-subscribed: lowering a quota under what a person already has removes nothing, it stops new ones.

A person disabled by an operator loses everything at once. Their projects stay linked, so a project can be left with
no valid owner: the operators see it, and grant a new owner or revoke it.

## What was tested

Run on 2026-10-31 on Docker 29.1.3 with runc. The clients and proxies ran in containers on one machine.

### The link as a sidecar

A probe in a container with the socket mounted and a sidecar's settings (`--cap-drop ALL`, `no-new-privileges`, read-only root,
a tmpfs on `/tmp`, a network of its own) did everything the link needs: list, an internal network, create and start a container,
follow events and logs, exec with stdin and stdout (8 MiB through `cat`), stop and remove, and outbound HTTPS.

- **The sidecar user cannot open the socket as it is.** `65532:65532` is refused (`660 root:docker`). `65532:<socket gid>` and
  `--group-add <socket gid>` both work: the link keeps a non-root user and needs the socket's group.
- **For step 2:** `up` must learn the socket's group and its path on the engine's host. A CLI on another machine cannot `stat` it.
  Not tried yet.

### The connection

The client dialled through `HTTPS_PROXY`, and the hub's side and the link's side both opened streams.

| In the way | Result |
|---|---|
| Caddy | passes, no configuration |
| nginx with `Upgrade` and `Connection` headers | passes |
| nginx with a plain `proxy_pass` | refused: 426 |
| Squid, CONNECT | passes |
| Squid, CONNECT with Basic auth | passes with the credentials in `HTTPS_PROXY`; 407 without |
| Squid, TLS inspection (default) | refused: 426 |
| Squid, TLS inspection with `http_upgrade_request_protocols websocket allow all` | passes |

The client skipped certificate checks here, so trusting an inspecting proxy's CA is untested. NTLM and Kerberos proxies are too.

| | yamux 0.1.2 | smux 1.5.58 |
|---|---|---|
| 200 streams opened by the hub, through Caddy | 597 ms | 372 ms |
| half-close | `Close` | `CloseWrite` |
| throughput through Caddy | 456 MB/s | 517 MB/s |
| round trip beside a bulk download, 30 ms and 50 Mbit (p50, p99) | 30 ms, 171 ms | 30 ms, 170 ms |
| a stalled stream | stops at its window, others unaffected | the same |
| silent path noticed, keep-alive 15 s | 17 s | 52 s |
| licence | MPL-2.0 | MIT |

**yamux is the choice.** The two perform alike. yamux noticed a dead path sooner with no tuning beyond the interval (smux's timeout
was set to 30 s and could be lowered), and half-close, which `egzo agent forward` needs, is its plain `Close`.

What the link must do, whichever multiplexer:

- **Keep-alive is required.** Without it nginx cut an idle connection at its default 60 s, and a silent path was not noticed in
  120 s. Use 15 s.
- **Explain a 426**: it means something between the link and the hub dropped the upgrade, usually a reverse proxy without the
  headers, or an inspecting proxy. The docs carry the nginx lines.
- **Take the proxy from the environment**, credentials included: `up` must hand `HTTPS_PROXY` to the link.
- Use HTTP/1.1 for the upgrade, no WebSocket compression, and no read limit on the WebSocket: yamux frames its own data.

### Left for the later spikes

Partial notes, not conclusions:

- **Rootless Podman**: `65532:65532` is refused and root in the container worked. Events and log following returned nothing on the
  test machine under `journald`, from the host too, and worked with the file backends.
- **gVisor**: a container under default `runsc` could not connect to the mounted socket. With `--host-uds=open` it did, with the
  socket's group as the primary gid (`--group-add` was not enough). Outbound from a user-defined network failed: open.

## Alternatives considered

- **Keeping the engines next to the links**: two opposite implementations of everything the hub does. Rejected.
- **The link as a host service** (`egzo hub connect`, a systemd unit using the CLI's own engine connection): no socket mount,
  works with gVisor, one per machine. But it is installed and kept running apart from the projects, whose lifecycle it does not
  follow, and "a project connects itself" becomes "a machine does". Kept as the fallback if the sidecar fails the spike on
  rootless Podman.
- **The control sidecar as the link**: it is on every agent's network, and giving it the engine would make a container the
  agents talk to root-equivalent. Rejected.
- **HTTP/2 instead of a WebSocket**: cleaner streams, but common reverse proxies do not pass long bidirectional HTTP/2 streams to
  a backend.
