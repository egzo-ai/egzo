# Messaging: talking to agents, and agents talking to each other

See [managing projects](managing-projects.md) for the rest of the CLI.

Everything people and agents say to each other is a **message**, kept by the control sidecar. The terminal only
ever gets a short fixed line that announces a message; the agent fetches the text with a tool. Nothing a message
contains can be typed into the terminal, so a message cannot pretend to be you. The one exception is not a message: the
[task](#who-started-an-agent) the person who spawned an agent gave it, typed once as its first prompt.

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

`--wait` prints progress notes to stderr and the answer to stdout. Exit codes: 0 done, 3 declined, 4 failed, 5 the
`--timeout` passed (the message stays open).

## What agents can do

Agents get an `egzo` MCP server with these tools:

| tool | use |
|---|---|
| `list_messages` | what the agent owes: open requests and questions, unread replies; and under `sent`, what it asked of others and still waits on, with its state (`queued`, `announced`, `fetched`, `unconfirmed`, `resolved`), the latest update, since updates are never announced, and once resolved the reply to read. What is said on what the agent asked (the reply, a question back) is listed at once; new work only once it was announced |
| `get_message` | read a message addressed to it |
| `resolve` | close a request or question with a result (`done`, `declined`, `failed`) |
| `update` | a progress note for whoever asked |
| `ask` | ask the sender a question; the answer comes back as a reply |
| `message` | send a new request to the operator, a person or another agent, with a `subject` |
| `status` | one line on what it is doing, shown by `egzo ps` and in the hub; also how it says it is stuck (below) |
| `agents` | the other agents, with their template, harness and activity; under `you`, who started it and whether they can be reached |
| `access` | what it may reach: its egress profile, the hosts it allows, each service and how to use its credential, the ssh servers (`egzo agent access` says the same) |
| `expose` | open one of its declared ports for the hub or for the local machine, and get the address |
| `unexpose` | close it |
| `spawn_agent` | start a new agent of a template its own template's `spawns:` lists (`self`: its own), with a task; see below |
| `list_agents` | the agents it spawned |
| `stop_agent`, `start_agent`, `remove_agent` | stop, start again or remove an agent it spawned, and only those |

When `egzo project up` changes what a running agent may reach (a host allowed or taken away, a service, an ssh server), the
agent gets a request from `egzo` that says what changed, and `access` answers the new state at once. An agent whose access did
not change gets nothing; a new agent gets its access without a message. An agent has at most one such request open: a later
change closes the one it has not resolved and says everything that changed since. Nobody can send a message to `egzo`.

## Who started an agent

Every agent is told who started it, the person to turn to: `operator` for an agent spawned with the CLI, a hub user (`user:<id>`, by
name) for one spawned in the hub, or the agent that spawned it (`agent:<name>`, see below). `agents` shows it under `you.started_by`.

For a hub user, the hub also says whether a chat bridge can reach them now: they are enabled, may chat with the agents they started,
and have a chat account linked ([bridges](hub-bridges.md)). It says so again when that changes, and the agent gets a request from `egzo`
that says only that they can, or can no longer, be reached, never why. As with access, an agent has at most one such request open.

An agent that cannot go on without an answer says what it is waiting for on its status line, for example `Waiting for decision on
what branch name to push. Joe is unreachable.`, so the people who watch the project see it in `egzo ps` and in the hub.

**A task to start on.** Spawning in the hub can give the agent a task:
- Typed as its first prompt, once, as soon as the agent takes input, as if the person had typed it in its terminal. It does not wait
  for a quiet terminal: until it is typed, whoever attaches read-write waits (`egzo: the agent is starting and gets its task
  first...`), at most two minutes, so the task is always the first prompt. Read-only clients watch as usual.
  It is the one free text egzo ever types, kept apart from the event log; nothing goes to chat. (OpenCode in AHP mode gets it, like
  the other lines, through its server, in its main session: see [AHP mode](harnesses.md#ahp-mode).)
- **Unattended:** sent as a request from the person, and the agent is told they indicated they will not attend the session directly
  (a checkbox, not a lock: they may still attach): it answers them with its egzo tools. An unattended agent needs a task.

An attended agent is told nothing about being attended: it is the normal case. Exactly what an agent gets when it starts, its system
prompt and its first prompt, attended or not, with a task or not, is written out in the spec `specs/project/test_project_start.py`,
and what each harness adds around it in `specs/harness/prompts` ([pinned harness prompts](../specs/README.md#pinned-harness-prompts)).

So agents can hand work to each other (`message` to `agent:reviewer-1`, end the turn until the reply is announced, then resolve
their own request). An agent is told not to sleep or loop inside its turn to wait: an agent that never ends its turn is never idle,
so nothing is announced to it; `list_messages` still shows it the reply if it checks. Agents never share a network: messages, a shared directory workspace and the commits of a git workspace are the only
paths between them. Each agent is told its own [workspaces](workspaces.md#what-an-agent-is-told) and how to hand over code;
`agents` gives the other agents' names, templates, harnesses and activity, nothing more, and each agent is told its own name, template and harness. What an agent needs to know about the others (for example "to
reach service X, ask agent Y") belongs in its prompt.

## Agents that spawn agents

An agent whose template lists templates under [`spawns:`](project-file.md#spawns) starts agents of those templates itself:
`spawn_agent(template, name, subject, task)`, where `template` is a listed name or `self` and `name` may be left out (`<template>-<n>`). A
harness without MCP does the same with `POST /v1/agents` on the agent API. The new agent:

- belongs to the agent that asked: its `actor` is `agent:<parent>`, which `egzo ps` shows in `ACTOR`. Its parent lists it with
  `list_agents` and stops, starts and removes it with `stop_agent`, `start_agent` and `remove_agent`; no other agent can, and the parent
  can touch no other agent.
- works for whom its parent works for: the label `ai.egzo.principal` (`user:<id>` or `operator`) is copied down the tree. In the hub, the
  person who started the first agent of the tree owns the whole tree, administrators as usual ([hub](hub.md)).
- gets the task as a request from its parent, and is told nobody watches its terminal (unattended): it answers its parent with `resolve`,
  and messages `agent:<parent>` when it needs something.
- has its own template's access, never its parent's.
- stays when its parent is removed, and stays its principal's.

Agents never reach the engine: the control sidecar checks the template's `spawns:` and who owns what, and hands the request to the
project's link, which spawns, starts, stops or removes, and tells the hub through the events feed, which records it in its audit log. So
it works only in a project linked to a hub; elsewhere the tools answer that no link is running. A call waits up to 20 seconds; what takes
longer answers `pending`, and the agent gets a request from `egzo` that says how it ended. There is no limit yet on the number of agents.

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
