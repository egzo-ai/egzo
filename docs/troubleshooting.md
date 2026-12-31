# Troubleshooting

Start with `egzo system check` ([installing](install.md)), then `egzo ps`, then `egzo proxy log`.

## `project up` or `agent spawn` refuses

| message or symptom | what to do |
|---|---|
| a secret is missing | `egzo project check`; with `pass`, check that `pass show NAME` works in your shell; with `vaultwarden`, check `bw get item` and that the cache is fresh (`bw sync`); with `env`, export the variable. Secrets are read before anything is created, so nothing is half-made. |
| `pass`: `pass` was not found on PATH | Install `pass` (and `gpg`/gpg-agent) or correct `PATH`. |
| `pass`: gpg-agent prompts, cannot decrypt, or `pass show NAME` fails | Unlock the store in your shell first; egzo preserves your environment and terminal and uses whatever `PASSWORD_STORE_DIR` and `GNUPGHOME` your shell sets. Check `pass show NAME` works there before running egzo. |
| `vaultwarden`: `bw` was not found on PATH | Install the official Bitwarden CLI, `bw` (tested with 2026.11.2). |
| `vaultwarden`: not logged in, locked, or session expired | Run `bw login` and unlock with `bw unlock`; put the returned session key in `BW_SESSION` in your shell or set `BITWARDENCLI_APPDATA_DIR` for a profile. egzo never logs in or prompts. |
| `vaultwarden`: item not found, or a newly changed secret is missing | The backend reads `bw`'s local cache and never syncs automatically: run `bw sync`, then check `bw get item ITEM` in your shell. |
| `vaultwarden`: item requires master password re-prompt | egzo refuses re-prompt items instead of prompting or bypassing the re-prompt; use another item/vault or backend. |
| `vaultwarden`: item is in the trash | Trashed items are refused as `missing`, even by UUID; restore the item in Bitwarden/Vaultwarden and run `bw sync`, or point the reference at another item. |
| `vaultwarden`: item name matches more than one item | Use the item's UUID instead of its name, or rename one item. |
| `vaultwarden`: custom field matches more than one field | Rename or remove duplicate custom fields so the field name is unique. |
| `vaultwarden`: cannot reach the Bitwarden server | Check the self-hosted/Vaultwarden URL and TLS trust in the user's `bw` configuration; the paired `bw` command in your shell should succeed. |
| `these agents would be interrupted, or not see some of their files any more` | `project up` or `agent recreate` would make the containers of the agents it names again. Stop the running ones, or use `--force`; with `up --no-recreate` they stay as they are. [What a recreate keeps](managing-projects.md#recreating-an-agent). |
| `project up` recreated an agent | its template changed, or egzo was upgraded and its harness image with it (an egress change does only when it changes what the container holds, such as a placeholder variable). Its data stays. `egzo project up --dry-run` says what `up` would recreate, and `--no-recreate` leaves agents as they are. |
| "has a placeholder but no fields or headers" | a placeholder is swapped only where its service says: add `fields: [password]` (the name of the form or JSON field the secret goes in) or `headers: [X-Api-Key]` to the service. [Placeholders](sandboxing.md#secrets-the-agent-has-to-type-placeholders). |
| 401 from a service host, with nothing denied in `egzo proxy log` | the client did not send the agent's stand-in, so the proxy added no credential ([how](security.md#how-secret-injection-works)). Give the client its key from the service's variable (`$GH_TOKEN`, `$ANTHROPIC_API_KEY`, `egzo agent access` lists them), in a header the service names. A container the agent starts needs the variable passed to it. A request with the stand-in shows the service in `substituted`. |
| the name is taken (exit 17) | `egzo agent rm NAME`, or pick another. A leftover network counts as an instance; `agent rm` clears it, with its data. |
| a project of that name exists from another directory | rename with `-p`, `EGZO_PROJECT_NAME` or `name:`, or `egzo project down --volumes` the other, which deletes its data. |
| image cannot be pulled | the error names the image and the `image:` override. Set `EGZO_HARNESS_PREFIX` if your images are in a mirror; with an egzo you built from source, run `make images` ([installing](install.md), [images](images.md)). |
| `runtime "NAME", which the engine does not have` | A template's `runtime:` names a runtime the engine does not list. `egzo system check` lists the engine's runtimes; register it with the engine, or fix the name ([runtime](project-file.md#runtime)). |
| `all predefined address pools have been fully subnetted` | every project and every agent instance is a network of its own, and Docker's default pools hold about 30 networks for the whole engine, other projects included. Remove networks you do not use (`docker network prune`), or give Docker more room: `"default-address-pools": [{"base": "10.10.0.0/16", "size": 24}]` in `/etc/docker/daemon.json`, then restart Docker. |
| `disk: had no effect` | the template's `runtime:` is not Kata (or its disks could not be made, as the message says): the agent works, and its home is an ordinary folder, with its workspaces in it. `disk:` is for Kata only ([disks](kata.md#disks-disk)). |
| `agent spawn --reuse` says a volume is a disk image and a container mounts it | a disk is mounted by one container at a time: remove the container it names, then spawn again. |
| after a restart of the host, a Kata agent's home is empty | the registrations of its disks went with `/run`: stop it, and start it with `egzo start NAME` or after `egzo project up`, which write them again. Its files are still in its image. |
| `agent spawn` says an earlier instance left data | its home, disk image, worktrees or branches are still there (`agent rm --keep-data`, `project down`; `egzo agent ls --removed` lists them all): `egzo agent spawn --reuse` continues with them, or `egzo agent rm NAME` deletes them. |
| `agent spawn --reuse` says a worktree volume is a worktree of a base clone that is gone | the base clone was deleted while the worktree stayed, and a new base does not know it: delete the worktree volume it names (`docker volume rm`) and spawn again. Delete worktree volumes before their base ([workspaces](workspaces.md#what-removes-what)). |
| "another egzo command is changing this project" | one command at a time changes a project (a lease in the engine). Wait; if that command was killed, the next command takes the lease over at once when it ran on this boot in the same pid namespace; otherwise `egzo project unlock` removes it, or it expires after 30 minutes. |
| my files are not on my machine | workspaces are engine volumes: [the hub's Files page](hub.md#files) shows and downloads them, and `docker cp` through a container that mounts the volume copies files in and out ([workspaces](workspaces.md#directory-workspaces)). |
| `egzo ps` says the control sidecar is `older than this egzo` | the project's sidecars are of the egzo that brought it up last; this one is newer, and the sidecar may lack what it uses (`lacks …`). `egzo project up` brings them to this egzo; `egzo system check` lists every project on the engine that needs it ([versions and features](reference/hub-link.md#versions-and-features)). |
| an agent says `image of egzo 1.0.0; this egzo is 1.1.0` in `egzo ps` | its image was built by another egzo (the label `ai.egzo.release`): it runs, and a new spawn of a newer image brings it level. |
| a git workspace has no base clone | `egzo project up` could not clone it (it printed why): allow the host and give the profile the `github` service, then `egzo project up` again. |

## The agent cannot reach something

```bash
egzo proxy log            # look for "decision":"deny" and its reason
egzo proxy rules          # what this agent may reach
```

See [sandboxing agents](sandboxing.md) for how to change a profile.

Common reasons: the host is not in `allow` or in a service; the port is not 443 (only HTTPS is allowed); the address is
private; the agent named a profile that does not exist. Claude Code also needs `platform.claude.com`. If the proxy
log is empty and the agent still fails, the tool may not honour `HTTPS_PROXY`.

A `503` from the proxy means it lost its policy after a restart: `egzo restart proxy` or `egzo project up` loads it again.

A TLS error on a host with a credential usually means the tool pins certificates or ignores the CA bundle egzo provides
(`SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, and similar). `egzo project rotate-ca` issues a new CA and restarts the agents.

## A browser page does not load

```bash
egzo proxy log                     # the host, and the decision with its reason (`--agent NAME` for one agent)
```

- `deny` with the code `not-in-profile`: the page pulls from a host the profile does not list. Add it, or
  use a wildcard (`allow: ["*.cdn.example.com"]`); [browsing](browser.md) says how much to open.
- the mode `intercept` followed by a `handshake` error with the code `tls-handshake`: the browser does not trust the project CA. The stock images
  import it into Chromium's store; an image of your own needs `certutil` (the `libnss3-tools` package) and the `egzo
  agent run` entrypoint. Chromium ignores `SSL_CERT_FILE`.
- A site that loads for curl but not for the browser, with the mode `intercept` in the log: it pins its certificate.
- The browser's connections, Chromium's own background requests included, are the agent's: the browser sends nothing
  without the agent's credentials, so it leaves no `challenge` decisions.
- `Page.goto: net::ERR_TUNNEL_CONNECTION_FAILED`: the proxy refused the host (see its `deny`).

## An agent is not doing what you sent

(How messages work: [messaging](messaging.md).)

```bash
egzo ps                   # ACTIVITY: is it working, idle or blocked?
egzo message ls             # is the message queued, announced, fetched or unconfirmed?
egzo agent attach NAME          # look at the real terminal
```

- `blocked`: the harness is waiting on its own UI, often a login. Attach and answer it.
- `queued` for a long time: the agent is not idle, or someone typed recently. Wait, or `send --interrupt`.
- `unconfirmed`: the line was typed three times and never fetched. The agent may have lost track; it can still find
  the message with `list_messages`.

## Logs and shells

```bash
egzo logs -f proxy        # or control, or an instance name
egzo exec NAME -- sh
egzo events               # the typed event stream
```

The control sidecar writes JSON lines. The agents' status goes to standard output, one `{"type":"status",...}` line when
something changes and one every 30 seconds; anything control has to complain about goes to standard error as
`{"time","level","msg",...}`. To see only the problems: `docker logs PROJECT-control-1 >/dev/null` (or `podman logs`). If `egzo logs` prints nothing for a container that should have said something, run
`egzo system check` and read its `logs` line.

## Container logs

egzo uses the engine's default log driver, and reads the logs back, so the default must be readable ([logging](install.md#logging)).
`egzo system check` fails on a driver it cannot read, warns when it cannot tell, and warns about a `json-file` with no size limit.
When the hub cannot follow the status log, it shows the project's agents as **running** with a banner that says why; the terminal,
start, stop and remove still work, only live activity and the "waiting" question are missing.

Known to work: Docker `json-file`, `local`, `journald`, and its remote drivers through the dual-logging cache while their endpoint is
healthy (tested with `syslog`); Podman `k8s-file` (which `json-file` is an alias for) and `journald`.

Known not to work:

- **Docker, `none`:** `docker logs` fails with `configured logging driver does not support reading`.
- **Podman, `none`, `passthrough`, `passthrough-tty`:** `podman logs` fails with `cannot read logs: this container is not logging output`.
- **Docker, a remote driver with the local cache turned off** (`cache-disabled: true`): `syslog`, `gelf`, `fluentd`, `awslogs`,
  `splunk`, `gcplogs`, `etwlogs`. Docker reads them only through its dual-logging cache, on by default since Docker 20.10; an engine
  older than 20.10 cannot read them at all.
- **Docker, a remote driver whose endpoint is down or refuses:** the cache can stop receiving lines (seen with `gelf` pointed at a
  closed UDP port).
- **`journald` when the journal is not readable by the engine's user.** Reported for rootless Podman: `initial journal cursor`
  errors, or `podman logs` printing nothing while `journalctl` shows the lines.

## Known problems

- **Rootful Podman** is unsupported: outbound connections fail at random ([Using Podman](podman.md)).
- **A pi agent reports idle while a command it started in the background still runs** ([#550](https://github.com/egzo-ai/egzo/issues/550)),
  and pi never asks before a tool call ([pi](harnesses.md#pi)).

Please report anything else with the output of `egzo system check` and `egzo version`.
