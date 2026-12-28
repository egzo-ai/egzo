# Introduction

Egzo is Docker Compose for AI coding agents. You describe agents as **templates** in one `egzo.yaml`, start as many
**instances** as you need, each in its own sandbox, and attach to any of them with the real TUI of the harness
(Claude Code, OpenCode, Codex, pi). Egzo does not re-render anything: detach, reattach, scrollback and keys behave as usual.

Three ideas carry the design:

- **The sandbox is the security boundary.** An agent can run in its harness's bypass mode, set in the template's
  [`settings:`](harnesses.md#settings), and never stop to ask permission. What limits the damage is where it runs: a container of their own, on a network with no route out except
  through the egzo proxy, running as your uid, optionally under gVisor or sysbox.
- **Secrets never reach the agent.** Credentials live in the proxy, which adds them to outgoing requests for the
  hosts you named. A compromised agent cannot leak credentials it does not have. It can still use them through the
  proxy while it runs, for those hosts; [the security model](security.md) spells out what that means.
- **No daemon.** The `egzo` CLI is stateless. Everything else is containers on your own Docker or Podman, and the
  engine is the source of truth.

## How it fits together

![egzo architecture](architecture.svg)

In short:

```
 egzo CLI ──(Docker/Podman API)──▶ engine
                                    ├─ proxy     injects credentials, allowlists egress, audits
                                    ├─ control   agent status, message queue, MCP tools
                                    └─ agents    one container each, own network, own workspace
```

- `egzo project up` starts the **proxy** and the **control** sidecar and publishes the templates. It starts no agent.
- `egzo agent spawn <template>` makes an **instance**: a container, its own network, home volume and git worktrees (all in engine volumes).
- An agent can reach only the proxy and the control sidecar, never another agent and never your network. Nothing reaches an agent either, except a port its
  template [declares](project-file.md#ports) once it opens it.
- Messages and status flow through harness hooks and a small MCP tool set (`egzo` tools such as `resolve`, `ask`),
  not through screen scraping.
- [The hub](hub.md), optional, is a web UI over the projects that link to it: what every agent is doing, and their
  terminals in the browser, for a team with roles. A project dials out to it, so the CLI and the hub see the same thing.

## Requirements

Linux with a container engine. Docker is the one to start with; [pick an engine](install.md#pick-an-engine) has the others, and the
sandboxed runtimes: gVisor, Kata and sysbox.

Run `egzo system check` to check the engine and its isolation. [the security model](security.md) says what the isolation does and
does not give you.

## Next

[The quick start](quick-start.md) runs a hub, a project and an agent on this machine. egzo also works [without a
hub](local-operations.md), from the terminal alone. Then read about [the project file](project-file.md) and [sandboxing
agents](sandboxing.md).
