# egzo — design draft (v0, schema + UX)

## Principles
1. No daemon. The CLI is stateless; the container engine (docker/podman) is the source of truth.
2. Everything is a container: agents, proxy, vault, control plane.
3. Secrets live only in sidecars. Agent containers are never given real credentials, so a compromised agent cannot leak
   what it does not have (it can still use them through the proxy for the hosts its profile allows).
4. Each agent sits on its own internal network with no default route; the proxy is its only egress
   and the control sidecar its only peer. Agents cannot reach each other directly. Nothing reaches an agent either, except the ports its template
   declares by name, which stay closed until the agent opens one (`expose(name, where)`) for a hub or, through a relay, for the local machine
   (`local_ports`, off by default).
5. `specs/` (pytest, black-box, drives the real binary) is the specification.

## UX requirement (top priority, overrides convenience elsewhere)

The Claude Code TUI is today's gold standard and is what users want. Egzo must never degrade it.
Egzo's value is structure around it: several agents, competing harnesses/frameworks side by side,
and secure workflows, all while the user keeps the Claude Code experience they know and love.

Rules:
1. **Minimal fuss to a working Claude Code.** From zero to a sandboxed Claude Code prompt is a
   tiny explicit `egzo.yaml` (the hub's **New project** page writes a first one), then `egzo project up` and `egzo agent spawn AGENT --attach`. There is
   no implicit project and no implicit mounting of the user's directory: everything an agent can
   see is declared in the file.
2. **The TUI is untouched.** What the user sees is the real `claude` TUI, not an Egzo
   re-rendering. tmux (or any pty layer) must be invisible: no status bar, no prefix key, no
   mangled keys, mouse, scrollback, clipboard (OSC52), truecolor, Shift+Enter or resize.
   Slash commands, plan mode, `/resume`, skills, hooks and the user's own CLAUDE.md all work.
   A fidelity spec (pexpect) guards this; a regression there is a release blocker.
3. **No first-run friction.** No theme/login/trust/bypass-permission prompts inside the sandbox
   (v1 learned this: seed `~/.claude.json` onboarding + workspace trust, pre-allow the proxy-needed
   hosts). Authentication is a secret in a vault or reuse of the host's login; the
   agent is never given the real credential (the proxy injects it).
4. **Familiar config carries over.** Optionally mount/copy the user's `~/.claude` settings,
   CLAUDE.md, skills and MCP servers into the agent (read-only, explicit opt-in in YAML) so it
   feels like their own Claude Code.
5. **Egzo features are additive.** Multi-agent, messaging, status, policies appear as
   extra tools and `egzo` subcommands, never as changes to how `claude` itself behaves. Anything
   Egzo needs to tell the user goes out-of-band (`egzo ps`, notifications), not into the TUI.
6. **Same experience for other harnesses.** OpenCode/pi/etc. also run as their native TUI, so
   users can compare frameworks by attaching to each in the same way (`egzo agent attach <agent>`).
7. **Progressive disclosure of config.** Level 1: a few lines. Level 2: full schema (vaults,
   egress, workspaces). Everything is denied unless declared.
8. **Each harness runs with its own defaults; `settings:` is the way out (#548).** The sandbox (rootless/
   gVisor, isolated network, proxy, no real secrets in the agent) is the security boundary, not
   the harness's permission prompts. But each harness has its own permission model (Claude Code's
   modes, Codex's `approval_policy`, OpenCode's rules, none at all for pi), and one egzo word
   translated into each of them did not generalize. So:
   - egzo picks no permission mode. A template's `settings:` is written verbatim into the harness's
     own configuration, with the keys that harness documents. egzo does not translate or validate
     the keys inside, and promises nothing about them: they follow the harness's version.
   - The harness's config file is generated whole at every start (#555): egzo's keys and the
     template's `settings:`, merged in memory and written once (Claude Code's `settings.json`,
     Codex's `config.toml`, OpenCode's `opencode.json`, pi's `settings.json`). No overlay over it,
     no merge into what an earlier run left: egzo controls the sandbox, so what that file says is
     what the harness runs with, and the template wins over a change made in the TUI or a file an
     image shipped. State files (Claude Code's `~/.claude.json`, Codex's `auth.json`) are the
     harness's: egzo merges only the few keys that skip the first-run questions. pi's `trust.json`
     and sessions are pi's, and egzo does not touch them.
   - The keys egzo writes into the same configuration (its MCP servers, hooks and plugins,
     instructions, AHP plumbing, the model) are egzo's: `project check` refuses them, and refuses
     `settings:` on a harness egzo does not configure. Everything else in `settings:` wins over
     egzo's own values.
   - An unattended agent needs its harness's bypass/yolo setting in `settings:`, and every integrated
     harness must have one (pi needs none: it never asks, and egzo adds no prompt to it). The docs and the examples show them.
   - Harness-specific gotchas live in the integration, e.g. Claude Code refuses bypass as root
     unless `IS_SANDBOX=1`, which egzo always sets: the container is a sandbox.
   - Containment specs must not depend on the harness: they assume a hostile agent and assert the
     intended limits (no egress except via proxy, no secrets in the agent, no host access beyond what the file mounts).
   - Prompts are the harness's: a blocked agent is reported as such, and only Claude Code's can be
     answered from the hub's chat (AHP mode).

Level 1 example:

```yaml
secret_key: env/EGZO_PROJECT_SECRET_KEY
providers:
  anthropic: { type: anthropic, credential: env/ANTHROPIC_API_KEY }    # one account at one model provider
egress:
  default:                    # the profile agents get when they name none
    allow: [platform.claude.com]
workspaces:
  repo:
    git: { url: https://github.com/me/repo.git }
agents:
  claude:
    harness: claude-code
    provider: anthropic
    workspaces: [repo]        # single workspace => it is the working directory
```

### Project name resolution (like docker-compose)
`name:` is optional. Precedence: `-p/--project-name` flag > `EGZO_PROJECT_NAME` env > `name:`
in the file > basename of the directory containing `egzo.yaml` . The result is normalized (lowercase, `[a-z0-9_-]`, must start with a letter or digit) and
is the identity: it becomes the `ai.egzo.project` label and the `<project>-...` name prefix, so
renaming a project creates a new one and orphans the old containers. `egzo project check --resolved` always prints
the resolved name. To catch two directories with the same basename, containers also carry
`ai.egzo.project-dir=<abs path>`. If a project of that name already exists from another directory,
every command (not only `up`) fails with a clear error naming the other directory and refuses
to work. There is no override flag; rename the project (`-p`, env or `name:`) or `down --volumes` the other: its data keeps the name.

## Naming (decided)
- Product, CLI and binary: `egzo`. Hub + web UI: `egzo-hub` (one project; the web UI lives inside it,
  not a separately named product). This repo is the real v1: the earlier attempt in `../egzo` was
  never published, so there is nothing to archive or rename.
- One git repository. Core is the Go module `github.com/egzo-ai/egzo`: `cmd/egzo`, shared code under `internal/`, the pytest suite under
  `specs/`. The hub is a module of its own under `hub/`, with its binary in `hub/cmd/egzo-hub` and its web frontend in `hub/web/`.
- Org and registry: GitHub `egzo-ai`, images under `ghcr.io/egzo-ai/`, domain `egzo.ai`. Trademark,
  domain, org and registry availability still need a real check (EGZOTech exists in another field).
- Images: one all-in-one image `ghcr.io/egzo-ai/egzo` holds the static `egzo` binary and runs every
  sidecar role as a subcommand: `egzo proxy`, `egzo control`, `egzo prep`. The CLI always uses the
  image tagged with its own version, so CLI and sidecars cannot drift once `up` runs (until then `egzo ps` and `egzo system check` name
  a control sidecar of an older egzo, and `up` also recreates a sidecar whose image was rebuilt under the same tag). It includes git >= 2.47 for
  the prep role. `proxy.image` stays overridable. Harness images are separate:
  `ghcr.io/egzo-ai/egzo-harness-<name>`.
- `egzo agent run`, `egzo agent browser` and `egzo state` are the in-container roles (pty holder, state reports), the same binary, copied into
  every harness image.
- Config file `egzo.yaml`, env vars `EGZO_*`. egzo keeps nothing in the project directory.
- Labels follow the DNS convention under our domain: `ai.egzo.*` (e.g. `ai.egzo.project`).

## Reconciliation model
Every resource (container, volume, network) gets flat, readable labels (compose-style):

    ai.egzo.project=<name>
    ai.egzo.service=<key>            # e.g. reviewer
    ai.egzo.kind=agent|proxy|vault|control
    ai.egzo.config-hash=<sha256 of the resolved service spec>
    ai.egzo.spec-version=1
    ai.egzo.project-dir=<abs path>
    ai.egzo.created-by=egzo/<version>
    ai.egzo.agent.harness=claude-code   # a few semantic fields so tools can show an agent card
    ai.egzo.agent.workspaces=repo,scratch #   without parsing a spec

Label rules (spec-enforced): plain short strings; no JSON, base64 or compression; no secrets; a
hard maximum value size far below the engine's ~64 KB ceiling. Labels are for selecting and
filtering, not for storing config (Compose stores only a hash; Kubernetes' last-applied-config
annotation is the cautionary tale).

Names: sidecars `<project>-control-1`, `<project>-proxy-1`; agent instances `<project>-<instance>` (see
"Templates and instances"); networks `<project>_<instance>` (one per instance); volumes `<project>_<vol>`.
`egzo project up` = list by label -> diff config-hash -> create/recreate/remove the **infrastructure** and publish the
templates (agent instances are spawned, not declared; `up` recreates those whose template moved, on their data).
Idempotent. `up` always
returns once converged: there is no foreground mode and no `-d` (agents are TUIs you `attach` to,
nothing streams to the `up` terminal). Preview with `--dry-run` (long form only, no short flag).
Caveat: labels are immutable, so *runtime status* (starting/idle/working/blocked) is NOT stored in labels.
It is held by the `control` sidecar (in-memory + volume), queried via `engine exec`, and written to the sidecar's log as
status lines that a client can follow through the engine's log API (see **Logging** below).
Existence/config = engine; liveness/status = control sidecar. Engine health = container health.

## Example project file (egzo.yaml)

```yaml
version: 1
name: myproj

secret_key: main/egzo/myproj-key   # required: seals what egzo keeps at rest (see Secrets and vaults)

vaults:
  main:
    backend: pass              # pass (see Secrets and vaults); a reference main/<name> declares a secret; env/<NAME> is built in

proxy:                         # infrastructure of the egress sidecar
  image: ghcr.io/egzo-ai/egzo  # optional override; default is the all-in-one egzo image (`egzo proxy`)

providers:                     # accounts at model providers; an agent names one (docs/providers.md)
  claude: { type: anthropic, credential: main/anthropic/api-key }
  go: { type: opencode-go, credential: main/opencode/go-key }

egress:                        # named profiles; an agent links to one (omitted => `default`)
  default:                     # undefined `default` = deny everything
    allow: [platform.claude.com, "*.pypi.org"]   # hosts/globs reachable, no credential
                               # allow: ["*"] grants full internet access (still via the proxy)
    services:                  # the built-in service, github, needs only a secret
      github: main/github/token
  operator:
    extends: default           # builds on another profile
    services:
      deploy-api:              # an object defines a custom service
        hosts: [api.deploy.example.com]
        placeholder: DEPLOY_TOKEN  # the agent's own stand-in is in this variable
        headers: [Authorization]   # swapped only in this header (`Bearer $DEPLOY_TOKEN`)
        credential: main/deploy/token
      example-login:           # a secret the agent types (see Stand-ins)
        hosts: [app.example.com]
        credential: main/sites/example/password
        placeholder: EXAMPLE_PASSWORD
        fields: [password]     # swapped only in this form or JSON field (and headers: [...], if any)

workspaces:                    # project-scoped; referenced by name from agents
  repo:
    git: { url: https://github.com/me/repo.git, branch: main }   # https only: a base clone, a worktree per agent
  scratch: {}                  # a directory, in an engine volume (filled with the engine's own tools)
  notes: { volume: ./notes }   # a directory of the host, bind-mounted; a name instead of a path is an existing engine volume
  docs: {}

agents:                        # templates: nothing runs until `egzo agent spawn <name>`
  coder:
    harness: claude-code       # claude-code | opencode | codex | pi | custom
    image: ghcr.io/egzo-ai/egzo-harness-claude-code
    workspaces: [repo, scratch] # at /home/agent/workspace/<name>; 2+ => workdir is /home/agent/workspace
    egress: default            # profile name; omitted => default
    # workdir: repo            # optional override (name under /home/agent/workspace, or a path)
    provider: claude           # one of providers:, never several
    model: claude-sonnet-5-5   # the model's id at the provider, without a prefix
    prompt: ./prompts/coder.md
    resources: { cpus: 2, memory: 4g, pids: 4096 }   # pids default 4096
    settings: { permissions: { defaultMode: bypassPermissions } }   # the harness's own, verbatim
    env: { FOO: bar }          # non-secret only; validated, secret-looking values rejected

  reviewer:
    harness: opencode
    provider: go
    model: glm-5.4             # given to OpenCode as opencode-go/glm-5.4
    workspaces: ["docs:ro"]   # a directory workspace, read-only (a git workspace cannot be :ro)

control: {}                    # orchestrator MCP + status sidecar (always present); no settings yet

# No users here. Who may talk to agents is a hub feature, never declared in project YAML (see
# Not in core).
```

## CLI UX

