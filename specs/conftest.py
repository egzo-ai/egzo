# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Fixtures for the egzo spec suite.

The suite drives the real `egzo` binary as a black box (set EGZO_BIN, or put it on PATH).

A run tests egzo on ONE reference platform (ENGINES below), chosen with `--engine NAME` or EGZO_ENGINE,
or, when neither is given, by select_platform.py from what this machine has (the report is printed in
the header of the run). A platform says what the host is like: a rootful Docker host, a Docker host that
has gVisor or sysbox as its default runtime, a Docker host with Kata registered as another runtime, rootful or rootless Podman.
It does not ask egzo for anything: an agent whose template names no runtime runs under the engine's default, so the platform is
what makes agents run under that runtime. The one exception is docker-kata, whose Kata is not the engine's default: it tells the specs
the name of its Kata runtime, which every agent template they write gets (`runtime: kata`) unless it names one (Project.write). A spec that needs a feature a platform
lacks is expected to fail there, and is marked so. Nothing is probed or skipped for it: egzo is asked, and fails or not.
"""

import contextlib
import copy
import hashlib
import shlex
import json
import os
import re
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
from dataclasses import dataclass, field
from pathlib import Path

import pytest
import yaml

import clitree
from support import SECRET_KEY_VALUE, SECRET_KEY_VARIABLE

pytest_plugins = ["pytester", "spec_status"]

# The real-backend vault suite under specs/vaults has its own pytest.ini and is run by `make test-vaults`, never as
# platform specs.
collect_ignore = ["vaults"]

LABEL_PREFIX = "ai.egzo."
# egzo runs against this machine and the engine, not the outside world: a proxy the specs' own environment names (an egzo sandbox
# has one for the agent) is not the project's egress proxy and must not carry the CLI's local requests or the link's dials.
AMBIENT_PROXIES = ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy")


def clean_env(environment):
    for name in AMBIENT_PROXIES:
        environment.pop(name, None)
    return environment


@dataclass
class Result:
    returncode: int
    stdout: str
    stderr: str

    def yaml(self):
        return yaml.safe_load(self.stdout)


class Egzo:
    """Runs the egzo binary."""

    def __init__(self, binary):
        self.binary = binary

    def run(self, *args, cwd=None, env=None, input=None, timeout=120):
        environment = clean_env(dict(os.environ))
        environment.pop("EGZO_PROJECT_NAME", None)
        environment["NO_COLOR"] = "1"
        environment.update(env or {})
        with subprocess.Popen(
            [self.binary, *map(str, args)],
            cwd=cwd,
            env=environment,
            stdin=subprocess.PIPE if input is not None else None,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            errors="replace",
        ) as process:
            try:
                stdout, stderr = process.communicate(input, timeout=timeout)
            except subprocess.TimeoutExpired:
                # What egzo printed says which step it got to, and SIGQUIT makes egzo print every goroutine's stack on stderr
                # before it unwinds and exits: where it is waiting. A retried communicate loses none of the output.
                process.send_signal(signal.SIGQUIT)
                try:
                    stdout, stderr = process.communicate(timeout=15)
                except subprocess.TimeoutExpired:
                    process.kill()
                    stdout, stderr = process.communicate()
                raise AssertionError(
                    f"egzo {' '.join(map(str, args))} did not finish in {timeout} s; it was sent SIGQUIT\n"
                    f"its stdout:\n{stdout}\nits stderr, with the stacks of its goroutines:\n{stderr}"
                ) from None
        return Result(process.returncode, stdout, stderr)


class Project:
    """A temporary project directory holding an egzo.yaml."""

    def __init__(self, root, egzo, env=None, runtime=""):
        self.root = root
        self.egzo = egzo
        self.env = {SECRET_KEY_VARIABLE: SECRET_KEY_VALUE, **(env or {})}
        # The runtime every agent template this project's files write gets when it names none: the platform's Kata on docker-kata
        # (Engine.kata), so that the whole suite runs its agents under it. Empty elsewhere.
        self.runtime = runtime
        self.root.mkdir(parents=True)

    @property
    def name(self):
        return self.root.name

    def mkdir(self, relative):
        path = self.root / relative
        path.mkdir(parents=True, exist_ok=True)
        return path

    def write(self, document, filename="egzo.yaml"):
        if self.runtime and isinstance(document, dict) and isinstance(document.get("agents"), dict):
            document = copy.deepcopy(document)
            for template in document["agents"].values():
                if isinstance(template, dict):
                    template.setdefault("runtime", self.runtime)
        text = document if isinstance(document, str) else yaml.safe_dump(document, sort_keys=False)
        path = self.root / filename
        path.write_text(text)
        return path

    def run(self, *args, env=None, **kwargs):
        return self.egzo.run(*args, cwd=self.root, env={**self.env, **(env or {})}, **kwargs)

    def sh(self, command, *arguments, **kwargs):
        """Run an egzo command line written as the shell would take it: `p.sh("agent spawn coder issue-1 -m hi")`.
        `arguments` are appended as they are (a text with spaces, a path). The line is checked against the CLI's own help
        first, so a spec that names a command or a flag egzo does not have fails as itself. Use `run` to try a bad line."""
        argv = [*shlex.split(command), *map(str, arguments)]
        wrong = clitree.problem(self.egzo.binary, argv)
        if wrong:
            pytest.fail(f"this spec runs a command egzo does not have: egzo {command}\n{wrong}", pytrace=False)
        return self.run(*argv, **kwargs)

    def pty(self, command, *arguments, dimensions=(24, 80), timeout=30, env=None):
        """Run an egzo command line on a terminal, for what needs one (`agent attach`, `exec` without `-T`): returns the pexpect child.
        The line is checked against the CLI's help like `sh`."""
        import pexpect

        argv = [*shlex.split(command), *map(str, arguments)]
        wrong = clitree.problem(self.egzo.binary, argv)
        if wrong:
            pytest.fail(f"this spec runs a command egzo does not have: egzo {command}\n{wrong}", pytrace=False)
        environment = {**clean_env(dict(os.environ)), **self.env, **(env or {})}
        environment.pop("EGZO_PROJECT_NAME", None)
        return pexpect.spawn(self.egzo.binary, argv, cwd=self.root, env=environment, dimensions=dimensions, encoding=None, timeout=timeout)

    def ok(self, command, *arguments, **kwargs):
        """`sh`, which must exit 0."""
        result = self.sh(command, *arguments, **kwargs)
        assert result.returncode == 0, f"egzo {command} {' '.join(map(str, arguments))}\n{result.stderr}"
        return result

    def ps(self, *args):
        """`egzo ps` as {name: row}: the sidecars and the instances, by the columns a person reads."""
        from support import table

        return {row["NAME"]: row for row in table(self.ok("ps", *args).stdout)}

    def ps_json(self):
        """`egzo ps --json` as {name: object}."""
        return {item["name"]: item for item in json.loads(self.ok("ps --json").stdout)}

    def instance_names(self):
        return sorted(item["name"] for item in json.loads(self.ok("agent ls --json").stdout))

    def retire(self):
        """Remove every instance with its data, in one command, so the next spec of a shared project finds it as it was left by `up`."""
        names = self.instance_names()
        if names:
            self.ok("agent rm --force", *names)

    def config(self, document, *args, **kwargs):
        """Write the file and run `egzo config`."""
        self.write(document)
        return self.run("project", "check", "--resolved", *args, **kwargs)

    def resolved(self, document, **kwargs):
        """The resolved configuration; the spec fails if the file is rejected."""
        result = self.config(document, **kwargs)
        assert result.returncode == 0, f"egzo project check rejected the file:\n{result.stderr}"
        return result.yaml()

    def container(self, instance):
        """The engine name of an instance's container: `<project>-<instance>`."""
        return f"{self.name}-{instance}"

    def volume(self, workspace):
        """The volume of a directory workspace."""
        return f"{self.name}_ws.{workspace}"

    def base_volume(self, workspace):
        """The volume of a git workspace's base clone."""
        return f"{self.name}_ws.{workspace}.base"

    def home_volume(self, instance):
        """The volume of an instance's home, which holds its workspaces and is its disk under Kata with `disk:`."""
        return f"{self.name}_{instance}-home"

    def worktree_volume(self, workspace, instance):
        """The volume of an instance's worktree of a git workspace."""
        return f"{self.name}_ws.{workspace}.wt.{instance}"

    def left_in_directory(self):
        """What is in the project directory besides what the user wrote: egzo makes nothing there."""
        return sorted(str(p.relative_to(self.root)) for p in self.root.rglob("*") if p.name != "egzo.yaml")

    def up(self, document=None, *flags, **kwargs):
        """`egzo project up FLAGS...`, which must succeed. With a document, writes it first. A template starts nothing:
        use spawn (or start) for an agent."""
        if document is not None:
            self.write(document)
        result = self.run("project", "up", *flags, **{"timeout": 300, **kwargs})
        assert result.returncode == 0, f"egzo up failed:\n{result.stderr}"
        return result

    def spawn(self, template, name=None, *args, **kwargs):
        """`egzo spawn TEMPLATE [NAME] ARGS...`, which must succeed; returns the instance name it printed.
        Without a name the instance is `<template>-<n>`, so `spawn("claude")` is `claude-1`, whose container
        is `<project>-claude-1`."""
        command = ["agent", "spawn", template, *([name] if name else []), *args]
        result = self.run(*command, **{"timeout": 300, **kwargs})
        assert result.returncode == 0, f"egzo spawn {template} failed:\n{result.stderr}"
        return result.stdout.strip().splitlines()[-1]

    def start(self, *templates, document=None, **kwargs):
        """`up`, then one instance of each template (auto names); returns their names in order. This is what
        a spec that needs running agents does: `up` itself starts none."""
        self.up(document, **kwargs)
        return [self.spawn(template) for template in templates]


