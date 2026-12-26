# The project file

A project is one `egzo.yaml`. Everything is denied unless the file declares it, so the file reads as a list of what
agents may use. It has six parts: **secret_key** (what egzo seals its own secrets with), **vaults** (the secret stores
besides the environment), **egress** (what agents may reach), **workspaces** (what they work on), **agents** (the templates) and,
optionally, **jobs** (the job templates an agent may request), **proxy**/**name**/**hub**.

`egzo project check --resolved` prints the file validated and fully resolved: the quickest way to see what a short
file expands to. The project name defaults to the directory name (`name:`, `-p` or `EGZO_PROJECT_NAME` override it);
renaming a project creates a new one. A name is 1 to 63 lowercase letters, digits, `-` and `_`, starting with a letter or
digit, like every name in the file.

## The smallest useful file

```yaml
secret_key: env/EGZO_PROJECT_SECRET_KEY   # env/ is the environment or .env: nothing to declare

egress:
  default:
    allow: [platform.claude.com]
    services:
      anthropic: env/ANTHROPIC_API_KEY

workspaces:
  repo:
    git: { url: https://github.com/me/repo.git }

agents:
  claude:
    harness: claude-code
    workspaces: [repo]
```

`egzo project up`, then `egzo agent spawn claude --attach` ([managing projects](managing-projects.md)). With one workspace, its directory is the agent's working directory (for a git workspace, the agent's own worktree).

## The hub

