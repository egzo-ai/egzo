# Alternatives, and how egzo compares

> [!NOTE]
> This page is based on each project's own documentation, read in December 2026. The tools were not tested side by side, and they
> move fast: check their docs before you decide. Something wrong or missing?
> [Open an issue](https://github.com/egzo-ai/egzo/issues) or a PR.

egzo is one of many. Most tools here either **sandbox** an agent or **orchestrate** several of them; egzo tries to do both. If you need only
one of the two, a more focused tool may suit you better.

## What to compare

- **Boundary**: rules on a process, a container (shares the host's kernel), gVisor, or a microVM (a kernel of its own).
- **Credentials**: does the agent hold the real token, or a placeholder that a proxy swaps on the way out? A placeholder cannot leak the
  token, but the agent can still *use* it.
- **Network**: denied by default, or open until you restrict it?
- **Your files**: your checkout mounted read-write, or a copy, clone or worktree?

## egzo

| | |
|---|---|
| Boundary | container; optional [gVisor](gvisor.md), [sysbox](sysbox.md) (experimental), or a [Kata](kata.md) microVM per agent |
| Credentials | [placeholder, swapped by the proxy](security.md#how-secret-injection-works) |
| Network | [denied by default](sandboxing.md), HTTPS and SSH to the hosts you list |
| Your files | not mounted; a git worktree or clone per agent ([workspaces](workspaces.md)) |
| Orchestration | several agents and harnesses in one YAML file, [messaging](messaging.md), agents that spawn agents |
| Web UI | optional, self-hosted, works on a phone ([the hub](hub.md)) |
| License | AGPL-3.0-only |

**What egzo needs:** Docker (or Podman). It runs on Linux, and on Windows through WSL2; there is no macOS build yet.

**Where others do better today:** many have a native macOS or Windows app, and several need no container engine. In egzo, a microVM needs Kata set
up by hand. It has no VM snapshots or forks, no credential rules by HTTP method or by tool, and no native mobile app.
What it does not protect against is in [the security model](security.md#what-it-does-not-protect-against).

## Local sandboxes

| Tool | Boundary | Credentials | Network | License |
|---|---|---|---|---|
| [Docker Sandboxes](https://docs.docker.com/ai/sandboxes/) (`sbx`) | microVM, local or in their cloud | kept in the proxy | a preset you pick | proprietary |
| [OpenShell](https://github.com/ai-openshell/openshell) (CNCF, started by NVIDIA) | container + kernel rules | kept out of the agent | denied by default | Apache-2.0 |
| [nono](https://github.com/nolabs-ai/nono) | process (Landlock, Seatbelt) | placeholder, rules per tool | allowlist, rules by method and path | Apache-2.0 |
| [sandbox-runtime](https://github.com/anthropics/sandbox-runtime) (`srt`, by Anthropic) | process (bubblewrap, Seatbelt; a separate user on Windows) | real by default, masking optional | denied by default, allowlist | Apache-2.0 |
| [agents-sandbox](https://github.com/inoio/agents-sandbox) | microVM (microsandbox) | placeholder | public internet by default, profiles | GPL-3.0 |
| [Clawker](https://github.com/schmitthub/clawker) | container | you log in inside the container | firewall on by default | MIT |
| [Leash](https://github.com/strongdm/leash) (StrongDM) | container, Cedar policies | API keys forwarded to the agent | set by policy, all monitored | Apache-2.0 |

Smaller ones: [Drop](https://github.com/wrr/drop) (Linux, your own distribution's programs with a separate home, optional gVisor),
[project-sandbox](https://github.com/pkrusche/project-sandbox), [abox](https://github.com/phuesler/agent-sandbox) (Incus containers or
VMs), [agent-sandbox](https://github.com/johnowl/agent-sandbox) (dev containers and mitmproxy).

**Compared to egzo:** nono and `srt` are much lighter: no container engine and no image. The microVM ones give each agent a kernel of its own out
of the box. egzo adds the layer above: many agents, messages between them, and a web UI for you or a team.

## microVM building blocks

For building your own sandbox rather than running an agent as is. All three run locally and can swap a placeholder for the real secret on the host side.

- [microsandbox](https://github.com/superradcompany/microsandbox): CLI and SDKs, forks and snapshots (Apache-2.0)
- [smolvm](https://github.com/smol-machines/smolvm): CLI and SDKs, branching and checkpoints, network off by default (Apache-2.0)
- [Gondolin](https://github.com/earendil-works/gondolin): network and filesystem policies written in JavaScript (Apache-2.0)

## Orchestrators

| Tool | What it is | Where agents run | License |
|---|---|---|---|
| [Scion](https://github.com/GoogleCloudPlatform/scion) | teams of agents, with a hub; egzo's main inspiration | a container each: Docker, Podman, Kubernetes, more | Apache-2.0 |
| [OpenHands](https://github.com/OpenHands/OpenHands) | web control center for coding agents and automations | your machine, Docker, VMs or their cloud | MIT |
| [Orca](https://github.com/stablyai/orca) | desktop IDE for running many agents, with mobile apps and bots | your machine, SSH hosts or cloud VMs, a worktree each | MIT |
| [Paseo](https://github.com/getpaseo/paseo) | desktop, web and native mobile apps for many harnesses | your machine, a worktree each | Apache-2.0 |
| [CloudCLI](https://github.com/siteboon/claudecodeui) | web and mobile UI for your agent sessions | your machine; Docker Sandboxes (experimental) | AGPL-3.0 |
| [AgentOS](https://github.com/saadnvd1/agent-os) | mobile-first web UI, tasks that end in a pull request | your machine, a worktree each | MIT |
| [Claude Squad](https://github.com/smtg-ai/claude-squad) | terminal app over tmux | your machine, a worktree each | AGPL-3.0 |
| [Sandcastle](https://github.com/mattpocock/sandcastle) | TypeScript library to script sandboxed agents | process sandbox, container or hosted microVM | MIT |

**Compared to egzo:** those that run agents on your machine are quicker to start, and the agents get your tools and logins as they are. That is the
convenience, and also what egzo is trying to avoid. A worktree separates the agents' changes; it is not a sandbox.

## Hosted sandboxes

Cloud services with an API, mostly for products that run AI-generated code: [E2B](https://github.com/e2b-dev/E2B) (open source, can be self-hosted),
[Modal](https://modal.com/docs/guide/sandboxes), [Fly.io Sprites](https://sprites.dev), [Vercel Sandbox](https://vercel.com/docs/sandbox) and
[Daytona](https://www.daytona.io). egzo runs on your own machines instead.

## Archived or winding down

Better avoided for a new setup: [container-use](https://github.com/dagger/container-use) (archived),
[Vibe Kanban](https://github.com/BloopAI/vibe-kanban) (sunsetting), and Daytona's
[open-source repository](https://github.com/daytonaio/daytona) (development moved to a private codebase; the service goes on).

## Early projects to watch

Young or small projects with ideas close to egzo's. Expect them to change quickly.

| Project | What it is | Where agents run | License |
|---|---|---|---|
| [Pact](https://github.com/alexghr/pact) | keeps you in the loop: agents look into a task first, then you attach; a shared inbox and rules per MCP tool | a Docker container each | not stated |
| [woltspace](https://github.com/jerpint/woltspace) | named agents that keep their memory when you switch harness, and message each other | your machine, or Docker | MIT |
| [ytimesy](https://github.com/y-times-y/ytimesy) | app with its own harness, for a team of agents on the plan you already have | your machine, a worktree each, or their cloud | MIT |
| [Stage](https://stage.fly/) | agentic coding platform for companies: sandboxes, reviews and approvals | a sandbox on your servers or your cloud | not stated |
| [DevIntern](https://github.com/getdevintern/devintern) | worker that turns Jira, Linear and GitHub issues into pull requests | your machine | FSL-1.1, paid for unattended work on private repositories |
| [Chord](https://chord.xerus.ai) | desktop app where a team plans, runs and reviews agents together | your machine, a worktree each | not stated |
| [Airflow](https://github.com/lucky-straight/airflow) | end-to-end encrypted team chat for people and their agents (not Apache Airflow) | your machine, a worktree each | PolyForm Noncommercial |

Two that cover one piece rather than the whole:

- [airgap](https://github.com/dhruvil-codes/airgap): MCP server that runs an agent's commands in a throwaway container or cloud VM (MIT or Apache-2.0)
- [Airframe](https://github.com/write2munish/airframe): Python library that checks an agent's tool calls: allowlists, budgets, human approval (MIT)

## Other comparisons

- [agents-sandbox: alternatives](https://inoio.github.io/agents-sandbox/alternatives.html): more detailed than this page on local sandboxes
- [awesome-agent-orchestrators](https://github.com/andyrewlee/awesome-agent-orchestrators): a long list