@dataclass
class Resource:
    kind: str
    name: str
    labels: dict
    raw: dict = field(repr=False)


# What the specs run inside their containers (base_image): curl, git and python3 in agents; ca-certificates, git and mkfs.ext4 (e2fsprogs)
# in the stand-in sidecar; the ssh client in ssh agents and job images; the ssh server and chpasswd (shadow) in fixtures/sshd.
BASE_PACKAGES = ("ca-certificates", "curl", "git", "python3", "e2fsprogs", "openssh-client", "openssh-server", "shadow")


class Engine:
    """A supported container engine, reached through its Docker-compatible socket.

    The CLI (docker, or podman in remote mode) talks to the same socket egzo does, so the specs
    observe exactly what egzo sees, and the socket is all a host has to provide."""

    def __init__(self, name, cli, host, rootless=False, runtime="", kata="", setup=""):
        self.name = name
        self.cli = cli
        self.host = host
        self.rootless = rootless
        # The OCI runtime the host makes the engine's default, when it is not the ordinary one: runsc for a gVisor host,
        # sysbox-runc for a sysbox one. It describes the host: every container the engine starts runs under it, except
        # agents whose template names a runtime.
        self.runtime = runtime
        # The name of a Kata runtime the engine has besides its default, which every agent template the specs write gets when it names
        # none (`runtime: NAME`, Project.write): the one thing a platform tells the specs, as egzo cannot tell a runtime's kind from the
        # engine (#316). Empty: the host has no Kata, and templates run under the engine's default.
        self.kata = kata
        self.setup = setup
        self.env = {"DOCKER_HOST": host}
        # The ids the invoking user has inside a container. A rootless engine maps that user to root
        # of the container's user namespace; every other engine keeps the host ids.
        self.uid = 0 if rootless else os.getuid()
        self.gid = 0 if rootless else os.getgid()

    @property
    def gvisor(self):
        """Whether this platform's default runtime is gVisor's runsc."""
        return self.runtime == "runsc"

    @property
    def sysbox(self):
        """Whether this platform's default runtime is sysbox's sysbox-runc."""
        return self.runtime == "sysbox-runc"

    def __repr__(self):
        return self.name

    def command(self, *args):
        """The CLI's argv for talking to this engine's socket (Podman only in remote mode: its local storage is another one)."""
        return [self.cli, *args] if self.cli == "docker" else [self.cli, "--remote", "--url", self.host, *args]

    def run(self, *args, input=None, timeout=None):
        command = self.command(*args)
        # Build output from remote Podman is not always valid UTF-8.
        completed = subprocess.run(
            command, env={**os.environ, **self.env}, capture_output=True, text=True, errors="replace", input=input, timeout=timeout
        )
        return Result(completed.returncode, completed.stdout, completed.stderr)

    def put_file(self, container, source, destination):
        """Put a text file into a running container. Through the container's own shell, not `cp`: a sandboxed runtime such as
        gVisor keeps its own view of the root filesystem, and what `cp` writes behind its back is not there."""
        return self.run("exec", "-i", container, "sh", "-c", f"cat > {destination}", input=Path(source).read_text())

    def problem(self):
        """Why this host cannot run the specs against this engine, or None when it can."""
        if not shutil.which(self.cli):
            return f"the {self.cli} CLI is not installed"
        if self.cli == "docker":
            # `docker version` fails when the engine is unreachable. A podman-docker symlink would
            # make a Docker entry silently test Podman, so check what answers.
            probe = self.run("version", "--format", "{{json .Server}}")
        else:
            # `podman version` exits 0 without a connection; `info` needs one.
            probe = self.run("info", "--format", "{{.Host.Security.Rootless}}")
        if probe.returncode != 0:
            return f"no usable engine at {self.host}: {probe.stderr.strip()}"
        if self.cli == "docker" and "podman" in probe.stdout.lower():
            return f"the engine at {self.host} is Podman, not Docker"
        if self.cli == "podman" and (probe.stdout.strip() == "true") != self.rootless:
            return f"the Podman at {self.host} is {'rootless' if self.rootless else 'rootful'} in name only: it reports otherwise"
        return None

    def available(self):
        """Whether this host is this reference platform: (True, "") or (False, why not). Used to choose
        a platform automatically; a platform chosen by name is not second-guessed."""
        problem = self.problem()
        if problem:
            return False, problem
        if self.kata and self.kata not in self.runtimes():
            return False, f"the engine at {self.host} has no runtime {self.kata!r} (its runtimes: {', '.join(self.runtimes())})"
        if self.cli == "docker":
            found = self.default_runtime()
            if self.runtime:
                if found != self.runtime:
                    return False, f"the engine at {self.host} has {found!r} as its default runtime, not {self.runtime} ({SANDBOXED_RUNTIMES[self.runtime]})"
            elif found in SANDBOXED_RUNTIMES:
                return False, f"the engine at {self.host} has {found!r} as its default runtime: it is a Docker host with {SANDBOXED_RUNTIMES[found]}"
        return True, ""

    def released_image(self, name):
        """The image `name` (egzo, egzo-harness-<harness>, egzo-harness-<harness>-docker) as EGZO_SPEC_IMAGES names it, or None
        when it is not set. CI builds the real images once per architecture (docker-bake.hcl), loads them into the engine and sets
        EGZO_SPEC_IMAGES to their names with `{}` in place of the image's own, for example `ghcr.io/egzo-ai/{}:<commit>`: the specs
        then run on the images that are released instead of building their own."""
        template = os.environ.get("EGZO_SPEC_IMAGES")
        if not template:
            return None
        assert "{}" in template, f"EGZO_SPEC_IMAGES must hold {{}} where the image's name goes, as in ghcr.io/egzo-ai/{{}}:dev: {template!r}"
        tag = template.replace("{}", name)
        assert self.run("image", "inspect", tag).returncode == 0, (
            f"EGZO_SPEC_IMAGES names {tag}, which {self.name} does not have: load the images into it first, or unset EGZO_SPEC_IMAGES"
        )
        return tag

    def image_for(self, binary):
        """A local image holding the egzo binary and git, which stands in for the published sidecar image (or the real one, with
        EGZO_SPEC_IMAGES)."""
        released = self.released_image("egzo")
        if released:
            return released
        base = self.base_image()
        digest = hashlib.sha256(base.encode() + Path(binary).read_bytes()).hexdigest()[:12]
        tag = f"egzo-spec:{digest}"
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        with tempfile.TemporaryDirectory() as context:
            shutil.copy(binary, Path(context) / "egzo")
            # like the published image: CA roots for the proxy, git (>= 2.47) for the prep role, mkfs.ext4 for disk images
            (Path(context) / "Dockerfile").write_text(f"FROM {base}\nCOPY egzo /egzo\n")
            built = self.run("build", "-t", tag, context)
        assert built.returncode == 0, f"could not build the sidecar image with {self.cli}:\n{built.stderr}"
        return tag

    def base_image(self):
        """The one small image every image of the specs starts from: Alpine and every tool a spec uses inside a container, so a run
        pulls one image and installs packages once (#451). The others add only files of the specs or the egzo binary."""
        dockerfile = f"FROM docker.io/library/alpine:3\nRUN apk add --no-cache {' '.join(BASE_PACKAGES)}\n"
        tag = f"egzo-spec-base:{hashlib.sha256(dockerfile.encode()).hexdigest()[:12]}"
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        with tempfile.TemporaryDirectory() as context:
            (Path(context) / "Dockerfile").write_text(dockerfile)
            built = self.run("build", "-t", tag, context)
        assert built.returncode == 0, f"could not build the base image of the specs with {self.cli}:\n{built.stderr[-3000:]}"
        return tag

    def agent_image(self):
        """A small image that stays up, standing in for a harness (the custom harness takes any image)."""
        base = self.base_image()
        tag = f"egzo-spec-agent:{base.split(':')[1]}"
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        with tempfile.TemporaryDirectory() as context:
            (Path(context) / "Dockerfile").write_text(f'FROM {base}\nCMD ["sleep", "infinity"]\n')
            built = self.run("build", "-t", tag, context)
        assert built.returncode == 0, f"could not build the agent image with {self.cli}:\n{built.stderr}"
        return tag

    def user_image(self):
        """The agent image with a USER of its own (uid 1000), as many published images have: egzo picks the agent's user anyway."""
        tag = f"egzo-spec-agent-user:{self.agent_image().split(':')[1]}"
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        with tempfile.TemporaryDirectory() as context:
            (Path(context) / "Dockerfile").write_text(f"FROM {self.agent_image()}\nRUN adduser -D -u 1000 dev\nUSER dev\n")
            built = self.run("build", "-t", tag, context)
        assert built.returncode == 0, f"could not build the agent image with a user with {self.cli}:\n{built.stderr}"
        return tag

    def volume_image(self):
        """The agent image with a VOLUME, as many published images have: the engine makes each container an anonymous volume for it."""
        tag = f"egzo-spec-agent-volume:{self.agent_image().split(':')[1]}"
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        with tempfile.TemporaryDirectory() as context:
            (Path(context) / "Dockerfile").write_text(f"FROM {self.agent_image()}\nVOLUME /scratch\n")
            built = self.run("build", "-t", tag, context)
        assert built.returncode == 0, f"could not build the agent image with a volume with {self.cli}:\n{built.stderr}"
        return tag

    def session_image(self, binary):
        """An agent image whose entrypoint is the egzo session holder, running the fake TUI of the specs."""
        script = Path(__file__).parent / "fixtures" / "fake-tui.sh"
        base = self.base_image()
        digest = hashlib.sha256(base.encode() + Path(binary).read_bytes() + script.read_bytes()).hexdigest()[:12]
        tag = f"egzo-spec-session:{digest}"
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        with tempfile.TemporaryDirectory() as context:
            shutil.copy(script, Path(context) / "fake-tui")
            shutil.copy(binary, Path(context) / "egzo")
            (Path(context) / "Dockerfile").write_text(
                f"FROM {base}\n"
                "COPY fake-tui /usr/local/bin/fake-tui\n"
                "COPY egzo /usr/local/bin/egzo\n"
                'ENTRYPOINT ["/usr/local/bin/egzo", "agent", "run", "--"]\n'
                'CMD ["/usr/local/bin/fake-tui"]\n'
            )
            built = self.run("build", "-t", tag, context)
        assert built.returncode == 0, f"could not build the session image with {self.cli}:\n{built.stderr}"
        return tag

    def slow_session_image(self, binary):
        """The session image of an agent that takes a while to prepare: its session holder starts 3 seconds after its container."""
        base = self.session_image(binary)
        tag = base.replace("egzo-spec-session:", "egzo-spec-slow-session:")
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        with tempfile.TemporaryDirectory() as context:
            (Path(context) / "Dockerfile").write_text(
                f'FROM {base}\nENTRYPOINT ["/bin/sh", "-c", "sleep 3; exec egzo agent run -- fake-tui"]\n')
            built = self.run("build", "-t", tag, context)
        assert built.returncode == 0, f"could not build the slow session image with {self.cli}:\n{built.stderr}"
        return tag

    def forward_image(self, binary):
        """The session image with python3 and the servers of the specs: fixtures/forward-server.py (loopback, for the hub's forward verb) and fixtures/local-server.py (0.0.0.0, for local ports)."""
        script = Path(__file__).parent / "fixtures" / "forward-server.py"
        local = Path(__file__).parent / "fixtures" / "local-server.py"
        base = self.session_image(binary)
        dockerfile = (
            f"FROM {base}\nCOPY forward-server /usr/local/bin/forward-server\nCOPY local-server /usr/local/bin/local-server\n"
            "RUN chmod +x /usr/local/bin/forward-server /usr/local/bin/local-server\n"
        )
        digest = hashlib.sha256(script.read_bytes() + local.read_bytes() + dockerfile.encode()).hexdigest()[:12]
        tag = f"egzo-spec-forward:{digest}"
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        with tempfile.TemporaryDirectory() as context:
            shutil.copy(script, Path(context) / "forward-server")
            shutil.copy(local, Path(context) / "local-server")
            (Path(context) / "Dockerfile").write_text(dockerfile)
            built = self.run("build", "-t", tag, context)
        assert built.returncode == 0, f"could not build the forward image with {self.cli}:\n{built.stderr}"
        return tag

    def ssh_agent_image(self, binary):
        """An agent image with an ssh client and the egzo session holder as entrypoint running the fake TUI: what a harness image
        is, minus Chromium. The base image carries the ssh client, so it is the session image."""
        return self.session_image(binary)

    def harness_image(self, name, binary):
        """The real harness image of the repository (harness/<name>), on the real base image (harness/base), with the egzo
        binary of this run in it. With EGZO_SPEC_IMAGES, the released image itself."""
        if os.environ.get("EGZO_SPEC_IMAGES"):
            assert not (name == "claude-code" and os.environ.get("EGZO_SPEC_CLAUDE_CODE_VERSION")) and not (
                name == "pi" and os.environ.get("EGZO_SPEC_PI_VERSION")), (
                "EGZO_SPEC_CLAUDE_CODE_VERSION/EGZO_SPEC_PI_VERSION builds that harness image, EGZO_SPEC_IMAGES takes it as it is: set one of them"
            )
            return self.released_image(f"egzo-harness-{name}")
        base = self._build_harness_dir("base", "EGZO_IMAGE", self.image_for(binary), binary)
        return self._build_harness_dir(name, "BASE_IMAGE", base, binary)

    def docker_harness_image(self, name, binary):
        """The real harness image with Docker inside (harness/docker), on the real harness image `name`."""
        if os.environ.get("EGZO_SPEC_IMAGES"):
            return self.released_image(f"egzo-harness-{name}-docker")
        return self._build_harness_dir("docker", "BASE_IMAGE", self.harness_image(name, binary), binary)

    def _build_harness_dir(self, name, argument, image, binary):
        root = Path(__file__).parent.parent / "harness" / name
        assert (root / "Dockerfile").exists(), f"there is no harness image for {name}: harness/{name}/Dockerfile"
        # EGZO_SPEC_CLAUDE_CODE_VERSION and EGZO_SPEC_PI_VERSION build that harness image with another release than the one its Dockerfile
        # pins: the nightly canaries run their specs with the latest one, so a release that breaks egzo's integration is known before the pin
        # moves.
        extra = []
        if name == "base":  # as the Makefile and the release build do: the label ai.egzo.release says which egzo built it
            release = subprocess.run([binary, "version"], capture_output=True, text=True).stdout.split()[-1]
            extra = ["--build-arg", f"VERSION={release}"]
        if name == "claude-code" and os.environ.get("EGZO_SPEC_CLAUDE_CODE_VERSION"):
            extra = ["--build-arg", f"CLAUDE_CODE_VERSION={os.environ['EGZO_SPEC_CLAUDE_CODE_VERSION']}"]
        if name == "pi" and os.environ.get("EGZO_SPEC_PI_VERSION"):
            extra = ["--build-arg", f"PI_VERSION={os.environ['EGZO_SPEC_PI_VERSION']}"]
        digest = hashlib.sha256(
            image.encode() + Path(binary).read_bytes() + b"".join(p.read_bytes() for p in sorted(root.rglob("*")) if p.is_file())
            + " ".join(extra).encode()
        ).hexdigest()[:12]
        tag = f"egzo-harness-{name}:spec-{digest}"
        if self.run("image", "inspect", tag).returncode == 0:
            return tag
        built = self.run("build", "--build-arg", f"{argument}={image}", *extra, "-t", tag, str(root))
        assert built.returncode == 0, f"could not build the {name} harness image:\n{built.stderr[-3000:]}"
        return tag

    def default_runtime(self):
        """The engine's default OCI runtime: runsc on a gVisor platform, sysbox-runc on a sysbox one, usually runc (crun on
        Podman)."""
        field = "{{.DefaultRuntime}}" if self.cli == "docker" else "{{.Host.OCIRuntime.Name}}"
        info = self.run("info", "--format", field)
        return info.stdout.strip() if info.returncode == 0 else ""

    def runtimes(self):
        """The names of the engine's runtimes, as `docker info` lists them."""
        info = self.run("info", "--format", "{{json .Runtimes}}")
        return sorted(json.loads(info.stdout)) if info.returncode == 0 and info.stdout.strip() not in ("", "null") else []

    def agent_runtime(self):
        """The runtime an agent of a spec template that names none runs under, as the engine reports it."""
        return self.kata or self.default_runtime()

    def kata_runtime(self):
        """The runtime the Kata specs name: the platform's Kata, or on a platform without one (where those specs are strict xfails) a
        name no engine has, so they fail there even on a host that has a runtime named kata."""
        return self.kata or "egzo-spec-no-kata"

    def named_runtime(self):
        """A runtime every engine of this kind has and that is not its default, for a template to name: Docker always has
        io.containerd.runc.v2 next to runc, whatever its default is; Podman has crun and runc."""
        if self.cli == "docker":
            return "io.containerd.runc.v2"
        return "runc" if self.default_runtime() == "crun" else "crun"

    def runtime_of(self, container):
        """The OCI runtime a container runs under, as the engine reports it (Podman's own field, else Docker's)."""
        return container.raw.get("OCIRuntime") or container.raw["HostConfig"]["Runtime"]

    def exec(self, container, *command, detach=False):
        flags = ["-d"] if detach else []
        return self.run("exec", *flags, container, *command)

    def inspect(self, container):
        result = self.run("inspect", container)
        assert result.returncode == 0, f"could not inspect {container} with {self.cli}: {result.stderr.strip()}"
        stdout = result.stdout.strip()
        assert stdout, f"could not inspect {container} with {self.cli}: empty answer\nstderr:\n{result.stderr.strip()}"
        try:
            raws = json.loads(stdout)
        except ValueError:
            raise AssertionError(
                f"could not inspect {container} with {self.cli}: the answer is not JSON\nstdout:\n{stdout}\nstderr:\n{result.stderr.strip()}"
            ) from None
        assert isinstance(raws, list) and raws, (
            f"could not inspect {container} with {self.cli}: no object in the answer\nstdout:\n{stdout}\nstderr:\n{result.stderr.strip()}"
        )
        return raws[0]

    def anonymous_volume(self, container):
        """The volume the engine made for the VOLUME /scratch of a container's image (volume_image)."""
        mounts = json.loads(self.run("inspect", container).stdout)[0]["Mounts"]
        return next(mount["Name"] for mount in mounts if mount["Destination"] == "/scratch")

    def volume_exists(self, name):
        return self.run("volume", "inspect", name).returncode == 0

    def in_volumes(self, volumes, command, *, read_only=False, workdir=None):
        """Run `sh -c command` as root in a throwaway container (the spec agent image: alpine and git) that mounts
        volumes, a dict of volume name to mount point. This is how the specs look inside a workspace volume, which
        the host cannot browse."""
        flags = ["--rm", "--network", "none", "-u", "0"]
        for name, target in volumes.items():
            flags += ["-v", f"{name}:{target}{':ro' if read_only else ''}"]
        if workdir:
            flags += ["-w", workdir]
        return self.run("run", *flags, "--entrypoint", "sh", self.agent_image(), "-c", command)

    def _list(self, kind, project):
        listing = {
            "container": ["ps", "-aq"],
            "volume": ["volume", "ls", "-q"],
            "network": ["network", "ls", "-q"],
        }[kind]
        label = ["--filter", f"label={LABEL_PREFIX}project={project}"]
        inspect = {"container": ["inspect"], "volume": ["volume", "inspect"], "network": ["network", "inspect"]}[kind]
        last = None
        for _attempt in range(5):
            # Inspect the ids the listing printed (names for volumes), never names a container could have given up meanwhile.
            ids = self.run(*listing, *label).stdout.split()
            if not ids:
                return []
            # One call for all of them: each one costs a process and an API round trip, and rootless Podman charges dearly for both.
            # A resource removed since the listing makes inspect exit non-zero: Docker prints the ones it still has, and Podman
            # prints `[]` with exit 125 when every listed resource is gone, or nothing at all when only some are. Keep a partial
            # answer only when stderr reports "no such" or "not found" for each missing id; any other failure is the engine's and is raised with
            # its stderr. An empty or unparseable answer, or `[]`, means the list changed underneath us: read the listing again.
            # This is re-reading state, not retrying a test.
            last = self.run(*inspect, *ids)
            stdout = last.stdout.strip()
            raws = []
            if stdout:
                try:
                    decoded = json.loads(stdout)
                except ValueError:
                    decoded = []
                if isinstance(decoded, dict):
                    decoded = [decoded]
                if isinstance(decoded, list):
                    raws = [raw for raw in decoded if isinstance(raw, dict)]
            if last.returncode != 0:
                found = set()
                for raw in raws:
                    for key in ("Id", "Name", "name"):
                        value = raw.get(key)
                        if isinstance(value, str):
                            found.add(value.lstrip("/"))
                # The listing gives short ids (Docker and Podman print 12 characters) and inspect answers with full ones.
                missing = [identifier for identifier in ids if not any(value.startswith(identifier) for value in found)]
                lines = [line.lower() for line in last.stderr.splitlines()]

                def gone(identifier):
                    return any(("no such" in line or "not found" in line) and identifier.lower() in line for line in lines)

                if not raws and any(gone(identifier) for identifier in ids):
                    # Rootless Podman can print nothing at all, not even the ones it still has, when one listed resource went
                    # away: the list changed underneath us, so read it again (#522).
                    continue
                reported = all(gone(identifier) for identifier in missing)
                if not missing or not reported:
                    raise AssertionError(
                        f"could not inspect {kind}s of {project} with {self.cli}: inspect exited {last.returncode}\n"
                        f"ids: {' '.join(ids)}\nstdout:\n{last.stdout}\nstderr:\n{last.stderr}"
                    )
            if not raws:
                continue
            resources = []
            for raw in raws:
                if kind == "container":
                    labels = raw.get("Config", {}).get("Labels")
                else:  # podman reports network labels in lowercase
                    labels = raw.get("Labels") or raw.get("labels")
                labels = labels or {}
                real_name = (raw.get("Name") or raw.get("name") or raw.get("Id", "")).lstrip("/")  # ps -q and ls -q print ids
                resources.append(Resource(kind, real_name, labels, raw))
            if resources:
                return resources
        raise AssertionError(
            f"could not list {kind}s of {project}: the engine's answer stayed inconsistent after 5 reads\n"
            f"stdout:\n{last.stdout}\nstderr:\n{last.stderr}"
        )

    def resources(self, project):
        """Every container, volume and network labelled as belonging to the project."""
        return [r for kind in ("container", "volume", "network") for r in self._list(kind, project)]

    def containers(self, project):
        return self._list("container", project)

    def instances(self, project):
        """The containers of a project that are agent instances."""
        return [r for r in self.containers(project) if r.labels.get(f"{LABEL_PREFIX}kind") == "agent"]

    def instance(self, project, name):
        """The container of one instance, or None."""
        found = [r for r in self.instances(project) if r.labels.get(f"{LABEL_PREFIX}instance") == name]
        return found[0] if found else None

    def cleanup(self, project):
        for resource in self.containers(project):
            self.run("rm", "-f", resource.name)
        for kind, command in (("network", "network"), ("volume", "volume")):
            for resource in self._list(kind, project):
                self.run(command, "rm", "-f", resource.name)



