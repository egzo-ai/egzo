# egzo specs

The executable specification of egzo. These are black-box tests that drive the real `egzo`
binary. Running the suite tells you what is done and what is not, so no
other document has to be trusted for that.

## Running

```console
$ python3 -m venv specs/.venv          # on Debian/Ubuntu without python3-venv, see below
$ specs/.venv/bin/pip install -r specs/requirements.txt
$ EGZO_BIN=/path/to/egzo specs/.venv/bin/pytest specs --engine docker
```

`EGZO_BIN` defaults to `egzo` on `PATH`. A run tests egzo on **one reference platform**. A platform says what
the host is like; it does not ask egzo for anything:

| platform | the host is | socket |
|---|---|---|
| `docker` | a rootful Docker host | `/var/run/docker.sock` |
| `docker-gvisor` | the same, with `runsc` (gVisor) as the engine's default runtime | `/var/run/docker.sock` |
| `docker-sysbox` | the same, with `sysbox-runc` (sysbox) as the engine's default runtime | `/var/run/docker.sock` |
| `docker-kata` | the same, with Kata registered as a runtime named `kata`, besides the default | `/var/run/docker.sock` |
| `podman` | a rootful Podman host | `/run/podman/podman.sock` (this user needs access to it) |
| `podman-rootless` | a rootless Podman host | `$XDG_RUNTIME_DIR/podman/podman.sock` |

egzo's own containers, and agents whose template names no runtime, run under the engine's default one, so gVisor and sysbox are
properties of the host, which `docker-gvisor` and `docker-sysbox` make true. The specs of a template's `runtime:` name a runtime
every engine of its kind has (`io.containerd.runc.v2` on Docker), so they need no other. A `podman-gvisor` or `podman-sysbox` platform would be Podman with that
runtime as its default in `containers.conf`; there is none yet (sysbox needs rootful Docker and systemd on the host).

