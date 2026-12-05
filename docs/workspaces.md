# Workspaces

A workspace is something the agents work in. It is declared once, at the top of the project file, and belongs to the
project: any number of agents may list it. There are two kinds. The short version is in
[the project file](project-file.md); for the egress side of cloning see [sandboxing](sandboxing.md).

```yaml
egress:
  default: { services: { github: env/GITHUB_TOKEN } }
workspaces:
  shop:                                  # a git repository
    git: { url: https://github.com/acme/shop.git, branch: main }
  docs: {}                               # a directory egzo keeps
agents:
  coder: { harness: claude-code, workspaces: [shop, "docs:ro"] }
```

An agent lists declared names only (`name` or `name:ro`); a path in an agent's list is an error that says to declare
it.

**A workspace lives in an engine volume, never on your machine.** egzo leaves nothing in the project directory except
what you wrote in it, and every command that works on agents (`spawn`, `rm`, `start`, `attach`, `send`) needs only the
engine: it works the same against a Docker or Podman on another machine, and from a tool that has no access to your
files, such as the hub. The price is that you cannot open an agent's files in your editor as they change: agents put
their work back with `git push`, [the hub's Files page](hub.md#files) shows and downloads what is in a workspace, and
anything else is the engine's job. egzo has no command of its own to manage the volumes; they are plain engine volumes,
and `docker volume`, `docker cp` and `docker run -v` (or Podman's same commands) work on them.

## The volumes

| volume | what it is | labels |
|---|---|---|
| `<project>_ws.<name>` | a directory workspace | `ai.egzo.project=<project>`, `ai.egzo.kind=workspace`, `ai.egzo.workspace=<name>` |
| `<project>_ws.<name>.base` | the base clone of a git workspace | the same |
| `<project>_ws.<name>.wt.<instance>` | the worktree of an instance in a git workspace | the same, and `ai.egzo.instance=<instance>` |
| `<project>_ws.<name>.clone.<instance>` | the clone of an instance in a git workspace in [clone mode](#clone-mode) | the same, and `ai.egzo.instance=<instance>` |

```console
$ docker volume ls --filter label=ai.egzo.project=myproj --filter label=ai.egzo.kind=workspace
DRIVER    VOLUME NAME
local     myproj_ws.docs
local     myproj_ws.shop.base
local     myproj_ws.shop.wt.coder-1
local     myproj_ws.shop.wt.coder-2
```

## Directory workspaces

No `git`: one volume, `<project>_ws.<name>`, mounted at `/workspace/<name>` in every agent that lists it, all of them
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

```console
$ docker run --rm -u 1000:1000 -v myproj_ws.docs:/w -v "$PWD/notes":/src:ro alpine cp -r /src/. /w/
# the contents of ./notes, into the root of the workspace (rootless: -u 0:0)
```

`docker cp` works on a remote engine too, through a container that is created and never started. Who owns what it
writes depends on the files and the engine (Docker 29 keeps the local owner), so hand the files to the agents' user
afterwards, with a container that runs as root of the engine, which may chown:

```console
$ docker create --name seed -v myproj_ws.docs:/w alpine
$ docker cp ./notes seed:/w/notes             # into the workspace
$ docker cp seed:/w/out ./results             # and out of it
$ docker rm seed
$ docker run --rm -v myproj_ws.docs:/w alpine chown -R 1000:1000 /w/notes    # rootless: 0:0
```

`podman cp` gives what it copies to the container's user, so with Podman create the container as the agents' user
(`podman create --user 1000:1000 ...`, or `--user 0:0` rootless) and nothing needs handing over.

[The hub's Files page](hub.md#files) shows a workspace and downloads its files, read only.

## Git workspaces

Two kinds of volume hold the repository, laid out for agents that work side by side:

```
myproj_ws.shop.base            the base clone, made by `egzo project up`, with no files checked out
myproj_ws.shop.wt.coder-1      the worktree of the instance coder-1, made by `egzo agent spawn`
myproj_ws.shop.wt.coder-2
```

Inside an agent they are mounted next to each other, so the links git keeps between a worktree and its base (relative
paths) resolve: it sees its own worktree at `/workspace/shop/coder-1` (its working directory when it lists only that
workspace) and the base at `/workspace/shop/.base`, never another agent's worktree, which is not mounted at all.

- **`egzo project up`** clones the base last, through the proxy, as the egress profile of the first template that lists the
  workspace. A clone that fails (the host is not allowed, the repository is private and no service has its token) is
  a warning, not an error: `up` finishes, and the next `agent spawn` tries again. A base that is already
  there is left as it is, with a warning when its url is not the one in the file.
  `egzo project check` warns, before that, about each template whose egress profile does not reach the remote's host (in `allow` or
  a service's hosts), and about a remote on a port other than 443, which the proxy never lets through.
- **`egzo agent spawn`** fetches the configured branch into the base through the proxy, as the new instance, and makes the
  worktree on a branch of its own, `egzo/<instance>`, starting at what was fetched. A fetch that fails only warns and
  the worktree starts from the base as it is; `--no-fetch` skips it. A base that is missing is cloned first.
- **Credentials.** Agents hold none. The `github` service injects the token for `github.com`, so `git push` works
  from inside the agent. Only HTTPS URLs are accepted. A repository on your disk is not a git source: copy it into a
  directory workspace with the engine (above).
- **Looking at an agent's files.** [The hub's Files page](hub.md#files) shows an instance's worktree; `docker cp` copies
  a path of it out, through a container that mounts `myproj_ws.shop.wt.coder-1`. What an agent should keep, it commits
  and pushes.
- **Removing** an instance (`egzo agent rm`, `egzo project down`) keeps its worktree volume, with what the agent left
  uncommitted in it: [the hub](hub.md#files) shows it, `docker cp` copies it out, and `egzo agent spawn --reuse`
  continues in it. `egzo agent rm --worktrees` deletes the worktrees with the instance, with no check, and
  `docker volume rm <project>_ws.<name>.wt.<instance>` deletes one later (the base clone still lists it in
  `git worktree list`, which harms nothing: `--reuse` replaces it). What the agent committed stays on its branch in the base clone,
  `egzo/<instance>`, either way. Tell agents to commit and push when they are done.
- **Spawning a name again** fails while its worktree volume or its branch is still there. `egzo agent spawn --reuse`
  continues with them (the branch is checked out again in a fresh worktree). A name egzo picks itself
  (`coder-2`) skips the names that left a worktree volume or a branch behind.
- A git workspace cannot be `:ro`; git needs to write. For read-only files, use a directory workspace.

### Clone mode

`layout` says how each instance gets the repository: `worktree`, the default and everything above, or `clone`:

```yaml
workspaces:
  shop:
    git: { url: https://github.com/acme/shop.git, branch: main, layout: clone }
```

In clone mode each instance has a full clone of its own, and nothing of one agent is mounted in another
([security](security.md#clone-mode)). It costs a full checkout per instance, in disk and in time at its start, where a worktree
shares one object store.

```
myproj_ws.shop.base             the base clone, made by `egzo project up`, mounted by the control sidecar alone
myproj_ws.shop.clone.coder-1    the clone of coder-1, at /workspace/shop in its container
myproj_ws.shop.clone.coder-2
```

- **`egzo project up`** clones the base as in worktree mode. The control sidecar mounts it and serves it over git's HTTP protocol at
  `http://control:7777/git/shop`, to the agents whose template lists the workspace, each with its own token. No agent mounts it.
- **`egzo agent spawn`** fetches into the base through the proxy, as the new instance (`--no-fetch` skips it), makes the branch
  `egzo/<instance>` there at what was fetched, and an empty clone volume. The agent clones that branch from control when it starts
  (`egzo agent run`, the entrypoint of every harness image), before its harness: it shows as `preparing` until then. A clone that
  is already there (a restart, `--reuse`) is left as it is. An image of your own needs git for it.
- **Handing work over.** The clone's `origin` is control, which takes a push of `egzo/<instance>` and nothing else: no other
  branch, no tag, no delete. An agent hands code over with `git push origin egzo/<instance>`, and another reads it with
  `git fetch origin egzo/<instance>`. Agents still push to the real remote through the proxy as in worktree mode
  (`git push https://github.com/...`), when their egress allows it.
- **Removing** an instance keeps its clone volume, with what the agent did not push; `--reuse` continues in it, and
  `egzo agent rm --worktrees` deletes it. What it pushed stays on its branch `egzo/<instance>` in the base, and a `--reuse`
  after the clone is gone clones that branch again. A name is taken while its clone volume or its branch is there, as in worktree
  mode.
- **Changing the layout** of a workspace takes `egzo project up`, and applies to the instances spawned after it. From worktree to
  clone, the base is handed to the control sidecar's user. Going back, the base stays that user's, which agents cannot write: after
  that `up`, delete the base (its worktree and clone volumes first, [below](#what-removes-what)) and run `egzo project up` again,
  which clones it for the agents.

## What an agent is told

Each agent is told its own workspaces when it starts, in its instructions: the path of each, whether it is a directory (the same
files for every agent that lists it, read-only with `:ro`) or a git worktree (its own, on the branch `egzo/<instance>`, started from the
configured branch), and how to hand code to another agent: commit it and send the branch and commit, which the other reads with
`git show` from the shared base, without a push. In clone mode it is told that the workspace is a full clone of its own, that
nothing it does there reaches another agent, and that it hands code over by pushing its branch to `origin` (egzo) and reads
another's by fetching that agent's branch, with nothing about a shared base. It is never told which other templates list a workspace, or anything else about them:
what agents need to know to work together (who can reach what, whom to ask) belongs in their [prompts](project-file.md). A `custom`
image gets the same description as JSON in `EGZO_WORKSPACE_INFO`: `name`, `kind`, `path`, `mode`, for a git workspace `branch` and
`from`, and in clone mode `layout: "clone"` and `origin`, the URL it clones from and pushes to.

## What removes what

| | directory volume | base clone | worktree or clone volume |
|---|---|---|---|
| `egzo agent rm` | kept | kept | kept |
| `egzo agent rm --worktrees` | kept | kept | removed |
| `egzo project down` | kept | kept | kept |
| `docker volume rm VOLUME` | removed | removed | removed |

`down` says which volumes it keeps, and the command that deletes each. `egzo project up` after a `down` finds them
again, so a clone is not made twice. The engine refuses to delete a volume a container still mounts: remove the
instance first (`egzo agent rm`). A volume the hub's Files page looked at in the last five minutes is mounted by its
file helper, `<volume>-files`, which only reads: `docker rm -f <volume>-files` and delete the volume.

Deleting a base clone deletes the branches `egzo/<instance>` it holds that were never pushed, and leaves its worktrees
pointing at a git directory that is gone: a new base does not know them, and `agent spawn --reuse` refuses one, with
the volume to delete. Delete a git workspace's worktree volumes first, then its base:

```console
$ docker volume ls -q --filter label=ai.egzo.project=myproj --filter label=ai.egzo.workspace=shop --filter label=ai.egzo.instance
myproj_ws.shop.wt.coder-1
myproj_ws.shop.wt.coder-2
$ docker volume rm myproj_ws.shop.wt.coder-1 myproj_ws.shop.wt.coder-2
$ docker volume rm myproj_ws.shop.base
```

## Moving an existing project

Workspaces used to be directories on your machine (`path:`, `./workspaces/<name>`). `path:` is gone, with an error that
says so. Copy what you need into the new volumes ([above](#directory-workspaces)); a git workspace is
cloned again by `egzo project up`, and the branches `egzo/<instance>` your old base held can be pushed from it
before you delete it. The `workspaces/` and `.egzo/` entries `egzo project init` added to `.gitignore` can go.