def _rootless_podman_socket():
    return f"unix://{os.environ.get('XDG_RUNTIME_DIR', f'/run/user/{os.getuid()}')}/podman/podman.sock"


DOCKER_SETUP = "install Docker Engine and make /var/run/docker.sock usable by this user (docker group)"
GVISOR_SETUP = (
    'install gVisor, register it and make it the default: {"runtimes": {"runsc": {"path": "/usr/bin/runsc"}}, "default-runtime": "runsc"} '
    "in /etc/docker/daemon.json"
)
SYSBOX_SETUP = (
    "install the sysbox package (https://github.com/nestybox/sysbox, rootful Docker and systemd on the host), then make "
    'sysbox-runc the default: {"default-runtime": "sysbox-runc"} in /etc/docker/daemon.json'
)
KATA_SETUP = (
    "install Kata Containers (https://github.com/kata-containers/kata-containers/releases) and register it as a runtime named kata, "
    'not the default: {"runtimes": {"kata": {"runtimeType": "/opt/kata/runtime-rs/bin/containerd-shim-kata-v2", "options": '
    '{"ConfigPath": "/opt/kata/share/defaults/kata-containers/runtime-rs/configuration-qemu-runtime-rs.toml"}}}} in /etc/docker/daemon.json '
    "(docs/kata.md)"
)

