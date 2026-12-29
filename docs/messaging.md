# Messaging: talking to agents, and agents talking to each other

See [managing projects](managing-projects.md) for the rest of the CLI.

Everything people and agents say to each other is a **message**, kept by the control sidecar. The terminal only
ever gets a short fixed line that announces a message; the agent fetches the text with a tool. Nothing a message
contains can be typed into the terminal, so a message cannot pretend to be you. The one exception is not a message: the
[task](#who-started-an-agent) the person who spawned an agent gave it, typed once as its first prompt.

## Names and ids

Every agent reference egzo stores, sends or compares is the instance's durable id, the ULID in `ai.egzo.instance-id`,
written `agent:<instance id>` in an address. A name is a label for people to read and type. A name can be given to another
instance later; an id never is.

- The CLI and the MCP tools take a name (`egzo agent rm coder-1`, `message(to: "agent:coder-1")`) or the id
  (`agent:<instance id>`). The CLI or the control sidecar resolves a live name to that agent's instance id at that
  moment. A name that no live instance has is refused; an id of a removed agent fails with "that agent was removed".
  A later instance of the same name is another agent with another id and inherits nothing.
- Messages store `from` and `to` as `agent:<instance id>`, `user:<id>`, `operator` or `egzo`. When an agent reads a
  message, `from` and `to` show the live agent's name, and `from_id` and `to_id` carry the instance ids for replies;
  `egzo message ls` shows names too. Control events, the hub's link and the audit trail carry `agent_id` (or
  `AgentID`) and the name beside it for display only, never a name as the reference.
- The container's `ai.egzo.actor` is `agent:<parent instance id>` for an agent's child, `user:<id>` for a hub user's
  agent or `operator` for the CLI; `EGZO_AGENT`, the proxy credential's user name and `HTTPS_PROXY` hold the instance id,
  and `EGZO_AGENT_NAME` holds the name for the harness prompt. `egzo ps` shows the actor address.

## Sending a task

```console
$ egzo message send coder-1 "Fix the flaky checkout test, then open a PR"
$ egzo message send coder-1 --subject "Flaky checkout test" "It fails one run in ten on CI: ..."
$ egzo message send coder-1 "Stop, use the v2 API instead" --interrupt    # stops what it is doing first
$ egzo message send reviewer-1 "Review PR 88" --wait                      # block until it answers
$ egzo agent spawn coder issue-412 -m "..." --wait                      # spawn, send, and wait
```

