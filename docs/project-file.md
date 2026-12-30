# The project file

A project is one `egzo.yaml`. Everything is denied unless the file declares it, so the file reads as a list of what
agents may use. It has seven parts: **secret_key** (what egzo seals its own secrets with), **vaults** (the secret stores
besides the environment), **providers** (the accounts at model providers), **egress** (what agents may reach), **workspaces** (what they work on), **agents** (the templates) and,
optionally, **jobs** (the job templates an agent may request), **proxy**/**name**/**hub**.

`egzo project check --resolved` prints the file validated and fully resolved: the quickest way to see what a short
file expands to. The project name defaults to the directory name (`name:`, `-p` or `EGZO_PROJECT_NAME` override it);
renaming a project creates a new one. A name is 1 to 63 lowercase letters, digits, `-` and `_`, starting with a letter or
digit, like every name in the file.

## The smallest useful file

```yaml
secret_key: env/EGZO_PROJECT_SECRET_KEY   # env/ is the environment or .env: nothing to declare

providers:
  anthropic: { type: anthropic, credential: env/ANTHROPIC_API_KEY }

egress:
  default:
    allow: [platform.claude.com]

workspaces:
  repo:
    git: { url: https://github.com/me/repo.git }

agents:
  claude:
    harness: claude-code
    provider: anthropic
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

```bash
openssl rand -hex 32 | pass insert --multiline egzo/shop-key
```

- **Required.** A file without it is refused, and the error gives the command above for the file's own vault.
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

## Vaults and secrets

A vault is one secret store: a name and a `backend`. A secret is declared where it is used, by its reference
`<vault>/<name>` (a service's secret, an ssh server's key): nothing lists it a second time. The CLI reads the
secrets on your machine at `egzo project up` time. `egzo project check --resolved` lists, under each vault, every
secret the file refers to; a vault nothing refers to is a warning. Every project has the vault `env`, the environment,
without declaring it; `vaults:` declares the others, each naming a backend (`pass` or `vaultwarden`) and strictly
its own options. There is no default declared vault.

egzo **only reads** secrets from every backend: create, change and remove them in your password manager. `egzo
project check` reports each secret as `set`, `empty`, `missing` or `unreadable` with a safe reason, never a value;
a global failure (a backend's program is missing, the session is logged out or locked, the service is unreachable)
fails the check before other answers mean anything.

### pass

**`pass`** ([the standard unix password manager](https://www.passwordstore.org/)) is described by its backend
`pass`. egzo runs `pass show <name>`, so unlocking is whatever your `pass` and gpg-agent already do. The first line
of the entry is the secret and the other lines are notes; for a multi-line text secret such as an SSH private key
the whole entry is read. Names are the entry names, slashes included (a name cannot start with `-`, start or end
with `/`, or contain an empty, `.` or `..` segment):

```yaml
vaults:
  main:
    backend: pass

providers:
  anthropic: { type: anthropic, credential: main/anthropic/api-key }   # the entry anthropic/api-key

egress:
  default:
    services:
      github: main/company/project/deploy-token  # the entry company/project/deploy-token
```

The reference splits at the first `/`: the vault is `main`, the rest is the entry name. The project file cannot
configure pass: `pass` stays unconfigurable and takes no options. To use another store, set `PASSWORD_STORE_DIR`
(or `GNUPGHOME`, ...) in your shell, as you would for pass itself; in a headless or CI shell unlock the key
non-interactively or have gpg-agent hold it, since egzo preserves your environment and terminal and never prompts
itself. A name that is a pass directory is not a secret; an empty entry or empty first line is `empty`, a missing
entry is `missing` with pass's first error line, and a missing `pass` program is a global error. egzo only reads
secrets: create and change them with `pass insert` (or whatever manages your store).

### vaultwarden

**`vaultwarden`** reads secrets from a Bitwarden-compatible account through the official Bitwarden CLI, `bw`
(tested with `bw` 2026.11.2, Linux amd64; it is not tested against Bitwarden cloud or `bws` Secrets Manager). The
vault declaration takes no options: the server URL, account, profile and TLS configuration are the CLI's own,
configured in your shell or CLI config (`bw config server`, `bw login`, `BW_SESSION`, and for separate profiles
`BITWARDENCLI_APPDATA_DIR`; for a private CA, `NODE_EXTRA_CA_CERTS`). Never put credentials, session keys or
master passwords in `egzo.yaml`:

```yaml
vaults:
  team:
    backend: vaultwarden

egress:
  default:
    services:
      deploy: team/2af246dc-147b-42c2-a347-088fb0749047/password   # item UUID, field password
      github: team/Deploy Login/token                              # exact item name, custom field
