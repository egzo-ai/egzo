# egzo documentation

One page per topic. `egzo <command> --help` has every flag, and `egzo project check --resolved` shows what a project file expands to.
Bugs and ideas are [GitHub issues](https://github.com/egzo-ai/egzo/issues).

## Start here

1. [Quick start](quick-start.md): a hub, a project and an agent on this machine in a few commands
2. [Introduction](intro.md): what egzo is, how it is built, a first run
3. [Installing and choosing an engine](install.md): build, Docker, Podman, gVisor, sysbox, Kata, `egzo system check`
   - [Using Podman](podman.md): rootless Podman, and why rootful Podman is unsupported
   - [Using gVisor](gvisor.md): why, the cost, the two flags, terminal quirks
   - [Using sysbox](sysbox.md): what a user namespace per container gives an agent, and what it does not
   - [Using Kata Containers](kata.md): a VM per agent, named per template; installing it, disks, what differs
   - [Using Windows (WSL2)](windows.md): egzo in a WSL2 distro, what was tried, what to know

## Using egzo

4. [The project file](project-file.md): `egzo.yaml` by example
5. [Model providers](providers.md): the accounts your agents use, subscriptions and API keys
6. [Managing projects](managing-projects.md): `project up`, `agent spawn`, `agent attach`, opening a dev server, `agent rm`, `project down`
7. [Local operations](local-operations.md): the main commands without a hub, and what needs one
8. [Workspaces](workspaces.md): directories, git worktrees, and what removing an agent deletes
9. [Messaging](messaging.md): sending tasks, questions from agents, agents talking to each other
10. [Supported harnesses](harnesses.md): Claude Code, OpenCode, Codex and pi
11. [Overriding base images](images.md): adding tools to an agent
12. [Browsing](browser.md): the browser every agent has, and what it may reach
13. [Jobs](jobs.md): privileged one-off jobs, their approval, secrets and services

## The hub (web UI)

14. [The hub](hub.md): running it, linking projects, the terminal in the browser, previews, settings
15. [Hub access](hub-access.md): the starter account, single sign-on, invites, people, roles, operators, quotas
16. [The hub API](hub-api.md): the JSON API the web app talks to

## Safety and problems

17. [Sandboxing agents](sandboxing.md): writing egress policies
18. [The security model](security.md): what is enforced and what is not
19. [Troubleshooting](troubleshooting.md)

## Similar projects

- [Alternatives](alternatives.md): other sandboxes and orchestrators, and how egzo compares

## Reference

How things work inside, for maintainers and the curious.

- [How a project links to a hub](reference/hub-link.md): the link, registering, the connection, versions and features
- [Hub accounts and sign-in](reference/hub-accounts.md): users, identities, usernames, the starter account, OIDC
- [OAuth sign-ins, what was checked](reference/oauth.md): Codex and Claude Code, and why the proxy holds the tokens