A message waits in the queue until the agent is idle, nobody has typed in its terminal for a while (30 s by default)
and the harness is ready. Only keys count as typing: what a terminal sends on its own (focus events when its window or tab gets
the focus, mouse reports, answers to the program's queries) does not. Then a line like `check egzo message m3f... and handle the request for me.` is typed in, and
the agent fetches and answers it. If it does not fetch it within a minute, the line is typed again, up to three
times, after which the message is marked `unconfirmed`. A message for a stopped agent waits until it runs again.

**A subject.** Every message has one: a short line people read in `egzo message ls`, in the hub's Activity tab and in a Rich UI chat,
without opening the message. An agent names every request it sends (the `message` tool requires a `subject`, one line of plain text, at
most 120 characters). A person may leave it out (`--subject` is optional, and so is a chat platform's subject line): egzo takes the
start of the message's first line. What answers a request (a question, an update, the result) carries its subject as `Re: ...`. The
subject is the sender's words like the text, so it is never typed into the terminal either.

`--wait` prints progress notes to stderr and the answer to stdout. Exit codes: 0 done, 3 declined, 4 failed (for example, the
instance was removed), 5 the `--timeout` passed (the message stays open).

## What agents can do

Agents get an `egzo` MCP server with these tools:

| tool | use |
|---|---|
| `list_messages` | what the agent owes: open requests and questions, unread replies and updates; and under `sent`, what it asked of others and still waits on, with its state (`queued`, `announced`, `fetched`, `unconfirmed`, `resolved`), the latest update, and once resolved the reply to read. A message a person archived is still listed under `sent` with `archived: true`, without a resolution or notice; the agent can resolve it to clear it, and the control log eventually drops closed messages (7 days, or sooner under log pressure). What is said on what the agent asked (the reply, a question back, an update) is listed at once; new work only once it was announced |
| `get_message` | read a message addressed to it |
| `resolve` | close a request or question with a result (`done`, `declined`, `failed`); also one the agent sent a person that no longer needs an answer (below) |
| `update` | a progress note for whoever asked, announced to it like a reply while the request is open; only the latest update on a request is announced |
| `ask` | ask the sender a question, with optional `choices`; the answer comes back as a reply |
| `message` | send a new request to the operator, a person or another agent, with a `subject` and, to a person, optional `choices` |
| `status` | one line on what it is doing, shown by `egzo ps` and in the hub; also how it says it is stuck (below) |
| `agents` | the other agents, with their template, harness, activity, who started each and whom each works for; every template, with what its agents may spawn and run; under `you`, your template, who started you, and what you may spawn and run; `job_templates` holds the jobs you may request, with each one's image, timeout, egress, effective resource limits (including the default pids), and what secrets and services it allows |
| `run_job` | ask a person to approve running a bundle of files once, in a throwaway container; only an agent whose template has `jobs:` gets it. It takes a required description of what the job does and why, checks the request and returns a job id, and the request waits for an approver. The template's image, timeout, egress and resource limits, the bundle and the description are what the approval covers and the hub keeps in its audit record |
| `cancel_job` | withdraw a job request of yours that is still pending |
| `jobs` | the job requests you made, newest first, and where each stands: pending, approved, running, done, denied (with the `denied_reason`), cancelled or killed |
| `access` | what it may reach: its egress profile, the hosts it allows, each service and how to use its credential, the ssh servers (`egzo agent access` says the same) |
| `expose` | open one of its declared ports for the hub or for the local machine, and get the address |
| `unexpose` | close it |

When `egzo project up` changes what a running agent may reach (a host allowed or taken away, a service, an ssh server), the
agent gets a request from `egzo` that says what changed, and `access` answers the new state at once. An agent whose access did
not change gets nothing; a new agent gets its access without a message. An agent has at most one such request open: a later
change closes the one it has not resolved and says everything that changed since. Nobody can send a message to `egzo`.

## Who started an agent

Every agent is told who started it, the person to turn to: `operator` for an agent spawned with the CLI, a hub user (`user:<id>`, by
name) for one spawned in the hub, or the agent that spawned it (`agent:<parent instance id>`, see below). `agents` shows it under
`you.started_by`, and who started each other agent under that agent's `started_by`, as `{id, name}`: the creating
user's or spawning agent's id, and the name for display. Each agent in `agents` also carries its own `id` (instance id)
and `name`.

A hub user is always reachable: what an agent sends them waits in their [inbox](hub.md#the-inbox), and a
[notification](hub.md#notifications), when they turned them on, only tells them. An agent is never told ahead of time whether a person can
be reached. A message to a user who is disabled or holds no role on the project bounces: the agent gets a notice from `egzo` for that
message ([not delivered](hub.md#not-delivered)).

An agent that cannot go on without an answer says what it is waiting for on its status line, for example `Waiting for decision on
what branch name to push. Joe is unreachable.`, so the people who watch the project see it in `egzo ps` and in the hub.

**Choices.** `message` to a person, and `ask`, take optional `choices`: short answers the person picks in one click, the one the agent
recommends first (the hub's inbox shows them as buttons, the first highlighted). A picked choice comes back as the reply's text,
with outcome `done`; the person can still write their own. The tools and the system prompt tell agents to offer them.

**Closing what it asked.** An agent can close its own open request or question to a person (`operator` or `user:<id>`) with `resolve`,
when it no longer needs an answer, for example because the person answered in the chat. The person gets its text as the resolution, and
the inbox moves the message to the archive. A person can also archive a message in their inbox without answering it: the agent is not
notified, and the message stays in its list, marked `archived` in `list_messages`, until it is resolved or the control log drops closed
messages. What an agent sent another agent is not its to close.

**A task to start on.** Spawning in the hub can give the agent a task:
- Typed as its first prompt, once, as soon as the agent takes input, as if the person had typed it in its terminal. It does not wait
  for a quiet terminal: until it is typed, whoever attaches read-write waits (`egzo: the agent is starting and gets its task
  first...`), at most two minutes, so the task is always the first prompt. Read-only clients watch as usual.
  It is the one free text egzo ever types, kept apart from the event log; nothing goes to chat. (OpenCode in AHP mode gets it, like
  the other lines, through its server, in its main session: see [AHP mode](harnesses.md#ahp-mode).)
- **Unattended:** sent as a request from the person, and the agent is told they indicated they will not attend the session directly
  (a checkbox, not a lock: they may still attach): it answers them with its egzo tools. An unattended agent needs a task.

An attended agent is told nothing about being attended: it is the normal case.

So agents can hand work to each other (`message` to `agent:reviewer-1`, a typed name the control sidecar resolves to
the live instance id, end the turn until the reply is announced, then resolve their own request). An agent is told not to sleep or loop inside its turn to wait: an agent that never ends its turn is never idle,
so nothing is announced to it; `list_messages` still shows it the reply if it checks. Agents never share a network: messages, a shared directory workspace and the commits of a git workspace (in worktree mode; in
[clone mode](workspaces.md#clone-mode) nothing, unless agents push to the remote) are the only paths between them. Each agent is told its own [workspaces](workspaces.md#what-an-agent-is-told) and how to hand over code;
`agents` gives the other agents' names, templates, harnesses, activity, who started each and whom each works for, and every template
with what its agents may spawn. It never shows a template's workspaces, egress, prompt or env: what an agent needs to know about the
others (for example "to reach service X, ask agent Y") belongs in its prompt.

## Agents that spawn agents

An agent whose template has [`spawns:`](project-file.md#spawns) gets four more tools: `spawn_agent(template, name, subject, task)`
(`template` a listed name or `self`; `name` optional), and `stop_agent`, `start_agent`, `remove_agent` for the agents it spawned, and no
other. `agents` is the one list: it shows every template with `can_spawn` (what its agents may themselves spawn), the caller's own
`can_spawn`, and marks each agent it spawned with `spawned_by_you`. A harness without MCP spawns with `POST /v1/agents`.
The new agent's `actor` is `agent:<parent instance id>` (`egzo ps`, `ACTOR`), its `ai.egzo.principal` its parent's
(`user:<id>` or `operator`, copied down the tree, so in the hub the person who started the first agent owns the whole
tree), it has its own template's access, it has a [Rich UI](hub.md#rich-ui) chat when its parent has one and its
harness offers it (otherwise only its terminal), it gets the task as a request from its parent's address, unattended, and it
stays when its parent is removed. Ownership is by instance id and principal: a child belongs to the parent whose
instance id is in `child.actor == "agent:" + parent.instanceID` and whose principal is the child's. A later agent of the
parent's name is another instance id and owns none of the children the earlier one left. There is no separate parent
label: the actor is the parent's id.

Nobody watches a spawned agent's terminal, so give the template it is spawned from the [`settings:`](harnesses.md#settings) that let its
harness run tools without asking: with its harness's defaults it may stop at a permission prompt and be reported as blocked.

The control sidecar checks the policy and ownership and hands the request to the project's link, which does it and tells the hub through
the events feed (`agent.spawn`, `agent.start`, `agent.stop`, `agent.rm`), for its audit log: it works only in a project linked to a hub.
The tools check the policy and ownership at once, and a refusal is an error; otherwise they answer `accepted` and a request from `egzo`
says how it ended, or that the link did not say within 10 minutes.

## Ports an agent opens

An agent can only serve the ports its template [declares](project-file.md#ports), by name. A declared port is closed until the agent calls
`expose(name, where)`, where `where` is `hub` (a preview people open from the [hub](hub.md); `http` ports in a project that names one) or `local`
(a port on the machine that runs the project; needs [`local_ports`](project-file.md#local-ports)). The answer is
`{name, port, protocol, where, address}`, plus an `id` for `hub`, and `address` is the one place the app can be reached:

| call | answer |
|---|---|
| `http`, `hub` | `https://<id>-<project>.<domain>/`, from the hub |
| `http`, `local` | `http://<host>:<outside>/` |
| `tcp` or `udp`, `local` | `<host>:<outside>` |

Refused: a name that is not declared (the answer lists the names), `tcp` or `udp` for the hub, `hub` when no hub serves the project, `local` when the
project has no `local_ports`, the other `where` while a port is open (close it first), and a `local` port beyond `local_ports.max_exposed` open in the
project. Asking again for what is open gives the same answer.

`unexpose(name)` answers `{ok: true, note}`, and the note says that active connections may remain active until the agent closes its server.

An agent with ports is told them when it starts: which ports, that the servers listen on `0.0.0.0`, that they are closed until `expose`, that it exposes
one only when a person needs it, and which values of `where` this project has. An agent with no ports is told nothing about them.

- A restart of the agent closes what it exposed, because its server is gone and it starts with no memory of it. It exposes the port again, or its prompt
  says to, and a `local` port has the same address; a preview keeps its id too. A new agent with the same name gets new previews. A restart of the
  sidecars changes nothing. It is the entrypoint that tells control of a restart, so a `custom` image that replaces it [keeps its exposures](images.md).

`egzo ps` shows them in `PORTS` as `web:hub,db:local`, and `egzo ps --json` with their address. A stopped agent shows none. To close a port, ask the agent, or stop it.

## Questions from agents

```console
$ egzo message ls --kind question                  # what agents have asked and nobody has answered
$ egzo message ls [--all]           # every open message, and where it stands
$ egzo message reply m3f... "Use the v2 API"
$ egzo message reply m3f... "No, skip it" --outcome declined
```

A message to a person is not typed into any terminal; it waits here until answered. The answer goes back to the
agent as a reply, announced in its terminal like any message. An answer is final: replying again is refused.

## What you see in `egzo ps`

- `ACTIVITY`: `starting`, `idle`, `working`, `blocked` (the harness is stuck on its own UI, such as a login that only a
  person can answer), `stopped`.
- `OPEN`: requests the agent has fetched and not resolved.
- `WAITING`: it has asked a question nobody answered.
- `ACTOR`: who started the agent: `operator`, `user:<id>`, or `agent:<parent instance id>` for an agent's child.

An agent with [background tasks](harnesses.md#background-tasks) running is `idle` here: the hub shows the tasks.

Hooks (Claude Code) or a plugin (OpenCode) provide the activity ([harnesses](harnesses.md)). For a `custom` image, quiet output means idle.

## Limits

At most 20 open requests per recipient, threads at most 8 messages deep, and 30 messages a minute per sender, so a
loop between two agents ends on its own. One sender (an agent, `operator` or a `user:`) holds at most 5 of an agent's 20 open requests,
so a busy or looping sender cannot keep everyone else from reaching it. A message to a person goes to one the project knows:
`operator`, a hub user the hub lists for the project, the person who started one of its agents, or the other party of the thread it
answers; anyone else is refused (404). A send refused by a limit still counts toward the sender's 30 a minute. A refused message says which limit it hit: the recipient's
20, or the sender's 5 with that agent; it is accepted again once the agent resolves one. A message is at most 16 KB, and every tool that sends a text says so in its
description (the limit is one constant, `maxTextSize`): an agent knows it before it meets it. `egzo events` streams everything as JSON
lines if you want to watch or script it.

**How long messages are kept.** The event log is compacted when it reaches 64 MB. Compaction drops a closed message (a request or
question once resolved, with its result; an update; a reply to a person) with all its events once it is 7 days old, and the oldest
closed ones sooner if the log would still be over half its size. Requests and questions still open are always kept. The hub keeps its
own record of what reached people.

## Tuning

Timings can be set per agent:

```yaml
agents:
  coder:
    harness: claude-code
    inject:
      human_quiet: 10s     # how long nobody may have typed before a line is typed in
      ack_timeout: 90s     # how long to wait for a fetch before announcing again
```
