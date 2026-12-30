<h1>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo/egzo-logo-dark.svg">
    <img src="assets/logo/egzo-logo-light.svg" alt="egzo" height="72">
  </picture>
</h1>

**An exoskeleton for your agents.** Don't lock your agents in a restrictive sandbox. Give them a suit they can work in at full power,
while you control what they reach.

[Website](https://egzo.ai/) · [Quick start](https://egzo.ai/docs/quick-start/) · [Documentation](https://egzo.ai/docs/) ·
[Examples](https://github.com/egzo-ai/egzo-examples)

[![specs](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml/badge.svg?branch=main)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml)
[![ci](https://github.com/egzo-ai/egzo/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/egzo-ai/egzo/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/egzo-ai/egzo?sort=semver)](https://github.com/egzo-ai/egzo/releases)
[![license](https://img.shields.io/github/license/egzo-ai/egzo)](LICENSE)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/hub-dark.png">
  <img src="assets/hub-light.png" alt="A drawing of the egzo hub on a desktop and on a phone: a project's agents by template, three working and one waiting for you">
</picture>

Egzo runs Claude Code, Codex, OpenCode and pi in containers that reach only what you allow. You watch and answer them from a
self-hosted web UI, on your desk or your phone, or from the terminal.

I built it to stop wondering what each of my agents has access to. No web forms with dozens of options, no complex state kept in
databases and daemons: a project is one short YAML file, and your container engine does the rest.

- **[Denied by default](https://egzo.ai/docs/sandboxing/).** Turn off the permission prompts: an agent sees the files you gave it and reaches the
  hosts you listed, over HTTPS and SSH. Nothing else.
- **[Secrets stay out](https://egzo.ai/docs/security/#how-secret-injection-works).** A proxy adds your credentials on the way out. Agents can't leak
  tokens they never see.
- **[Real TUIs](https://egzo.ai/docs/managing-projects/), or a [chat](https://egzo.ai/docs/hub/#rich-ui).** Each harness's own interface, in your terminal or in the
  browser. Chat with Claude Code, OpenCode and pi.
- **[Teams of agents](https://egzo.ai/docs/messaging/).** Agents message each other, and start the agents you let them start. When one needs you, its
  question lands in your [inbox](https://egzo.ai/docs/hub/#the-inbox).
- **[Teams of people](https://egzo.ai/docs/hub-access/).** Invite your teammates to a project, each with a role that says
  what they may do.
- **[Git](https://egzo.ai/docs/workspaces/).** A worktree or a full clone for each agent, so they do not step on each other.
- **[One hub](https://egzo.ai/docs/hub/) for every machine.** Projects connect out to it. [Previews](https://egzo.ai/docs/hub/#previews) of what agents build,
  notifications and single sign-on.
- **[Stronger isolation](https://egzo.ai/docs/install/#pick-an-engine) when you want it.** gVisor, or a Kata VM for each agent.
- **No telemetry, nothing for sale.** Fully open source, built for self-hosters.

## Quick start

You need Linux (amd64 or arm64) with Docker. Start the hub, the web UI:

```sh
PW=$(openssl rand -hex 12); docker run -d --name egzo-hub --restart unless-stopped -p 8080:8080 \
  -e EGZO_PUBLIC_URL=http://localhost:8080 \
  -e EGZO_ADMIN_PASSWORD="$PW" \
  -v egzo-hub-data:/data \
  ghcr.io/egzo-ai/egzo-hub:latest && echo "admin password: $PW"
```

Open http://localhost:8080, sign in as `admin` and click **Set up your first project**. The page takes you from installing the CLI to
linking the project, and [the quick start](https://egzo.ai/docs/quick-start/) up to your first agent.

**This is a quick demo:** it is plain HTTP, and other machines on your network can reach it. For production, put the hub behind a reverse
proxy with TLS, and add an identity provider for single sign-on. The [hub examples](https://github.com/egzo-ai/egzo-examples/tree/main/hub)
have recipes to start from.

The hub is optional: egzo also [works from the terminal](https://egzo.ai/docs/managing-projects/).

## One file for the whole project

```yaml
# egzo.yaml
secret_key: env/EGZO_PROJECT_SECRET_KEY   # seals what egzo keeps at rest: `openssl rand -hex 32`
providers:                                # the proxy holds the real key
  anthropic: { type: anthropic, credential: env/ANTHROPIC_API_KEY }

egress:
  default:                                # everything not listed is denied
    allow: [platform.claude.com, models.opencode.ai]
    services:
      github: env/GITHUB_TOKEN

workspaces:
  repo:
    git: { url: https://github.com/you/shop.git, branch: main }

agents:
  architect:
    harness: claude-code
    provider: anthropic
    workspaces: [repo]
    spawns: [coder]                       # it can start coders

  coder:
    harness: opencode
    provider: anthropic
    model: claude-sonnet-5-5
    workspaces: [repo]
```

```sh
# start the proxy and the control sidecar
egzo project up
# start an agent, with a task
egzo agent spawn architect -m "Plan the 2.0 milestone"
# open its real Claude Code TUI; detach with Ctrl-]
egzo agent attach architect-1
```

[The project file](https://egzo.ai/docs/project-file/) has every setting, and the
[project examples](https://github.com/egzo-ai/egzo-examples/tree/main/projects) are ready to run.

## Supported platforms

**Supported:** regular Docker, [gVisor](https://egzo.ai/docs/gvisor/) and [Kata](https://egzo.ai/docs/kata/) microVMs, on Linux.

[![docker](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)
[![docker-arm64](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker-arm64.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)
[![docker-gvisor](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker-gvisor.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)
[![docker-kata](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker-kata.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)

**Experimental:** [rootless Podman](https://egzo.ai/docs/podman/), Docker [sysbox](https://egzo.ai/docs/sysbox/) and Windows through [WSL2](https://egzo.ai/docs/install/#supported-platforms).

[![podman-rootless](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-podman-rootless.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)
[![docker-sysbox](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2Fegzo-ai%2Fegzo%2Fbadges%2Fspecs-docker-sysbox.json)](https://github.com/egzo-ai/egzo/actions/workflows/specs.yml?query=branch%3Amain)

**Not yet:** macOS, and Windows with Docker Desktop ([#147](https://github.com/egzo-ai/egzo/issues/147)).
[Installation](https://egzo.ai/docs/install/) has the details.

## Similar projects

See [Alternatives](https://egzo.ai/docs/alternatives/).

## License

Copyright (C) Neopeak Internet Solutions inc. egzo is licensed under the [GNU Affero General Public License v3.0](LICENSE) (`AGPL-3.0-only`).