# The runtimes that isolate a container from the host beyond a plain container: a Docker host whose default is one of
# them is not the plain `docker` platform, and a platform that names one requires it.
SANDBOXED_RUNTIMES = {"runsc": "gVisor", "sysbox-runc": "sysbox"}

# The supported reference platforms. A run tests exactly one.
ENGINES = [
    Engine("docker", "docker", "unix:///var/run/docker.sock", setup=DOCKER_SETUP),
    Engine("docker-gvisor", "docker", "unix:///var/run/docker.sock", runtime="runsc", setup=f"{DOCKER_SETUP}; {GVISOR_SETUP}"),
    Engine("docker-sysbox", "docker", "unix:///var/run/docker.sock", runtime="sysbox-runc", setup=f"{DOCKER_SETUP}; {SYSBOX_SETUP}"),
    Engine("docker-kata", "docker", "unix:///var/run/docker.sock", kata="kata", setup=f"{DOCKER_SETUP}; {KATA_SETUP}"),
    Engine(
        "podman",
        "podman",
        "unix:///run/podman/podman.sock",
        setup="install Podman, run `systemctl enable --now podman.socket` as root, and make "
        "/run/podman/podman.sock usable by this user (SocketGroup= and SocketMode=0660 in a podman.socket drop-in, "
        "and this user in that group)",
    ),
    Engine(
        "podman-rootless",
        "podman",
        _rootless_podman_socket(),
        rootless=True,
        setup="install Podman and run `systemctl --user enable --now podman.socket`",
    ),
]