A platform describes the host and tells the specs nothing, with one exception: `docker-kata` tells them the name of its Kata
runtime, as Kata is not the engine's default and egzo cannot tell a runtime's kind from the engine. Every agent template the specs
write (`Project.write` in `conftest.py`) gets `runtime: kata` unless it names a runtime, so the whole suite runs its agents under
Kata there, and the Kata specs (`agent/test_agent_disk.py`, `agent/test_agent_docker_kata.py`) name it in theirs. On every other
platform those are strict xfails ("this platform has no Kata runtime"). A machine with a runtime named `kata` is `docker-kata` when
chosen automatically; run it as `docker` and its agents run under runc, and the Kata specs pass where they are said to fail, which is
reported. What Kata cannot do is [docs/kata.md](../docs/kata.md#what-differs).

Name the platform with `--engine NAME` (or `EGZO_ENGINE`), as CI does, one machine per platform. With none
named, `select_platform.py` picks the first one this machine can be, in the order `docker-gvisor`, `docker-sysbox`, `docker-kata`,
`podman-rootless`, `docker`, `podman`, and the run prints what it found, what it chose and how to override
(`python specs/select_platform.py` prints just that). A platform that is named but missing fails the engine
specs with what to set up.

A spec that needs a feature a platform lacks is marked to fail there (strict xfail), so it shows as unsupported on
that platform: on `docker-kata`, a pids limit inside the agent and file watching across agents; on `docker-gvisor`, end of input
typed at the start of a line, a pids limit inside the agent, file watching across agents and the
space a sparse disk image takes. One spec checks, from inside an
agent, that it runs under gVisor exactly when the platform says so, and that its ids are mapped when the platform is sysbox or a rootless engine. Nothing is probed or skipped: egzo is
asked, and the outcome is the result. CI runs them on every platform: see [In CI](#in-ci).

### The host's address the specs use

A spec that starts a server on this machine for containers to reach (the fake hub in `hubkit.py`, the spec sshd in `sshd.py`) uses
this machine's address on its default route. Where this machine has no default route (an egzo sandbox), it uses the gateway of the
engine's default bridge network instead (`docker network inspect bridge`, or `podman network inspect podman` on rootful Podman; a
rootless Podman keeps its `host.containers.internal` name). Set `EGZO_SPECS_HOST` to use another address as it is, for example when
the engine does not report the address containers reach this machine at.

The proxy variables of the environment the specs are run from (an egzo sandbox sets `HTTP_PROXY` and `HTTPS_PROXY` for the agent)
are cleared for the egzo binary: they are the agent's egress proxy, not the project's, and must not carry the CLI's local requests
or the link's dials. The engine's own proxy configuration still applies to pulls and builds.

### Pinned harness prompts

`harness/test_harness_happy_path.py` pins the whole system prompt each harness gives its model, in
`harness/prompts/<harness>.txt`. A harness version that words it differently, or a change to what egzo tells agents, fails
there with a diff until it is pinned again, by hand; a version bump (`ARG ..._VERSION`, opened by the bump workflow) that leaves
the prompt as it was passes. Nothing pins it automatically:

```console
$ EGZO_BIN=/path/to/egzo specs/.venv/bin/pytest specs/harness/test_harness_happy_path.py -k pinned --update-prompts
```

Read the diff before you commit it: a harness that words its prompt differently can stop working with egzo. The tools are not pinned: their schemas are too large to review. Only what
changes on every run (the project's name, the date, the host's kernel, the version, hashes, prompt id and prompt counts in Claude Code's billing header) is replaced by a fixed
`<...>`, by `normalized()` in that spec. Exactly what egzo tells an agent is not pinned there but written out in
`project/test_project_start.py`, which a change to that text starts with.

Without `python3-venv`: `python3 -m venv --without-pip specs/.venv`, then bootstrap pip with
`get-pip.py`.

## In CI

The specs run on GitHub Actions, one fresh VM per reference platform (`.github/workflows/specs.yml`, set up by `scripts/ci-engine.sh`):

| scenario | the host is | on a pull request | on `main` |
|---|---|---|---|
| `docker` | a typical rootful Docker host, no gVisor | smoke set | four shards, required |
| `docker-arm64` | the same, on arm64 | smoke set | required |
| `docker-gvisor` | Docker with `runsc` as the engine's default runtime | smoke set, four shards | four shards, required |
| `docker-sysbox` | Docker with `sysbox-runc` as the engine's default runtime | smoke set | smoke set, experimental |
| `docker-kata` | Docker with Kata registered as the runtime `kata`, given to every agent | smoke set, four shards | four shards, required |
| `podman-rootless` | a rootless Podman host, no gVisor | smoke set, four shards | four shards, experimental |

The smoke set is the specs marked `smoke` (`pytest -m smoke`): one or two per core area, about a minute on Docker. Every job a pull
request runs can fail its run ([#373](https://github.com/egzo-ai/egzo/issues/373)): `specs (<cell>, smoke)` and
`specs (<cell>, <shard>)`. A pull request that changes only docs or the website runs none of them.

Every cell is Ubuntu 26.04, so a green cell reads as "works on Ubuntu 26.04 for that platform" ([#139](https://github.com/egzo-ai/egzo/issues/139)
for other distributions). Still open: red specs for unbuilt features against a green pull request
([#135](https://github.com/egzo-ai/egzo/issues/135)).

The README shows one badge per cell (rootful Podman has no cell, and docker-sysbox no badge there) from the last run on `main`. GitHub's own badge is per
workflow, and an experimental cell that fails does not fail the run, so the `badges` job of specs.yml reads the conclusion of each
`specs (<cell>)` job, or of every `specs (<cell>, <shard>)` job of a sharded cell, from the API and writes a shields.io endpoint file
per cell to the `badges` branch (`scripts/ci-badges.sh`).

### Decided

- **GitHub Actions, hosted runners.** A matrix cell is a job, a job is a fresh VM, so a cell never shares a kernel, a daemon or
  a network pool with another: Docker and Podman are never on the same machine. `ubuntu-26.04` carries Docker and Podman
  already (the runner image README lists Docker 29.4.2 and Podman 5.7.0); gVisor, sysbox, Kata and the Podman API sockets are set up by
  `scripts/ci-engine.sh`. The hosted amd64 runners have KVM (`/dev/kvm`), which Kata needs: `docker-kata` installs Kata's static
  release (checked against the digest GitHub publishes), registers it with Docker beside runc with `default_memory` at 1 GB, and
  fails loudly on a runner without `/dev/kvm`.
- **When it runs** (`.github/workflows/specs.yml`):

  | Event | Platforms | Blocks? |
  |---|---|---|
  | `pull_request` | the smoke set on all but `podman`; every shard of `docker-gvisor`, `docker-kata` and `podman-rootless` | no: a red job fails the run, and whoever merges decides. None when only the hub (`hub/`) changed besides docs: no spec runs its code, and `hub-stack` still runs. Not run when only docs or the website changed (`paths-ignore`) |
  | a push to `main` | all, `docker-sysbox` only its smoke set; none when only docs or the website changed | no; a release tag requires every cell that is not experimental to have passed |
  | nightly, and by hand | the same | no; a red night is a finding |
  | a release tag | every cell that is not experimental | `release.yml` builds nothing unless the tagged commit is on `main` and its push run succeeded (or, when only docs or the website changed since, that of the last commit that has one: `scripts/specs-commit.sh`), which means every cell that is not experimental passed; it then calls `specs.yml` for its version, and pushes the images those cells passed on |

  No check is required to merge (`.github/rulesets/main.json`): a required check that a path filter skips stays pending and blocks
  the merge. Merge once the jobs pass. `main` is linear (rebase merges only, no merge queue), and a
  pull request need not be up to date with `main` to merge, as "Rebase and merge" rebases it then. The whole matrix runs on
  every push to `main` that changes more than docs or the website, after the merge, so what one platform rejects, or two pull requests that pass apart and break together,
  shows there. The nightly run catches what no push touched: a new runner image
  (an engine version), a new engine release, an online service the specs reach going away.
- **The platforms supported in 1.0 are required; the others are `experimental`**
  ([#136](https://github.com/egzo-ai/egzo/issues/136), decided 2026-12-22). Required on `main`: `docker`, `docker-arm64`,
  `docker-gvisor` and `docker-kata`, which lost the flag in `specs.yml` after a clean history: arm64 had no flake from 2026-12-14
  to 12-22, Kata none since 12-18, and gVisor none since 12-21 (watch items: [#450](https://github.com/egzo-ai/egzo/issues/450),
  [#509](https://github.com/egzo-ai/egzo/issues/509), [#545](https://github.com/egzo-ai/egzo/issues/545)). Experimental:
  `docker-sysbox` and `podman-rootless`, which run and show, and cannot fail the run. `docker-sysbox` has best-effort support and runs only
  the smoke set: its whole suite reached a job's 60 minutes, which cancels the run, and the release gate refuses a cancelled run. A cell that is not experimental holds every
  release (the release gate reads the run's conclusion, so nothing else changes). On a pull request no job is experimental: the
  smoke set everywhere and the security platforms' whole suite must pass. Rootful Podman (`podman`) is unsupported in 1.0 and has
  no cell ([docs/podman.md](../docs/podman.md)).
- **Serial.** Each cell runs the specs one at a time. Four `pytest-xdist` workers (`--dist loadfile`) were tried on the first
  runs: locally with Docker and gVisor they took 3 minutes instead of about 12, but 54 specs failed on `all predefined address
  pools have been fully subnetted` (every project and instance is a network and Docker's default pool holds about 30), and with
  the pool widened the timing-sensitive specs (a terminal's colours, the pty attach, the browser, the stand-in agents' timings)
  failed on three platforms. Serial passes on every Docker cell. Stable runs are preferred to fast ones, so xdist and the pool
  setting are gone; parallel runs stay out ("not for now", [#123](https://github.com/egzo-ai/egzo/issues/123)).
- **Four shards** ([#299](https://github.com/egzo-ai/egzo/issues/299)): `docker`, `docker-gvisor`, `docker-kata` and
  `podman-rootless` run their whole suite as four jobs on four fresh VMs, `specs (<cell>, <shard>)`, each running one shard's files
  serially (`pytest --shard <name>`; `SHARDS` in `conftest.py` maps paths to shards, and a file it does not name is in `rest`). Only
  the harness shards and the smoke set download the harness images. A cell's badge is failing when one of its shards failed
  (`scripts/ci-badges.sh`). Unsharded, docker-kata took about an hour.
- **The Podman cell.** Something the first runs found that is about the host, not egzo, and that `scripts/ci-engine.sh` sets up:
  the test registry on `localhost:5000` is declared insecure (Podman does not trust localhost for plain HTTP as Docker
  does). gVisor comes from its release archive (`gvisor.tar.bz2`), as the separate
  `runsc` files are gone; sysbox from its release package (`sysbox-ce_<version>.linux_<arch>.deb`), checked against the
  digest GitHub publishes, then made the default runtime in `daemon.json`. Podman 5.7 refuses the `uid=` option of a tmpfs mount, so egzo's sidecar tmpfs use `mode=1777`.
- **The images are built once per run, and the specs run on them.** The `images (amd64)` and `images (arm64)` jobs of
  `specs.yml` build every image of `docker-bake.hcl` on a runner of each architecture, with the registry cache (written by `main`
  and releases, read by pull requests), and the version set to the commit (a release's tag in a release). Both build on every
  pull request, so a broken Dockerfile shows there. The images are loaded into the runner's Docker and saved as zstd archives
  (`scripts/ci-images.sh save`; the runners' Docker uses the containerd image store, so these are OCI layouts with Docker's
  `manifest.json`, which Podman loads by name), one workflow artifact per group and architecture, kept for a day: `images-<arch>-egzo` (the
  sidecar image), `images-<arch>-hub` and `images-<arch>-harness` (the harness base, each harness image and its Docker variant,
  which share the base's layers). An arm64 pull request only builds, as no job of it uses arm64. Each cell downloads the egzo and
  harness archives of its architecture, takes the egzo binary under test out of the egzo image (`scripts/ci-images.sh cli`), so
  the CLI and the images are one build, loads the images into its engine (Docker, root's Podman or the runner user's), and sets
  `EGZO_SPEC_IMAGES` (below); `load` removes each archive once loaded and fails naming any image the engine does not then have. The `hub-stack` job runs `hub/e2e/stack.sh` on the hub and egzo images of the run the same way.
  The test images of the specs are still built by the specs, all from one base image (`Engine.base_image`: Alpine and every tool a
  spec uses inside a container, so a run pulls one image and installs packages once): the stand-in sidecar, agent, session (also
  the ssh agent image), forward and sshd images add only files.
- **A release ships what the specs passed.** `release.yml` calls `specs.yml` (`workflow_call`) with its tag as the version: the
  images jobs push each image by digest, with its provenance, from the same build they save for the specs (a second output of
  one `docker buildx bake`), and the cells that are not experimental run on them. Only when they pass are the binaries taken out
  of the egzo images of both architectures, the multi-architecture indexes made from the pushed digests and signed, and the
  images tagged. A version is another build than `main`'s commit (the version is in the binary), which is why it is tested again.
  `docker-arm64` holds the release on arm64. The archives live for a day: a job of a release re-run after that (`binaries`,
  `index`) fails at its download, and the whole workflow is re-run instead.
  The Claude Code canary (`claude-code-canary.yml`) and the pi canary (`pi-canary.yml`) still build their own images, with the release
  each judges.
- **Artifacts.** Each cell uploads the log of its run (the summary per area is its last lines) and a JUnit file. A failed spec's entry in the
  log has the state and last log lines of its projects' sidecars.

### Flake report

`scripts/flake-report` builds a per-spec flake report from the JUnit XML artifacts of the completed
`specs.yml` runs (`gh run list --workflow specs.yml -L 300` and the artifacts API). The first full
run downloads about 4,000 artifact zips and takes a while; the XML is cached outside the repository
(default `~/.cache/egzo-flake-report`, or `--cache DIR`), so reruns are quick. For each testcase it
records its cell, shard, branch (`main` or `PR`), head sha, run id/url, outcome, the first line of
the failure message and a normalized signature (timestamps, dates, UUIDs, ULIDs, hashes, ids, ports,
durations, project temp names and temp paths removed). One outcome is counted per (artifact, spec),
with failure winning over pass/skip in an artifact; skips and xfails count as neither pass nor fail.

Classification is per **(spec, cell)**: a spec is **flaky** on a cell when it both passes and fails
there, on the same head sha or across at least 5 main runs with a failure rate from 2% to under 80%;
a PR failure is flaky only with same-sha pass evidence on that cell. **Broken on that cell**
(platform-consistent) means it fails on at least 80% of at least 5 main runs on that cell.
**Consistent failure on a sha** means it fails in every occurrence on that sha (no pass on that
sha); that check comes before flaky, so a PR's real regression is not counted as a flake. Consistent
failures are listed separately as probably real, and specs whose failure says `blocked on …` are
marked intentionally red. Rootful `podman`, which has had no cell since #252, is excluded from
the flake ranking, broken section, consistent section and summaries unless `--include-experimental`
is given, so its old artifacts do not swamp the report. Every cell that runs today is ranked: the
experimental `docker-sysbox` and `podman-rootless` too, as their pull-request jobs can fail a run.

Known issues come from the issues labelled `flaky`, read read-only from GitHub with
`gh issue list --label flaky --state all`. Failures are matched by signature/mechanism: built-in
rules keyed by issue number (#450 Kata `ttrpc: closed`/vsock, #451 public internet, #452 conftest
`_list` JSONDecodeError, #453 project lock, #454 hub-stack, #467 curl 28 timeout to control), or a
line `flake-signature: <regex>` in the issue body. Otherwise the report says `no issue yet`. A
failure matching a closed `flaky` issue and occurring after its close is flagged as a regression of
that issue. New flake issues should be labelled `flaky`. The script only reads from GitHub and does
not change CI or any spec.

```console
$ scripts/flake-report                         # Markdown to stdout, cached in ~/.cache/egzo-flake-report
$ scripts/flake-report --cache /tmp/flake --top 30 --include-experimental
$ scripts/flake-report --format json           # structured report (title, summaries, specs, counts)
```

### What a cell must show

- The suite runs to the end with the platform's expected result. Specs that need a feature the platform lacks (none
  today) are strict xfail there, so a cell that **unexpectedly passes or fails is a finding**,
  not noise.
- The summary per area (one area per `test_<area>.py`) is kept as an artifact, so a regression on one platform shows as
  a change in a column.
- A sandboxed runtime is checked on a pair of platforms: an agent really runs under gVisor where it is the engine's default
  runtime, and does not where it is not (`test_agents_run_under_the_engines_default_runtime…`); the same spec says an agent
  is in a user namespace on a sysbox platform.
- Known host-level problems stay visible: they show up as a flaky cell and are not hidden by retries.

## Status model

| Outcome | Column | Meaning |
|---|---|---|
| pass | done | the behaviour exists and works |
| fail | broken | the spec fails: the feature is not built yet, or it is wrong |
| xfail (strict) | unsupported | this reference platform cannot do it (gVisor on a platform without gVisor) |
| skip | skipped | does not apply to this platform (for example a spec about Podman on Docker) |

**The failing specs are the todo list.** A spec for a feature that is not built fails; there is no marker
that turns it green, and no `xfail` or `skip` for "not implemented", "not decided" or "blocked" (a blocked
spec fails and says what it waits for). `xfail` is only for platforms, and is strict, so a pass on a
platform said to lack the feature is reported as broken too. The summary at the end of every run counts each
outcome per area (one area per `test_<area>.py`).

## Writing specs

- Write a spec before the feature and make its assertions the exact behaviour you want. It must fail for
  the right reason, not because it is half written. Leave it failing until the feature lands.
- A "valid input is accepted" spec only means something next to the rejection specs that pin the
  rules down. A binary that validates nothing passes it.
- Use `support.py` builders (`spec`, `agent`, `anthropic_profile`, ...) so a spec reads as the YAML
  it describes. Specs that need an engine take `live_project`, which cleans up everything it created.
- Specs assert behaviour at the CLI and engine boundary only, never implementation details.
- **Write the command as the shell would take it**: `project.sh("agent spawn coder issue-1 -m hi")`, or `project.ok(...)` when it
  must exit 0; values with spaces go after the string (`project.ok("message send coder", text)`). The line is checked against
  the CLI's own help, at run time and, for every literal, by a spec in `test_meta.py`, so a renamed command or flag fails the spec.
  `run` is for a line that is meant to be wrong.
- **Share what can be shared.** `shared_project` and `team` (in `conftest.py` and `agentapi.py`) bring one project up for a whole
  module, with a template `worker` and the instances `coder` and `reviewer`. A spec that counts something (open requests, a rate
  limit, the rows of `ps`) takes fresh agents with `pair`. A spec about `up`, `down`, stale instances or the lock keeps
  `live_project`. Prefer a scenario that follows one story, with an assertion at each step, over many specs that each set the
  same thing up; the engine specs of a module should cost about one `up`.

## Helpers for a spec that needs a running agent

`up` starts no agent: it makes the infrastructure and publishes the templates. The `live_project` fixture has
`up(document=None)`, `spawn(template, name=None, *flags)` (returns the instance name; `spawn("claude")` is
`claude-1`, container `<project>-claude-1`), `start(*templates)` (`up`, then one instance of each) and
`container(instance)`. The `engine` fixture has `instances(project)` and `instance(project, name)`.

## Fixtures

`fixtures/` holds the programs the specs run *inside* an agent: `fake-tui.sh` (a stand-in TUI), `tls_client.py` (sends one
ClientHello through the proxy, with or without Encrypted Client Hello, and says what answered; the spec agent image
carries `python3` for it) and `mcp_client.mjs` (starts the MCP server a harness is configured with and calls its tools,
for the browser specs).

### Servers the specs bring along

A spec must not depend on a site it does not control. `ssh_server` (`sshd.py`, image in `fixtures/sshd/`) is a real OpenSSH
server in a container of the engine under test, up for the whole run, with one unprivileged user (`ops`), key authentication only,
and keys made when it starts: `host`, `port`, `user`, `private_key`, `public_key`, `host_key`, `fingerprint` (`SHA256:...`), `sh(script)` to
look inside, and `keygen()` for a key pair it does not know. It is published on the host's address (on a rootless Podman, under
the name Podman gives the host), which a container of every platform can reach.

The public HTTPS sites the specs reach through the proxy are the specs' own too (`sitekit.py`, serving `fixtures/local_site.py`):
a container on the project's egress network under the names `example.com`, `www.example.com`, `example.org`, `httpbin.org` and
`httpbingo.org`, with a certificate of a test CA. The project trusts that CA upstream and lets those names be private addresses
(`proxy.upstream`, the setting an operator uses for an internal CA and internal hosts), so the proxy reaches the stand-in as it would the
real site. It serves a page under any path, a form, a redirect to another host, and httpbin's echo (`/headers`, `/get`, `/post`,
`/anything/...`). Call `sitekit.make_certificates(p.root)` before `up`, put `proxy=sitekit.upstream()` in the file, and start the site
with `sitekit.serving(engine, p)` after `up`; it must be gone before `project down`, which removes the egress network.
Where the proxy only tunnels (a plain `allow`), the agent checks the certificate itself: give curl the test CA (`Probe.trust_site`,
`Probe.tunnel` in `proxykit.py`). Chromium needs nothing: it sends Encrypted Client Hello, which the proxy terminates with the project CA.

## Output contract assumed by the specs

`egzo project check --resolved` prints the resolved configuration as YAML and exits non-zero with a message on stderr
when the file is invalid. The specs read these keys:

```yaml
name: <project>
workspaces:
  <name>: {} | { git: {url, branch} } | { volume: <name> | <absolute path> }   # a path is a directory of the host
agents:
  <agent>:
    workdir: /workspace/<name> | /workspace
    egress: <profile>
    workspaces:
      - { name, mount, mode: rw|ro }
    jobs: [<job>]                 # the job templates its agents may request
egress:
  <profile>: { allow: [...], services: { <name>: { hosts, inject?, secret?, placeholder?, inspect? } },
               ssh: { <name>: { host, port, user, key, host_key } } }
jobs:
  <job>:
    secrets: { <vault>/<name>: <description> }   # the list is the declaration; `up` reads the values
    services: { <name>: <description> }          # each declared, with a credential, in the job's egress profile
    image: <image>
    timeout: <duration>                          # 10m when left out
    egress: <profile>                            # default when left out
    runtime: { name }                            # only when the file names one
    resources: { cpus, memory, pids }            # only when the file names them
```

`agents:` entries are templates; there is no `depends_on`, no cross-agent workspace reference and no host path
(a directory of the host is declared under `workspaces:`).
Warnings (for example an agent whose profile cannot reach its harness's provider) go to stderr and
do not change the exit code. Changing this contract means changing these specs first.

## Areas

The specs are laid out by the command they are about, as the CLI is (`egzo project`, `egzo agent`, ...). A file's docstring says what
it covers and how the project it runs on is shared.

| File | Covers |
|---|---|
| `test_spec_fixtures.py` | the servers the specs bring along (the ssh server) do what the specs rely on |
| `test_meta.py` | the status model itself; every command line a spec writes is one egzo has; every command and flag of egzo is run by a spec |
| `test_schema.py` | validation of `egzo.yaml` (`egzo project check --resolved`), no users in files, no secrets in output, the `inject` section |
| `test_jobs.py` | the `jobs:` map of job templates and a template's `jobs:`: their secrets and services, image, timeout, egress, runtime, resources |
| `proxy/test_job_identity.py` | a job's proxy credential: minted for an approved request, its egress under the job template's profile, its one fetch of its secrets, per-job stand-ins, revoke |
| `test_egress_ssh.py` | ssh servers in a profile: fields, the pinned host key, the key reference, extends |
| `test_egress.py` | profiles, services (wildcards only without a secret), built-ins, extends, placeholders, by-host rules, reachability warnings |
| `test_secrets.py` | vault declarations and their strict options, the built-in `env` vault, `.env`, and `project check` secret lines (generic egzo behavior) |
| `test_workspaces.py` | the declaration of workspaces: volumes, no `path`, references, mounts, working directory |
| `test_project_name.py` | name resolution and the same-name-other-directory refusal |
| `test_project_check.py` | `egzo project check`, and `egzo msg` as the alias of `message` |
| `test_images.py` | harness image names, pulled from a registry (`EGZO_SPEC_REGISTRY`, default localhost:5000), `egzo version` |
| `project/test_project_up_down.py` | `project up` and `project down`, with and without `--volumes`, in one story |
| `project/test_project_operations.py` | `up --dry-run`, `rotate-ca`, `proxy log` and `rules`, the operator API under `/v1`, the project lock and `unlock` |
| `project/test_project_labels.py` | the `ai.egzo.*` label contract |
| `project/test_project_logs.py` | the engine's default logging; the control sidecar's JSON logs, status on standard output |
| `project/test_project_build.py` | `build:` on an agent: `up` builds through the engine's build endpoint, by content, `.dockerignore`, base images, staleness, `down` |
| `project/test_project_snapshot.py` | the resolved project kept on the control volume, read through `/v1` |
| `system/test_system_check.py` | `egzo system check`: engine, isolation, log driver, git |
| `agent/test_agent_spawn.py` | `agent spawn`: names, exit 17, published templates, `-m`, `--wait`, `--attach`, refusals |
| `agent/test_agent_lifecycle.py` | `ps`, `agent ls`, `agent rm` and its filters, `start`, `stop`, what a removed container leaves |
| `agent/test_agent_recreate.py` | `agent recreate`: a new container for the same instance on its data, and the old one back when it fails |
| `agent/test_agent_removed.py` | what an instance has and leaves (home, disk image, worktrees, branches): `agent ls --removed`, `agent rm` and `--keep-data`, `agent prune`, a spawn of the name with and without `--reuse` |
| `agent/test_agent_stale.py` | stale instances, what `up` recreates, what it refuses without `--force`, `down` and a name that was an instance |
| `agent/test_agent_docker.py` | Docker inside an agent with `drop_capabilities: false`, on the harness image with Docker (sysbox only; not in the smoke set, so no CI job passes it) |
| `agent/test_agent_containers.py` | the network, who an agent runs as, limits, whether it runs under gVisor or sysbox on those platforms, and the workspace volumes it mounts |
| `service/test_service_commands.py` | `logs`, `exec` (with and without a terminal), `start`, `stop`, `restart` on an instance or a sidecar |
| `message/test_message_cli.py` | `message send|ls|reply`, `--wait`, what a person sees in `ps` and `events` |
| `message/test_agent_api.py` | what an agent does to the control sidecar: the HTTP tools, MCP, state reports, and the limits |
| `message/test_message_announcements.py` | agent states, announcing queued messages, the human-quiet rule, acks, interrupt |
| `session/test_session_attach.py` | `agent attach` and the session fidelity matrix, against a stand-in TUI |
| `proxy/test_proxy_isolation.py` | how an agent reaches the proxy, private addresses, Encrypted Client Hello (no internet needed) |
| `proxy/test_proxy_egress.py` | profiles, the audit trail, `inspect` and wildcard services, bindings of instances |
| `proxy/test_proxy_secrets.py` | injection, placeholders, rotation, refused secrets |
| `harness/test_harness_integrations.py` | the Claude Code, OpenCode and pi images: harness defaults and settings:, first-run state, state reports, MCP, the real TUIs |
| `harness/test_harness_happy_path.py` | every harness through the real proxy and a scripted model: ping, browser redirect, pinned system prompt, workspace and home |
| `harness/test_harness_ahp.py` | AHP mode: the link's filter and main session, OpenCode, Claude Code and pi serving AHP |
| `harness/test_harness_claude_ahp.py` | Claude Code's AHP chat with a scripted model: streaming, approvals, questions, steering, cancel, subagents, title, restart |
| `harness/test_harness_pi_ahp.py` | pi's AHP chat with a scripted model: streaming, tool calls that run unasked, a codemode script's nested call, steering, cancel, another session opened in the TUI, restart |
| `browser/test_browser.py` | the Chromium and Playwright MCP server built into the harness images (Claude Code, OpenCode, pi), browsing through the proxy, a form login with a placeholder |
| `workspace/test_host_directories.py` | a directory of the host as a workspace (`volume: ./path`): made at `up`, shared both ways, never removed |
| `workspace/test_git_workspaces.py` | the base clone at `up`, a worktree per instance at spawn, fetch, `--reuse`, removal with the instance (clones from github.com) |

## Not covered

Vault backend behavior is not tested here: each backend's option validation, reads, error classification and
secret-key hints live in fast Go contract tests under `internal/vault`. Real backends run in the separate pytest
suite under `specs/vaults`, invoked by `make test-vaults` and `.github/workflows/vaults.yml`: it starts real `pass`
and a pinned local Vaultwarden with real `bw`, then runs the built `egzo project check` binary on a small project.
See `internal/vault/README.md` for local runs, prerequisites and fixture setup. The platform specs stay
implementation-agnostic and use the built-in `env` vault.

A model is never called: the harness specs stop at what egzo configures, what the TUI shows and what the
harness reports as states (prompt submitted, session idle), which needs no credential. The outside world the specs still
reach, on purpose: small public repositories on github.com for the git specs (a git server of the specs' own would be more test
code than the risk is worth), and Docker Hub for the base images and for the specs about pulling and pinning images. A run without
them fails, it does not skip ([#105](https://github.com/egzo-ai/egzo/issues/105), [#451](https://github.com/egzo-ai/egzo/issues/451)).
The harness specs build the real images from `harness/` (a few minutes the first time, cached by content), on a stand-in
sidecar image (the specs' base image and the egzo binary of the run).

### The released images instead: `EGZO_SPEC_IMAGES`

With `EGZO_SPEC_IMAGES` set, the specs build none of the images egzo releases and use the ones the engine already has:
`{}` in it is replaced by the image's name, `egzo` (the sidecar image, also `EGZO_IMAGE` of the projects), `egzo-harness-<harness>`
and `egzo-harness-<harness>-docker`. A spec fails, naming the image, when the engine lacks it. CI sets it to
`ghcr.io/egzo-ai/{}:<version>` after loading the images of its run; locally, after `VERSION=x docker buildx bake`:

```console
$ EGZO_BIN=/path/to/egzo EGZO_SPEC_IMAGES='ghcr.io/egzo-ai/{}:x' specs/.venv/bin/pytest specs/harness/test_harness_codex.py
```

`EGZO_SPEC_CLAUDE_CODE_VERSION` and `EGZO_SPEC_PI_VERSION` (the canaries': build that harness image with another release) cannot be
set with it.
