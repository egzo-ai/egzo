# egzo: simple agent sandboxing and orchestration

[![specs](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml/badge.svg?branch=main)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml)
[![ci](https://github.com/egzo-ai/egzo/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/egzo-ai/egzo/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/egzo-ai/egzo?sort=semver)](https://github.com/egzo-ai/egzo/releases)
[![license](https://img.shields.io/github/license/egzo-ai/egzo)](LICENSE)

The specs on each reference platform, from the last run on main (every merge, and nightly). Every pull request runs a smoke set on
each of them, and the whole suite on gVisor, Kata and rootless Podman. Supported in 1.0, each holding a release:

[![docker](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)
[![docker-arm64](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker-arm64.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)
[![docker-gvisor](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker-gvisor.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)
[![docker-kata](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker-kata.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)

Experimental, a failure does not hold a release:

[![podman-rootless](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-podman-rootless.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)
[![docker-sysbox](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker-sysbox.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)

> [!NOTE]
> **Project status:** egzo is in active development. Expect some breaking changes as we work toward a 1.0 release.
> The core CLI tool and web UI are stable enough for testing and non-production work.
> See [the 1.0.0 milestone](https://github.com/egzo-ai/egzo/milestone/1) for details.

> [!NOTE]
> Egzo 0.19.0 runs agents in [Kata Containers](docs/kata.md) microVMs, and since 0.18 agents can spawn agents of their own, which the
> hub draws as a live org chart. We are nearing feature completion for 1.0.
> [I am looking for beta testers!](https://github.com/egzo-ai/egzo/discussions/209)

![The egzo hub: a dealer agent spawned with a task starts a randomizer and two players, the randomizer asks to approve its shuffle command, the answer comes from the inbox, and the Graph shows each agent's status](assets/hub.gif)

Egzo is a CLI tool to sandbox coding agents and organize your projects, with an optional [web UI](docs/hub.md),
to watch and drive them from a browser.

A project is one YAML file: the files and services you are working on, and the agents you want to use.

I built it to stop wondering what each of my agents has access to. No web forms with dozens of options, no complex state
kept in databases and daemons. Just a short project file that you apply with `egzo project up`, and your container engine
does the rest.

## How it works

![A project on one machine: the CLI, three agents, the control sidecar and the proxy, which lets through the hosts you listed and denies the rest. The project and one on another machine dial out to the hub, where a browser or a phone connects.](assets/overview.svg)

Egzo isolates agents in standard containers, with all file and network access denied by default. Network access goes
through a built-in proxy that injects the credentials. Services, allowed hosts and file access are configured in a short
YAML project file.

Agents work as a team: they [message each other](docs/messaging.md), and an agent can [spawn the agents](docs/messaging.md#agents-that-spawn-agents)
its template lists, to delegate. When one needs you, its question lands in your [inbox](docs/hub.md#the-inbox).

Projects can live on different machines and connect out to a central hub over a WebSocket. There you control every agent, watch
who talks to whom on the [Graph](docs/hub.md#graph), get [notifications](docs/hub.md#notifications) when they need you,
and [invite other people](docs/hub-access.md#invites) to collaborate on your projects.

Agents can expose [TCP/UDP ports on your LAN](docs/project-file.md#local-ports), so you can reach the Minecraft mod or game server
your agent is working on. You can also use [web previews](docs/hub.md#previews) to securely access any web app it is working on,
through the hub.

## Features

- **Claude Code, OpenCode, Codex and pi.** More harnesses planned.
- **[Real TUIs](docs/managing-projects.md).** The harness's own interface, in your terminal or in the web UI. Or a [chat](docs/hub.md#rich-ui)
  in the web UI, for OpenCode, Claude Code and pi.
- **[Templates and instances](docs/project-file.md).** Declare an agent once, spawn as many instances as you need, each with its
  own container, network and workspace.
- **[Isolation by default](docs/security.md).** List the files your agents can reach.
- **[gVisor and Kata](docs/install.md#pick-an-engine).** Supported, for additional security. Under
  [Kata](docs/kata.md), each agent is a VM with its own kernel, and can run Docker inside it. Sysbox and rootless Podman are
  experimental.
- **[Built-in HTTPS and SSH proxy](docs/sandboxing.md).** List the services your agents can reach, everything else is denied by default.
- **[Credential injection](docs/security.md#how-secret-injection-works).** Agents can't leak passwords and tokens they don't have access to.
- **[Secrets](docs/project-file.md#vaults-and-secrets).** Read from `pass`, environment variables or a `.env` file. More password managers planned.
- **[Git integration](docs/workspaces.md).** A worktree or a [full clone](docs/workspaces.md#clone-mode) per agent, and multiple repos per agent.
- **[Messaging](docs/messaging.md).** User to agent, agent to agent and agent to user. Through the hub's [inbox](docs/hub.md#the-inbox) too.
- **[Agents spawn agents](docs/project-file.md#spawns).** A template lists what its agents may start. The children get their own
  template's access, never their parent's.
- **[Built-in browser](docs/browser.md).** Batteries included with Chromium and the Playwright MCP pre-installed in our default
  harness images.
- **[Your own tools](docs/images.md).** Add software to a harness image, or run any image with the `custom` harness.
- **[The hub](docs/hub.md).** A web UI: every project and agent, terminals in the browser, previews of what agents build, single sign-on and per-project roles.

## Quick start

Install egzo (Linux, amd64 or arm64; the binary is checked against the release's `SHA256SUMS` and goes in `~/.local/bin`):

```console
$ curl -fsSL https://github.com/egzo-ai/egzo/releases/latest/download/install.sh | sh
$ egzo system check                   # is your container engine ready?
```

To read the script first, or download the binary by hand, see [Installation](docs/install.md#get-egzo).

Then clone [egzo-examples](https://github.com/egzo-ai/egzo-examples) and follow it: a first project with one Claude Code agent
([`projects/simple`](https://github.com/egzo-ai/egzo-examples/tree/main/projects/simple)), then a hub to try on this machine
([`hub/demo`](https://github.com/egzo-ai/egzo-examples/tree/main/hub/demo)). In a repository of your own, `egzo project init` writes a project file like it.

## Web UI

The hub runs as one container, and your projects link to it. Try it with [`hub/demo`](https://github.com/egzo-ai/egzo-examples/tree/main/hub/demo), or set it up for a
team with [`hub/caddy-dex-github`](https://github.com/egzo-ai/egzo-examples/tree/main/hub/caddy-dex-github). See [the hub](docs/hub.md).

## Example: architect with Claude, code with OpenCode

A GitHub repo and two agents. [`projects/multi-providers`](https://github.com/egzo-ai/egzo-examples/tree/main/projects/multi-providers) has Claude Code,
OpenCode and Codex in one project, ready to run.

```yaml
# egzo.yaml
secret_key: env/EGZO_PROJECT_SECRET_KEY    # seals what egzo keeps at rest: `openssl rand -hex 32`
egress:
  default:                           # one profile for everyone; anything not allowed is denied
    allow: [platform.claude.com]
    services:
      anthropic: env/ANTHROPIC_API_KEY
      github: env/GITHUB_TOKEN

workspaces:
  repo:
    git: { url: https://github.com/egzo-ai/egzo.git, branch: main }

agents:
  architect:
    harness: claude-code
    workspaces: [repo]
    prompt: ./prompts/architect.md   # "You are a senior software architect..."
    spawns: [coder]                  # it may start coders, to hand them the work
    settings:                        # Claude Code's own settings: run tools without asking, the sandbox is the boundary
      permissions: { defaultMode: bypassPermissions }
      skipDangerousModePermissionPrompt: true

  coder:
    harness: opencode
    workspaces: [repo]
    prompt: ./prompts/coder.md       # "Make no mistake"
    settings:                        # OpenCode's own: nobody watches a spawned coder, so it never stops to ask
      permissions: [{ action: "*", resource: "*", effect: allow }]
```

Without `settings:` each harness runs with its own defaults and may stop to ask before a tool call
([settings](docs/harnesses.md#settings)).

Each `agents:` entry is a template: `egzo project up` starts the infra, `egzo agent spawn` starts a throwaway agent.

```console
$ export ANTHROPIC_API_KEY=... GITHUB_TOKEN=...
$ egzo project up                                     # the proxy, the control sidecar, the templates
$ egzo agent spawn architect -m "I want to build my own agent orchestration system"
$ egzo agent spawn coder issue-123 -m "Start work on the oldest backlog item" --attach
$ egzo ps
NAME             SERVICE    STATE    HEALTH   ACTIVITY  OPEN  WAITING  ACTOR     AGE  STALE  PORTS  STATUS
architect-1      architect  running           working   1              operator  2m
issue-123        coder      running           working   1              operator  1m
myapp-control-1  control    running  healthy                                     3m
myapp-proxy-1    proxy      running  healthy                                     3m

$ egzo agent attach architect-1  # the real Claude Code TUI; detach with Ctrl-]
$ egzo agent spawn coder review-123 -m "Review the new PR" --wait    # waits for the answer, exits 0 when done
$ egzo agent rm review-123
```

## Similar projects

I am aware of similar projects and took inspiration from some of them. [Scion](https://googlecloudplatform.github.io/scion/) was the
main inspiration, and this is what I wanted to improve:

- [declarative projects](docs/project-file.md) in a single config file, with no REST API or database to configure them.
- [network and file isolation](docs/security.md) (sandbox), with [secret injection](docs/security.md#how-secret-injection-works)
  through the proxy.
- easily authenticate agents to claude/chatgpt/opencode-go using subscriptions and the normal browser based login flow.
- explore enhanced container security using [gVisor](docs/gvisor.md), [rootless Podman](docs/podman.md),
  [sysbox](docs/sysbox.md) and [Kata Containers](docs/kata.md).

| | **egzo** | **Docker sbx** | **Claude Code (bubblewrap)** | **NVIDIA OpenShell** | **Scion** |
|---|---|---|---|---|---|
| **Config lives in** | one `egzo.yaml` | `sbxenv.yaml` (experimental) + `sbx policy` | `settings.json` files | policy YAML + gateway state | Hub database (UI, API, CLI) |
| **Isolation** | container | microVM | shell commands only | container, kernel rules | container |
| **Network** | denied by default | a preset you pick | allowlist | denied by default | open by default |
| **Credentials** | kept in the proxy | kept in the proxy | in the agent by default | kept out of the agent | given to the agent |
| **Your files** | not mounted | mounted by default | used in place | the paths you declare | worktree or clone |
| **Web UI, chat** | yes | no | no | no | yes |
| **License** | AGPL-3.0-only | proprietary | Apache-2.0 (sandbox part) | Apache-2.0 | Apache-2.0 |

Docker sbx and OpenShell are sandboxes. Scion is more an orchestration platform. With Egzo I am attempting to do both.

## Supported platforms

Egzo needs a working Docker or Podman engine.

Supported in 1.0: every release passes the whole spec suite on each of them, on every merge and nightly too.

- Docker engine on Linux (amd64 and arm64)
- Docker with [gVisor](docs/install.md#using-gvisor)
- Docker with [Kata Containers](docs/install.md#using-kata-containers)

Experimental: the whole suite runs on every merge and nightly, and a failure does not hold a release.

- Rootless Podman on Linux
- Docker with [sysbox](docs/install.md#using-sysbox)

All of them on Ubuntu 26.04: other distributions with a supported engine likely work, but are untested.

Rootful Podman is unsupported in 1.0: see [Using Podman](docs/podman.md).

Work in progress:

- macOS and Windows (through WSL2) are untested: [#147](https://github.com/egzo-ai/egzo/issues/147).

See [Installation](docs/install.md) for more details.

## Documentation

See [`docs/`](docs/README.md): the CLI and the project file, then [the hub](docs/hub.md), the web UI.

## License

Copyright (C) Neopeak Internet Solutions inc. egzo is licensed under the [GNU Affero General Public License v3.0](LICENSE) (`AGPL-3.0-only`).