```

egzo calls `bw --nointeraction` without a shell, preserves your environment and never passes a session key or
password on the command line. It never logs in, never prompts and never writes to Bitwarden. It also does not
sync automatically: `bw get item` and `bw list items` read the local vault cache, so run `bw sync` in your shell
after changing items on the server. A missing item's error says when the cache may be stale.

The part of the reference after the vault is `<item>/<field>`; the last `/` separates them (an item ID or title may
contain `/`, a field name cannot):

- **item** is a Bitwarden item **UUID** or the exact item name. Names are looked up through `bw list items
  --search` and matched exactly in Go; a name matching more than one item is refused, so use the UUID when names
  repeat. Collections and folders are not filtered: the vault is the whole Bitwarden account/profile, not a single
  collection.
- **field** is a built-in field:
  - login items: `username`, `password`, `totp` (the stored seed or `otpauth://` URI, not a generated code), `uri`
    (the first login URI);
  - SSH key items: `private_key`, `public_key`, `fingerprint`;
  - every item: `notes` (multi-line notes are read whole).
  It can also be a custom field name, matched exactly. Custom fields that are linked to a built-in login, card or
  identity field resolve through their `linkedId`; duplicate custom-field names are refused. Built-in names are
  reserved, and using a built-in field that the item's type does not have reports `missing`.
- Custom fields that exist with no value, and built-in fields whose value is empty, report `empty`; a field name
  the item does not have reports `missing`. Multi-line values are kept verbatim.
- Items with **master-password re-prompt** enabled are refused: egzo does not prompt or bypass the re-prompt.
  TOTP fields return stored material, not a changing code. Items in the **trash** are refused as `missing`, even
  when referenced by UUID. Collection/folder filtering is not implemented.

egzo only reads secrets: create, change and remove items in Bitwarden/Vaultwarden itself. `egzo project check`
reports `missing`, `empty`, `unreadable` and global failures (`bw` not on `PATH`, not logged in, locked session,
unreachable server) with safe reasons and never a value.

### env

**`env`** is the built-in vault: `env/NAME` reads the environment variable `NAME` from your shell or, as Docker Compose
does, from the `.env` file next to `egzo.yaml`. It is not declared, takes no options, and `env` cannot be the name of
a declared vault. A secret name must be a valid environment variable name. An encrypted password store is better,
and `egzo project check` recommends one: any process of yours can read an environment variable or a file in clear.
A missing variable is `missing`, a variable set to nothing hides `.env` and is `missing` with that reason, an empty
`.env` value is `empty`, and a `.env` that cannot be parsed is `unreadable` with its line number and no value.

```yaml
providers:
  anthropic: { type: anthropic, credential: env/ANTHROPIC_API_KEY }    # the variable ANTHROPIC_API_KEY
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

A service is a built-in one bound to a secret (`github: main/github/token`), or one of your own: its hosts, the variable the agent's
stand-in is given in, and where the proxy swaps it for the secret. See [built-in services](sandboxing.md#built-in-services) and
[your own services](sandboxing.md#your-own-services).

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
  notes:
    volume: ./notes            # a directory of the host

agents:
  coder:
    harness: claude-code
    workspaces: [repo, "docs:ro", media, notes]   # two or more: the working directory is /home/agent/workspace
```

- A workspace is an engine volume, unless `volume:` gives a path. Files go in and out of a volume
  through the engine's own tools ([workspaces](workspaces.md)), and [the hub](hub.md#files) shows them.
- A **directory** workspace is shared by every agent that lists it. `egzo project up` creates it, empty, and egzo never
  deletes it on its own. `:ro` makes it read-only for an agent.
- An **existing volume** (`volume: NAME`) is an engine volume you made yourself, with any driver and options. It cannot
  be combined with `git:`. `egzo project up` and `egzo agent spawn` refuse a missing volume or one with any `ai.egzo.*`
  label; egzo never creates, labels, chowns, copies into or removes it. `:ro` makes it read-only for an agent, and the
  agent's user needs access to its files ([permissions](workspaces.md#existing-engine-volumes)).