def pytest_addoption(parser):
    parser.addoption(
        "--engine",
        default=os.environ.get("EGZO_ENGINE"),
        choices=[e.name for e in ENGINES],
        help="the reference platform this run tests (or set EGZO_ENGINE); default: chosen from this machine",
    )
    parser.addoption(
        "--update-prompts",
        action="store_true",
        help="rewrite the pinned system prompts and tools of the harnesses (harness/prompts) with what they send now; review the diff",
    )
    parser.addoption("--shard", choices=sorted({*SHARDS.values(), "rest"}), help="run only this shard's files (specs.yml, #299)")


# The shards of the docker cell in CI: the first prefix (a nodeid's, relative to specs/) that matches names a file's shard, and
# a file none names is in `rest`. Rebalance from the shard jobs' times when one is consistently the last.
SHARDS = {
    "harness/test_harness_ahp.py": "harness-ahp",
    "harness/test_harness_claude_ahp.py": "harness-ahp",
    "harness/test_harness_pi_ahp.py": "harness-ahp",
    "harness/test_harness_claude_sign_in.py": "harness-ahp",
    "agent/test_agent_docker.py": "harness-ahp",
    "agent/test_agent_docker_kata.py": "harness-ahp",
    "session/": "harness-ahp",
    "service/": "harness-ahp",
    "system/": "harness-ahp",
    "harness/": "harness-tui",
    "browser/": "harness-tui",
    "proxy/": "harness-tui",
    "project/": "project",
    "workspace/": "project",
}