Commands are grouped by what they act on. There are no aliases for names that moved: egzo is pre-1.0.

    egzo project up [--recreate] [--no-recreate] [--remove-orphans] [--force] [--dry-run]
                                                   # reconcile the infrastructure, publish templates, clone the git bases, recreate stale agents.
                                                   #   --dry-run lists what would change and exits 1 when something would
    egzo project down [--force] [--volumes]        # remove the containers, networks and egzo's state; --volumes the data too; refused while an agent runs
    egzo project check [--resolved]                # the file, the secrets (set, never their values), drift as a warning; exit 1 on error
    egzo project rotate-ca                         # new project CA; restarts agents
    egzo project unlock                            # remove the project lock left by a command that was killed
    egzo agent spawn TEMPLATE [NAME] [-m MSG] [--attach|--wait] [--reuse] [--no-fetch]   # an agent from a template
    egzo agent prune [--force] [--dry-run]         # delete what instances that are gone left
    egzo agent ls [--removed] [--json]             # the instances, without the sidecars; or those that are gone and left data
    egzo agent rm NAME... | --stale|--stopped|--older-than D [--dry-run] [--yes] [--force] [--keep-data]   # remove instances, with their data
    egzo agent recreate NAME... [--force]          # a new container for the same instance, on its data
    egzo agent start|stop <name>                   # the same as start and stop below, for agents
    egzo agent attach <agent>                      # native TUI; detach key configurable (default Ctrl-])
    egzo message send <agent> "message" [--wait]   # a request from the operator; --wait prints the resolution
    egzo message ls [--kind K] [--state S] [--to X] [--from X] [--all]    # `msg` is an alias of `message`
    egzo message reply <id> <text>                 # answer or close one addressed to a person
    egzo system check                              # engine, rootless, default runtime (gVisor? sysbox?) and the others, network, git: no project file needed
    egzo ps                                        # engine state + status from control sidecar
    egzo start|stop|restart <svc>                  # operate on existing containers (no reconcile)
    egzo logs [-f] <svc>
    egzo exec <svc> -- cmd
    egzo events [-f] [--agent A]
    egzo proxy log|rules                           # audit trail

