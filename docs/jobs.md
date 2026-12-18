# Jobs

A **job** is a small bundle of files with one main command, run once in a throwaway container, that an agent asks a person to
approve. A job can be privileged: it can receive secret values the agent never sees, use stand-ins for services, and reach the
hosts of its egress profile. Nothing in the project file runs a job by itself. An agent requests one, a project admin or owner
approves that exact request in the [hub](hub.md), and one approval covers one run. A [hub](hub.md) is required; without one the
tool refuses, as it does for spawning agents.

## The project file

The file's `jobs:` section declares what a request may ask for ([project file](project-file.md#jobs)):

```yaml
jobs:
  prod-deploy:
    image: alpine:3
    timeout: 10m
    egress: prod
    runtime: kata
    resources: { cpus: 2, memory: 4g, pids: 4096 }
    secrets:
      main/deploy-token: "token for the release API"
    services:
      github: "push to the deploy repo"

agents:
  coder:
    harness: claude-code
    jobs: [prod-deploy]
```

- `jobs:` is a map of job templates. An agent template's `jobs:` lists the job templates its agents may request; without that
  key, an agent cannot request a job.
- A job template's container is described with the same keys as an agent template's, checked by the same rules: `image:` or
  `build:`, `runtime:`, `egress:` and `resources:` ([the container of a template](project-file.md#the-container-of-a-template)).
  The capability settings, `drop_capabilities`, `cap_add` and `security_opt`, are an agent's alone: a job template cannot
  take them, and the file is refused if it names one.
- `image:` or `build:` is required. `image:` is any image. `egzo project up` makes sure it is on the engine (pulling it if missing, as it does for
  agent images), pins it to its repository digest (`repository@sha256:…`) and publishes the template with that digest. A
  template that already names a digest is published as written, once the image is on the engine. An image that cannot be
  pulled, or that the engine has no repository digest for (an image loaded from an archive, for example), fails `up`
  naming the job template. A locally built image is pinned to its local digest (on Podman, `localhost/…@sha256:…`) and
  must stay on the engine: it cannot be pulled back from a registry if it is removed or pruned. To move a job to a new image,
  pull the new tag and re-run `egzo project up`. `project check` does not pull anything.
- `build:` is an image `egzo project up` builds from a Dockerfile, exactly as for an agent template
  ([let egzo build it](images.md#let-egzo-build-it)): the same keys and defaults, the same build through the engine's API, the same tag by
  content (in a repository of its own, `localhost/egzo-build/<project>-job-<name>`), and the same removal of the project's older
  builds. A job's build gets no harness image arguments: a job has no harness. `up` then pins the job template to the built
  image's own digest, its image ID (`localhost/egzo-build/<project>-job-<name>@sha256:…`), since a local build has no repository
  digest, and publishes the template with it. The approval binds that digest, and the link checks the image is on the engine
  before a run. **A built job image must stay on the engine:** it is in no registry, so if it is removed or pruned the job
  cannot run, and the link says to run `egzo project up` again, which builds it anew under a new digest that needs a new
  approval. A changed build context gives a new tag and digest at the next `up`, and `up` removes the old image: a request
  approved for the old digest then cannot run.
- `timeout:` is a positive duration such as `30s` or `10m`; it is `10m` when left out.
- `egress:` is the profile the job's container reaches the network under; it is `default` when left out.
- `resources:` takes `cpus`, `memory` and `pids` as an agent template does. A template without `pids:` gets the same default
  process limit as an agent, 4096.
- `runtime:` is the OCI runtime the job runs under, in a template's short and long forms; without it, the engine's default.
  `disk:` is refused: a job has no volumes. `project check` applies the same runtime rules as for templates, and refuses a
  runtime on Podman.
- `secrets:` and `services:` are the allowlists, each a map of name to the description an agent reads before writing a job.
- The settings that give an agent extra privileges are refused: `drop_capabilities`, `cap_add`, `security_opt`,
  `workspaces`, `ports` and a `browser`. They are not part of the container settings agents and jobs share, so no job template
  can carry them.

This page is the request, the approval, what reaches the job, and what an approver should check.

## A request: `run_job`

An agent whose template lists job templates under `jobs:` gets three tools: `run_job`, `cancel_job` and `jobs`. `agents`
shows the job templates it may request under `job_templates`, with each template's image pinned to its digest
(`repository@sha256:…`), timeout, resource limits, the secrets and services it allows (each with its description), and its
egress profile.

The job template's `egress` describes the profile a job runs under in the same shape `access` gives an agent for its own
profile: `profile`, `allow` (the hosts it allows), `other_hosts` (every other host is refused by the proxy), `services` and
`ssh` (the profile's ssh servers by name). Each service lists its `hosts`, its kind of `credential` and how a job uses it,
and `requestable` marks whether the job template's `services:` allowlist lets a request name it:

- a requestable service shows its `variable` (the stand-in's environment variable), `fields`/`headers` where the proxy swaps it,
  and its `description` from the template's `services:` list. A job gets a stand-in only for a service its request names and a
  person approves: one made for that job alone, swapped for the service's credential by the proxy on the job's requests to
  those hosts;
- another service of the profile is still listed with its hosts, but is not requestable: `credential` is `none` and `how` says
  its hosts are reachable, with no credential for the job. Naming it in a request is refused.

Like `access`, the job's egress profile names no secret value and no vault. When `up` changes a job template or its profile,
the next `agents` call shows the change for a running agent, with no restart. The hub's approval view lists the same allowed
hosts and service hosts, from the same profile description, so the agent and the approver cannot disagree.

`run_job` takes:

- `template`: one of the job templates the agent's own template lists;
- `files`: the bundle, a map of relative path to contents;
- `command`: the main command, as argv;
- `description`: **required**: describe what the job does and why it is needed, as UTF-8 text of at most 2 KB with no control
  characters except newlines. It is covered by the request hash, shown to the approver, listed by `jobs`, kept in the job's record
  and written to the hub's audit log;
- `secrets`: the secret references to fetch, from the template's `secrets:`;
- `services`: the service names to get a stand-in for, from the template's `services:`.

It checks the request before anyone is asked, and returns at once with a job id and state `pending`. The check fails closed if
the `jobs` feature is turned off, the hub lacks it, its features have not been reported yet, or the project has no link at all.
The job protocol carries the description and bundle on `job.request` and the clipped output on `job.done` and `job.killed`, so
the hub can keep the full audit record.

The check refuses:

- a template not listed by the agent's template;
- no files, a path that is absolute or leaves the bundle, contains a control character, or is not UTF-8; more than 16 files, a
  file over 16 KB, or a bundle over 32 KB;
- no main command, more than 32 arguments, an empty argument, an argument over 4 KB, or one with a NUL or a line break;
- a `command[0]` that is not a relative path to a file in the bundle. egzo runs `command[0]` directly and its shebang picks the
  interpreter (`#!/bin/sh`, `#!/usr/bin/env python3`). The other arguments are free-form and shown to the approver. `sh -c "…"`
  is refused because its first argument is not a bundle file, and an interpreter flag cannot smuggle a program from the image;
- a missing, blank, non-UTF-8 or over-2-KB `description`, or one with a control character other than a newline;
- a secret or service the job template does not allow, or more than 32 of either;
- a second pending request from the same agent. One pending request (or one approval being carried out) per agent is allowed;
  the refusal names the first job's id.

Only an agent template's own `jobs:` list is checked; changes to it take effect for the next request without making agents stale.

The request always carries the digest `up` pinned the job template's image to, and control computes the request hash at once from
it; the request reaches the hub without waiting on the link or the engine. The approval covers the reference
`repository@digest`, and the job runs exactly that digest; before starting the container, the link still makes sure that exact
digest is on the engine (pulling it again if it was pruned). What an approval covers is hashed as one value: the template,
`repository@digest`, egress profile, timeout, runtime, effective `resources`, command, every file's path and contents, the
sorted secret and service names, and the `description`. Each decision names that hash, the proxy binds the job's credential to it, and the job presents
it when it fetches its secrets: a replayed or edited request, or a fetch with another hash, is refused. Before the link starts
the container, it recomputes the hash from exactly what it is about to run and compares it with the hash the approval named and
the proxy bound the credential to, never with one the control sidecar hands it next to the files. On a mismatch nothing runs:
the job ends `done` with exit code `-1` and the reason, and its credential is revoked.

`cancel_job` withdraws a request that is still `pending`; a request being approved, approved, denied or run cannot be cancelled.
`jobs` lists the agent's requests newest first, with each one's state, template, image and digest, reference, request hash,
command, file names, `description`, resources, secrets, services, any `denied_reason` and the end reason of a killed or failed run.

A pending request waits until it is approved, denied or cancelled: it does not expire. It survives a restart of the project's
control sidecar.

## Approval in the hub

The hub's pending request appears as a card in the inbox of every **admin and owner** of the project, and under **Approvals**.
Users, viewers, operators without a role, and agents are never approvers. The card shows the description and opens an approval view
showing:

- the description the agent gave (which must match the code), the files of the bundle kept with the job record, readable after
  the run too, and the request hash the person saw;
- the main command, with `command[0]` marked as the bundle file that runs;
- the secret references and services, each with the description the job template gives it;
- the image as `repository@digest`, the runtime or the engine's default, the timeout, and the effective resource limits (`cpus`,
  `memory` and `pids`; a template without `pids` gets the agents' default of 4096);
- the egress profile with every host it reaches, including each service's hosts and each ssh server's host, described by the
  same function as the job template's `egress` in `agents`; the ssh servers also show their name and the `user@host` the proxy
  would log in as ([ssh to servers](sandboxing.md#ssh-to-servers));
- the requesting agent, its activity and status line, and its recent job requests.

Only admins and owners can **Approve**, **Deny** or **Kill**. Each decision is bound to the request hash the person saw and
recorded with who made it and when, in the job's record and the project's audit log. **Deny** carries an optional `denied_reason`;
it goes back to the agent as a message and nothing runs. **Kill** stops a job that is `running`, bound to the hash it was approved
with, and the agent is told who stopped it.

States are `pending`, `approving` (the link is minting the job's proxy credential), `approved`, `running`, `done`, `denied`,
`cancelled` and `killed`. While a decision is being carried out (`approving`), the agent cannot cancel and nobody else can
decide. A job that cannot be prepared (the image, network, container or proxy) ends `done` with exit code `-1` and the reason
in its message; it did not run. A job also ends `killed` at its template's `timeout:`, when a person kills it, or when the link
restarts mid-run.

## Secrets and services

A job template declares two allowlists, each a map of name to description an agent reads before writing the job: `secrets:`
maps secret references `<vault>/<name>` to descriptions, and `services:` maps service names to descriptions. The description is
what the agent is told; `agents` shows both.

The two reach a job differently. Choose **services** when the proxy can swap the credential in a request to the service's
hosts: an API token, an HTTP API key, a password the service accepts in a named header or field, such as `github`. The job gets
a stand-in in the variable the service's `placeholder:` names, made for that job alone. The proxy swaps it for the credential
only in requests to the service's hosts, fields and headers, under its `paths` if it has some, exactly as for an agent
([how](security.md#how-secret-injection-works)). The job never holds the credential, and an agent's own stand-in is not it. A
service must be declared with a secret credential in the job's `egress:` profile; an OAuth sign-in is refused, since a job has
no sign-in for the proxy to use.

A service a job template's `services:` list names is marked `requestable: true` in its `egress` view in `agents`; another
service of the same profile is reachable by the job under the profile's `allow` and service hosts, but gets no credential and
cannot be named in a request.

Choose a **secret** when the job itself needs the value and the proxy cannot swap it in: a database URL, or any credential a
client transforms or does not send in a header or field the service names. An ssh server's key is not a job secret: declare the
server in the job's `egress:` profile and the proxy keeps the key, as it does for an agent. These are real values. The job
can read them, print them, or send them to a host its egress profile allows. A job template's `secrets:` list is also the
secret's declaration, so a secret only jobs need has no other place to be declared; `project check` and `up` read every value,
and a missing one stops `up`. The project's `secret_key` cannot be listed.

A job can request both kinds in one job.

### ssh to servers

A job whose template's `egress:` profile declares `ssh:` servers can run `ssh <name> ...`, and `scp`, `sftp` and `rsync -e ssh`
to them, exactly as an agent of that profile can ([ssh to servers](sandboxing.md#ssh-to-servers)). The job's image needs
`openssh-client`. The key stays in the proxy and the server's host key is pinned; forwarding, X11 and agent forwarding are
refused, and every session is audited as the job (`job` and `job_template`, not an agent). Access ends when the job's credential
is revoked or expires, which closes live sessions too.

The helper writes the job's ssh identity (derived from its proxy token) and a config for the profile's servers under
`/run/egzo/ssh/.ssh` and gives the job that directory as `HOME`, only when the profile names ssh servers. The job has no home of
its own; `/run/egzo` is a tmpfs like the one holding the secrets.

### How a secret reaches a job

The CLI reads the values from their vaults at `egzo project up` and pushes them to the proxy, which keeps them in memory.
Neither the hub nor the link nor the control sidecar holds a value: they carry references, the approved request hash, and the
job's own proxy credential.

At approval the proxy mints a proxy identity for that job alone. The job's container gets it as its proxy credential in
`HTTPS_PROXY`. Before the main command runs, egzo's helper (hidden `egzo job run`) asks the proxy for the approved secrets, once:
a `POST /v1/job/secrets` with the job's credential and the approved request hash in `X-Egzo-Job-Request`. The proxy checks the
credential, the hash, and that every requested secret is still allowed by the loaded policy, and returns the values. A second
fetch is refused; a fetch with another hash is refused and does not use up the one fetch. The audit records the fetch with the
job id and the secret **references**, never values.

The helper writes each secret to a file at `$EGZO_JOB_SECRETS/<vault>/<name>`, with directories mode 0700 and files mode 0400
in the `/run/egzo` tmpfs (4 MB), then replaces itself with the main command. Secrets are files rather than environment variables
because keys are often multi-line, an environment reaches every child process of the command, and the engine shows a
container's environment to anyone who can inspect it, while a file in the container's tmpfs stays in the container. The
bundle is at `/job` and is the working directory. The image's own entrypoint never runs.

## The job's proxy identity

The job's proxy identity (a job id and a 256-bit random token) lives in the proxy's memory from approval to the end of the run.
It is bound to the job's ULID, its job template and the hash of the approved request, and is checked by the proxy itself against
the loaded policy: the job template, the egress profile, and every secret reference and service name must be in the template's
allowlist. A hub approval alone cannot get a secret or service outside the project file's allowlists.

The credential authorizes the job's egress under its template's `egress:` profile, and the proxy audits those requests as the
job (`job` and `job_template`, not an agent). Stand-ins and service credentials are only for the services the request was
approved for; another service of the same profile is not the job's. A policy reload re-checks a job's services against its
template.

It expires at the job template's `timeout:` plus a five-minute grace, as a backstop for a link that dies before revoking it. It
is revoked when the run ends, whether the command exits, the timeout fires, a person kills it, or the link restarts and
removes the job. Revocation is final: the id is spent and cannot be minted again. If the proxy restarts between approval and the
run, the link re-mints the credential under the same approved hash, and the run is still checked against it; a spent id is
refused.

## The job container

A job's container is made by the same code as an agent's: one builder makes the part every template's container has from its
container settings (image, runtime, limits, network, user, CA and proxy settings), and each kind adds only its own. A job adds
egzo's helper as its entrypoint, its bundle, the secrets' tmpfs, its own user and its stand-ins, and nothing extra:

- It gets the project CA read-only, `/etc/hosts` naming `control` and `proxy`, its own network with the proxy and control
  attached, the tmpfs `/tmp` and `/var/tmp`, and a tmpfs `/run/egzo` for the secrets and, when the profile names ssh servers,
  the ssh config and identity (`HOME=/run/egzo/ssh`).
- It runs as a non-zero user on every engine: the agents' user on a rootful engine, and the fixed `65532:65532` on a rootless
  one (where agents run as container root, but a job has no host-mounted writable path and must not own its bundle).
- Every capability is dropped, `no-new-privileges` is set, an init reaps, and there is no harness, home, workspace, port or
  browser. The bundle and egzo's helper are copied into the container root-owned and read-only (`0555`), so the job cannot
  change them.
- Its egress goes only through egzo's proxy under the template's profile, and is audited.
- It runs under the project's `runtime:` setting for that job template (`jobs.<name>.runtime`), or the engine's default.
  `runtime:` takes a template's short and long forms ([runtime](project-file.md#runtime)); a `disk:` is refused because a job
  has no volumes. `project check` applies the same rules as for templates: a named runtime with `resources.cpus` needs
  `resources.memory` (Kata's rule), a runtime the engine lacks warns, and on Podman a runtime is refused by `check` and `up`.
  The `/dev/shm` check includes job templates.
- It runs with exactly the approved effective resource limits: `cpus` as a CPU limit, `memory` including swap counted once, and
  `pids` (4096 when the template sets none). There is no run-time default beyond that.
- The template's `timeout:` is enforced by the link; at its end the container is killed with `SIGKILL`. A person can kill it
  sooner from the hub.

The settings that give an agent extra privileges are refused under a job template: `drop_capabilities: false`, `cap_add`,
`security_opt`, `workspaces`, `ports` and a `browser`. A job always drops every capability, mounts only its bundle read-only,
serves no port and runs no browser, so approving a job cannot also mean Docker inside it, a workspace, a published port or a
browser.

Every end cleans up: the proxy credential is revoked, the container and its network are removed, the bundle is dropped from
the control sidecar's records (the file names stay; the hub keeps its verified copy for the audit record), the hub gets the end
event, and the agent gets its message. `egzo project up` removes leftover job containers and networks; `down` removes them with
everything else.

## Output

The agent gets the exit code, stdout and stderr back as a message. The link keeps the first 8 KB of each stream; the control
sidecar clips both to fit a 16 KB message and adds a note when either was cut.

The hub also keeps the output for the job's audit record: the link sends the clipped output (the first 8 KB of each stream, in
engine order) with the `job.done` or `job.killed` event, the hub checks it against `output_hash` (the `sha256` of all output
streamed, both streams in the order the engine sent them) when neither stream was clipped, records `output_clipped` when one
was, and stores the full hash either way. Project admins and owners see the output on the job's page; no other role can read it,
and it is never in a push notification, inbox preview or event feed other roles read.

**Output is kept as is, in the hub's database too.** egzo does not filter, redact or scan it: a job can print a secret to stdout
or stderr, and that text reaches the agent in its message, the hub's message record, and the hub's job record. Treat a job's
output as sensitive as any secret it was given. The audit hash shows what the job wrote was not changed in transit; it does not
keep a secret out, and nothing removes a secret a job printed from the hub's database.

## What an approver should check

An approval is a decision that code written by an agent may run once with the access you approve. Before you approve:

- **The files.** Read every file of the bundle, not just the main one. A job is meant to be reviewable by a person; if it
  hides a script, fetch or command inside another file or argument, deny it.
- **The main command and its arguments.** `command[0]` is a bundle file run directly, with its shebang choosing the
  interpreter. Check the interpreter and every argument.
- **The description.** Check the agent's description matches what the bundle and command actually do, and that this is work the
  job is needed for. The description is covered by the request hash and kept in the job's audit record.
- **The image.** The view shows `repository@digest`: the digest was pinned when `egzo project up` last ran, the hash covers
  this digest, and the job runs exactly this digest. Check it is the repository and image you expect. A tag changed since
  `up` does not change the pinned digest until `up` runs again. An image under `localhost/egzo-build/` was built by `up` from
  the job template's `build:` in the project's files: no registry holds it, so check the build context in the project.
- **The secrets and services.** Check the agent asks only for what the job needs. Services give stand-ins the job cannot read;
  `secrets` give the job the real values as files, which it can print or send where its egress profile allows. Remember that
  the job's output comes back as is.
- **The egress profile, its hosts and ssh servers.** Check every host the job can reach, including each service's hosts, and
  every ssh server it may log in to (name and `user@host`). The same profile description is shown to the requesting agent under
  `job_templates.<name>.egress` in `agents`. The profile is the limit on where the job can send what it has, and the ssh
  servers are accounts it can run commands as.
- **The runtime, timeout and resource limits.** Check how long the job may run and what it may use.

If anything is not what you expect, **Deny** with the reason: the agent gets the reason, and nothing runs.