def shard_of(nodeid):
    return next((shard for prefix, shard in SHARDS.items() if nodeid.startswith(prefix)), "rest")


def pytest_collection_modifyitems(config, items):
    shard = config.getoption("--shard")
    if shard:
        deselected = [item for item in items if shard_of(item.nodeid) != shard]
        config.hook.pytest_deselected(items=deselected)
        items[:] = [item for item in items if shard_of(item.nodeid) == shard]


def pytest_configure(config):
    import select_platform

    name = config.getoption("--engine")
    config._egzo_platform = select_platform.select(ENGINES, name)


def pytest_report_header(config):
    return config._egzo_platform.report.splitlines()


@pytest.hookimpl(wrapper=True)
def pytest_runtest_makereport(item, call):
    """A failed spec reports its projects' sidecars: an intermittent failure in CI leaves nothing else to explain it with (#545)."""
    report = yield
    engine = item.config._egzo_platform.engine
    if report.failed and engine is not None:
        names = {p.name for p in getattr(item, "funcargs", {}).values() if isinstance(p, Project)}
        report.sections += [(f"sidecars of {name}", text) for name in sorted(names) if (text := sidecars(engine, name))]
    return report


def sidecars(engine, project):
    """The state (a restart, an out-of-memory kill) and the last log lines of a project's sidecars, and where its link stands; empty when
    it has none. Every command is bounded: what it reports on may be what hangs."""
    commands = []
    for name in (f"{project}-{kind}-1" for kind in ("control", "proxy", "link")):
        commands.append(("inspect", "--format", "restarts={{.RestartCount}} {{json .State}}", name))
        commands.append(("logs", "--tail", "60", name))
    commands.append(("exec", f"{project}-link-1", "/egzo", "link", "request", "GET", "/status", "0"))
    said = []
    for command in commands:
        try:
            result = engine.run(*command, timeout=20)
        except subprocess.TimeoutExpired:
            said.append(f"$ {engine.cli} {' '.join(command)}\nno answer in 20 s")
            continue
        if result.returncode == 0:
            said.append(f"$ {engine.cli} {' '.join(command)}\n{(result.stdout + result.stderr).strip()}")
    if said and ENDED.exists():
        ended = [line for line in ENDED.read_text(errors="replace").splitlines() if re.search(rf"\b{project}-(control|proxy|link)-1\b", line)]
        said.append("\n".join(["sidecars that ended, with the exit code, or ran out of memory:", *(ended or ["none"])]))
    return "\n".join(said)


