# egzo documentation

Egzo is early (0.x releases): see the [1.0.0 milestone](https://github.com/egzo-ai/egzo/milestone/1) for what is left, the docs'
review included ([#132](https://github.com/egzo-ai/egzo/issues/132)). Planning, ideas and bugs are [GitHub issues](https://github.com/egzo-ai/egzo/issues). These pages are quick pointers, not a reference; `egzo <command> --help` and `egzo project check --resolved` are the
detail, and the executable specs in `specs/` are the status report.

## Start here

1. [Quick start](quick-start.md): a hub, a project and an agent on this machine in a few commands
2. [Introduction](intro.md): what egzo is, how it is built, a first run
3. [Installing and choosing an engine](install.md): build, Docker, Podman, gVisor, sysbox, Kata, `egzo system check`
   - [Using Podman](podman.md): rootless Podman, and why rootful Podman is unsupported
   - [Using gVisor](gvisor.md): why, the cost, the two flags, terminal quirks
   - [Using sysbox](sysbox.md): what a user namespace per container gives an agent, and what it does not
   - [Using Kata Containers](kata.md): a VM per agent, named per template; installing it, disks, what differs

## Using egzo

4. [The project file](project-file.md): `egzo.yaml` by example
5. [Managing projects](managing-projects.md): `project up`, `agent spawn`, `agent attach`, opening a dev server, `agent rm`, `project down`
6. [Workspaces](workspaces.md): directories, git worktrees, and what removing an agent deletes
7. [Messaging](messaging.md): sending tasks, questions from agents, agents talking to each other
8. [Supported harnesses](harnesses.md): Claude Code, OpenCode, Codex and pi
9. [Overriding base images](images.md): adding tools to an agent
10. [Browsing](browser.md): the browser every agent has, and what it may reach
11. [Jobs](jobs.md): privileged one-off jobs, their approval, secrets and services

## The hub (web UI)

12. [The hub](hub.md): running it, linking projects, the terminal in the browser, previews, settings
13. [Hub access](hub-access.md): the starter account, single sign-on, invites, people, roles, operators, quotas
14. [The hub API](hub-api.md): the JSON API the web app talks to

## Safety and problems

15. [Sandboxing agents](sandboxing.md): writing egress policies
16. [The security model](security.md): what is enforced and what is not
17. [Troubleshooting](troubleshooting.md)

## Similar projects

- [Alternatives](alternatives.md): other sandboxes and orchestrators, and how egzo compares (work in progress)

## Reference

How things work inside, for maintainers and the curious; moved from the design pages of the old roadmap.

- [How a project links to a hub](reference/hub-link.md): the link, registering, the connection, versions, roles and invites
- [Hub accounts and sign-in](reference/hub-accounts.md): users, identities, usernames, the starter account, OIDC
- [OAuth sign-ins, what was checked](reference/oauth.md): Codex and Claude Code, and why the proxy holds the tokens