`hub:` names the hub this project links to ([managing projects](managing-projects.md#linking-to-a-hub)). A project has one hub, and this
key is the only place that says so: remove it and run `egzo project up` to unlink.

```yaml
hub: https://my-egzo.example.org
```

When the hub's certificate is not from a CA of the system's, name the file of PEM certificates, relative to the project file:

```yaml
hub:
  url: https://my-egzo.example.org
  ca: certs/company-ca.pem
```

An address is a scheme and a host, with an optional port. Plain `http://` works and `project check` warns: anyone on the way can then pose as the
hub.

A project can turn off what its link offers the hub, any feature but `core` ([features](reference/hub-link.md#a-project-turns-a-feature-off)):
`messages`, `files`, `jobs`, `terminal`, `previews`, `ahp-preview`, `resources`, `git-identity`. The link refuses their verbs whatever the hub asks, and the hub says the project
turned them off.

```yaml
features:
  off: [files, previews]
```

## Local ports

`local_ports:` turns on ports that an agent opens on the machine that runs the project. Without it they are off: nothing is published.

```yaml
local_ports:
  bind: 192.168.8.242    # required: the IP to listen on
  host: mybox.lan        # optional, defaults to bind; required for 0.0.0.0 and ::
  pool: 20000-29999      # optional, this is the default
  max_exposed: 10        # optional, this is the default
```

`bind` is the address the ports listen on and `host` the name people use for it, which is what an agent hands over. The smallest file is
`local_ports: { bind: 127.0.0.1 }`, which only this machine can reach. `pool` is the range the ports are chosen from, one for each declared port
of each instance. `max_exposed` is how many local ports may be open at once in the whole project; a preview for a hub does not count. A change to
`max_exposed` takes an `egzo project up`, and lowering it below what is open closes nothing: it only refuses further exposures.

There is no sign-in on a local port. Whoever can reach `bind` can use what the agent exposed, so `bind` is a decision about who that is:
[what that means](security.md#what-it-does-not-protect-against).

An address that is not on this machine is not checked: the relay fails to start and the engine's message is what `egzo agent spawn` shows.

## The secret key

egzo keeps secrets of its own: the private key of the project CA, which every agent trusts, and the ssh identity of the
proxy. They live in a volume only the proxy mounts, sealed with a key derived from the project's **secret key**, which
you keep in a vault like any secret. A copy or a backup of the volume is useless without it.

```yaml
secret_key: main/egzo/shop-key

vaults:
  main: { backend: pass }
```

```console
$ openssl rand -hex 32 | pass insert --multiline egzo/shop-key
```

- **Required.** A file without it is refused, and the error gives the command above for the file's own vault. `egzo
  project wizard` writes the line, makes a key and adds it to [`.env`](#env).
- **At least 32 bytes**, opaque: egzo does not parse it. `egzo project check` reads it like the other secrets.
- **One per project, or shared**: the keys egzo uses are derived from it and the project's name, so one secret can serve
  several projects without them sharing a key.
- It reaches the proxy with the egress policy, at `egzo project up` and `egzo restart proxy`, and lives in its memory only:
  a proxy restarted any other way opens nothing until the next `up`.
- **Keep it.** egzo cannot tell a wrong key from a right one until it opens what was sealed: with another key, `egzo
  project up` stops and says so. Give the old key back, or run `egzo project rotate-ca`, which makes a new CA sealed with
  the key the file names now and restarts the agents.
- The agents' [stand-ins](security.md#how-secret-injection-works) are derived from it too. With another key, the stand-ins
  that running agents hold get no credential: spawn them again (`egzo agent rm`, then `egzo agent spawn`).
- A project made by an egzo from before the secret key is refused by `up`: run `egzo project down`, then `egzo project up`, for a
  new CA (the workspaces are kept).

## Vaults and secrets

A vault is one secret store: a name and a `backend`. A secret is declared where it is used, by its reference
`<vault>/<name>` (a service's secret, an ssh server's key): nothing lists it a second time. The CLI reads the
secrets on your machine at `egzo project up` time. `egzo project check --resolved` lists, under each vault, every
secret the file refers to; a vault nothing refers to is a warning. Every project has the vault `env`, the environment,
without declaring it; `vaults:` declares the others, which use the `pass` backend.

### pass

**`pass`** ([the standard unix password manager](https://www.passwordstore.org/)) is the one to use. egzo runs `pass show <name>`, so
unlocking is whatever your `pass` and gpg-agent already do, and the first line of the entry is the secret. Names
are the entry names, slashes included:

```yaml
vaults:
  main:
    backend: pass

egress:
  default:
    services:
      anthropic: main/anthropic/api-key          # the entry anthropic/api-key
      github: main/company/project/deploy-token  # the entry company/project/deploy-token
```

The reference splits at the first `/`: the vault is `main`, the rest is the entry name. The project file cannot
configure pass. To use another store, set `PASSWORD_STORE_DIR` (or `GNUPGHOME`, ...) in your shell,
as you would for pass itself. egzo only reads secrets: create and change them with `pass insert` (or whatever manages
your store).

### env

**`env`** is the built-in vault: `env/NAME` reads the environment variable `NAME` from your shell or, as Docker Compose
does, from the `.env` file next to `egzo.yaml`. It is not declared, and `env` cannot be the name of a declared vault. It works, and egzo warns each time (`Using ENV var based secret backend is not
recommended.`): any process of yours can read an environment variable or a file in clear, and they tend to end up in
shell history, dotfiles and backups. It is fine for a quick try.

```yaml
egress:
  default:
    services:
      anthropic: env/ANTHROPIC_API_KEY    # the variable ANTHROPIC_API_KEY
```

`.env` follows Compose's rules:
- **The shell wins.** A variable of your environment is used even when `.env` has it too, and one set to nothing hides
  the file's (`project check` says so).
- **Compose's syntax**, read with Compose's own parser: `KEY=value`, `export KEY=value`, `#` comments, single quotes
  taken literally, double quotes with escapes, and `${VAR}` filled from your environment, then from the lines above.
- **Only the project's.** The `.env` in the directory of `egzo.yaml`, wherever you run egzo from. No file is no
  variable. A file that cannot be parsed fails the secret it was needed for, with its line, never a value.

egzo never copies `.env` anywhere: it is not in a workspace unless you put it there. Keep it out of git.

`egzo project check` shows, for every secret the file refers to, whether it is set (never the value), and says
when it came from `.env`. Secrets reach the proxy only ([security
model](security.md)). They are never in an agent's environment, in labels or in `docker inspect`.

## Egress profiles

A profile lists the hosts an agent may reach and the services whose secrets the proxy uses for it. An agent uses the profile
named by its `egress:` key, or `default` if it names none. Anything not listed is denied. See [sandboxing
agents](sandboxing.md).

A service with a secret names the variable the agent's stand-in is given in (`placeholder`), and where the proxy swaps it
for the secret (`headers`, `fields`, and `paths` to limit it). The proxy adds a credential only to a request that carries the
agent's own stand-in ([how](security.md#how-secret-injection-works)). The built-in services use the variables their clients
read: `ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN`, `OPENCODE_API_KEY`, `OPENAI_API_KEY`, and `GH_TOKEN` with git's
credential helper ([built-in services](sandboxing.md#built-in-services)).

A built-in service is a shortcut: each can be written out as a service of your own. `github: main/github/token` is exactly:

```yaml
egress:
  default:
    services:
      github:
        hosts: [github.com, api.github.com]
        credential: main/github/token
        placeholder: GH_TOKEN               # gh reads it, and sends `Authorization: token $GH_TOKEN`
        headers: [Authorization]            # the only place the proxy swaps it
        git_credential_helper:              # egzo configures git's credential helper for the hosts
          username: x-access-token          # it answers this user and $GH_TOKEN as the password
```

- `git_credential_helper` makes egzo configure git's credential helper for each of the service's hosts, in the agent's
  environment (`GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_<n>`, `GIT_CONFIG_VALUE_<n>`). Asked for a credential, it answers
  `username` and the agent's stand-in as the password. git over HTTPS sends them as `Authorization: Basic`, and the proxy
  decodes it and swaps the password. egzo's own git jobs for the workspaces (the base clone, the fetch before a worktree) get
  the same.
- It needs a `placeholder` and `Authorization` in `headers`. `username` is letters, digits and `. _ @ + -` (what the
  git host expects for a token, such as `x-access-token` for GitHub or `oauth2` for GitLab).

## Workspaces

Declared once, project-wide, listed by name in agents. They appear at `/home/agent/workspace/<name>`, inside the agent's home.
[Workspaces](workspaces.md) covers volumes, worktrees, credentials and cleanup.

```yaml
workspaces:
  repo:
    git: { url: https://github.com/acme/shop.git, branch: main }   # a git repository: each agent gets a worktree
  docs: {}                     # a directory egzo keeps
  media:
    volume: nas-media          # an existing engine volume

agents:
  coder:
    harness: claude-code
    workspaces: [repo, "docs:ro", media]   # two or more: the working directory is /home/agent/workspace
```

- Every workspace is an engine volume: nothing of it is on your machine, and there is no `path:`. Files go in and out
  through the engine's own tools ([workspaces](workspaces.md)), and [the hub](hub.md#files) shows them.
- A **directory** workspace is shared by every agent that lists it. `egzo project up` creates it, empty, and egzo never
  deletes it on its own. `:ro` makes it read-only for an agent.
- An **existing volume** (`volume: NAME`) is an engine volume you made yourself, with any driver and options. It cannot
  be combined with `git:`. `egzo project up` and `egzo agent spawn` refuse a missing volume or one with any `ai.egzo.*`
  label; egzo never creates, labels, chowns, copies into or removes it. `:ro` makes it read-only for an agent, and the
  agent's user needs access to its files ([permissions](workspaces.md#existing-engine-volumes)).
- A **git** workspace holds a base clone made by `egzo project up` and a worktree per instance, made by `egzo agent spawn`
  on its own branch `egzo/<instance>`. It cannot be `:ro`. `egzo agent rm` keeps the instance's worktree (`--worktrees`
  deletes it); what it committed stays on its branch in the base either way.
- `layout: clone` (`git: {url: ..., layout: clone}`) gives each instance a full clone of its own instead, inside its home, which the
  agent makes from the remote when it starts; its origin is the remote, and `egzo agent rm` deletes it with the home.
  `egzo project up` makes no base for it, but checks that the remote can be read under the workspace's egress profile.
  `layout: worktree`, or none, is the worktree per instance above. See [workspaces](workspaces.md#clone-mode) and
  [security](security.md#clone-mode).
- Git sources are HTTPS only. The clone and the fetch go through the proxy, which swaps the token in (the `github`
  service), so agents hold no git credential, only their stand-in, and push their own work.
- egzo keeps nothing in the project directory. `egzo project wizard` puts the secret key and the keys you enter in `.env` and,
  in a git repository, adds `.env` to `.gitignore` unless git ignores it already. It writes no secret to a `.env` git tracks.
  It also adds an empty `scratchpad` workspace to the agent, and `workdir: repo` when the project has a git workspace.

## Agents

An agent entry is a **template**; nothing runs until `egzo agent spawn`. See [harnesses](harnesses.md) for `harness:`,
[overriding base images](images.md) for `image:`, and [messaging](messaging.md) for the `inject:` timings.

```yaml
agents:
  coder:
    harness: claude-code          # claude-code | opencode | codex | pi | custom (see harnesses.md)
    image: registry.example/my-claude:1   # optional, see images.md
    # build: ./agent                      # or let `up` build it, instead of image: (images.md)
    workspaces: [repo]
    egress: default               # profile; omitted => default
    model: claude-sonnet-5-5
    prompt: ./prompts/coder.md    # the agent's standing instructions
    resources: { cpus: 2, memory: 4g, pids: 4096 }
    settings:                     # the harness's own settings, verbatim; see harnesses.md#settings
      permissions: { defaultMode: bypassPermissions }
    env: { LOG_LEVEL: debug }     # plain settings; secret-looking values are rejected
    drop_capabilities: true       # default; false keeps the container's capabilities, see below
    cap_add: [SYS_ADMIN]          # optional, as in Compose; needs drop_capabilities: false and weakens isolation, see below
    security_opt: [seccomp=unconfined]  # optional, as in Compose, three values only; weakens isolation, see below
    runtime: kata                 # optional: the engine's OCI runtime its agents run under, see below
    ports:                        # what the agent may serve, by name; see below
      web: "5173/http"
      db: "5432/tcp"
    spawns: [self, reviewer]      # what its agents may spawn; see below
    jobs: [prod-deploy]           # the job templates its agents may request; see Jobs
```

### `/tmp` and `/var/tmp`

Every agent has `/tmp` and `/var/tmp` in a tmpfs, whatever its runtime: memory, not disk, writable by everyone (`mode=1777`), and
programs can run from it. With `resources.memory` each holds up to half of it, and what it holds counts toward the limit; without
one, the kernel sizes it at half the memory of the host (of the VM under [Kata](kata.md#tmp-and-vartmp)). Its contents are gone when the agent's
container restarts. A build that needs more temporary space than that can point `TMPDIR` into the home.

### Settings

`settings:` is written into the harness's own configuration, with the keys as that harness documents them; without it the
harness runs with its own defaults, and egzo picks no permission mode. `egzo project check` refuses the keys egzo writes
itself, `settings:` on the `custom` harness, and values that look like secrets. Which file each harness's block goes to,
what each defaults to, and the settings an unattended agent needs: [harnesses](harnesses.md#settings). `permissions:`, which
egzo had before, is gone: a file that still has it is refused, with a pointer here.

### Spawns

`spawns:` lists the templates whose agents an agent of this template may start with `spawn_agent`
([messaging](messaging.md#agents-that-spawn-agents)): names under `agents:`, or `self` for another instance of its own template. A template
without `spawns:` cannot spawn. The new agent gets its own template's access, never its parent's. Its actor is
`agent:<parent instance id>`, and only that parent instance (with the same principal) owns it; a later agent of the parent's name
does not. A change of `spawns:` makes no agent stale. It needs a project linked to a [hub](hub.md). There is no limit yet on the
number of agents.

A template's `jobs:` lists the job templates its agents may request, with the same rules ([jobs](#jobs)).

The `agents` tool lists every template with its harness, model and `can_spawn`: its `spawns:` with `self` made its own name. A parent
can see from it whether the template it spawns can itself delegate further.

### Capabilities

`drop_capabilities:` is true by default: egzo starts the agent's container with every Linux capability dropped and with
`no-new-privileges`. `false` starts it with neither: the container has the engine's default capabilities, and a setuid program of
its image such as `sudo` can make the agent, which starts as your uid, root in its container. With sysbox and a harness image with
Docker inside, that gives an agent Docker in its own sandbox ([images](images.md#docker-inside-an-agent)). Read
[the security model](security.md) first: on a rootful engine without sysbox, root in the container is root on the host.

`cap_add:` and `security_opt:` are Docker Compose's keys, for the agent's container only (egzo's own containers and helpers never get
them). `cap_add:` lists capabilities added to the container (`SYS_ADMIN`, `sys_admin` or `CAP_SYS_ADMIN`), on top of the engine's default
set. It needs `drop_capabilities: false` (egzo refuses it otherwise): by default the agent is not root and `no-new-privileges` keeps it
from becoming root, so added capabilities would never reach it. Of Compose's `security_opt:` values, egzo takes only three, and refuses
any other: `seccomp=unconfined` and `apparmor=unconfined` (no seccomp or AppArmor profile) and `systempaths=unconfined` (no masked or
read-only paths under `/proc` and `/sys`). They apply under any runtime: under runc they are as good as root on the host. A change of either makes the template's agents
[stale](managing-projects.md#editing-the-file).

**Both weaken the agent's isolation.** They are meant for a runtime that gives the agent a VM, such as Kata, where they stay in its
guest: [Docker inside an agent](images.md#docker-inside-an-agent) under Kata needs `cap_add: [SYS_ADMIN, NET_ADMIN, SYS_PTRACE]` and the three
`security_opt` values. Under runc, `SYS_ADMIN` with no seccomp or AppArmor profile is as good as root on the host. egzo does not
check the runtime: it does what the file says, like Compose.

### Runtime

`runtime:` names the OCI runtime the template's agents run under, as the engine names it (`docker info` lists its runtimes, and so
does `egzo system check`). Without it they run under the engine's default, like every container of egzo's own: the
control sidecar, the proxy, the link, the relays and the helpers always do. A runtime that gives each agent a kernel of its own,
such as Kata, costs a guest per container, and egzo's own containers are trusted code that a VM protects nothing from.

```yaml
agents:
  coder:
    runtime: kata                 # short form: the runtime's name
  builder:
    runtime:                      # long form: the name, and settings for the runtime
      name: kata
      disk: 8GB                   # Kata only: the instance's home, and its workspaces in it, on a disk of this size
```

It sets the runtime of the agent's container and nothing else. A template or job template that names a runtime and sets
`resources.cpus` must set `resources.memory` too: Kata's VM does not start with CPUs and no memory limit, and egzo cannot tell a
runtime's kind, so it asks this of every named runtime ([Kata](kata.md#what-differs)). A change makes the template's agents
[stale](managing-projects.md#editing-the-file): they keep the runtime they were spawned with, and the next spawn uses the new one. A name the engine does not have
fails the spawn (`egzo project check` warns about it); for a Kata runtime the check also reads the host's `/dev/shm`, which must hold
its VMs' memory ([Kata](kata.md#host-memory)). On Podman, `egzo project check` and `egzo project up` refuse a template that
names a runtime, and a job template that names one: Podman's Docker API ignores it
([containers/podman#30082](https://github.com/containers/podman/pull/30082)) and the container would run under the default
runtime ([Podman](podman.md)). A gVisor or
sysbox host can keep making it the engine's default ([gVisor](gvisor.md), [sysbox](sysbox.md)), or name it per template.

`disk: SIZE` (`8GB`, `20GiB`) is for Kata. Under Kata every volume reaches the guest over virtio-fs, which is slow on small files (a
`git status` or an `npm install` takes several times as long). With `disk:`, the instance's **home** is one ext4 disk image of that
size, which Kata attaches to the VM as a disk: it runs at the guest's own speed, and the instance's workspaces live in it, so a
[clone](workspaces.md#clone-mode) and the harness's caches are on the disk too, not just a directory workspace. Shared volumes
(directory workspaces, worktrees and their base, the CA) stay as they are, mounted as folders over the tree of the disk. A template
with several clone-mode workspaces still gets one disk: the size is the instance's, not one per workspace. The image is sparse, so a
generous size costs only what is used; a disk does not grow (make the size large enough for the home and every clone in it).

- The image lives in the project volume `<project>_disks`, one `<instance>-home.img` per instance, and Kata finds it through its
  registration, `/run/kata-containers/shared/direct-volumes/<key>/mountInfo.json` on the host (the key is the home volume's mountpoint
  in URL-safe base64). `agent spawn` makes both, with a short-lived helper that has no access but the Docker socket, the disks volume
  and that folder. On a rootless Kata the folder is elsewhere, and egzo does not write it: `disk:` has no effect there.
- egzo cannot tell Kata from the engine before an agent starts, so it always makes the disk, which another runtime ignores. Once the
  agent runs, egzo reads the agent's own mounts: under a runtime that is not Kata it says `disk: had no effect` and deletes the image,
  and the home is an ordinary folder. A home that was already a disk (an instance kept for `agent spawn --reuse`) keeps its image:
  only Kata sees its files.
- `/run` is emptied when the host restarts. `egzo project up`, `egzo start` and `egzo restart`, and a start from the hub, write the
  missing registrations again before an agent starts; an agent started any other way after a restart sees an empty home.
- A disk is mounted by one container at a time (two VMs writing one ext4 image would corrupt it): `agent spawn --reuse` refuses a disk
  volume another container mounts, and names it. From outside the VM a disk volume is an empty folder: `docker cp` and a container
  that mounts the volume do not see its files. egzo never reads a clone, and the hub does not show homes.
- `agent rm` and `project down` delete the image with the home; `project down` removes `<project>_disks` once it holds no image.
  Deleting a disk volume yourself (`docker volume rm`) leaves its image and registration: the next spawn that makes a volume of that
  name replaces them.

### Ports

`ports:` declares every port the agent may serve, by name, as `PORT/PROTOCOL` with a protocol of `http`, `tcp` or `udp`. Nothing else can be opened,
and a declared port is closed until the agent calls `expose(name, where)` ([messaging](messaging.md#ports-an-agent-opens)). A template with no
`ports:` is told nothing about ports and gets no relay.

`http` can be opened for a [hub](hub.md) (a preview) or for the local machine; `tcp` and `udp` only for the local machine, so they need
`local_ports:`. `egzo project check` refuses a file with a port that could never open: an `http` port in a project with neither `hub:` nor
`local_ports:`, a `tcp` or `udp` port without `local_ports:`, more than 32 ports in a template, a name outside `[a-z][a-z0-9-]*` or over 32
characters, the same number twice (one `tcp` and one `udp` may share it), and more `tcp` and `udp` ports in a template than `max_exposed`.

## Jobs

`jobs:` declares the kinds of one-off privileged job an agent may ask to run: a small bundle of files with one main command,
run in a throwaway container. **Nothing runs because the file says so.** An agent requests a job, a person approves that
request in the [hub](hub.md), and one approval covers one run ([jobs](jobs.md), [the epic](https://github.com/egzo-ai/egzo/issues/362)).
The file decides only what a request may ask for.

`jobs:` is a map of job templates, the way `agents:` is a map of agent templates: each is a kind of job such as `prod-deploy`
or `mail`, with its own access and settings. An agent template lists the job templates its agents may request with `jobs:`,
the way `spawns:` lists the templates they may spawn. Without that key, an agent cannot request a job.

```yaml
jobs:
  prod-deploy:
    image: alpine:3
    timeout: 10m
    egress: prod                  # the profile its container reaches the network under
    runtime: kata
    resources: { cpus: 2, memory: 4g, pids: 4096 }
    secrets:
      main/deploy-token: "token for the release API"
    services:
      github: "push to the deploy repo"
  mail:
    image: registry.example/mail-job:1
    secrets:
      main/smtp-password: "the mail relay's password"

agents:
  coder:
    harness: claude-code
    jobs: [prod-deploy]           # what its agents may request
```

- **`secrets:`** maps a secret reference, `<vault>/<name>`, to a description an agent reads before it writes a job. The list is
  itself the declaration: it names no second place. `egzo project check` reads each value, and `egzo project up` reads them too,
  so a missing one stops `up` before anything starts. Only an approved job ever receives one, and never an agent. The project's
  `secret_key` cannot be listed.
- **`services:`** maps a service name to a description. The service must be declared, with a credential, in the job's own
  `egress:` profile; a profile no template uses is fine, so a credential can exist for jobs alone. A job gets a stand-in for the
  service, made for that job only, which the proxy swaps for the credential in the service's hosts, fields and headers
  ([how](security.md#how-secret-injection-works)). The job never holds the credential, and an agent's own stand-in is not it.
- **`egress:`** is the egress profile the job's container reaches the network under, and the profile whose services its
  `services:` must name. It is `default` when left out, as for an agent. Its `ssh:` servers are reachable from the job with
  `ssh <name>` when the image carries `openssh-client`; the key stays in the proxy ([jobs](jobs.md#ssh-to-servers)).
- **`image:`** is the image a job's container runs, any image, and it is required. egzo adds what it gives an agent's container
  (the project CA, the proxy settings, `/etc/hosts`, a temporary `/tmp` and `/var/tmp`, a fixed non-root user), so the image needs
  no egzo changes. `egzo project up` makes sure the image is on the engine (pulling it if missing) and pins the job template to
  its repository digest (`repository@sha256:…`): the approval covers that digest, and the job runs exactly it. An image that
  cannot be pulled, or that the engine has no repository digest for (an image loaded from an archive, for example), fails `up`
  naming the template. A locally built image is pinned to its local digest (on Podman, `localhost/…@sha256:…`) and must stay on
  the engine: it cannot be pulled back from a registry if it is removed or pruned. A template that already names a digest is
  published as written, once the image is on the engine. To update a job's image, pull the new tag and re-run
  `egzo project up`. `egzo project check` does not pull anything.
- **`timeout:`** is how long a job may run, a positive duration such as `30s` or `10m`; it is `10m` when left out.
- **`resources:`** limits the job's container as an agent template's does: `cpus` (such as `1.5`), `memory` (a size such as
  `512m` or `4g`) and `pids` (a process limit). A job that leaves `pids:` out gets the same default process limit as an agent.
  A job template that names a `runtime:` and sets `resources.cpus` must set `resources.memory` too, for the reason above.
- **`runtime:`** is the OCI runtime a job's container runs under, in [a template's short and long forms](#runtime): `kata`, or
  `{name: kata}`. Without it, the engine's default. `runtime: {name: ..., disk: ...}` is refused: a job has no volumes for a
  disk. `egzo project check` warns about a runtime the engine does not have and, on Podman, refuses one, as it does for a template.
- **At run**, the container is made as an agent's: the CA, the proxy (with the job's own credential), `/etc/hosts`, the tmpfs
  `/tmp` and `/var/tmp`, and every capability dropped. Its command runs as a non-zero user on every engine: the agents' user on
  a rootful engine, and the fixed `65532:65532` on a rootless one (where agents run as container root so host-owned files stay
  theirs, but a job has no host-mounted writable path and must not own its bundle). Its bundle is copied in root-owned and
  read-only (0555), and the image's entrypoint never runs: egzo's helper fetches the approved secrets once and writes each to
  `$EGZO_JOB_SECRETS/<vault>/<name>` (mode 0400, in a tmpfs), then becomes the main command. When the profile names ssh
  servers it also writes the job's ssh config and identity into `/run/egzo/ssh`. An approved service's stand-in is the variable
  its `placeholder:` names. At the template's `timeout:` the container is killed; a person may kill it sooner from
  the hub. Every end revokes its proxy credential and removes its container and network. The agent gets a message with the exit
  code and the output (each stream cut to what a message carries), and the event carries the sha256 of all output streamed
  (the reply is truncated, but the hash covers everything).

The settings that give an agent extra privileges are not for a job template, and are refused there: `drop_capabilities: false`,
`cap_add`, `security_opt`, `workspaces`, `ports`, and a `browser`. A job always drops every capability and sets `no-new-privileges`,
mounts only its bundle, read-only, serves no port and runs no browser: an approval for a job must not also mean Docker inside it,
a workspace, a published port or a browser.

A template's `jobs:` works as `spawns:` does: it names job templates under `jobs:`, each once. A name that is not a job template
of the file, or one named twice, is refused. A change of `jobs:` makes no agent stale, as for `spawns:`: the control sidecar
reads it when an agent asks.

`egzo project check` refuses a job template without an `image:`, an unknown egress profile, a secret reference that does not
resolve (an unknown vault, an invalid name) or is the project's `secret_key`, a service the job's egress profile does not declare
with a credential, a service that is an OAuth sign-in (a job has no sign-in, so the proxy would have no token to put in its
stand-in's place), an empty description, an invalid or negative resource limit, and an agent `jobs:` name that is not under
`jobs:` or appears twice.

## Extends

An entry of `agents:`, `jobs:`, `workspaces:` or `egress:` can name another entry of the same section with `extends:`. It is then
that entry with its own keys merged over it:

```yaml
agents:
  .base:                          # hidden: only there to be extended
    harness: claude-code
    workspaces: [repo]
    env: { LANG: C.UTF-8, TZ: UTC }
    settings:
      permissions: { defaultMode: bypassPermissions, allow: [Read] }
  coder:
    extends: .base
    env: { TZ: America/Montreal }       # merged: LANG stays
    settings:
      permissions: { allow: [Bash] }    # allow: [Read, Bash]; defaultMode stays
  reviewer:
    extends: .base
    workspaces: !override [docs]        # replaces [repo] instead of adding to it
    env: { TZ: !reset }                 # removes TZ
```

- One parent: `extends:` names one entry, which may extend another. A parent can be hidden or not. A cycle, an unknown parent and
  an entry of another section are errors, reported with their line and column. There is no implicit parent: `extends: default`
  needs a `default` profile in the file.
- An entry whose name starts with a dot (`.base`) is hidden: a dot and a name. It is checked (its keys and their types) but is not
  part of the project once the file is read. `project check --resolved` does not show it, it is never spawned, requested,
  mounted or shown in the hub, and naming it in an agent's `workspaces:`, `spawns:`, `jobs:` or `egress:`, or a job's `egress:`,
  is an error.
- It is all done when the file is read: `project check --resolved` shows each entry whole, without `extends:`.
- YAML merge keys (`<<:`) are not accepted: use `extends:`.
- `extend:` was renamed `extends:`. The old key is refused with a message saying so.

### Merge rules

The rules of [Docker Compose's merge](https://docs.docker.com/reference/compose-file/merge/), the same in every section and inside
`settings:`:

| Inherited | Written in the child | Result |
|---|---|---|
| mapping | mapping | merged key by key, at every depth |
| list | list | the parent's entries, then the child's, without duplicates (entries compared by their whole value) |
| value | value | the child's (`null` is a value like any other) |
| anything | `!override <value>` | the child's value, not merged |
| anything | `!reset` | the key is removed |
| mapping | value, or list | an error: write `!override` to replace it |

- `!override` and `!reset` are only for a key the entry inherits through `extends:`. Anywhere else, and any other tag, is an
  error.
- An egress service is a mapping like any other. `api: { credential: env/OTHER }` changes only the secret of an inherited `api`,
  `api: !override { hosts: [...], ... }` defines it anew, and `api: env/OTHER` over an inherited definition is an error.

## One file, several harnesses

```yaml
agents:
  coder:
    harness: claude-code
    workspaces: [repo]
    prompt: ./prompts/coder.md
  reviewer:
    harness: opencode             # compare frameworks side by side on the same repo
    workspaces: [repo]
    prompt: ./prompts/reviewer.md
```

The complete example (three agents, one repo, one profile) is in the [README](../README.md).