## Decisions
- Language: Go.
- Engine access: Docker Engine API (Go docker client). The engine is whatever `DOCKER_HOST` points at
  (default `/var/run/docker.sock`), like the docker CLI: no probing, no engine setting in egzo.yaml.
  Podman works through its Docker-compat socket (`podman.socket`). egzo's own containers (control, proxy, link,
  relay, the prep and files helpers) always run under the engine's default OCI runtime. An agent template may name another
  (`runtime:`, the engine's name for it, short form or a mapping like `build:`): it sets the agent container's runtime and nothing
  else, because a microVM runtime such as Kata is for the code nobody vetted, and egzo's own code would pay a guest for nothing
  (#207, #316). A change makes the template's instances stale, and `up` recreates them under it. A name the engine does not have fails
  the spawn. egzo does not guess before the start what kind of runtime a name is: a setting for one kind (`disk:`, Kata's) has no
  effect under another, and egzo tells from inside the started agent (#318). gVisor or sysbox as the host's default runtime (`default-runtime` in Docker's `daemon.json`) works
  as before, and the `docker-gvisor` and `docker-sysbox` platforms of the specs are those hosts; `docker-kata` has Kata as a
  runtime besides runc, which the specs name in every template (docs/kata.md). Never mount the
  socket into agent containers. Engine matrix in specs.
- No daemon. Everything runs in containers except the `egzo` CLI.
- Harness control is TUI-first (Scion-style). The native TUI always runs in the agent container
  behind a pty layer (the `Session` backend, see Session backend below); there is never a mode
  switch. ACP was the v1 primary channel and is dropped: it cannot run concurrently with the TUI on
  one session. It may return later as an optional driver for headless agents only.
  - Human -> agent: a message in the control sidecar; a short fixed line naming it is typed into the terminal
    (see "Messages"), and the agent fetches it with a tool.
  - Agent state -> orchestrator: a harness reports its state (`egzo state`, or `POST /v1/state`) to the control sidecar's agent API.
  - Agent -> human: MCP `egzo` tools (`resolve`, `update`, `ask`, `message`, `status`; see "Messages").
  - Attach (CLI and web UI) = `engine exec -it` into the Session backend.
- Specs: pytest in `specs/`. A spec for an unbuilt feature fails (the failing specs are the todo list); strict
  xfail is only for platforms that lack a feature.
- Reuse from v1 (the abandoned first attempt): harness adapter Render logic (pure, golden-tested), proxy/gate
  lessons (todos/0002), Claude onboarding/trust seeding in ~/.claude.json.

## Workspaces (engine volumes)
- Declared at top level and **project-scoped**: one workspace is shared by every template that lists it. An agent
  references them in `workspaces:` as a list of `name[:ro]`; a name that is not declared is an error, and so is a
  path (`./docs`, `/srv/data`), with a message that says to declare it. Nothing of the host is mounted unless the
  file names it (`volume:` with a path, below), and egzo leaves nothing of its own in the project directory. Everything that works on agents needs the engine and nothing else, so it works from another
  machine and from the hub.
- `volume:` mounts what is already there, by Compose's rule: a value that starts with `.`, `/` or `~` is a **directory of the host**,
  anything else the name of an existing engine volume. egzo never labels, chowns or removes either. The CLI makes the path absolute
  before the templates are published, so a spawn from the hub mounts the same directory; the engine looks it up on its own machine.
  With an engine on a unix socket, `up` refuses what is not a directory and creates a missing one as the invoking user (a rootful
  engine would make it root's); otherwise the engine creates it at the spawn. No container checks or creates it.
- egzo makes two kinds itself, both **engine volumes** (labelled `ai.egzo.kind=workspace`):
  - **Directory** (no `git`): `<project>_ws.<name>`, mounted at `/home/agent/workspace/<name>` in every agent that lists it. `up`
    creates it empty and owned by the agent user; egzo never deletes it and never looks inside. Files go in and
    out with the engine's own tools (`docker cp`, `docker run -v`, `docker volume rm`): egzo has no command to manage
    workspace volumes, and the hub reads them through the link's `files` verb.
  - **Git** (`git: {url, branch}`): the base clone in `<project>_ws.<name>.base` (`up` makes it, last, with no files
    checked out) and one worktree per instance in `<project>_ws.<name>.wt.<instance>` (made by `spawn` on the branch
    `egzo/<instance>`, labelled with the instance so removing the instance removes it).
    In clone mode, a clone per instance instead of a worktree (below).
- The dot in a volume name cannot appear in a project, workspace or instance name, so a workspace volume never has
  the name of another egzo volume (`control`, `ca`, `ca-private`, `egress`, `<agent>-home`).
- Mount point: `/home/agent/workspace/<name>` for a directory. For a git workspace the container sees
  `/home/agent/workspace/<name>/<instance>` (the instance's own worktree volume, its working directory when it is the only
  workspace) and `/home/agent/workspace/<name>/.base` (the base volume), as siblings. Never another instance's worktree: it is
  not mounted, and one agent cannot reach another's work except by what it pushed.
- Working directory: exactly one workspace => its directory (a git workspace: the instance's worktree); two or more
  => `/home/agent/workspace`. `workdir:` overrides (a workspace name or a path).
- `:ro` on a git workspace is a validation error: git needs write access. For read access use a directory workspace.
- Git sources are HTTPS only: ssh and local paths are validation errors. A repository on the machine is a directory
  workspace filled with the engine's tools, with no git semantics.
- The names `control`, `ca`, `ca-private`, `egress` and `<agent>-home` stay reserved for workspaces.
- Who does the git: a short-lived **prep container** (git >= 2.48, run with the agent uid, the volumes mounted, egress
  via the project proxy only). The CLI creates it through the engine API and removes it afterwards. Reasons: no host
  git, correct ownership under rootless engines, the same behaviour for local and remote engines, and no credentials on
  the CLI: the proxy injects the HTTPS token (the `github` service). Agents push the same way, so no agent holds a git
  credential. Questions about a volume that the CLI cannot read (is the base cloned, what url, which `egzo/*` branches
  exist) are answered by `egzo prep git info` in a prep container; `egzo prep git discard` deletes the branches of removed
  instances and makes a base forget their worktrees.
- **`up`** clones each base that an agent lists and that is missing, before it recreates agents and never fatally (a failure is a warning;
  `spawn` tries again, and an empty base volume that a failed clone made is removed). The clone has no instance to speak
  as, so it runs on a network of its own under the reserved identity `prep`, bound in the proxy to the egress profile of
  the first template that lists the workspace. A base that exists is left alone, with a warning when its origin url is
  not the one in the file.
- **`spawn`** fetches the configured branch (the url of the file, never the base's remote, which may be one the proxy
  cannot serve) into a ref of its own, as the instance, and runs `git worktree add --relative-paths -b egzo/<name>`
  from it. A failed fetch warns and uses the base as it is (`--no-fetch` skips it); a missing base is cloned first.
  It refuses a name `stack.FindRemoved` finds anything under (a home, a disk image, a worktree, a branch), whether the template would use
  it or not, and lists it; `--reuse` continues with it.
- **Relative links.** Git writes the links between a worktree and its base as relative paths, `../.base/.git/...` and
  back, which resolve in every container because the two volumes are mounted side by side under these names. There
  is no worktree to open on the host: the hub's Files page shows it, and `docker cp` copies files out.
- **Removal.** `agent rm` deletes all an instance has: containers, registrations and network first, then its volumes, its branches in the
  base clones (which forget its worktrees) and its disk image. A removal that fails partway leaves a name with data and no container, which
  `agent rm` takes too, so asking again finishes it. `--keep-data` stops after the network, and `spawn --reuse` continues with the rest.
  `stack.FindRemoved` is the one inventory of what names without an instance hold; `agent ls --removed` prints it and `agent prune`
  deletes it. `project down` keeps every volume with data (homes, disk images, base clones, worktrees, directories) and says so, as compose
  does; `--volumes` deletes them. Deleted by hand, a base goes after its worktrees: a worktree
  whose base was deleted and cloned again points at a git directory that is gone, and `spawn --reuse` refuses it
  (`gitprep.Orphaned`) with the volume to delete, rather than hand the agent a broken worktree. `up` after `down`
  finds them again.
- **Clone mode** (`git: {url, branch, layout: clone}`; `worktree`, or no layout, is everything above, and an empty layout stays empty in
  the resolved config so no template hash changes). No base, no clone volume: the instance's workspaces live in its home
  (`/home/agent/workspace/<name>`), which is one volume, and under Kata one disk (`disk:`). The agent clones the remote itself when it
  starts (`egzo agent run`, `gitprep.MakeClone`, activity `preparing`) when the directory holds no valid repository: it builds the git
  directory under another name, fetching the remote's branches, its tags and the start point as `egzo/<instance>`, sets `origin` to
  the remote's URL, checks out, and renames it `.git` last, so a clone cut short is not a repository and is cleared and made again.
  `up` makes no base and `spawn` does no git work for a clone workspace; only the first start needs the remote. egzo never takes work
  back: no git server, no fetch from a clone, nothing of a clone mounted in control. `agent rm` deletes the home and the clone in it,
  and the name with them. The link lists a clone from the agent's labels with `Clone` set and its `files` verb refuses one
  (`stack.NotReadable`).
- **The project lock** is an engine-side lease, not a file: a container `<project>.lock` created and never started
  (creating a container under a name is atomic), labelled with its holder (egzo release, pid and host), its expiry (30
  minutes), and on Linux the holder's boot id, pid-namespace inode and process start time (field 22 of
  `/proc/<pid>/stat`). The command that took it removes it when it ends. A holder is taken over at once only when its
  boot id and pid namespace are this machine's and its pid is gone or now has another start time; a holder on another
  machine or namespace, or one without these labels, keeps the lock until it expires or `egzo project unlock` removes
  it. It is not observed, so `ps`, `up` and `down` never see it. A flock on the project directory would not work for a
  client that has no access to the directory.
- **The prompt** of an agent is read by `up` and published in the template (at most 64 KB); an instance gets it in
  `EGZO_PROMPT`, so a spawn needs no file of the host.
- Harness integrations map extra workspaces to the harness (e.g. Claude Code additional directories) and seed
  workspace trust for each directory.

## Templates and instances (decided, built)

An entry under `agents:` is a **template**: it says how to run an agent and runs nothing. `egzo project up` brings up
the project's infrastructure (networks, volumes, proxy, control), validates the file and **publishes the
resolved templates** to the control volume. An **instance** is an agent made from a template with `egzo agent spawn`.
Spawn does not read `egzo.yaml`: it uses the templates `up` last published, so an instance is always what `up`
applied, and only the CLI's `up` changes templates. A spawn from the CLI, the hub or any other tool is the same
operation (an importable package, not CLI code).

### The experience

    egzo project up                                       # infrastructure + publish templates; starts no agent
    egzo agent spawn coder                              # instance `coder-1` (auto name), returns
    egzo agent spawn coder issue-412 -m "Fix #412"      # named, first message sent
    egzo agent spawn coder issue-412 -m "..." --attach  # ...and attach to it
    egzo agent spawn reviewer pr-88 -m "Review PR 88" --wait [--timeout D]   # exit codes as `send --wait`
    egzo ps                                       # instances, with TEMPLATE, ACTOR, AGE, STALE
    egzo agent attach issue-412 | send | logs | exec | start | stop | restart   # by instance name
    egzo agent rm issue-412 [--force] [--dry-run]
    egzo agent rm [--stopped] [--stale] [--older-than D] [--dry-run] [--yes]

There are no parameters: an instance is a template, a name and an optional first message. What differs per task is
said in the message. Anything else per instance belongs in another template.

### Rules
- **Names and ids.** An instance name is unique among the live instances of the project, follows the same name rules as
  every other name, and is what people and the CLI type and read. Every reference egzo stores, sends or compares is the
  instance's durable id (`ai.egzo.instance-id`): `agent:<instance id>` in an address, the proxy credential's user name,
  the actor of an agent's child. A name is resolved to the live instance's id at the edge (CLI, MCP tool); a removed id
  is refused as "that agent was removed", and a name can come back with a new id. Omitted, a name is `<template>-<n>`
  with the first `n` that no instance has and nothing is left under. It cannot equal a template name, `control` or `proxy`, or make a container name that
  a sidecar has. Container `<project>-<name>`, network `<project>_<name>`.
- **Spawn refuses a name that exists.** It fails with exit code 17 (`EEXIST`) and says which instance and
  template the name belongs to; no message is sent and nothing changes. A script that retries an event treats 17
  as "already there" and decides whether to `send`. The engine's unique container name makes the check atomic
  when two callers race.
- **Spawn needs the infrastructure** (`up` was run and proxy and control run): otherwise it fails and says so.
  It never starts the infrastructure, and never creates an instance outside what a template says.
- **What spawn does** is the per-agent half of `up`: the instance's network (control and proxy join it), token,
  home volume, workspace preparation (a worktree of each git workspace, named after the instance), the container,
  and two registrations: control learns the agent (one verb to add and one to remove an agent, never a whole
  list) and the proxy binds the instance's token to the template's egress profile. **Spawn never reads a
  secret**: `up` loads the egress profiles, with their secret values, into the proxy; the binding carries only
  the token and the profile's name. That is what lets the hub, which never touches secrets, spawn. Spawn with
  `-m` then sends the message; it waits in the queue until the harness is ready, as every message does.
  A spawn that fails halfway removes what it created, and never a worktree that holds work.
- **`rm`** removes the instance's container and network and all its data: home, worktrees, branches. `--keep-data` leaves the data.
  A running instance needs `--force`.
- **`down`** removes every instance, like every other resource of the project, and keeps the data: the agents' and the workspaces'.
  `--volumes` deletes it too.
- **Stale.** An instance whose template changed since it was spawned, or whose template no longer exists, is
  **stale**: its `ai.egzo.template-hash` differs from the hash of the template in `egzo.yaml` (the hash covers
  everything that went into the instance's container: the agent, the workspaces it lists, its prompt's content, its
  image, and of its egress profile only what the container gets from it: the variables of the credential its harness
  uses, the placeholder variables, the hosts and user of git's credential helper, the OAuth services whose stand-ins spawn gives it).
  The rest of the profile (allowed hosts, services' hosts and paths, `inspect`, ssh servers, a secret's value) is the
  proxy's policy: `up` reloads it and running instances follow at once, without being stale. A running agent's
  `egzo agent run` follows the ssh servers the proxy publishes and rewrites its `~/.ssh/config`. The file, not the last published templates, is what
  an instance is compared with. `ps` marks a stale instance, and `up` recreates it last, once the sidecars, the policy and the templates are
  in place, as `agent recreate` does. It never asks: when one would lose something (it runs, or would not see all its files any more) it refuses before it
  changes anything, and `--force` recreates them all the same. `--dry-run` names each, with the reason. One that fails is left as it was, the others go on, and
  `up` fails. `--no-recreate` leaves them, still stale: an old agent runs on beside new sidecars, with the variables it was made
  with and the egress profile its template names now. One whose template is gone is left with a warning, and is denied once no template uses its
  profile or the proxy forgets its binding; `--remove-orphans` removes it and keeps its data.
- **Reaping.** egzo has no reaper. `agent rm --stopped|--stale|--older-than` removes stopped, stale or old instances (age is the container's
  creation time); `ps --json` gives a script or a timer what it needs to decide. it asks first, unless `--yes`; `--dry-run` lists and changes nothing.
- **Labels.** `ai.egzo.service=<template key>` (so `ps` groups by it), `ai.egzo.instance=<name>`,
  `ai.egzo.actor=<who>` (`operator` from the CLI; `user:<id>` for a hub user; `agent:<parent instance id>` for an agent an
  agent spawned, #302) and `ai.egzo.principal` on the container (who it works for in the end, `operator` or `user:<id>`:
  its actor, or its parent's principal) and `ai.egzo.template-hash=<hash>` on the instance's container, network and home
  volume. `ai.egzo.instance-id=<ULID>` on its container and network, and on the worktree volume it makes: spawn makes it
  and it is never reused, so history (the proxy's audit trail, the hub, and who owns whose children) tells two instances
  of one name apart. The actor of a child is its parent's instance id (`agent:<parent instance id>`); there is no separate
  parent label. Home and directory volumes can be taken up by the next instance of the name and do not carry it.
  `ps --json`, `agent ls --json` and `agent spawn --json` show it as `id`.
- **Ownership.** A child agent is its parent's when `child.actor == "agent:" + parent.instanceID` and the child's
  `ai.egzo.principal` is the parent's. A later agent of the parent's name has another instance id and owns nothing of the
  earlier one; children stay owned by the principal after their parent is removed.
- **Workspaces belong to the project; worktrees to the instance.** A worktree is a volume named after the
  instance; the base clone and every directory workspace are volumes shared by every instance that lists them.

### For other tools (hub, broker, scripts)
`agent spawn`, `agent ls`, `agent rm` and `ps` take `--json`. A project's link calls the same package for the hub; a broker can run the CLI against
the engine. A webhook becomes `spawn` followed by `send` (or `spawn -m`). Retrying a webhook is safe for the
spawn and not for the message. Spawning, stopping and removing instances of declared templates is **operating**,
not creating or changing a project: the hub's rule that only YAML and the CLI create projects holds, because the
templates are declared and published by `up`.

## Control plane (decided)
- The control sidecar holds status, event log, message queue and spec snapshots (volume).
- Agent -> control: HTTP on the container network. MCP over streamable HTTP; state reports go through the `egzo` binary in the image.
- One network per agent; control and proxy join each agent's network, agents never share one, so
  agent-to-agent traffic only exists through control and policy. `NO_PROXY` covers the control host.
- An agent finds `control` and `proxy` in its `/etc/hosts`, not through the engine's resolver (`127.0.0.11`), which the guest
  of a microVM runtime cannot reach; every runtime takes the same path. They join each agent's network at fixed addresses at the
  top of the subnet the engine gave it (control the broadcast address minus 1, the proxy minus 2; IPv4 only, instance networks have
  no IPv6), and `up` reconnects a recreated sidecar at the same one: the engine hands out the lowest free address, so two sidecars
  recreated in another order would swap theirs. The agent keeps an automatic address, from the bottom (`internal/stack/hosts.go`).
  A static address on a network whose subnet the engine chose takes Docker 25 (moby/moby#46183; egzo needs 28 anyway); Podman
  accepts it (tested with 5.7.0).
- Per-agent token (generated by `up`, injected as env) identifies the agent to control. It is an
  agent identity, not a provider secret; compromising an agent only lets it act as itself. It is bound to the instance's
  durable id (never a name that can come back). `EGZO_AGENT` and the proxy credential's user name are the instance id,
  `EGZO_AGENT_NAME` the name for the harness prompt; the token is the proxy credential
  (`HTTPS_PROXY=http://<instance id>:<token>@proxy:3128`).
- Control has two listeners: an **agent API** (TCP, token auth, agent verbs only: the message tools,
  status, agents, state ingest) and an **operator API** on a unix socket inside the container,
  reached only via `engine exec` by the CLI and a project's link (read spec, send and list messages, answer, interrupt).
  Operator verbs are never on the network.
- To verify in a spike: per-agent `internal` networks on rootless podman; why not unix sockets:
  gVisor probably blocks connecting to host-created unix sockets via bind mounts.

## Secrets and vaults (decided)

- A **vault** is one secret store: a name and a `backend`. There is no per-secret source (no `from:`): the
  backend knows where its secrets live. A secret is **declared where it is used**, by its reference
  `<vault>/<secret>` (a service's secret, an ssh server's key); a vault does not list its secrets, which would
  only repeat the references. The reference is split at the first `/`: vault names cannot contain `/`, secret
  names can when the backend has hierarchical names (`main/company/project/test` is the secret
  `company/project/test` of `main`). A reference to an unknown vault is an error naming the vaults that exist;
  a vault nothing refers to is a warning. `egzo project check --resolved` lists every referenced secret under
  its vault, so what egzo reads is still in one view.
- **The project secret key** (`secret_key: <vault>/<secret>`, required) seals what egzo keeps at rest: the CA's
  private key and the proxy's ssh host key, in the volume only the proxy mounts. Keys are derived with HKDF-SHA256
  from it, the project name as salt, one label per use (`egzo/v1/ca`, `egzo/v1/ssh-host-key`, `egzo/v1/oauth`); records
  are sealed with XChaCha20-Poly1305, a random nonce each, and associated data naming the project, the use and the
  format version. Each record carries a key check (an HMAC of a fixed label under its own derived key), so a wrong key
  is told apart from corrupt data. The key is at least 32 bytes, opaque, and travels with the policy through exec
  stdin; the proxy keeps it in memory only. The public halves (the CA certificate, the ssh host public key) are kept
  in clear so a restarted proxy publishes them before it has the key. Another key stops `up` (the CA cannot be
  opened); `rotate-ca` makes a new CA sealed with the file's key. A volume from before the key (a CA key in clear) stops
  the proxy: before 1.0 there is no migration, `down` and `up` make the project again. Rejected: a key per service, a key on a vault, a naming convention, a key pair (the proxy
  must read its own data back), a random key in the volume, envelope encryption (only helps rotation).
- **The environment is the built-in vault `env`.** Every project has it and no file declares it: `env/NAME` is the
  variable `NAME`. `env` is the one reserved vault name (declaring it is an error), and its backend is its own: a
  declared vault cannot have `backend: env`, and the error says to write `env/NAME`. It is listed by `--resolved` only
  when something refers to it, and is never a vault nothing refers to. The env backend was a vault that took no
  options, so declaring it was boilerplate in every project.
- **Backends are plugins behind one interface: `pass` and `vaultwarden` are declared; `env` is built in.** Any other
  name, whatever it is, is the same validation error (`unknown backend "x"`, naming the backends that exist). A
  vault has a backend and that backend's options, which it validates strictly at load time: `pass` and
  `vaultwarden` take none. Each backend owns its secret-name rules,
  reads (including whole-text reads), error classification (`set`, `empty`, `missing`, `unreadable`, and whether a
  failure is global to the vault) and secret-key hints/commands. A vault-level `vault.Check` API takes configured
  vaults and secret references and returns per-reference statuses without a project or engine; `project check` only
  formats it and never sees a value. Tests are fast Go contract tests per backend with fake CLIs, a standalone
  pytest integration suite under `specs/vaults` (run by `make test-vaults` and `.github/workflows/vaults.yml`, never
  the platform specs matrix) that starts real pass/Vaultwarden and runs the built `egzo project check` binary, and
  implementation-agnostic platform specs that use `env`. A backend is added when it works, with its docs and tests.
- **`vaultwarden`** is Bitwarden-compatible through the official `bw` CLI (tested with 2026.11.2), not Bitwarden
  cloud or `bws`; it takes no vault options because server URL, account/profile and TLS trust are the CLI's own
  configuration and environment (`BW_SESSION`, `BITWARDENCLI_APPDATA_DIR`, ...), which egzo preserves. It reads with
  `--nointeraction`, no shell, no argv secrets and no automatic sync: `bw` reads its local cache and docs/missing
  errors say to run `bw sync`. `<item>/<field>` names an item by UUID (stable) or exact name (looked up through
  `list items --search` and matched in Go; ambiguous names refused) and a field parsed in Go from `bw get item` JSON:
  login built-ins, notes, SSH key fields, custom fields, linked fields by `linkedId` (login/card/identity); duplicate
  custom fields, trashed items (also by UUID) and master-password re-prompt items are refused, TOTP returns stored
  material, and collections/folders are not a security boundary (whole account/profile). CLI missing, not logged in/locked/network are global
  failures; missing/stale cache, access denial/re-prompt, empty and generic errors classify per secret. Real tests
  use a pinned local Vaultwarden container (`EGZO_VAULT_VAULTWARDEN=1`), never Bitwarden cloud.
- **`env`** reads the environment variable of the same name from the shell that runs the CLI or, when the
  environment does not have it, from `.env` in the project directory (the directory of `egzo.yaml`), as Docker Compose
  does: the environment wins, even a variable set to nothing; Compose's own parser (`compose-go/v2/dotenv`), so the
  syntax and `${VAR}` are Compose's; no file, or a directory, is no variable. The file is read only for a variable the
  environment lacks. Its errors keep a line number and egzo's own words, never the parser's message (it can quote a
  value). `project check` says which secrets came from `.env`. A secret name must be a valid variable name. It is accepted, and an encrypted store is better (every process of the user can read it, and
  it ends up in shell history and dotfiles): `project check` has an `info` line that recommends an encrypted store. The other commands say nothing.
- **`pass`** runs the `pass` program (https://www.passwordstore.org/) directly, `pass show <name>`, with the
  secret name as the entry name, slashes included (a name never starts with `-`, so it cannot be taken for an
  option). The secret is the first line of the entry (pass's own convention; the other lines are notes; whole-entry
  reads such as SSH keys use all of it). A name that is a pass directory is not a secret: `pass show` prints a tree for it,
  and egzo reports it as a directory. egzo gives pass the environment and terminal of the CLI untouched,
  so unlocking is whatever the user's pass and gpg-agent already do (a pinentry prompt, or none when the
  agent has the key). **The project file cannot configure pass**: no store path, no gpg home, nothing. Someone
  with another store sets `PASSWORD_STORE_DIR`, `GNUPGHOME` and the like in their shell, as for any use of
  pass. If `pass` is not on `PATH`, a command that needs a secret fails and names it.
- **egzo never writes a secret.** There is no `secrets set` or `secrets rm`: secrets are created, changed and
  removed with the user's own password manager (`pass insert`, Vaultwarden itself, an export in the shell). egzo only reads them, and `egzo project check` says which ones it can.
- **There is no file backend, and no plain-text source of any kind**: a secret in a file is protected by
  nothing but permissions, which is not a store egzo supports. `env` stays only because a throwaway shell
  export is how people try things; it warns for that reason.
- **When secrets are read.** On the host, by the CLI, in the user's session, once per command, and only by the
  commands that need the values (`up`, `diff` and `restart proxy`, which loads the policy again; `spawn` and
  `rm` never read one). They go to the
  proxy as described under Hardening ("Secrets reach the proxy only through `engine exec` stdin"). A command
  that cannot read a secret fails before it creates anything. `project check` reports `set`, `empty`, `missing` or
  `unreadable` with the backend's safe reason and never a value.

### Stand-ins

A secret lives in the proxy. The agent gets a **stand-in** for it, its own, in the variable the service names
(`placeholder`), and uses it as if it were the secret. The proxy swaps it for the secret in requests to the service's
hosts, in the fields and headers the service names only. **A request without the agent's stand-in gets no credential**:
it goes as it was sent. There is no other way to use a secret (no header set on every request): holding the agent's
proxy address (an install script, a page in the browser, a container the agent starts) is not enough.

```yaml
egress:
  default:
    services:
      example-login:
        hosts: [app.example.com]
        credential: main/sites/example/password
        placeholder: EXAMPLE_PASSWORD
        fields: [password]
```

- Every agent whose profile has the service (after `extends`) gets `EXAMPLE_PASSWORD=egzo-ph-<32 hex>` in its
  environment. The name must be a valid variable name that egzo does not set itself, and cannot also be in
  the agent's `env`. Every service with a secret has a `placeholder`; a service without one is an allowlist entry.
- **Per instance, derived, never stored.** The stand-in is `egzo-ph-` and 16 bytes of an HMAC-SHA256, keyed with a key
  derived from the project's secret key, of the instance's id and the service's name (`internal/proxy/standins.go`).
  The proxy computes it for the instance a request's proxy credentials prove, so only that instance's stand-in is
  swapped: another agent's, an earlier instance's, or a public constant goes unchanged. Spawn asks the proxy for the
  instance's stand-ins once it has bound the instance (`GET /agents/{id}/stand-ins` on its operator API) and puts them
  in the container's environment. They survive a proxy restart and a secret's rotation; a new secret key changes them
  (the instances must be spawned again). Without the secret key the proxy swaps nothing.
- The built-in `github` gives the variable its client reads, `GH_TOKEN` (`Authorization`), and a provider the one its harness reads. A
  built-in is only a shortcut for a definition the file could write out.
- **`git_credential_helper: { username: <user> }`** on a service makes egzo configure git's credential helper for each of
  its hosts, through `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_n`/`GIT_CONFIG_VALUE_n`, answering the user and the stand-in's
  variable, so git over HTTPS sends `Authorization: Basic` with the stand-in as the password. It needs a placeholder and
  `Authorization` in `headers`; the user name is a plain word (it is written into the helper's shell line). The built-in
  `github` has it with `x-access-token`. The git jobs egzo runs through the proxy (the base clone, the fetch before a
  worktree) get the same, as their identity's.
- The proxy swaps the stand-in **only in requests to the hosts of that service (under its `paths`, when it has some),
  from the instance it belongs to, and only where the service says**: `fields` (names of fields of an
  `application/x-www-form-urlencoded` body, or of members of a JSON body at any depth, whose whole string value is the
  stand-in; matched exactly; a form body with a byte a browser would have encoded gets nothing swapped, since a
  server may read it as JSON or split it on `;`) and `headers` (header names, matched without case: the stand-in
  anywhere in the value, or as the password of `Authorization: Basic`, which is decoded, swapped and encoded again with
  the same user). A service with a placeholder needs one of them (`project check` refuses one without, with no
  default: a default would keep the hole) and only such a service has them. Anywhere else (another field, the path,
  the query, another header, a multipart or plain body) the stand-in goes unchanged, and the request's audit event
  says so (allowed, code `outside-fields`, naming the service, never where it was): a site echoes fields such as a
  user name, a search or a saved comment back, and a stand-in swapped there would hand the secret to the agent. The
  proxy never looks at responses.
- The value is written the way the place needs it: percent-encoded in a form field, JSON-escaped in a JSON string,
  as is or Basic-encoded in a header; every other byte of the body stays as it was. `Content-Length` is recomputed.
- Bodies are scanned only for a service with `fields`, when they are uncompressed and at most 1 MiB. **A request to
  the host of such a service with a body that cannot be scanned (compressed, or over 1 MiB) is refused**, never
  forwarded half-handled: the proxy answers `413` (too large) or `415` (compressed, with `Accept-Encoding: identity`,
  RFC 9110 15.5.16) with a message that names the reason, and logs the request as denied (code `placeholder`) with the
  same reason. The rule depends only on the request, so a given request always succeeds or always fails, and the
  failure says why. The reason is a fixed sentence: nothing taken from the request is ever put in it, since the agent
  controls the request. Such hosts are meant for logins and API calls, not uploads; see
  [docs/sandboxing.md](docs/sandboxing.md#limits-of-secret-injection).
- Hosts of a service with a secret are TLS-intercepted and audited.
- None of this stops the agent from *using* the secret while it runs: it reads its own stand-in (see
  `docs/security.md`, "How secret injection works").
- **Approved jobs get values through the job's own proxy identity; the hub never holds a value.** A job template's `secrets:`
  lists `<vault>/<name>` references with descriptions, and its `services:` names services of its `egress:` profile. The CLI reads
  the secret values at `up` and hands them to the proxy with the policy; the link, control and hub carry only references. When a
  hub user approves a job request, the proxy mints a proxy credential for that job alone, bound to its id, job template and the
  hash of the approved request (files, command, `repository@digest`, egress, timeout, runtime, resources, secrets, services),
  after checking every secret and service against the template's allowlist in the loaded policy. Before it starts the
  container, the link recomputes that hash from exactly what it is about to run and refuses to start on a mismatch with the
  approved hash (the hub's decision and the proxy's binding, never control's record). The container gets that
  credential as its proxy credential: it authorizes the job's egress under the template's profile, audited as the job, and one
  fetch of the approved values (`POST /v1/job/secrets` with the request hash; egzo's helper writes each as a `0400` file under
  `/run/egzo/secrets` in a tmpfs, then execs the main command). The approved services get stand-ins made for that job only; a
  service credential is never in the container. The credential is revoked when the run ends (exit, timeout, kill, link restart)
  and expires at the template's timeout plus five minutes if a link dies; a revoked or expired id is spent. The hub keeps the
  request's names, command and hash, reads the bundle only for the approval view bound to that hash, and never holds a secret
  value. Output is returned as is, so a job can print a secret; the approver reviews the bundle, command and digest
  (`docs/jobs.md`, `docs/security.md`).

## Egress policy (decided)
- Two top-level concerns: `proxy:` is infrastructure (image, audit); `egress:` is policy.
- `egress:` is a map of named **profiles**. A profile defines all rules and credential injections.
  An agent links to exactly one profile with `egress: <name>`; omitted => `default`. If `default`
  is not defined, it denies everything. There is no `deny` key and no other default: anything not
  allowed is denied.
- Profile keys: `extends` (one parent profile), `allow` (hostnames, `*.domain` globs, or `*`),
  `services` (map).
- `allow: ["*"]` is how full internet access is granted; it is still proxied and audited, and
  stand-ins are still swapped only for hosts of services in the profile.
- A **service** defines *how* to talk to something: `hosts` (required), an optional `credential`, and at most
  for a secret credential a `placeholder` (an environment variable name, with `fields` and/or `headers` saying where it
  goes, see Stand-ins). A service without one is a pure allowlist and cannot have a secret. Optional `inspect: true` audits request paths.
  Optional `paths` (path prefixes, matched by whole segments) limits the swap to the requests under them, for a
  host that is also a website or a console; the other paths stay reachable, with nothing swapped. A prefix is a plain
  path, and a request under one whose path the server could resolve outside it (a dot segment, a backslash, a needless
  or double escape, an escaped control character or byte outside ASCII) is refused. The audit names on each request the
  services whose stand-in was swapped (`substituted`), the OAuth service whose token was (`injected`), or says why none
  was (`outside-paths`). There is no method scope; a key for it is rejected like any other unknown key.
- **Service hosts are exact, or a wildcard without a secret.** `hosts` take what `allow` takes (`host`, `*.domain`,
  `*`, folded like any name). A service with a `placeholder` may only name exact hosts: a wildcard
  would hand the secret to every subdomain, including attacker-controlled ones, so `egzo project check --resolved` refuses it (a secret
  bound to an inherited wildcard service fails the same way). A wildcard service without a secret is an allowlist entry
  (it counts for reachability and for the harness-provider warning) and, with `inspect`, audits every request to the
  hosts it covers. It can sit next to an exact service with a secret on a covered host: the exact one swaps, `inspect`
  still applies. `*.domain` does not cover `domain`. There is no key that weakens TLS verification or the Encrypted
  Client Hello rule, and unknown keys stay errors.
- A **credential** has a `method`: `secret` (`{ method: secret, secret: <vault>/<secret> }`, read from a vault at
  `up`; a string is short for it) or `oauth` (`{ method: oauth, token_url, revoke_url }`: the tokens of a sign-in,
  captured and renewed by the proxy, see OAuth services). `secret:` on a service is gone (no backward compatibility).
- `services` entries have two forms: a **string** `<vault>/<secret>` is short for `{ credential: <vault>/<secret> }`;
  an **object** with `hosts` defines the service, an object **without** `hosts` binds a credential to a built-in service
  (over an inherited service, it merges into it: `extends` below) and may name nothing else. A binding's method must be the
  service's: a sign-in for an OAuth service, a secret for the others. There is no null form. An object with
  **`extends: <built-in>`** is that built-in under another name (its hosts, paths and injection, which follow egzo's), with its own `credential`, `paths` and `inspect`; other keys
  are refused, and only a built-in can be extended (a service of the profile already is in it).
- **OAuth services** (`credential: { method: oauth, token_url, revoke_url }`, or a provider with `method: oauth`). The proxy
  terminates TLS for the token URL's host: while the service has no live sign-in (none yet, or one that ended), a code
  exchange goes to the provider and the tokens of its answer are kept (sealed with the project secret key,
  `egzo/v1/oauth`, in the private volume) and replaced by stand-ins; a refresh with a stand-in is answered by the proxy;
  a stand-in in any other grant is refused. **While a sign-in is live, no agent can replace it or go around it**: any
  other grant (a code exchange, a raw refresh token) is refused with `invalid_grant` before it reaches the provider and
  audited as denied (code `sign-in`); a capture that loses a race to another is refused the same way. A revoke with a
  stand-in ends nothing: the stand-ins are shared by the project's agents, so the client is answered `200` (it forgets
  its tokens) and the audit says so; only `egzo proxy logout` revokes the real refresh token and ends the sign-in. On the service's hosts and paths, `Authorization: Bearer <stand-in>`
  becomes the real access token; any other token is untouched. Stand-ins are recognizable (an `egzo-` signature or
  prefix), so a stale one gets a 401 "sign in again" instead of reaching the provider. The proxy renews ahead of
  expiry (5 minutes, at least every 8 days, no more than every 30 seconds), saving the rotated refresh token first;
  `invalid_grant` ends the sign-in. Two OAuth services in one profile cannot share a host or a token URL (the proxy
  would use the first by name). One sign-in per service per project; `project check` and `agent spawn` report it,
  `egzo proxy logout` ends it, `project down` and a move to another secret key end it.
- `proxy.upstream` is what the proxy trusts and may dial on the way out, project-wide: `ca`, PEM certificates added to
  the system roots for the TLS it makes upstream (read at `up`, sent with the policy), and `private_hosts`, exact names
  it may reach at a private address (never loopback or link-local). For a service inside a company network; the OAuth
  specs put their stub provider behind it.
- Name resolution for a service: the profile's own definition (with what it inherits through `extends`), then the
  built-ins. Binding a service that has a `placeholder` with no secret is a validation error, and
  so is a secret on a service without one.
- `extends` is resolved when the file is read, with Compose's merge rules, as for every section (docs/project-file.md, "Merge
  rules"): `allow` lists combine; `services` and `ssh` merge by name and key by key, so `{ credential: ... }` changes only the
  secret of an inherited definition; `!override` replaces, `!reset` removes; a string over an inherited definition is an error.
  One parent only; cycles and unknown parents are errors, and there is no implicit `default` to extend.
- **One built-in service** ships with egzo as data: `github` (`github.com` and `api.github.com`, `GH_TOKEN` in `Authorization`: `gh`'s
  `token`, or the password of git's Basic credential, from `git_credential_helper` with `x-access-token`). An object with its name replaces it.
- **Model providers are not services in the file** (`providers:`, [docs/providers.md](docs/providers.md)), as an account is chosen per agent
  while a profile is shared. An entry is one account at one provider, under a name of the user's; `type` is the provider's id in OpenCode and
  models.dev. An agent names one, whatever its harness: two are two templates. `model:` is the id at the provider, and egzo adds the
  harness's prefix.
  - **To the proxy a provider is one more service**, under its own name, of a policy made for the agents that use it: `<egress
    profile>+<provider>` (`ResolvedAgent.ProfileName`, `Resolved.ProfileOf`). Isolation, stand-ins, paths, OAuth and the audit are the services'
    own, and an agent never gets another account's credential. A provider and a service cannot share a name, and one agent's provider and
    services cannot share a variable, a host or a token URL.
  - **The types are a hand-written table** (`internal/config/providers.go`): hosts, paths, variable, headers and sign-ins. It decides where a
    key may go, so it is never fetched or generated; models.dev is only a reference, which a weekly check compares it with
    ([internal/config/PROVIDERS.md](internal/config/PROVIDERS.md)). An entry without a `type` gives the same itself.
  - What a harness needs to find a provider that is not its own (Claude Code and Codex on OpenCode's models) is filled in when the file is
    resolved, as the template's `env` and `settings`, which win over it.
  - A subscription token (`method: setup-token`) and an API key are told apart at `up`, by the value's prefix. OpenCode's types need a
    `model:`, as a harness left to choose picks one that is billed per use.
  `egzo project check --resolved` prints each profile fully resolved.
- **ssh servers** (`ssh:` in a profile, a map by name) are the ssh analogue of a secret service: the agent runs `ssh <name>`, the proxy
  holds the key and re-originates the connection. A server has `host` (one exact name or address, no
  wildcard, no port), `port` (default 22), `user` (fixed here: the agent never picks the remote account), `key` (a
  `<vault>/<secret>` holding an unencrypted private key) and `host_key` (required: a `SHA256:` fingerprint or a public key line,
  and there is no value that means trust on first use). The name is a lowercase label (the agent's `Host` alias; not `root`).
  No other key exists, so nothing weakens the checks. `extends` merges ssh servers by name, key by key. A server opens no HTTPS
  host. `--resolved` shows the key's reference, never the key.
- Reachability for an agent = its profile's `allow` plus the hosts of its services (after extends).
- Validation: unknown profile, unknown parent, cycle, unknown service name (suggest close names),
  unknown vault secret, two services in one profile sharing a host with different credentials
  (ambiguous), and a warning when an agent's profile cannot reach its harness's provider host.
- The proxy config is compiled per profile and applied per agent through the per-agent proxy
  credential; changing a profile changes the proxy's config hash (proxy recreated, CA kept).
- Harness integrations may need credential-free hosts (Claude Code: `platform.claude.com`). For now
  these are declared explicitly in `allow`; whether integrations declare them is open.
- Unverified: that GitHub accepts `Authorization: Bearer` for git over HTTPS (spike).

## ssh through the proxy (decided, built)
- A second listener of the proxy (`:2222`, agents reach it as `proxy`) terminates ssh and re-originates it (`internal/proxy/ssh*.go`, `golang.org/x/crypto/ssh`).
  Public key authentication only. The identity of an instance is an ed25519 key **derived from its token** (HKDF), so there is nothing to
  store: `up`/`spawn` bind the public half (`Binding.ssh_key`), `egzo agent run` writes the private half to `~/.ssh`. The decision is taken on the key
  that signed, not on the keys offered (CVE-2024-45337). The ssh *user* the agent asks for is the name of a server in its profile; an unknown
  identity, a server of another profile and an agent without a server get the same refusal.
- Then the proxy dials the server (dial timeout, private addresses allowed because an operator named the host; loopback and cloud metadata
  addresses refused) with the key of the profile and checks the pinned host key. A fingerprint pin cannot say which key type the server has, so
  each type is tried in turn; a public key line fixes it. A failure reaches the agent as ssh itself would show it (stderr, exit status 255) and never
  quotes the key; the audit records the key the server presented.
- Relayed: exec, shell, pty, window-change, env, signal, stderr, exit status, end of input. Refused and audited: direct-tcpip, tcpip-forward, agent and
  X11 forwarding, every subsystem but `sftp`. Bounded: 10 sessions per connection, per-agent and global connection limits, 16 handshakes at once per source address (each agent has a network of its own) and 256 in all, keepalive both
  ways, one hour idle. Unbinding an agent or changing its identity closes its connections.
- The proxy publishes `ssh_config` (one `Host` per server name of the policy, all the proxy's listener, told apart by the user) and `ssh_known_hosts`
  (its host key under the alias `egzo-proxy`, strict checking) in the shared CA volume whenever a policy is loaded. The agent copies the servers into a
  managed block at the top of `~/.ssh/config` (copied, not included: ssh refuses an included file owned by neither the user nor root).
- ssh needs a passwd entry for its uid and takes `~/.ssh` from its home; egzo gives the agent's user one (see "The agent's user has a passwd
  entry"), so the stock `openssh-client` runs as it is.
- Config: `egress.<profile>.ssh.<name>: {host, port?, user, key, host_key}` (see Egress policy). Keys are unencrypted (no passphrase, no FIDO).

## Egress proxy and TLS (decided)
- MITM for hosts of services with credential injection in the agent's profile. Everything else allowed
  is a CONNECT tunnel with host/SNI match (domain-fronting protection), **except for a client that sends Encrypted
  Client Hello**: the extension can hide the real server name, and GREASE (what Chromium sends to every host through a
  proxy, since it never resolves the destination and so never learns an ECHConfig) has the same format as real ECH
  (RFC 9849), so the proxy cannot tell them apart and cannot strip the extension (the client's `Finished` covers
  its hello). It therefore never tunnels such a hello: if the outer SNI is the approved host it terminates TLS with the
  project CA, replaying the bytes it read (failing closed to interception, never to passthrough); a missing or different
  name is denied as for any hello. This needs no switch and no client change. A terminated-because-ECH connection is
  logged as a `connect` with the mode `intercept` (reason code `ech`) and a `close` with bytes, not per request (a host with `inspect`
  never gets there: it is intercepted for every client from the start and logs each request, with the mode `inspect`). Every ECH codepoint of the drafts and the legacy ESNI extension count as ECH. A client that does not
  trust the project CA fails the handshake and the audit says why and what to do. The handshake has a hard time limit
  that a trickle of bytes cannot extend; the idle timeout counts after it. Hosts are compared lower case with one
  trailing dot trimmed (CONNECT target and Host header alike), and a Host header that is not a plain name is a 400. Clients that send
  no ECH are tunneled as before. Hosts of services with a
  a secret are intercepted too. `inspect: true` on a service intercepts its hosts only to audit them
  (off by default): the audit then has a `request` line (method, path, status; never the query string or a
  body) for every request, which is exactly what an intercepted host with a secret already
  gets, so `inspect` matters for the hosts of a service with neither. The price is the interception: a client
  that pins its certificate stops working on an inspected host.
- One CA per project, generated by the proxy when the first policy brings the secret key (ECDSA P-256), private
  key only in a volume mounted into the proxy, sealed with the project secret key; never in an agent, the CLI or the hub. Persistent across proxy
  recreation (regenerating would force agent restarts); `egzo project rotate-ca` is explicit. Leaf certs are
  minted on the fly, short-lived, cached in memory. NameConstraints = later hardening (todo spec).
- Trust distribution: proxy publishes `ca.crt` and a combined bundle (system CAs + project CA) to a
  volume writable by the proxy, read-only for agents. Agents bind-mount the bundle over
  `/etc/ssl/certs/ca-certificates.crt` and get `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`,
  `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`. Agents start after the proxy is healthy.
- Per-agent policy comes from the agent's egress profile, keyed by the per-agent proxy credential.
- v1 lessons to port as specs: always HTTP/1.1 toward the agent (Bun rejects an HTTP/2 status line);
  never re-encode bodiless responses (304/204/1xx/HEAD) as chunked; aborted handshakes from
  pre-warmed connections log as `aborted`, not `denied`; `platform.claude.com` allowed w/o injection.
- Pinned-cert hosts cannot be injected (out of scope).

## Browser
- The stock harness images (`claude-code`, `opencode`, `codex`, `pi`) carry Chromium (installed at build time in `/opt/ms-playwright`), the
  pinned `@playwright/mcp`, and `libnss3-tools`. No flavor, no recipe: a browser is a basic tool.
- `egzo agent browser` (in-container role) builds the Playwright MCP configuration from the agent's environment (the
  proxy URL's credentials as separate fields, loopback bypassing the proxy, headless, isolated profile, no sandbox,
  small `/dev/shm`, output in a temporary directory, never the workspace) and runs `playwright-mcp`. Nothing is configured
  by hand in the client: no ECH policy, no proxy flags.
- The harness integration registers it as a stdio MCP server `playwright` next to `egzo`, only when `playwright-mcp` is on
  the `PATH`. `egzo agent run` imports the project CA into `~/.pki/nssdb` when `certutil` is on the `PATH` (Chromium
  ignores `SSL_CERT_FILE`).
- Reach is the egress profile; the proxy terminates what a browser sends (see Egress proxy and TLS).

## Session backend (decided: the pty holder, built)
The holder is `egzo agent run`, the entrypoint of every egzo harness image (`internal/session`). It runs the
harness on a pty inside the agent container, serves clients on a unix socket in the container, and is a raw
pass-through: no tmux, no screen model, nothing drawn around the TUI, so the user's own terminal keeps its
scrollback, clipboard (OSC 52), hyperlinks, truecolor, Shift+Enter and mouse. What it does add:
- clients are `egzo agent attach` run through `engine exec` with a terminal (`egzo agent attach`): any number of
  read-write clients, and read-only observers (`--read-only`) whose keys are ignored and never count as a
  human typing; the detach key is the client's (default Ctrl-], `--detach-keys`), and the engine's own
  Ctrl-P Ctrl-Q detach is switched off for terminals, because it would swallow keys of a TUI;
- a client starts with the last 64 KB the program wrote, then the program is asked to repaint at the client's
  size (a real size change, or a one-column wobble when the size is the same: the kernel only signals on a change);
- it types injected messages (bracketed paste, then Enter) and the interrupt key, and watches the output for
  quiescence-based harnesses.
The fidelity matrix is `specs/session/test_session_attach.py`, run against a stand-in TUI (`specs/fixtures/fake-tui.sh`) so
every row is observable: all byte values both ways, a 36 KB bracketed paste, resize, truecolor, no alternate
screen, Ctrl-C and Ctrl-D reaching the program, OSC 52 / OSC 8, detach and reattach, two clients, observers.
Known limit: a detach-key byte inside pasted data detaches. tmux was not built: it takes the outer alternate
screen, so native scrollback is lost.

## Messages (decided, replaces pasting message text into the terminal)

Everything people and agents say to each other is a **message**. The terminal only ever gets a short fixed
line announcing a message; the message itself is fetched through the agent's tools (MCP). This keeps the
sender out of anything typed (nothing a message contains can forge an origin or leave the paste), gives
the typed line a user's authority, and makes a retry safe because the announcement carries no content.

### The model
- **Addresses:** `operator` (the CLI), `user:<id>` (a person, via the hub), `agent:<instance id>` (never a name: a typed name is
  resolved to the live instance's id at the edge), and `egzo`, which only sends notices: the
  request that tells a running agent its access changed (`access`, below), and the one that tells it a message it sent a person did not
  reach them (the hub's `undelivered` verb). Each kind of notice has an announcement of its own; they are not rate-limited.
- **A message to a person the hub kept from them** (disabled, or no role on the project): the hub says so with the link's `undelivered` verb
  and a reason in words for the agent.
  Control sends the agent a notice from `egzo`, keyed by the message, so a report made twice is one notice. It names the message, its
  start and the reason, and says how to send it again with `message(to, re)`: the retry is the agent's. A question or request nobody will
  see is closed as `failed`, so the agent does not wait for an answer that cannot come; a result stays as the agent closed the request; an
  update gets no notice, since what ends the same request tells.
- **A message** has an id (`m` + 32 random hex characters, unguessable: it is a capability), `from`, `to`, a
  `kind`, `text` (at most 16 KB), `re` (the id it answers or belongs to), `hops`, and for a question
  `choices` (a list of strings, for quick answers; unused for now).
- **Kinds:** `request` (`message`, or `egzo message send`), `question` (`ask`), `resolution` (what `resolve`
  sends back to the sender: the result of a request, or the answer to a question; it carries an `outcome`),
  `update` (`update`: progress on a request).
- **States** of a request or question: `queued` (written), `announced` (the line was typed into the
  recipient's terminal), `fetched` (the recipient fetched it), `resolved` (with an outcome: `done`,
  `declined` or `failed`; terminal: a requester who is unhappy sends a new message). A resolution or update
  is announced like a message and closed once fetched; a newer update on an open request supersedes an earlier
  unread one, and an update on a resolved request is neither announced nor listed. A message to a person is not
  announced: it waits in `egzo message ls` until answered (`egzo message reply`); the hub shows it in their inbox.
- **Ids are checked, not trusted:** `get_message`, `resolve`, `update` and `ask` work only on messages
  addressed to the calling agent, and `resolve`, `update` and `ask` only after it fetched the message. An
  unknown id and someone else's id answer the same: "no such message".

### The agent's tools (MCP server `egzo`, `http://control:7777/mcp`)

| Tool | What it does |
|---|---|
| `list_messages()` | The agent's own open items: requests and questions it has been announced or has fetched and not resolved, and unread resolutions and updates. After a restart, or when context was compacted and ids were lost, this is how it finds what it owes. Never shows what was not announced yet. Also `sent`: the requests and questions it sent that are not resolved, with their state and latest update (`GET /v1/messages?sent=1`), so a sender sees progress and delivery. |
| `get_message(id)` | Fetch one message addressed to the agent: sender, kind, text, `re`, time, with `from`/`to` shown as the live names and `from_id`/`to_id` carrying the instance ids. Marks it `fetched`. |
| `resolve(id, text, outcome)` | Close a request or question with a result. Sends a `resolution` to the sender. Terminal. On a request or question the agent sent a person, it closes it (it no longer needs an answer): the person gets the text as the `resolution`. |
| `update(id, text)` | A progress note for the sender of request `id`. Agents are told to send one when they need time. |
| `ask(id, text, [choices])` | Ask the sender of message `id` something. Leaves `id` open; the answer comes back as a `resolution` linked to it. |
| `message(to, text, [re], [choices])` | A new request to `operator`, `user:<id>` or `agent:<name>` (resolved to the live instance id) or `agent:<instance id>`. It does not resolve anything. This replaces `handoff`: an agent that needs something done sends a message, waits for the resolution, then resolves its own request. |
| `status(text)` | One line on what the agent is doing, shown by `egzo ps`. |
| `agents` | The other agents, each with its instance `id`, `name`, template, harness, activity, open counts, who started it and whom it works for; every template with its harness, model and what its agents may spawn; under `you`, its own `id`, `name`, template, principal and what it may spawn. `spawned_by_you` compares instance ids. Never a template's workspaces, egress, prompt or env (core gives control each instance's template, harness, starter and principal at spawn and at every `up`, keyed by instance id in `PUT /v1/identities`). |
| `access` | What the agent may reach (`internal/access`): its egress profile, allowed hosts, each service with its kind of credential (injected, placeholder and its variable, sign-in, none) and how to use it, the ssh servers. Never a secret or a vault reference. Core gives it to the control sidecar at spawn and at every `up` (`PUT /v1/access`, all instances at once, after the policy is loaded); when it changes for an agent that had one, control sends that agent a request from `egzo` saying what changed, closing (outcome `superseded`) the one it had not resolved: the new one says what changed since the access the agent last knew, so an agent has at most one open. The session holder checks the published ssh servers once more before it types a line, so the agent finds them. `GET /v1/access` and `egzo agent access` answer the same. |

Retired: `say` (use `message` to `operator` or `update`), `ask_user` (`ask`), `get_answer` (the answer is a
message), `check_inbox` (`list_messages`), `handoff` (`message`).

### Announcing
The holder asks the control sidecar when the terminal is ready; control answers with the line to type.
- **Gates:** the agent is `idle`, nothing it was announced is awaiting a fetch, the TUI has taken the terminal and
  drawn its prompt, and no read-write client has typed for `inject.human_quiet` (default 30 s). Read-only
  observers never block, and only keys count as typing: focus events, mouse reports and a terminal's answers to queries do not
  (`session.Typed`). A spawn's task skips the quiet gate: the holder keeps read-write clients out (`HoldAttach`) from its start until
  control says no task waits (`GET /v1/task`) or the task is typed, at most two minutes, so the task is the first prompt. A half-typed draft merges with the line (no screen model); accepted.
- **Mechanics:** one atomic write of `ESC[200~ line ESC[201~`, a pause, then Enter, as before. Only the
  id varies in the line, and it is hex, so there is nothing to sanitize but nothing to trust either.
- **The lines** (control composes them, in one place; one line per kind, joined, when several are pending):

| Kind (and sender) | Typed line |
|---|---|
| request from `operator` or a `user` | `check egzo message <id> and handle the request for me.` |
| request or question from an `agent` | `egzo message <id> from another agent is waiting: fetch it and decide whether it fits your work.` |
| resolution (a result) | `egzo message <id> is the reply to your earlier request: fetch it.` |
| update (progress) | `egzo message <id> is an update on your earlier request: fetch it.` |
| resolution of a question (an answer) | `egzo message <id> answers your question on request <request id>: fetch it.` A resolution carries `re_kind` (the kind it closes) and, for an answer, `on` (the request the question was asked about). |
| notice from `egzo`: access | `egzo message <id>: your network access changed; fetch it.` |
| notice from `egzo`: undelivered | `egzo message <id>: a message you sent a person did not reach them; fetch it.` |
| several of one kind | `check egzo messages <id1>, <id2> and handle each one.` (wording of the kind, ids listed) |

  A message pending when the harness starts is announced the same way once its TUI is ready.
- **Fetching is the acknowledgement.** No fetch within `inject.ack_timeout` (60 s by default) announces
  again, safely, up to three times in all; then the message is `unconfirmed`, shown by `egzo message ls`, and
  still found by `list_messages`. Reporting `working` no longer acknowledges anything.
- **Interrupt:** `egzo message send --interrupt` makes the holder send the harness's interrupt key first, as before.
- **Limits** (a loop between agents is easy to start): at most 20 open requests per recipient (one sender holds at most 5 of an agent's), a thread is
  at most 8 messages deep (`re` adds one hop), and a sender may send at most 30 messages a minute
  (a refused send counts). A person must be one the project knows (`operator`, the hub's people, a starter, the thread's other party).
  Compaction drops closed messages after 7 days, sooner when the log is full, and keeps only the newest status, activity and
  change of each exposed port of an agent, so the log and the sidecar's memory stay bounded.
  Past a limit the tool answers with an error that says which.

### Agent status: what the harness does, and what the agent owes
- **Activity** (from the states a harness reports, the holder and the engine): `starting`, `idle`, `working`, `blocked` (the
  harness is stuck on its own UI: a permission dialog, a login: something only a person at the terminal can
  answer), `stopped` (the container is not running). `working`, `blocked`, `starting` and `stopped` hold back
  announcements; messages for a stopped agent wait and are announced when it is ready again.
- **Overlay**, derived from messages and never a gate: `open: N` (requests and questions fetched and not
  resolved) and `waiting` (it has asked a question that is not answered). An agent that asked something
  usually ends its turn and goes `idle`, so `waiting` must not hold announcements back, or the answer
  could never arrive.
- **Background tasks** (#550) are what an idle agent left running, `[{type, text}]`, from a harness that reports it (Claude Code's `Stop` hook,
  OpenCode's `experimental.job.updated`). There is no activity for them and nothing is decided by them: the agent is `idle` and is announced
  its messages. They are in the data of the `activity` event. A list replaces the last one, `idle` without a list keeps it, and any other
  activity or a new boot ends it.
- `egzo ps` shows ACTIVITY, OPEN and WAITING next to the status line.
- Signals: the state a harness reports in egzo's own words (`idle`, `working`, `blocked`, with a `reason` for people that the
  control never reads). Claude Code's hooks run `egzo state <state> --reason <hook>`; the mapping from its hook names (and its
  notification kinds: `idle_prompt` idle, `permission_prompt` and `elicitation_dialog` blocked) lives in `internal/harness/claudecode.go`.
  OpenCode's plugin posts the states itself. Then the holder
  (for harnesses that report no state, quiet output means idle: `inject.idle_signal: quiescence`), the engine.
- If we interrupted, control marks idle itself; a human Esc may not fire Stop.

### The human side (CLI)
- `egzo message send AGENT TEXT [--interrupt] [--wait [--timeout D]]`: a request from the operator. `--wait` prints
  updates to stderr and the resolution's text to stdout, and exits 0 for `done`, 3 for `declined`, 4 for
  `failed`, 5 when the timeout passes (the message stays open).
- `egzo message ls [--kind K] [--state S] [--to X] [--from X] [--all]`: open messages (`--all` includes resolved ones) with id, from, to, kind,
  state and the start of the text. `egzo message ls --kind question` is `egzo message ls` limited to open questions.
- `egzo message reply ID TEXT [--outcome done|declined|failed]`: resolve a message addressed to a person: it
  answers a question, and closes a request an agent made of the operator.
- `egzo events`: the raw typed stream (`message`, `announced`, `fetched`, `resolved`, `unconfirmed`,
  `interrupt`, `interrupted`, `activity`, `state`, `status`, `retired`).

## Spec visibility (decided)
- Labels stay small, flat, readable (see Reconciliation model); observed state (image, env, mounts,
  networks, resources, health) comes from `inspect`: the engine is the truth.
- The full resolved spec is a redacted snapshot, not a label: `up` writes `specs/<hash>.json` to the
  control volume (history, keyed by hash), read via the operator socket; `up` also records which one
  is current, and publishes its hash with the templates. It includes per-service hashes, so
  staleness vs container labels is detectable (display problem only).
- Redaction: vault refs stored as refs; values from `${VAR}` interpolation stored as the original
  `${VAR}` text (the config hash covers the expanded value, so a changed var still recreates); the
  per-agent token never goes in a label or the snapshot.
- Drift detection is CLI-side (`egzo project up --dry-run` / `up --dry-run`): resolve the file, compare per-resource
  config hashes (Compose's model).
- Trade-off accepted: the hub's detailed spec view needs the link and the control container running.

## Still open (design)
- Self-ending instances (a `deadline`, an `on_done` of stop, remove or keep) enforced by the in-container
  supervisor. Not decided, so there is no policy and no default: an instance lives until someone removes it.
- A retried event that repeats its first message (spawn refuses an existing name, `send` is not idempotent).
- Which is the resolved template that spawn reads: it needs the expanded `env` values, which the redacted
  display snapshot does not keep (`${VAR}` text), so the published templates are a separate file.

## Still open (spikes)
Answered: the session backend is the pty holder (it passes the fidelity matrix; tmux was not built); `egzo-agent`
is the egzo binary baked into the harness images; OpenCode reports idle through a plugin (`session.idle`); a
Claude Code `SessionStart` arrives before its first-run dialogs are answered.
1. The specs on rootless Podman with gVisor, a platform that has no CI cell yet.
2. Claude Code hook behaviour on a user interrupt (does Stop fire?) and the exact Notification texts per release.
3. How a harness behaves with a real model in the loop (reply capture, `say` from the Stop text).
4. Practical label size limits on docker and podman, incl. remote engines.

## specs/ (pytest)

The suite is the status report: `specs/README.md` explains the done / broken / unsupported model.
A run tests egzo on one reference platform (docker, docker-gvisor, docker-sysbox, docker-kata, podman, podman-rootless: what the
host is like, not what egzo is asked; docker-gvisor is Docker with `runsc` as its default runtime and docker-sysbox Docker with
`sysbox-runc`; docker-kata is Docker with Kata registered as the runtime `kata`, which the specs give every agent template that
names none, the one thing a platform tells them, #319), named with `--engine` or chosen from the machine by `select_platform.py`; CI runs one machine
per platform (specs/README.md, "In CI"). It builds its own sidecar and agent images (in CI, it runs on the released images
of the run instead: `EGZO_SPEC_IMAGES`), and needs the internet for the specs that
talk to real hosts (they fail when offline) and a registry for the image-name spec (`EGZO_SPEC_REGISTRY`).

    specs/
      spec_status.py       # plugin: per-area table, --spec-json
      select_platform.py   # picks the reference platform on a developer machine
      conftest.py          # egzo binary, project dirs (live_project, shared_project, team), engine matrix, images, cleanup
      support.py           # builders so specs read as the YAML they describe
      clitree.py           # the command tree of the real binary, so a spec's command line is checked against it
      agentapi.py          # an agent as the control sidecar sees it; a team of agents sharing one project
      proxykit.py          # the proxy specs' profiles and probe
      test_*.py            # what needs no engine: schema, egress profiles, secrets, workspaces, project name, meta
      project/ agent/ service/ system/ message/ workspace/ session/ proxy/ harness/ browser/
                           # what runs on the engine, laid out like the CLI; one project per module, scenarios that follow a story

`specs/README.md` lists every file and what it covers, and how the specs are written.

Security specs are the differentiator: assert secrets never appear in `engine inspect`,
agent env, agent filesystem, or logs; assert direct egress fails.

## Implementation notes (what exists, and where it differs from the drafts above)

Built and covered by specs (Docker is the engine the specs run against now; Podman works through its
compatible socket but is not exercised by the current suite): `project up|down|check|rotate-ca|unlock`
(`up --dry-run`, `check --resolved`), `agent spawn|ls|rm|start|stop|attach`, `message send|ls|reply`,
`ps` (`--json`), `logs`, `exec`, `start|stop|restart`, `events`, `proxy log|rules`,
`system check`, `version`, plus the in-container roles `egzo control`, `egzo proxy serve`, `egzo agent run|browser`,
`egzo state`, `egzo prep`. Claude Code, OpenCode, Codex and pi run as harness images (`harness/<name>/Dockerfile`, built on the
shared `egzo-harness-base` image (`harness/base`: Node, git, the browser, the egzo entrypoint) with `make images`); `custom` runs any image.

Decisions taken while building (reversible; each is covered by specs):
- **`up` makes the infrastructure and spawn makes the agents.** Per-agent tokens are derived from the instance's name
  and a nonce control keeps for its instance id under a random project key on the control volume, so they are stable per
  instance and change when the instance is removed and its name comes back; the control sidecar hands them out by
  instance id. Secrets are read before anything is created, so a
  missing secret never leaves half a project behind. `up` leaves the instances that match their template alone,
  and re-attaches a recreated sidecar to the networks of all.
  Spawn creates the instance's network and home volume, attaches control and proxy to the network at their fixed addresses,
  registers the instance with control and binds it in the proxy, makes its worktrees (through the proxy, as the instance), then
  creates the container. If any step fails it removes what it made, in reverse, and never a worktree that holds work.
- **Staleness is judged against what `up` would publish from `egzo.yaml`**, so that it says what the next `up` recreates. `ps` and `agent rm --stale`
  compute the hashes from the file. A caller without the file (the hub) compares with the published templates.
  Spawn itself always uses the published ones.
- **Published templates** are JSON (`Published`: project, directory, egzo image, the uid:gid of whoever ran `up`,
  and one `Template` per agent: the resolved agent, its egress profile, the workspaces it lists, the absolute
  prompt path and digest, the resolved image and the hash) at `PUT /templates` in the control sidecar. They hold
  no secret, only references. The redacted snapshot below is for display; the templates are what spawn reads.
- **The proxy holds profiles and bindings.** `PUT /policy` carries the egress profiles with their secret values
  (hash-compared, in memory); `PUT /agents/{id}` binds an instance's token to a profile under the instance id (the proxy
  credential's user name) and `DELETE /agents/{id}` removes it, so spawn and rm never touch a secret and two spawns never
  race over a list. Audit events carry `agent_id` and `claimed_agent_id`, never a name. Loading a new policy keeps the
  bindings. `egzo restart proxy` loads the policy again and re-binds the instances.
- **The control sidecar registers agents by instance id** (`PUT|DELETE /v1/agents/{id}`; the file under `/state/agents`
  holds the instance's name and nonce). Names resolve to the live instance with that name; messages and registrations
  store ids. Unregistering closes every request still open for the agent as failed (so `send --wait`
  returns 4) and forgets its status. Messages to an unregistered id are refused as "that agent was removed".
- **What is left of an instance counts as the instance.** If its container was removed by hand, or a spawn could
  not undo itself, its network (labelled with the instance) still makes it an instance: `agent rm`
  and a second spawn of the name see it, and removing it clears its registrations too. `project down` unregisters
  every instance from control before it removes anything, and removes the control volume with the rest.
- **Recreate keeps the instance.** `agent recreate` makes a new container under the same id, so its token, its messages, its stand-ins and
  who started it stay (its labels and environment say who). Everything that can fail beside the old container is done first. Then the old
  one is stopped and renamed `<container>.old` (no instance's name has a dot), and removed once the new one is up; when that fails it gets
  its name back and starts again. A recreate that was cut short leaves the `.old` one, which the next recreate or `agent rm` clears; once there is a
  new container beside it, nothing else sees it. What takes something from an agent needs `--force`, and nothing is changed without it: it
  runs, or would not see all its files any more, because its template no longer uses its worktree or its home, has a directory where its clone
  is, or names another runtime than
  the one its disk image was made for. That data stays on the engine until `agent rm`.
- **An agent must be registered to be heard**, not only hold a valid token: a removed instance that is still
  running, and an id nobody registered, are refused by the agent API. A removed instance's registration and nonce are
  gone, so its token does not open a later instance of the same name.
- **Spawn and rm wait for the project lock** (up to ten minutes, saying so) instead of failing, so several
  spawns can be started at once and take turns; the network, the first thing a spawn creates, decides a race
  between two spawns of one name (the loser exits 17). A project made before instances existed has agent
  containers without an instance label: only `down` sees them.
- **Runtime errors belong to spawn.** An unpullable harness image,
  a program that exits at once and a git mode conflict fail the spawn, and `up` succeeds.
- **Secrets reach the proxy only through `engine exec` stdin** and live in its memory. The policy
  hash covers the secret values, so rotating a secret re-pushes the policy without recreating any
  container; a restarted proxy denies everything until the next `egzo project up` reloads its policy. The
  proxy container's `inspect` never holds a secret. Stand-ins are not in the policy: the proxy derives
  each instance's from the secret key, and the agent environments get only their own.
- **Operator APIs** are unix sockets inside the sidecar, called through `egzo <role> request METHOD
  PATH` run by exec (scratch images have no curl). Control: tokens, spec snapshots, the queue. Proxy: policy, CA rotation.
- **CA distribution is a read-only directory mount** (`/etc/egzo/ca` holding `ca.crt` and
  `ca-bundle.crt`) plus `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`
  and `NODE_EXTRA_CA_CERTS`, not an overlay of `/etc/ssl/certs/ca-certificates.crt`: a directory
  mount works the same on Docker and Podman. The CA key stays in a volume only the proxy mounts.
  `egzo project rotate-ca` makes a new CA in the proxy, publishes it and restarts the agents.
- **Proxy behaviour.** CONNECT only, port 443 only, agent identified by `Proxy-Authorization`
  (instance id and token). Hosts of services with a secret (or `inspect`) are
  intercepted: TLS is terminated with a project-CA certificate whose name must match the CONNECT
  target, requests for any other host inside the tunnel get 421, the agent's stand-in is swapped for the secret, the agent is always spoken to in HTTP/1.1, responses stream unbuffered. Every
  other allowed host is a tunnel, but the proxy reads the TLS ClientHello first and refuses the
  tunnel when the server name is missing or differs from the approved host (domain fronting), and terminates
  instead of tunneling when the hello carries Encrypted Client Hello with the approved name. A CONNECT with no
  `Proxy-Authorization` at all (how a browser starts: it sends credentials once challenged) is answered 407 and logged as
  the decision `challenge`; credentials that are present and wrong are a `deny` whose `claimed_agent_id` is the instance id the client
  named, with no proved `agent_id` or profile. Plain HTTP is refused (405); agents get `HTTP_PROXY`
  too so `http://` fails loudly. Audit lines (JSON, no bodies or query strings) go to the proxy's
  stdout (`egzo proxy log [--agent]`): one event per step of a connection, with the connection's id, its protocol, the
  decision and a reason code from a fixed list ([docs/sandboxing.md](docs/sandboxing.md), [the reason codes](docs/sandboxing.md#reason-codes)).
- **Hardening defaults.** Sidecars: read-only root filesystem, all capabilities dropped,
  `no-new-privileges`, tmpfs for `/tmp`. Agents: all capabilities dropped, `no-new-privileges`, an
  init process, writable root filesystem. Agents are always on an internal-only network, with egress only via the proxy. egzo's own containers run under the engine's default runtime, the host administrator's choice (gVisor or sysbox included); an agent runs under it too, unless its template names a runtime (`runtime:`).
- **Agents run as the invoking user** (`uid:gid` of whoever runs egzo, whatever the image's `USER` says), so
  what they write on the host belongs to that user. Volumes are created by the engine owned by root, so a prep
  container hands each volume an agent writes to (workspaces, its home) to that user after the agent's container
  is created and before it starts: the engine hands a volume to root when it is the container's working
  directory, which would undo an earlier chown.
- **On a rootless engine (Podman or Docker) agents run as `0:0`**, whatever the image's `USER` says, as on a rootful engine. The engine
  maps container root to the invoking user and the other uids to their subordinate ids, so the agent (with no capabilities) and
  everything it writes in a workspace, a worktree or its home are the invoking user's on the host; so is what is copied in as
  `0:0`, and what the prep container clones. egzo sets no user namespace mode. Decided in #119 (measured on Podman 5.7.0 and rootless
  Docker 29.1.3): an image's user would be a subordinate uid, which owns nothing of the user's, writes files they cannot edit, and cannot
  write the volumes (Podman even gives an empty volume to whichever container mounts it first). `keep-id` was not taken: it maps the
  invoking user to its own uid inside, like the rootful case, but it is Podman only, makes container root a subordinate uid, and has to
  be set on every container.
- **The agent's user has a passwd entry.** An image does not know the invoking user's uid, and ssh, `whoami` and git need an
  entry (ssh also takes `~/.ssh` from the entry's home, not from `$HOME`). After the agent's container is created and before it
  starts, egzo reads its `/etc/passwd` and `/etc/group` through the engine API and writes them back into the container's own
  layer: a uid the image does not know is added as `agent` with `$HOME` as its home; a uid it knows keeps its entry but takes
  `$HOME` as its home, since the home egzo mounts is the agent's home. It works for any image and any engine, including one on
  another machine. The sidecars (read-only root) do not need it.
- **Harness images** carry the egzo binary (`COPY --from=<egzo image>`), `HOME=/home/agent` (a volume
  `<project>_<agent>-home`, so `/resume` and settings survive recreating the agent) and
  `ENTRYPOINT egzo agent run --`. An integration (`internal/harness`) is pure: from the agent's definition it
  produces files (config files generated whole, a state file merged into), a command line and the interrupt
  key. Claude Code: `~/.claude.json` merged into (onboarding done, the auto-mode offer seen, each workspace trusted, the last 20
  characters of the agent's stand-in in `ANTHROPIC_API_KEY` pre-approved), `~/.claude/settings.json` generated (the template's `settings:`, hooks
  `egzo state <state> --reason <Name>`, the extra workspaces as `permissions.additionalDirectories`, the model), `--mcp-config
  ~/.egzo/claude-mcp.json` (the `egzo` MCP server, the browser's), `--append-system-prompt` with the platform instructions +
  the agent's prompt, `IS_SANDBOX=1`. No permission mode of egzo's. OpenCode: `opencode.json` generated (the template's `settings:`, the
  MCP servers, model, instructions, the AHP plugin in AHP mode), and a plugin that reports `SessionStart` when it loads (OpenCode only
  creates a session on the first prompt), `UserPromptSubmit` from `chat.message` and `Stop` from `session.idle`. Codex: `config.toml`
  generated (egzo's defaults, the template's `settings:`, egzo's keys) and `--dangerously-bypass-hook-trust`.
- **Messages and delivery** (`internal/control`, `internal/session`; the model is in "Messages"). The control
  sidecar keeps the messages and their states in memory, rebuilt from the event log, and derives the activity
  (`starting | idle | working | blocked`) from the states the harness reports (Claude Code's hooks run `egzo state`; OpenCode's plugin posts to `/v1/state`). The holder asks
  `POST /v1/claim` when the TUI is ready and nobody has typed (read-write clients only) for `inject.human_quiet`;
  control hands over an interrupt first, otherwise the announcement line for what is queued, but only to an idle
  agent with no announcement still awaiting its fetch. The line is composed in control from fixed words and ids and
  typed as one paste (the one free text is a spawn's task, typed once as the first prompt before any announcement, kept outside the
  event log); fetching is the acknowledgement; no fetch by `inject.ack_timeout` announces again, three
  times in all, then `unconfirmed`. Harnesses that report no state (`inject.idle_signal: quiescence`, the default for
  `custom`) are idle when their output has been quiet for `inject.quiescence`. `egzo ps` shows ACTIVITY, OPEN
  and WAITING next to the reported status.
- **Git workspaces** (`internal/stack/git.go`, `internal/gitprep`): the CLI decides the layout (a base volume and a
  worktree volume per instance, mounted side by side as `/home/agent/workspace/<name>/.base` and `/home/agent/workspace/<name>/<instance>`)
  and a prep container does the git, on the instance's own network so the clone and the fetch go through the proxy
  as that instance (`up`'s base clone, which has no instance, uses a network and a binding of its own under the
  reserved name `prep`). The relative links `git worktree add --relative-paths` writes resolve in every container that
  has the two volumes. Deleting a worktree volume with `agent rm` has a prep container delete its branch and make the base forget
  the entry it keeps about it (only that one: a `git worktree prune` would take the other instances' worktrees,
  which are not mounted there, for gone). `egzo prep git info` answers what the CLI cannot read in a volume.
- **Sidecar image** (`Dockerfile`) is the static binary on Alpine with CA roots and git >= 2.48.
- **Label kinds** in use: `control`, `proxy`, `agent`, `prep` (short-lived containers and the network of `up`'s
  base clones, which never outlive the command) and `files` (the hub's read-only view of a workspace volume, made by the
  link on demand and gone after five idle minutes; see docs/hub.md, "Files").
- **Logging.** egzo makes no choice about logging: every container it creates (agents, control, proxy, the short-lived prep
  containers) gets **the engine's default log driver and options**, because that default is the sysadmin's decision
  (journald is common). egzo sets no `LogConfig`; `egzo.yaml` has no logging key (a Compose-style one may come later).
  Bounding the logs is therefore the engine's configuration, and `egzo system check` says so when the default is a
  `json-file` with no size limit. egzo does read logs back (the git jobs' output, `egzo logs`, and the agents' status,
  which the hub follows), so the default must be a driver the engine can read and follow: `json-file`, `local` and
  `journald` on Docker, `k8s-file` and `journald` on Podman, and Docker's remote drivers through its local cache.
  `egzo system check` classifies the default by name and, when the egzo image is on the engine, tries it with a container
  that writes to both streams, reports `fail` for a driver that cannot be read back (`none`, Podman's `passthrough`), and
  `warn` when it cannot tell (see docs/troubleshooting.md, "Container logs").
  **The control sidecar logs JSON, one object per line, on two streams.** Standard output carries only the agents'
  status: `{"type":"status","v":1,"time","project","reason","interval","agents":[{agent,status,activity,open,waiting,updated,background_tasks?}]}`,
  written when something changes (`reason: "change"`, coalesced over 300 ms, and only when what a reader sees changed), when the sidecar
  comes up (`start`), and every `interval` seconds (30 by default, `EGZO_STATUS_INTERVAL` on the sidecar sets it) as a
  `heartbeat` that repeats the whole state, so a reader that joins late has the current state from the last line and can tell a silent sidecar
  from a quiet one. Standard error carries everything else control says, as `{"time","level","msg",...}` with a lowercase
  level. The proxy's audit lines (JSON, on its standard output) are unchanged. A client follows just the status with the
  engine's own log API (`ContainerLogs` with stdout only), with no `exec`.
- **Messaging contract** (control sidecar). Agent API on `http://control:7777` (HTTP basic: instance id and
  its token, in `EGZO_CONTROL_URL`, `EGZO_AGENT` and `EGZO_TOKEN`; `EGZO_AGENT_NAME` is the display name): `GET|POST /v1/messages`,
  `GET /v1/messages/{id}`, `POST /v1/messages/{id}/resolve|update|ask`, `GET /v1/agents`, `POST /v1/status`,
  `/v1/state` (`{state, reason?, background_tasks?}`), `/v1/activity`, `/v1/claim`, and MCP at `/mcp` with the tools `list_messages`, `get_message`,
  `resolve`, `update`, `ask`, `message`, `status` and `agents`. An agent can only act as itself and only sees
  messages addressed to it (an unknown id and someone else's answer alike: "no such message"), and the agent port
  serves no operator verb. Operator API (unix socket, exec only): `GET /events?after=&agent=<instance id>&follow=1`,
  `POST /messages` (`interrupt: true` asks for the current turn to be stopped; a typed agent name in `to` resolves to the
  live instance id, or fails "that agent was removed"), `GET /messages?agent=<instance id>&kind=&all=1`,
  `GET /messages/{id}`, `POST /messages/{id}/resolve`, `GET /agents`, `PUT|DELETE /v1/agents/{id}`, `PUT /v1/agents/{id}/task`,
  `PUT /v1/agents/{id}/ports`, `PUT /v1/identities` (keyed by instance id), `PUT|GET /templates`. Agent-facing message
  views show `from`/`to` names with `from_id`/`to_id`; stored messages and events use instance-id addresses and
  `agent_id`/`agent_name`. Event types: `status`,
  `message` (with `data.to`, `kind`, `re`, `hops`), `announced`, `fetched`, `resolved` (with the resolution's text and
  `data.outcome`), `unconfirmed`, `interrupt`, `interrupted`, `activity`, `state`, `retired` (an agent was unregistered: its status is forgotten).
- **Spec snapshot** is stored on the control volume at every `up` that changes it, keyed by hash,
  with the resolved config, the label contract version and the config hash of every container. Every `up` records which one is
  current (`PUT /v1/specs/current`, also for a snapshot stored before: a project can go back to an earlier configuration), and
  `GET /v1/specs/current` answers it, or the newest snapshot when none was recorded. It cannot be told from the snapshots: a
  change to agents or egress leaves the control sidecar as it is, so its config hash is in every snapshot since.

Open, in the order they matter:
1. The engine matrix beyond Docker (rootless and rootful Podman, gVisor, sysbox) is not part of the current spec run;
   the specs were written for it and need a pass on those hosts. Rootful Podman loses outbound connectivity
   intermittently ([docs/podman.md](docs/podman.md)).
2. `request_secret_access`, the optional mount of the user's own `~/.claude` settings.
3. A real model call is never made by the specs; the end-to-end behaviour of a harness with a model (that a
   reply comes back, that the Stop text reaches `say`) is unverified.

## Not in core: hub and web UI

Egzo core does not implement a hub or a web UI; they are a separate `egzo-hub` deliverable (see
"The hub" below and [docs/reference/hub-link.md](docs/reference/hub-link.md)). What that means for core:
- The project YAML and the CLI are the only way to create or change a project. Nothing else writes config.
- Secrets are CLI-only. No user identities live in YAML, ever; who may talk to agents is not declared there.
- A project connects itself to a hub: `hub:` in its file starts a **link** sidecar, which dials out, proves its key and, once a person has
  approved it, does what the hub asks with egzo's verbs and nothing else (`internal/link`). The hub holds no engine access and imports none of
  core's engine packages, only the protocol, `internal/hublink`, which needs no engine.
- Core exposes what the link needs: the `ai.egzo.*` label schema, the control sidecar's operator API (reached by `engine exec` only) and its
  status log, attach as `engine exec`, the message and event contract, and importable Go packages (list, inspect, read-spec, start/stop, attach,
  send) rather than logic inside CLI commands.

## The hub (`egzo-hub`)

The hub and its web UI are in `hub/`; how to run and use them is in [docs/hub.md](docs/hub.md), how to build and test them in [hub/README.md](hub/README.md).

### Model

- The hub + web UI is a **separate deliverable** (`egzo-hub`, own binary and image), shipped as a docker-compose
  stack and allowed its own database. It lives in the same git repository as core, in `hub/` (its own Go module),
  and imports core packages, never the reverse (see "Code layout and rules"); it is not part of the `egzo` CLI.
- Projects **link themselves** to the hub ([reference](docs/reference/hub-link.md)). The key of everything is the id of a registration.
- Multi-project and multi-user. **Users are global to the hub** and live only in the hub database.
- **Observe and operate only.** The project YAML + CLI is the one and only way to create or change a project
  (`project up`, `project down`, recreate, edit). The hub never writes YAML and never applies config.
- **Secrets are CLI-only.** The hub never reads or writes secret values; it may list which secrets exist and which
  agents use them. A hub compromise must not leak credentials.
- **No users or roles in YAML, ever.** Identities, roles and grants live in the hub database. The roles are fixed by
  the hub (below); the project file knows nothing about them.
- Trust: the hub is the policy enforcement point for its users and passes the acting user as an asserted `actor` on what it does. No token signing in projects. The CLI stays
  "OS user = operator".

### Deployment

- A docker-compose project. No TLS termination: users put a TLS reverse proxy in front (out of scope); the hub
  exposes one port for people and links, and one for previews.
- The public host is derived safely from `X-Forwarded-Host` and the related headers, following best practice (trust
  them only from a configured proxy).
- All configuration comes from environment variables, set in the compose file.

### Users and login

- **Local accounts and OIDC**, as [the reference](docs/reference/hub-accounts.md) describes. The hub only speaks OIDC, to any provider. Dex is a test fixture of
  `make hub-stack` and is not part of the compose stack. No provider code in the hub.
- An account takes an invite; signing in is not enough ([docs/hub-access.md](docs/hub-access.md)).
- **Operators** oversee every project and grant themselves a role to go further; operators make and remove other operators, and the last one stays.

### Permissions (RBAC)

- Resources: **projects and agents** only. Roles are granted per project. An agent has a creator field (the `actor` label that spawn already writes). Agents spawned
  from the CLI are the admins'. An agent another agent spawned is its principal's (the `ai.egzo.principal` label, copied down the tree): nothing walks the
  parent chain, and it stays theirs after its parent is removed. The spawner relation uses the parent's instance id
  (`child.actor == "agent:" + parent.instanceID`), never a name that can come back.
- Roles:
  - **viewer**: the web proxy only.
  - **user**: spawn, start, stop, attach and delete their own agents.
  - **admin**: the same on every agent of the project.
  - **owner**: admin, plus granting and removing roles, and unlinking. Destroying a project (`project down`) is not a hub action, by design: the CLI does it.
- An owner cannot remove themselves or drop their own permissions. An owner can remove other owners. A project keeps a valid owner.
- Chat needs no permission of its own: a person talks to an agent from a channel it was added to, with `user` or above. **A viewer can never talk to an agent.** See
  "Who decides what" in the messaging epic ([#145](https://github.com/egzo-ai/egzo/issues/145)), which also covers a `user` talking to another person's agent: allowed, sensitive, and to evaluate carefully before building.

### Web UI

What it shows is in [docs/hub.md](docs/hub.md). The decisions behind it:

- A project list first; inside a project, a left nav of that project's sections and its open terminals. The hub's own settings
  and the account are in the top bar.
- One terminal per agent at a time, with presence and take-over: no read-only observers (one pty has one size). The CLI is not
  managed, a documented known issue.
- **Rich UI** ([#227](https://github.com/egzo-ai/egzo/issues/227)): a chat view of an agent spawned in AHP mode, next to its terminal,
  for phones and many agents. AHP (Microsoft's Agent Host Protocol) is the normalized chat protocol: egzo does not invent its own. The
  AHP host runs in the agent's container (for OpenCode, egzo's fork of the opencode-ahp plugin inside OpenCode's own server, so the TUI
  and the chat share the session); `egzo agent ahp` bridges it to stdio, and the link carries it as the verb `ahp`, behind a filter that
  keeps the main session's chat and nothing else. Each harness declares whether it has an AHP mode, and one thing about it: whether the
  terminal stays. An agent another agent spawns is in AHP mode when its parent's container is and its own harness has the mode; there is
  no parameter for it. One session per agent, by ignoring the others: the main session is named when the agent first starts, the harness makes it then and its
  TUI starts on it (OpenCode's TUI shows a session it is started on only if the session is there before it), so the chat has a session
  before anybody types. Below the hub's
  chat interface, the code says "AHP mode", never "Rich UI". Claude Code ([#233](https://github.com/egzo-ai/egzo/issues/233)) has no AHP
  server: egzo's harness-agnostic AHP helper (internal/ahphelper, `egzo agent ahp-helper`) is one, run next to the TUI (a plan's
  `Background` command), with egzo's Claude Code mod (internal/claudeahp/mod), a plugin the TUI loads (`--plugin-dir`) that runs in
  Claude Code's own process and speaks the helper's normalized event/command protocol over a Unix socket. For
  each part of the chat the adapter takes the best way Claude Code offers: the mod streams the session as it happens (turn.step: the
  answer, thinking and tool arguments in pieces; the turns, prompts, tool calls, subagents), answers Claude Code's PermissionRequest from
  the chat (the TUI's dialog and the chat at once, the first answer wins), and puts the hub's prompts in the TUI's own prompt box, which
  the session holder submits with Enter, so Claude Code takes them as typed (steering included, with no plugin label); Esc stops a turn.
  The helper keeps the finished turns and title in `~/.egzo/ahp-state.json` for a restart. The terminal stays and the TUI remains the
  one agent. The mod API is not a stable contract of Claude Code's yet: specs/harness/test_harness_claude_ahp.py drives all of it with the real TUI and
  a scripted model, on every pull request and nightly with the newest release (the canary). The Agent SDK would replace the TUI. An ACP
  fallback (no terminal) comes later.
- What is rarely needed (health, the spec) is under **Advanced**.
- **Messaging** comes to the hub for 1.0 as an audit view of messages and the questions agents wait on
  ([#145](https://github.com/egzo-ai/egzo/issues/145)). Until then an agent's "waiting" state shows on its row and its page.

### Code layout and rules

**hub -> core, never core -> hub.** Any file is identifiable as hub or core by its path alone.

    cmd/egzo/, internal/, specs/   core (unchanged)
    hub/go.mod                     the hub module: github.com/egzo-ai/egzo/hub
    hub/cmd/egzo-hub/              the hub binary
    hub/internal/...               hub and adapter code (all of it: nothing importable outside hub/)
    hub/web/                       the web UI source (frontend toolchain stays inside hub/)
    hub/Dockerfile*, hub/compose.yaml   images, the compose stack

- **A separate Go module** (`hub/go.mod`). Core's `go.mod`, `staticcheck` and `govulncheck` never see NATS, OIDC,
  or the frontend libraries. The hub requires core with `replace github.com/egzo-ai/egzo => ../`. Go's
  `internal` rule is path-based, so the hub can import core's `internal/...` packages (confirmed by the build).
- **The compiler enforces the direction.** Code under `hub/internal/` can be imported only from `hub/`, and
  `hub/cmd/` packages are `main`. So nothing hub-side is importable by core. Never put hub code in a non-`internal`
  package under `hub/`.
- **A lint check** (`make lint`) also fails if any core package depends on a path containing `/hub/`, as a guard
  against a future move.
- **The web UI lives in `hub/web/`**, built in the image build and embedded in the hub binary (`go:embed`); build
  output is not committed.
- **Tests**: hub and adapters do **not** use the `specs/` first model. They use plain Go unit tests and other best
  practices (the engine seam faked, an embedded NATS, `httptest`), and a separate CI job. `specs/` stays core only.
- `make lint`, `make test` and the images get hub targets that run inside `hub/`; core's targets do not touch it.
- Hub documentation is part of the main docs (`docs/hub.md`, `docs/hub-access.md`, `docs/hub-api.md`, `docs/reference/`). Planning is in GitHub issues.

### Core ↔ hub contract

The protocol of `internal/hublink` ([reference](docs/reference/hub-link.md)): a link's verbs and feeds. Compatibility is by **features**, not
release numbers: each side announces the named features it supports (the link in its Hello, the hub in the verdict that approves it), a feature
is used only when both have it, and one that a side lacks is off with a reason, not the connection. `core` is required: no core in common, no
connection. A breaking change bumps one feature (`messages_v2`), an extension someone may want off is a feature of its own (`files-write`), and a
project can turn off any feature but core (`features.off`). The protocol version covers only the frame of the handshake. The control sidecar says
its release and the version of its core (`GET /v1/about`), so the CLI and the link can tell an older one, and images carry the release that built them (`ai.egzo.release`). The link runs the shared
Go packages (list, inspect, read-spec, start/stop, attach, send, spawn, rm, workspaces, files), which take an engine client and a `PrepEnv` and
read no file of the host. Actors: spawn writes the `actor` label (the hub passes `user:<id>`; an agent's spawn, which the link carries out for
the control sidecar, `agent:<parent instance id>`), and messages and answers carry one. Every agent record, protocol operation,
message, job event and denial carries the instance id; a name travels only beside it for display. Start, stop, rm
and attach leave no trace in core: the hub writes its own audit log for them, with the signed-in user.

### Hub design notes

- **An `Engine` seam owned by the hub** (`hub/internal/links`): the verbs of one project, implemented by `hublink.Peer` and faked in the hub's
  tests. That covers what is the hub's own logic: registrations, the operators' access, RBAC, a project going offline.
- Risk tracked in [#143](https://github.com/egzo-ai/egzo/issues/143): `project up` recreating containers while users are attached.

## Hardening decisions (code review of the first implementation)

- **Names.** Agents, workspaces: 1 to 63 of `[a-z0-9_-]`, starting with a letter or digit. Reserved: agents
  `control`, `proxy`, `prep`; workspaces `control`, `ca`, `ca-private`, `egress` and `<agent>-home`, which
  would otherwise be egzo's own volumes (a workspace named `control` would hand an agent the key every token
  derives from). Instance names follow the same rule and may not be a template name, `control-1` or `proxy-1`, or end in `-home`. Settings that would do nothing (`proxy.audit`, `control.tools`,
  `agent.tools`) are not in the schema.
- **Git sources** carry no credentials in the URL (the proxy injects them) and a real branch name. Git run by egzo
  ignores hooks and file-system monitors of the repository it works in, which every agent that lists the workspace can write.
- **Proxy.** It connects only to public addresses (checked on the address a name resolved to), caps connections per agent
  and in all, closes idle connections, terminates Encrypted Client Hello instead of tunneling it, keeps bytes sent right behind CONNECT, truncates
  logged values, logs bytes and duration of a tunnel, bounds its certificate cache, and answers 503 "run `egzo project up`" when
  it has no policy; `egzo start|restart proxy` reloads the policy. The CA is only ever replaced by an explicit rotation.
- **Control.** Verbs that write to the log have budgets per agent; state reports are reduced to a few named fields (plus
  the line egzo typed); the log is compacted past 64 MB; the project key is created once, atomically, and never replaced;
  snapshots are verified against their hash and retired past 50; every recipient has at most 20 open requests; the
  holder releases an agent that sits at "working" while its screen is silent (`if: working`), and announces itself with
  `if_unset`, so it never undoes the harness's own first report.
- **Containers.** Sidecars run as 65532 with memory and process limits; every container uses the engine's default logging (egzo sets none, so the sysadmin's choice stands); agents
  have a process limit and, with a memory limit, no extra swap; egzo run as root still gives agents uid 1000; rootless
  Docker is treated like Podman. Agents start only after the sidecars are healthy and attached. One command changes a
  project at a time (the engine-side lease `<project>.lock`).
- **Terminal.** Text an agent wrote is made harmless (`internal/termsafe`) before `ps`, `messages` and `send --wait`
  print it; `attach` turns off the modes a TUI left on when the user detaches.