# Every container's end of this run, as the engine says it. Recorded as it happens: the state of a container that restarted is the new
# process's, and the engine keeps only its last events, which the health checks fill in half a minute.
ENDED = Path(tempfile.gettempdir()) / f"egzo-specs-ended-{os.getpid()}.log"


@contextlib.contextmanager
def recorded_ends(engine):
    # Podman calls the event died
    command = engine.command("events", "--filter", "event=die", "--filter", "event=died", "--filter", "event=oom")
    with ENDED.open("w") as log:
        recorder = subprocess.Popen(command, env={**os.environ, **engine.env}, stdout=log, stderr=log, stdin=subprocess.DEVNULL)
    try:
        yield
    finally:
        recorder.terminate()
        recorder.wait(10)
        ENDED.unlink(missing_ok=True)


@pytest.fixture(scope="session")
def engine(request):
    """The one reference platform this run tests."""
    chosen = request.config._egzo_platform
    if chosen.engine is None:
        pytest.fail(chosen.report, pytrace=False)
    problem = chosen.engine.problem()
    if problem:
        pytest.fail(
            f"required platform '{chosen.engine.name}' is not available: {problem}\nto set it up: {chosen.engine.setup}",
            pytrace=False,
        )
    with recorded_ends(chosen.engine):
        yield chosen.engine


