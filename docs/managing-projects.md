# Managing projects

See also [the project file](project-file.md), [messaging](messaging.md) for `message send`, `message ls`
and `message reply`, and [troubleshooting](troubleshooting.md). [The hub](hub.md) does the daily loop below (spawn, attach,
stop, remove) from a browser; creating and changing projects stays with the CLI. Commands are grouped: `project`, `agent`, `message` and `system`,
with `ps`, `logs`, `exec`, `start`, `stop`, `restart`, `events` and `proxy` at the top. `egzo --help` lists them and `egzo <command> --help` explains each. Commands find
`egzo.yaml` in the current directory or the nearest parent (`-f` names another file, `-p` the project).

## The model

- `egzo project up` converges the project's **infrastructure** (the proxy, the control sidecar, the link of a project with a hub, networks, the CA) to the file
  and **publishes the templates**. It starts no agent, and it never removes or recreates a running instance without `--force`.
- `egzo agent spawn` makes an **instance** from a template. Spawning needs no edit of `egzo.yaml`.
- An instance is named by you (`issue-412`) or by egzo (`coder-1`). A template can be spawned as often as you like;
  each instance has its own container, network, home volume and, for each git workspace it lists, its own worktree volume.

Every project names a **secret key**, kept in a vault: make it once, before the first `up`, and keep it
([the secret key](project-file.md#the-secret-key)).

## The daily loop

```bash
egzo project up                                   # once, and after editing egzo.yaml
egzo agent spawn coder issue-412 -m "Fix the flaky checkout test, then open a PR" --attach
egzo ps                                   # the sidecars and every instance, with what each is doing
egzo agent attach issue-412                     # the real TUI; Ctrl-] detaches
egzo message send issue-412 "Also bump the changelog" --wait
egzo agent rm issue-412                         # when the work is pushed
```

`agent spawn -m` sends the first message (the task); `--wait` blocks until the agent resolves it and prints the answer,
which suits scripts. Messages wait in a queue until the harness is ready.

## Opening an agent's dev server

An agent that runs a server in its sandbox (`npm run dev`, a database) has no address you can reach: it is on an internal network of its own.
You decide which ports it may serve, and it opens them when someone needs them:

```yaml
local_ports: { bind: 192.168.8.242, host: mybox.lan }
agents:
  coder:
    harness: claude-code
    ports: { web: "5173/http", db: "5432/tcp" }
```

The agent runs its servers on `0.0.0.0` on those ports and calls `expose(web, local)`, which answers `http://mybox.lan:20481/`. That is the one
address where the app can be reached, from any machine that can reach `192.168.8.242`. A `tcp` or `udp` port answers `mybox.lan:20482`. A
project with a [hub](hub.md) can open an `http` port for it instead: `expose(web, hub)` answers the preview's address. A port is open for one of
the two at a time.

A local port goes through a small relay, a container of its own that lives as long as the instance: its port stays the same through `agent stop`
and `agent start` and a reboot, and `agent rm` frees it. Between `stop` and `start` a connection just fails. The agent's own network stays internal.
The relay turns away whatever comes from the agent, so an agent reaches nothing through it. Closing a port (`unexpose`) stops new connections; ones that are open last until they close.

The bind address must be on the host when the engine starts at boot. If it is not, the relay fails to start, and the engine can drop
its `local_ports` network ([#551](https://github.com/egzo-ai/egzo/issues/551)); on the next boot it runs publishing nothing. `egzo ps` then
shows no local port that the relay does not publish and says `local ports not published`, and the hub shows none of them either (it can
take until the agent's next status for the hub to show them again once repaired). `egzo project up` repairs the relay without restarting
it or the agent:

- a relay off the `local_ports` network is connected to it, then started if it is down;
- a relay that is down is started;
- a relay that runs on the network but publishes only some of its ports is disconnected and connected again, which drops the connections
  open through it.

A project linked to a [hub](hub.md) heals its relays by itself once `up` has run: when an agent has opened a local port that its relay
still does not publish in two of the agent's status updates at least 5 seconds apart (within about a minute: an idle agent's status comes
every 30 seconds), the link connects the relay to `local_ports` and starts it, under the project's lock, and says
so in its log (`docker logs <project>-link-1`). If the engine refuses (the bind address is still missing), the link warns once and tries
again later, waiting longer each time, up to every 5 minutes. The link never disconnects a running relay: one that publishes only some of
its ports waits for `egzo project up`.

`egzo ps` lists what is open under `PORTS` (`web:hub,db:local`), and `egzo ps --json` has the address of each. See [messaging](messaging.md#ports-an-agent-opens)
for what an agent is told, and [security](security.md) for what a local port gives away.

## Linking to a hub

A project connects itself to a hub: name it in the file ([`hub:`](project-file.md#the-hub)), run `up`, then register it once with a link code. A
**link** sidecar dials out to the hub on one HTTPS connection; nothing on your machine listens, so a laptop or a box behind NAT works.

```console
$ egzo project up
...
link: not registered: run `egzo project register`
$ egzo project register
Link code:
link: linked to https://my-egzo.example.org (egzo 1.0.0) as p1a2b3c4d5e6, owned by alice
```

An operator of the hub, or anybody with a project quota, makes the code, under Settings, Links, and it is good once, for 15 minutes. `register` asks for it without showing it, or reads
it from stdin when that is not a terminal (`egzo project register < code.txt`). There is no flag for it, and it goes to the link through
`engine exec`, so it is never in your shell's history, in `ps` or in the project file. Keep it out of the file: a file can be committed.

`up` never waits for this and never asks for anything: the project runs without the hub until it is registered, and after that the link's key is all
it takes. `egzo ps` and `egzo project check` say where it stands:

| State | Means | `project check` |
|---|---|---|
| not registered | the hub does not know this project: `egzo project register` brings a code. The link does not dial again until you do that or run `up` | warns |
| approved | linked: `linked to ... (egzo <the hub's release>) as ..., owned by ...` | ok |
| revoked | the hub turned it away; the link does nothing the hub asks and does not dial again | fails |
| unreachable | the last try failed, and the link keeps trying, from every second up to every minute | warns |
| locked | the sidecar restarted and has not got the secret key: `egzo project up` brings it | warns |

A code that is wrong, expired or used gets one answer, which does not say which. After a project is revoked, the hub can ask it nothing and the link
pushes nothing, and a code does not help: an operator has to **Forget** it first, and `egzo project register` then makes it a new project on the hub,
with no roles. Once registered, the hub can do what its
verbs say and no more: spawn from the project's own templates, start, stop and remove instances, attach to their sessions, reach the ports agents opened
for it, and read logs, events and the published templates. It cannot run a container, mount a path or run a command of its choosing.

- **Behind a company proxy**, set `HTTPS_PROXY` when you run `up`: it is handed to the link, credentials included, and never shows in `inspect`.
  A proxy that inspects TLS must let WebSockets through (Squid: `http_upgrade_request_protocols websocket allow all`) and the hub's `ca` must name
  its CA. A link that reports `HTTP 426` is being stopped by such a proxy, or by a reverse proxy in front of the hub without the `Upgrade` and
  `Connection` headers.
- **Unlinking:** remove `hub:` and run `up`, or run `project down`. Both tell the hub, which forgets the project, and remove the link's key. A
  project linked again needs a new code, and is a new project on the hub. A project that was revoked stays on the hub as revoked until an operator
  forgets it: `down` says so.
- **The link's key** is an Ed25519 key on its volume, sealed with the [secret key](project-file.md#the-secret-key). It is what the hub knows the
  project by. `egzo project rotate-ca` moves it to the new secret key while the link runs and holds it; a link that restarted is locked and cannot
  follow, so it warns, and a change of secret key without the old one means registering again, with a new code. So does losing the link's volume.

## After a restart

After a restart of the machine or the engine, run `egzo project up`. A project does not resume by itself: the proxy holds your credentials and the link
its key in memory only, and egzo reads secrets from your vault when you run a command. `up` starts the sidecars, reloads the policy and opens the link's
key. A linked project is back on its hub as it was, with the same key and owner: nobody registers it again. Until then the link waits `locked`, which
`egzo ps` shows, and the hub shows the project offline. Agents stay stopped until you, or the hub, start them.

With a hub link running, a relay that came up without its local ports heals by itself (see [opening a dev server](#opening-an-agents-dev-server));
without one, `egzo project up` repairs it.

How `up` gets run is yours to arrange, by hand or from your own boot script.

## Editing the file

```bash
egzo project check                 # is the file valid, can every secret be read
egzo project up --dry-run          # what `up` would change; exit 1 if anything
egzo project up                    # applies it
```

If a template changed, its instances are **stale**: `ps` marks them, and `up` recreates each on the data it has, as
[`agent recreate`](#recreating-an-agent) does. When one of them runs, or would not see all its files any more, `up` refuses, names each with the
reason, and changes nothing: stop the running ones, or use `--force` to recreate them all the same, or `--no-recreate` to leave them as they are.
Those stay marked stale, and the next `up` takes them up again. `up --dry-run` says what it would do. An instance whose template is gone from
the file stays, with a warning, but the access that template gave is gone too: it may reach nothing any more. `--remove-orphans` removes its
container and keeps its data, with `--force` while it runs. An egress change mostly does not count: allowing a host, `paths`, `headers`, `fields`, an ssh server or a new
secret value only reloads the proxy, and running agents follow at the next `up`. A new service with a secret (whose stand-in
the agent is given in its variable), or another kind of model credential, changes what the agent's container holds, and does make it stale. `egzo agent rm --stale` removes stale instances with their data instead. `up --recreate` rebuilds the
sidecars.

## Upgrading egzo

Install the new release, then run `egzo project up` in each project. The harness images of a release are its own, so agents on them are stale
and `up` recreates them, the running ones with `--force` only: their files, git work and open messages stay. A Rich UI agent resumes its conversation; in another agent's
terminal, resume it as its harness does (`/resume` in Claude Code). Run `egzo project up --no-recreate` to update the project first, and
`egzo agent recreate --force NAME` for each agent when it suits.

## Recreating an agent

`egzo agent recreate NAME` makes an agent's container again from the published template, on the data it has: its home, disk image, worktrees
and branches, and its open messages. Running processes, `/tmp` and files outside its home and its workspaces go. A stopped agent stays
stopped, and when the new container does not come up, the old one is put back.

It is refused, and nothing is changed, for an agent that runs, and for one that would not see all its files any more: its template no longer uses
its git worktree (the workspace is gone from it, or moved to `layout: clone`), has a directory where its clone is, or names another `runtime:` than the one its disk image was made for.
Stop the agent, or use `--force`. The worktree and the disk image stay with the agent until `egzo agent rm` deletes them: going back to the
former template shows them again.

## Tearing down

```bash
egzo agent rm NAME...          # an instance and all it has: container, network, home, worktrees, branches (--keep-data keeps its data)
egzo agent rm --stale       # remove instances matching a filter (see --help)
egzo agent ls --removed     # what removed instances left: worktrees, branches with their unpushed commits, homes, disk images
egzo agent prune            # delete all of that, after asking; `egzo agent rm NAME` deletes that of one
egzo project down                # the whole project: agents, sidecars, networks, CA, sign-ins. Refused while an agent runs
egzo project down --force        # removes the running agents too
egzo project down --volumes      # deletes the data too: workspaces, base clones, and the agents' homes, disk images, worktrees and branches
docker volume rm VOLUME          # one workspace volume (a base clone after its worktrees)
```

`down` names the volumes it keeps, as `docker compose down` keeps volumes. After the next `egzo project up`, `egzo agent spawn TEMPLATE NAME
--reuse` continues with what the agent of that name had. What is waiting in the messages goes with `down`.

## Looking around

```bash
egzo ps [--json]         # state, health, activity (idle/working/blocked), open requests
egzo logs -f proxy       # a service's engine logs
egzo exec coder-1 -- sh  # a command in a container
egzo events              # typed event stream
egzo message ls            # open requests; `egzo message ls --kind question` lists what agents asked people
egzo message reply ID "text"    # answer a question an agent asked
egzo proxy log           # what the agents tried to reach
egzo system check              # engine, isolation, git, and the control sidecar of every project (no project needed)
```

Workspaces are engine volumes, `<project>_ws.<name>` and so on: `docker volume ls --filter label=ai.egzo.project=NAME --filter
label=ai.egzo.kind=workspace` lists them, and [the hub's Files page](hub.md#files) shows what is in them ([workspaces](workspaces.md#the-volumes)).

Everything that creates or removes things takes `--json` where a script would want it (`agent spawn`, `agent ls`, `agent rm`, `ps`),
and `agent spawn` prints the instance name on stdout.

## Exit codes worth knowing

`agent spawn` with a name that is taken fails with 17 and changes nothing. `message send --wait` and `agent spawn --wait` exit with
how the request ended ([sending a task](messaging.md#sending-a-task)).
