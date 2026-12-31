# Workspaces

A workspace is something the agents work in. It is declared once, at the top of the project file, and belongs to the
project: any number of agents may list it. There are four kinds. The short version is in
[the project file](project-file.md); for the egress side of cloning see [sandboxing](sandboxing.md).

```yaml
egress:
  default: { services: { github: env/GITHUB_TOKEN } }
workspaces:
  shop:                                  # a git repository
    git: { url: https://github.com/acme/shop.git, branch: main }
  docs: {}                               # a directory egzo keeps
  media:                                 # an existing engine volume
    volume: nas-media
  notes:                                 # a directory of the host
    volume: ./notes
agents:
  coder: { harness: claude-code, workspaces: [shop, "docs:ro", "media:ro", notes] }
```

An agent lists declared names only (`name` or `name:ro`); a path in an agent's list is an error that says to declare
it.

**A workspace lives in an engine volume, unless you give it a [directory of the host](#directories-of-the-host).** egzo leaves nothing
in the project directory except what you wrote in it and the directories you name there, and every command that works on agents (`spawn`, `rm`, `start`, `attach`, `send`) needs only the
engine: it works the same against a Docker or Podman on another machine, and from a tool that has no access to your
files, such as the hub. The price is that you cannot open the files of a volume in your editor as they change: agents put
their work back with `git push`, [the hub's Files page](hub.md#files) shows and downloads what is in a workspace, and
anything else is the engine's job. egzo has no command of its own to manage the volumes; they are plain engine volumes,
and `docker volume`, `docker cp` and `docker run -v` (or Podman's same commands) work on them.

## The volumes

| volume | what it is | labels |
|---|---|---|
| `<project>_ws.<name>` | a directory workspace | `ai.egzo.project=<project>`, `ai.egzo.kind=workspace`, `ai.egzo.workspace=<name>` |
| `<project>_ws.<name>.base` | the base clone of a git workspace | the same |
| `<project>_ws.<name>.wt.<instance>` | the worktree of an instance in a git workspace | the same, and `ai.egzo.instance=<instance>` |

A clone, in a workspace in [clone mode](#clone-mode), has no volume: it is a directory of the instance's own home, at
`/home/agent/workspace/<name>`. Under Kata with [`disk:`](kata.md#disks-disk) that home is a disk image, and from outside the volume is an
empty folder.

```bash
docker volume ls --filter label=ai.egzo.project=myproj --filter label=ai.egzo.kind=workspace
```

```text
DRIVER    VOLUME NAME
local     myproj_ws.docs
local     myproj_ws.shop.base
local     myproj_ws.shop.wt.coder-1
local     myproj_ws.shop.wt.coder-2
```

## Directory workspaces

No `git`: one volume, `<project>_ws.<name>`, mounted at `/home/agent/workspace/<name>` in every agent that lists it, all of them
seeing the same files (`:ro` makes it read-only for an agent). `egzo project up` creates it, empty and owned by the
user the agents run as. egzo never looks inside it and never deletes it on its own.

To fill one, run `egzo project up` first, so the volume exists with egzo's labels (egzo refuses a volume of that name it
did not make), then copy into it as the user the agents run as, so they can write what you put there. Agents hold no
capability, so a file root owns is read-only to them. egzo picks that user, whatever the image says:

| engine | agents run as |
|---|---|
| rootful Docker or Podman | the uid and gid of the user who runs egzo, `1000:1000` when that is root |
| rootless Docker or Podman | `0:0`, which is you on the host ([Podman](podman.md#who-owns-an-agents-files)) |

Write the uid out (`1000:1000` below, for a rootful engine and egzo run by uid 1000): `$(id -u)` is not it in a root shell, nor on a rootless engine, where a uid
other than 0 is a subordinate uid of yours that the agents cannot write as.

```bash
docker run --rm -u 1000:1000 -v myproj_ws.docs:/w -v "$PWD/notes":/src:ro alpine cp -r /src/. /w/
# the contents of ./notes, into the root of the workspace (rootless: -u 0:0)
```

`docker cp` works on a remote engine too, through a container that is created and never started. Who owns what it
writes depends on the files and the engine (Docker 29 keeps the local owner), so hand the files to the agents' user
afterwards, with a container that runs as root of the engine, which may chown:

```bash
docker create --name seed -v myproj_ws.docs:/w alpine
docker cp ./notes seed:/w/notes             # into the workspace
docker cp seed:/w/out ./results             # and out of it
docker rm seed
docker run --rm -v myproj_ws.docs:/w alpine chown -R 1000:1000 /w/notes    # rootless: 0:0
```

`podman cp` gives what it copies to the container's user, so with Podman create the container as the agents' user
(`podman create --user 1000:1000 ...`, or `--user 0:0` rootless) and nothing needs handing over.

[The hub's Files page](hub.md#files) shows a workspace and downloads its files, read only.

## Existing engine volumes

A workspace can name a volume that already exists in the engine, made with Docker or Podman, with any driver and options:

```bash
docker volume create -d local -o type=none -o o=bind -o device=/mnt/nas/media nas-media
```

```yaml
workspaces:
  media:
    volume: nas-media
agents:
  coder: { harness: claude-code, workspaces: [media] }
  reviewer: { harness: claude-code, workspaces: ["media:ro"] }
```

`volume:` is the engine's volume name: letters, digits, `_`, `.` and `-`, starting with a letter or digit (at least two
characters). A value that starts with `.`, `/` or `~` is a [path](#directories-of-the-host) instead. It cannot be combined with `git:`. Every agent that lists the workspace sees the
volume at `/home/agent/workspace/<name>`, and `:ro` makes it read-only for that agent.

egzo never creates, labels, chowns or removes an existing engine volume. `egzo project up` and `egzo agent spawn` refuse
a missing volume, naming the workspace and the volume, and a volume that carries any `ai.egzo.*` label, before they
create anything. The engine mounts it with no-copy, so nothing of the image is copied into an empty volume. `egzo project
down` and `egzo agent rm` leave the volume and its content alone. Several workspaces and projects may name the same
volume.

**File permissions.** egzo never changes what is in the volume or who owns it: the agent's user needs access to the
files. Agents run as the user in the table above, the invoking user on a rootful engine and container root (`0:0`, which
is you on the host) on a rootless one. A file owned by another uid, or a directory the agent's user cannot traverse or
write, is refused or read-only until you hand it to that user with a container that runs as root of the engine. A
bind-backed volume over your own files on a rootful engine needs no change: agents run as you. On Podman, the engine
still hands the root of a new empty volume to the container's user and matches the mount target's permissions on its
first mount, `nocopy` or not; a volume that already holds files is left as it is.

The [hub's Files page](hub.md#files) shows the volume read-only, like any shared directory workspace. There is no
`subpath`: the whole volume is mounted (create a volume on the subfolder instead), and `readonly:` is not a workspace
setting; `:ro` on an agent's reference does it.

```bash
docker run --rm -u 1000:1000 -v nas-media:/w alpine sh -c 'echo hello > /w/hello'   # rootless: -u 0:0
docker run --rm -v nas-media:/w alpine cat /w/hello
```

## Directories of the host

`volume:` also takes a path, as in Docker Compose. The directory is bind-mounted into every agent that lists the workspace: you and
the agents see each other's changes as they are made.

```yaml
workspaces:
  notes:
    volume: ./notes            # relative to the project directory
  media:
    volume: /mnt/nas/media     # absolute
  todo:
    volume: ~/todo             # in the home of the user who runs egzo
agents:
  coder: { harness: claude-code, workspaces: [notes, todo, "media:ro"] }
```

- **Path or name.** A value that starts with `.`, `/` or `~` is a path; anything else is the name of an engine volume. `notes` is a
  volume, `./notes` a directory. A bare `~` is null in YAML, so write `~/` for the home itself. A path that holds a `:` cannot be mounted.
- **The rest is as for any directory workspace:** it is at `/home/agent/workspace/<name>`, `:ro` on an agent's reference makes it
  read-only for that agent, and it cannot be combined with `git:`.
- **A missing directory is created.** `egzo project up` creates it as you (as the agents' user when root runs egzo). It refuses a path
  that is not a directory. If you delete the directory after `up`, or `up` may not create it (it says so), the engine creates it when
  an agent is spawned: on a rootful engine it then belongs to root, and agents cannot write in it until you `chown` it.
- **egzo never changes a directory that exists:** no chown and no label, and `egzo project down` and `egzo agent rm` leave it alone.
- **Permissions.** Agents run as you ([the table above](#directory-workspaces)), so they can read and write what you can, and what they
  write is yours. When root runs egzo, agents are `1000:1000`, and need access to the files.
- **A remote engine** (`DOCKER_HOST` is not a `unix://` socket) mounts the directory of *its* machine. The path is made absolute on
  yours, `./` and `~` included, and the engine looks up the result on its own. egzo checks and creates nothing there: a missing
  directory is made by the engine, as above.
- **SELinux** (Fedora, RHEL): egzo does not relabel the directory, as Compose does not without `:z`, so agents are denied access until
  you label it: `chcon -Rt container_file_t ./notes`. Do not do that to a system directory or your whole home.

[The hub's Files page](hub.md#files) shows the directory read-only, like any shared workspace: everyone who may open the project's files
there can read all of it. Read [what an agent can do with a directory of yours](security.md#directories-of-the-host) before you mount
one.

## Git workspaces

Two kinds of volume hold the repository, laid out for agents that work side by side:

```
myproj_ws.shop.base            the base clone, made by `egzo project up`, with no files checked out
myproj_ws.shop.wt.coder-1      the worktree of the instance coder-1, made by `egzo agent spawn`
myproj_ws.shop.wt.coder-2
```

Inside an agent they are mounted next to each other, so the links git keeps between a worktree and its base (relative
paths) resolve: it sees its own worktree at `/home/agent/workspace/shop/coder-1` (its working directory when it lists only that
workspace) and the base at `/home/agent/workspace/shop/.base`, never another agent's worktree, which is not mounted at all.

- **`egzo project up`** clones the base once the rest of the project is up, through the proxy, as the egress profile of the first template that lists the
  workspace. A clone that fails (the host is not allowed, the repository is private and no service has its token) is
  a warning, not an error: `up` finishes, and the next `agent spawn` tries again. A base that is already
  there is left as it is, with a warning when its url is not the one in the file.
  The clone and the fetch need the git host in the profile's `allow` or services, and a private repository needs a service with a
  `git_credential_helper`, such as the built-in `github`.
  `egzo project check` warns, before that, about each template whose egress profile does not reach the remote's host (in `allow` or
  a service's hosts), and about a remote on a port other than 443, which the proxy never lets through.
- **`egzo agent spawn`** fetches the configured branch into the base through the proxy, as the new instance, and makes the
  worktree on a branch of its own, `egzo/<instance>`, starting at what was fetched. A fetch that fails only warns and
  the worktree starts from the base as it is; `--no-fetch` skips it. A base that is missing is cloned first.
- **Credentials.** Agents hold none: `git push` works from inside the agent because the proxy swaps the token in, with the
  [`github` service](sandboxing.md#built-in-services). Only HTTPS URLs are accepted. A repository on your disk is not a git source:
  copy it into a directory workspace with the engine (above).
- **Looking at an agent's files.** [The hub's Files page](hub.md#files) shows an instance's worktree; `docker cp` copies
  a path of it out, through a container that mounts `myproj_ws.shop.wt.coder-1`. What an agent should keep, it commits
  and pushes.
- **Removing** an instance (`egzo agent rm`) deletes its worktrees and its branch `egzo/<instance>` in the base clone, with whatever it did
  not push: it prints each branch it deletes, its last commit and how many commits were not pushed. Tell agents to commit and push when
  they are done. `egzo agent rm --keep-data` leaves its home, worktrees and branches: [the hub](hub.md#files) shows the worktree,
  `docker cp` copies it out, `egzo agent spawn --reuse` continues in it, and `egzo agent rm` with the same name deletes it.
  `egzo project down` keeps them too; `--volumes` deletes them.
- **Spawning a name again** fails while an earlier instance's home, disk image, worktree or branch is still there, and lists them.
  `egzo agent spawn --reuse` continues with them (a branch without its worktree is checked out again in a fresh one). A name egzo picks
  itself (`coder-2`) skips the names that left anything behind.
- A git workspace cannot be `:ro`; git needs to write. For read-only files, use a directory workspace.
- **Worktrees are shared.** Every agent of the workspace has the base's `.git` read-write, so one can tamper with the others'
  history or plant a git setting or hook that runs in another agent's git, with its credentials. Worktree mode trades security for
  speed and disk: use clone mode (below) for security-sensitive work. The [known issues](security.md#known-issues-of-worktree-mode)
  are listed in security.

### Clone mode

`layout` says how each instance gets the repository: `worktree` (or left out: the two are the same), everything above, or `clone`:

```yaml
workspaces:
  shop:
    git: { url: https://github.com/acme/shop.git, branch: main, layout: clone }
```

In clone mode each instance has a full clone of its own, and nothing of one agent is mounted in another
([security](security.md#clone-mode)). It costs a full checkout per instance, in disk and in time when it starts, where worktrees
share one object store. egzo never takes an agent's work back: it does not read a clone, fetch from it or merge it into the base.

```
<project>_<instance>-home       the instance's home, and the clone at /home/agent/workspace/shop in it
```

There is no base clone and no clone volume. The clone lives in the instance's home, and lives and dies with it.

- **`egzo project up`** makes no base for a clone workspace, and checks that the remote can be read through the proxy under the
  workspace's egress profile (a warning, not a failure). **`egzo agent spawn`** does no git work and no network for one: there is
  nothing to fetch on the host.
- **The agent clones the remote itself.** `egzo agent run`, the entrypoint of every harness image, makes the clone with `git clone`
  from the workspace's URL, through the proxy as the instance, when its directory holds no valid repository (what a clone cut short
  left is cleared and it is made again). It checks out a new branch `egzo/<instance>` from the configured branch (or the remote's
  default), and sets `origin` to the remote's URL, so `git fetch` and `git push` go to the remote through the proxy. A valid clone
  (a restart) is left as it is. The agent shows as `preparing` until it is done. An image whose entrypoint is not `egzo agent run`
  gets an empty `/home/agent/workspace/<name>`.
- **Sharing work.** Agents share it themselves, with whatever you give them: usually a `git push` to the remote, through the proxy,
  with the `github` service, as for worktrees. Nothing of one agent's clone reaches another, or egzo.
- **Removing** an instance deletes the clone with its home: what the agent did not push is gone. With `--keep-data` the
  home stays, and `--reuse` continues in it.
- **Looking at an agent's files.** egzo does not read clones: [the hub's Files page](hub.md#files) says an instance's clone belongs to
  its agent and is not readable by egzo. `docker cp` sees nothing of a home either: it is a volume, and under Kata with `disk:` an
  empty folder.
- **Changing the layout** takes `egzo project up`, which recreates the agents of the workspace. Moving to clone mode puts their worktrees out of
  their sight, so `up` refuses without `--force`: let them commit and push first. A worktree stays on the engine until `egzo agent rm` deletes it,
  and going back to worktree mode shows it again. When you switch to clone mode for
  agents that do not trust each other, make a fresh base first: worktree-mode agents had the old one read-write
  ([security](security.md#clone-mode)). Delete its worktree volumes, then `docker volume rm <project>_ws.<name>.base`, then
  `egzo project up` clones it again.

## Commit identity

When a person spawns an agent from the hub whose template has a git workspace (worktree or clone), or can spawn one that has (through
`spawns:`, directly or by way of other templates), the spawn form gives it the commit identity of the person spawning it: the name and
email of their hub profile, pre-filled and editable for this agent. It is fixed at spawn and reaches git as `user.name` and `user.email` through `GIT_CONFIG_COUNT` / `GIT_CONFIG_KEY_n` /
`GIT_CONFIG_VALUE_n` in the agent's environment, beside git's credential helpers. The repository's `.git/config` is never changed.
The agent's instructions tell it to commit under that identity and not to change it, and its details on the hub show it read-only.

The form's checkbox **Inform agent it can add a Co-authored-by suffix to your commits** is checked by default: checked, the
instructions say the agent may add a `Co-authored-by:` trailer; unchecked, they say it must not. An agent that spawns another agent
gives it the parent's identity and choice exactly, including any override made when the parent was spawned. An agent with no git
workspace that can spawn one that has (a planner that spawns coders) only keeps the identity to pass it on: its own git and
instructions say nothing of it. An agent of any other template gets no commit identity. An agent spawned from the CLI without a hub
gets none either (run `git config` in its worktree if you need one), and there is no per-template or per-project identity setting: to change an agent's identity, spawn another.
The link needs the `git-identity` feature ([hub link](reference/hub-link.md#features)).

## What an agent is told

Each agent is told its own workspaces when it starts, in its instructions: the path of each, whether it is a directory (the same
files for every agent that lists it, read-only with `:ro`) or a git worktree (its own, on the branch `egzo/<instance>`, started from the
configured branch), and how to hand code to another agent: commit it and send the branch and commit, which the other reads with
`git show` from the shared base, without a push. In clone mode it is told instead that the workspace is a full clone of its own, at
`/home/agent/workspace/<name>` on the branch `egzo/<instance>`, that nothing it does there reaches another agent or egzo, and that to share work
it pushes to the remote (`origin`) if it was given a way to; nothing about a shared base. It is never told which other templates list a workspace, or anything else about them:
what agents need to know to work together (who can reach what, whom to ask) belongs in their [prompts](project-file.md). A `custom`
image gets the same description as JSON in `EGZO_WORKSPACE_INFO`: `name`, `kind`, `path`, `mode`, `host: true` for a directory of the host, for a git workspace `branch` and
`from`, and in clone mode only `layout: "clone"` and `origin`, the remote's URL.

Every agent is also told what its files are, in its instructions, generated from its own configuration:

- `/home/agent` is its disk: a volume that survives a restart of the sandbox and is deleted with the agent. A `custom` image with
  no workspaces has no egzo home volume, and is told so instead.
- `/tmp` and `/var/tmp` are memory, each up to half of `resources.memory` (when one is set), counted toward that limit and
  emptied on a restart. Without a limit, the kernel sizes them from the host's or the VM's memory. The agent is told the real
  size, read when it starts.
- The places where the agent can leave a file for a person are its writable directory workspaces and its own git worktrees. A
  read-only (`:ro`) workspace is not a place to leave a file, and a clone is never one. With `hub:` and the `files` feature on
  (not `features.off: [files]`) a person opens them from the hub's Files page; otherwise, a person at the machine that runs
  egzo opens them with the engine's tools. For a [directory of the host](#directories-of-the-host) it is told that people open it
  directly on that machine, not its path there. An agent with none is told that a person cannot open any file it writes, and that a
  workspace is added in the project's configuration, not by the agent. The list comes only from what the agent has, so it never
  names another workspace.

A `custom` image gets the same facts as JSON in `EGZO_FILES_INFO`: `home` (whether `/home/agent` is a volume) and `hub`
(whether the hub's Files page can open its files: the project names a hub and has not turned the `files` feature off). Naming
or removing `hub:` does not make instances of templates without ports stale; an instance spawned afterwards gets the new value.

## What removes what

Nothing here removes an [existing engine volume](#existing-engine-volumes) or a [directory of the host](#directories-of-the-host).

| | directory volume | base clone | worktree volume | an instance's home |
|---|---|---|---|---|
| `egzo agent rm` | kept | kept, without its branch | removed | removed, with its clone |
| `egzo agent rm --keep-data` | kept | kept | kept | kept |
| `egzo agent prune` | kept | kept, without the branches of removed instances | removed, of removed instances | removed, of removed instances |
| `egzo project down` | kept | kept | kept | kept |
| `egzo project down --volumes` | removed | removed | removed | removed, with its clone |
| `docker volume rm VOLUME` | removed | removed | removed | removed, with its clone |

`egzo agent ls --removed` lists what removed instances left, by name: worktrees, homes, and the branches `egzo/<instance>` with how many of
their commits are on no branch of the remote, as far as the base clone knows. `egzo agent rm NAME` deletes that of one name, and
`egzo agent prune` that of all of them, after asking. An agent that made a branch `egzo/<something>` of its own in the base clone left it
under that name.

`down` says which volumes it keeps. `egzo project up` after a `down` finds them
again, so a clone is not made twice. The engine refuses to delete a volume a container still mounts: remove the
instance first (`egzo agent rm`). A volume the hub's Files page looked at in the last five minutes is mounted by its
file helper, `<volume>-files`, which only reads: `docker rm -f <volume>-files` and delete the volume.

Deleting a base clone deletes the branches `egzo/<instance>` it holds that were never pushed, and leaves its worktrees
pointing at a git directory that is gone: a new base does not know them, and `agent spawn --reuse` refuses one, with
the volume to delete. Delete a git workspace's worktree volumes first, then its base:

```bash
docker volume ls -q --filter label=ai.egzo.project=myproj --filter label=ai.egzo.workspace=shop --filter label=ai.egzo.instance
```

```text
myproj_ws.shop.wt.coder-1
myproj_ws.shop.wt.coder-2
```

```bash
docker volume rm myproj_ws.shop.wt.coder-1 myproj_ws.shop.wt.coder-2
docker volume rm myproj_ws.shop.base
```