- A **directory of the host** (`volume:` with a path, which starts with `.`, `/` or `~`) is bind-mounted, as in Docker Compose. A
  relative path starts at the project directory. `egzo project up` creates a missing directory; egzo never changes or removes one that
  exists. Agents can read everything in it, and change it unless they list it with `:ro`
  ([directories of the host](workspaces.md#directories-of-the-host), [security](security.md#directories-of-the-host)).
- A **git** workspace holds a base clone made by `egzo project up` and a worktree per instance, made by `egzo agent spawn`
  on its own branch `egzo/<instance>`. It cannot be `:ro`. `egzo agent rm` keeps the instance's worktree (`--worktrees`
  deletes it); what it committed stays on its branch in the base either way.
- `layout: clone` (`git: {url: ..., layout: clone}`) gives each instance a full clone of its own instead, inside its home
  ([clone mode](workspaces.md#clone-mode)).
- Git sources are HTTPS only, cloned through the proxy with the profile's credentials.
- egzo keeps nothing of its own in the project directory.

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
    provider: anthropic           # its account at a model provider, one of providers: (providers.md)
    model: claude-sonnet-5-5      # the model's id at that provider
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
what each defaults to, and the settings an unattended agent needs: [harnesses](harnesses.md#settings).

### Spawns

`spawns:` lists the templates whose agents an agent of this template may start: names under `agents:`, or `self` for another instance of
its own template. Without it, a template's agents cannot spawn. The new agent gets its own template's access, never its parent's. It needs
a project linked to a [hub](hub.md), and the number of agents is not limited. A change of `spawns:` makes no agent stale. The tools, and
who owns a spawned agent: [agents that spawn agents](messaging.md#agents-that-spawn-agents).

### Capabilities

`drop_capabilities:` is true by default: egzo starts the agent's container with every Linux capability dropped and with
`no-new-privileges`. `false` starts it with neither: the container has the engine's default capabilities, and a setuid program of
its image such as `sudo` can make the agent, which starts as your uid, root in its container: on a rootful engine without a sandboxed
runtime, that is root on the host. It is for [Docker inside an agent](images.md#docker-inside-an-agent), under sysbox or Kata.

`cap_add:` and `security_opt:` are Docker Compose's keys, for the agent's container only (egzo's own containers and helpers never get
them). `cap_add:` lists capabilities added to the container (`SYS_ADMIN`, `sys_admin` or `CAP_SYS_ADMIN`), on top of the engine's default
set. It needs `drop_capabilities: false` (egzo refuses it otherwise): by default the agent is not root and `no-new-privileges` keeps it
from becoming root, so added capabilities would never reach it. Of Compose's `security_opt:` values, egzo takes only three, and refuses
any other: `seccomp=unconfined` and `apparmor=unconfined` (no seccomp or AppArmor profile) and `systempaths=unconfined` (no masked or
read-only paths under `/proc` and `/sys`). A change of either makes the template's agents
[stale](managing-projects.md#editing-the-file).

**Both weaken the agent's isolation.** They are meant for a runtime that gives the agent a VM, such as Kata, where they stay in its
guest. Under runc, `SYS_ADMIN` with no seccomp or AppArmor profile is as good as root on the host. egzo does not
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

- A template or job template that names a runtime and sets `resources.cpus` must set `resources.memory` too: Kata's VM does not start
  with CPUs and no memory limit, and egzo cannot tell a runtime's kind, so it asks this of every named runtime.
- A change makes the template's agents [stale](managing-projects.md#editing-the-file): they keep the runtime they were spawned with, and
  the next spawn uses the new one.
- A name the engine does not have fails the spawn, and `egzo project check` warns about it. For a Kata runtime the check also looks at
  [the host's memory](kata.md#host-memory).
- On Podman, `egzo project check` and `egzo project up` refuse a template or a job template that names a runtime
  ([why](podman.md#a-templates-runtime)).
- `disk: SIZE` (`8GB`, `20GiB`) puts the instance's home, and the workspaces in it, on a disk of the VM
  ([Kata disks](kata.md#disks-disk)). It has no effect under another runtime.

The runtimes egzo is tested with, and how to install each: [gVisor](gvisor.md), [Kata](kata.md), [sysbox](sysbox.md).

### Ports

`ports:` declares every port the agent may serve, by name, as `PORT/PROTOCOL` with a protocol of `http`, `tcp` or `udp`. Nothing else can be opened,
and a declared port is closed until the agent calls `expose(name, where)` ([messaging](messaging.md#ports-an-agent-opens)). A template with no
`ports:` is told nothing about ports and gets no relay.

`http` can be opened for a [hub](hub.md) (a preview) or for the local machine; `tcp` and `udp` only for the local machine, so they need
`local_ports:`. `egzo project check` refuses a file with a port that could never open: an `http` port in a project with neither `hub:` nor
`local_ports:`, a `tcp` or `udp` port without `local_ports:`, more than 32 ports in a template, a name outside `[a-z][a-z0-9-]*` or over 32
characters, the same number twice (one `tcp` and one `udp` may share it), and more `tcp` and `udp` ports in a template than `max_exposed`.

## Jobs

`jobs:` is a map of job templates: the kinds of one-off privileged job an agent may ask to run. **Nothing runs because the file says so.**
An agent requests a job, a person approves that request in the [hub](hub.md), and one approval covers one run. An agent template lists the
job templates its agents may request with its own `jobs:`; without that key, an agent cannot request a job.

```yaml
jobs:
  prod-deploy:
    image: alpine:3
    egress: prod                  # the profile its container reaches the network under
    secrets:
      main/deploy-token: "token for the release API"

agents:
  coder:
    harness: claude-code
    jobs: [prod-deploy]           # what its agents may request
```

Every key, and what `project check` refuses: [jobs](jobs.md#the-project-file).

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