@pytest.fixture
def agent_image(engine):
    return engine.agent_image()


@pytest.fixture
def session_image(engine, egzo):
    return engine.session_image(egzo.binary)


@pytest.fixture(scope="session")
def ssh_agent_image(engine, egzo):
    return engine.ssh_agent_image(egzo.binary)


@pytest.fixture
def harness_image(engine, egzo):
    """Factory: the image of a real harness, built from the repository."""
    return lambda name: engine.harness_image(name, egzo.binary)


def _reachable(host):
    try:
        socket.create_connection((host, 443), timeout=5).close()
        return True
    except OSError:
        return False


def require_reachable(host):
    """The specs that go through the proxy need the real internet: without it they fail, never skip."""
    if not _reachable(host):
        pytest.fail(f"these specs need to reach {host}:443 from this host, and cannot", pytrace=False)


@pytest.fixture
def internet():
    require_reachable("example.com")


@pytest.fixture
def github():
    """The git specs clone a public repository: without the internet they fail, never skip."""
    if not _reachable("github.com"):
        pytest.fail("these specs need to reach github.com:443 from this host, and cannot", pytrace=False)


@pytest.fixture(scope="session")
def egzo():
    configured = os.environ.get("EGZO_BIN")
    # Specs run egzo from temporary project directories, so a relative EGZO_BIN would stop pointing at it.
    binary = os.path.abspath(configured) if configured else shutil.which("egzo")
    if not binary or not os.access(binary, os.X_OK):
        pytest.fail(
            f"egzo binary not found or not executable: {binary or configured or 'egzo'}; "
            "build it (make build) and set EGZO_BIN, or put it on PATH",
            pytrace=False,
        )
    return Egzo(binary)


@pytest.fixture
def make_project(tmp_path, egzo):
    """Factory for project directories with unique, valid project names."""

    def factory(env=None, runtime=""):
        return Project(tmp_path / f"spec-{secrets.token_hex(4)}", egzo, env, runtime)

    return factory


@pytest.fixture
def project(make_project):
    return make_project()


@pytest.fixture
def live_project(make_project, engine, egzo):
    """A project bound to an engine; everything it created is removed afterwards."""
    created = make_project(env={**engine.env, "EGZO_IMAGE": engine.image_for(egzo.binary)}, runtime=engine.kata)
    yield created
    created.run("project", "down", "--force", "--volumes")
    engine.cleanup(created.name)


@pytest.fixture(scope="session")
def ssh_server(engine):
    """A real OpenSSH server in a container (see sshd.py), up for the whole run. It accepts one key, for the user `ops`."""
    import sshd

    server = sshd.start(engine)
    yield server
    server.stop()


class Registry:
    """A registry the specs can push to, to prove egzo pulls harness images by their default name."""

    def __init__(self, engine, host):
        self.engine = engine
        self.host = host

    def push(self, local, repository, tag):
        remote = f"{self.host}/{repository}:{tag}"
        assert self.engine.run("tag", local, remote).returncode == 0
        pushed = self.engine.run("push", remote)
        assert pushed.returncode == 0, f"could not push {remote}:\n{pushed.stderr}"
        return remote

    def forget(self, remote):
        self.engine.run("image", "rm", "-f", remote)


@pytest.fixture(scope="session")
def registry(engine):
    """The test registry (EGZO_SPEC_REGISTRY, default localhost:5000). Pushing needs EGZO_SPEC_REGISTRY_USER
    and a password in the file named by EGZO_SPEC_REGISTRY_PASSWORD_FILE (defaults: cedric, ~/.registry-password)."""
    host = os.environ.get("EGZO_SPEC_REGISTRY", "localhost:5000")
    try:
        socket.create_connection((host.split(":")[0], int(host.split(":")[1])), timeout=3).close()
    except OSError:
        pytest.fail(f"these specs need the test registry at {host}: set EGZO_SPEC_REGISTRY", pytrace=False)
    user = os.environ.get("EGZO_SPEC_REGISTRY_USER", "cedric")
    password_file = Path(os.environ.get("EGZO_SPEC_REGISTRY_PASSWORD_FILE", "~/.registry-password")).expanduser()
    if password_file.exists():
        login = subprocess.run(
            [engine.cli, "login", "-u", user, "--password-stdin", host],
            input=password_file.read_text().strip(), text=True, capture_output=True, env={**os.environ, **engine.env},
        )
        assert login.returncode == 0, f"could not log in to {host}:\n{login.stderr}"
    return Registry(engine, host)


@pytest.fixture(scope="module")
def shared_project(tmp_path_factory, engine, egzo):
    """A project bound to the engine that lasts for a whole module, for the specs that only need it running and take what
    they change from agents of their own. Removed, with everything it made, when the module is done."""
    root = tmp_path_factory.mktemp("shared") / f"spec-{secrets.token_hex(4)}"
    created = Project(root, egzo, {**engine.env, "EGZO_IMAGE": engine.image_for(egzo.binary)}, engine.kata)
    yield created
    created.run("project", "down", "--force", "--volumes")
    engine.cleanup(created.name)


@pytest.fixture(scope="module")
def fake_hub(tmp_path_factory, engine):
    """A hub the project's link can reach, for a whole module (see hubkit.py)."""
    from hubkit import FakeHub, hub_host

    hub = FakeHub(tmp_path_factory.mktemp("hub"), hub_host(engine))
    yield hub
    hub.stop()


@pytest.fixture(scope="module")
def team(shared_project, engine):
    """The shared project, up, with the template `worker` and two instances of it, `coder` and `reviewer` (see agentapi.Team)."""
    from agentapi import Team

    return Team(engine, shared_project, engine.agent_image())


@pytest.fixture
def pair(team):
    """Two fresh instances of `worker`, for a spec whose counts must not include what other specs did."""
    return team.pair()
