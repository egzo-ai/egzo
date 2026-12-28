# Local operations

egzo works without [a hub](hub.md): the CLI alone runs projects and agents on this machine, from your terminal. This page has the
main commands, and [what needs a hub](#what-needs-a-hub).

## Create a project

A project is a directory with an `egzo.yaml`. Without a `hub:` line, it links to nothing:

```yaml
secret_key: env/EGZO_PROJECT_SECRET_KEY

providers:
  claude: { type: anthropic, credential: { method: oauth } }   # a Claude subscription: sign in with /login

egress:
  default:                      # everything not allowed here is denied
    allow: [github.com]

workspaces:
  repo:
    git: { url: https://github.com/you/repo.git }

agents:
  claude:
    harness: claude-code
    provider: claude
    workspaces: [repo]
```

The secret key seals what egzo stores. Make it once, in a `.env` file next to `egzo.yaml`, and keep that file out of git:

```console
$ echo "EGZO_PROJECT_SECRET_KEY=$(openssl rand -hex 32)" >> .env
$ chmod 600 .env
$ egzo project check
```

[The project file](project-file.md) has the rest of the format, and [model providers](providers.md) the other subscriptions and API keys.

## Run it

```console
$ egzo project up                          # once, and after editing egzo.yaml
$ egzo agent spawn claude --attach         # a new agent, in your terminal; Ctrl-] detaches, and it keeps running
$ egzo ps                                  # every agent, and what it is doing
$ egzo agent attach claude-1               # back to it
$ egzo stop claude-1                       # stop it, and egzo start claude-1 to start it again
$ egzo agent rm claude-1                   # remove it; its git worktree stays
$ egzo project down                        # remove the project; its workspaces stay
```

After a reboot, run `egzo project up`, then `egzo start` for each agent.

## Talk to agents

```console
$ egzo message send claude-1 "Fix the flaky checkout test" --wait    # give it a task and wait for the result
$ egzo message ls --kind question                                    # what agents asked you
$ egzo message reply ID "Use the v2 API"                             # answer one
```

Agents of a project can also [message each other](messaging.md).

## Look around

```console
$ egzo proxy log                 # what the agents tried to reach
$ egzo logs claude-1             # an agent's container log
$ egzo exec claude-1 -- sh       # a shell in its container
$ egzo system check              # is the engine fit for egzo
```

To open a web app an agent runs, give the project [local ports](managing-projects.md#opening-an-agents-dev-server).
[Managing projects](managing-projects.md) covers all of this in more depth.

## What needs a hub

The sandbox, the proxy and your credentials work the same with and without a hub. These do not work without one:

- **The web UI**, so no access from a phone or another machine, no notifications and no [Rich UI](hub.md#rich-ui) chat.
- **Agents that start other agents** ([`spawns:`](project-file.md#agents)).
- **[Jobs](jobs.md)**: a person approves them in the hub.
- **[Previews](hub.md#previews)** of web apps. Local ports are the alternative, on this machine or your network.
- **Several people** on a project, with [roles](hub-access.md). Locally, whoever can use the container engine controls every project.
- **One view** over several projects or machines. Each command works on one project, on one engine.

## Add a hub later

Nothing has to be redone: [start a hub](quick-start.md#start-the-hub), add its address to the file and [link the
project](managing-projects.md#linking-to-a-hub). Running agents keep running.

```yaml
hub: http://localhost:8080
```
