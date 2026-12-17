# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Docker inside an agent under Kata (docs/images.md): `runtime: {name: kata, disk: SIZE}`, `drop_capabilities: false`, Compose's
`cap_add: [SYS_ADMIN, NET_ADMIN, SYS_PTRACE]` and `security_opt: [seccomp=unconfined, apparmor=unconfined, systempaths=unconfined]` give the agent
root in its guest with what a Docker daemon needs. The harness image with Docker inside (harness/docker) starts the daemon, and puts its
storage on the agent's home disk, and gives the containers it runs the agent's proxy. Under runc those powers are root on the host; egzo does what the file says.

The specs need a platform with a Kata runtime (docker-kata, which names it); elsewhere they are strict xfails. Images are pulled
from the specs' test registry through a TLS front the spec runs on the project's egress network, not from Docker Hub."""

import contextlib
import json
import secrets
import time
from pathlib import Path

import pytest

from oauthkit import make_certificates
from sshd import host_address
from support import agent, anthropic_profile, spec

API_KEY = "sk-ant-egzo-spec-not-a-real-key-0000000000"
CAP_ADD = ["SYS_ADMIN", "NET_ADMIN", "SYS_PTRACE"]
SECURITY_OPT = ["seccomp=unconfined", "apparmor=unconfined", "systempaths=unconfined"]
FIXTURES = Path(__file__).parent.parent / "fixtures"
REGISTRY_HOST = "registry.egzo-spec.test"


@pytest.fixture(scope="module")
def project(shared_project):
    shared_project.env.update({"ANTHROPIC_API_KEY": API_KEY})
    return shared_project


@pytest.fixture(autouse=True)
def retire_after(project):
    yield
    project.retire()


@pytest.fixture
def kata(request, engine):
    """The Kata runtime the platform names; on a platform without one, the spec is a strict xfail."""
    if not engine.kata:
        request.applymarker(pytest.mark.xfail(strict=True, reason="this platform has no Kata runtime (docker-kata)"))
    return engine.kata_runtime()


def document(image, runtime, **extra):
    # The controlled registry on the project's egress network, under a name the proxy may reach at a private address.
    profile = anthropic_profile(allow=["platform.claude.com", REGISTRY_HOST])
    return spec(
        proxy={"upstream": {"private_hosts": [REGISTRY_HOST]}},
        egress={"default": profile},
        agents={"docker": agent(image=image, runtime=runtime, **extra)},
    )


def registry_upstream(registry):
    """The host and port the egress network reaches the specs' plain-HTTP test registry at."""
    host = registry.host
    if host.startswith("["):
        hostname, rest = host[1:].split("]", 1)
        port = rest.lstrip(":")
    else:
        hostname, port = host.rsplit(":", 1)
    if hostname in ("localhost", "127.0.0.1", "::1"):
        hostname = host_address(registry.engine)
    return hostname, int(port)


def start_registry_tls(engine, project, certs, upstream_host, upstream_port):
    """A TLS front on the egress network as REGISTRY_HOST: the guest Docker daemon reaches port 443 through the proxy,
    and this forwards to the plain-HTTP test registry on the host."""
    name = f"{project.name}-registry-tls"
    engine.run("rm", "-f", name)
    base = engine.agent_image()
    started = engine.run(
        "run", "-d", "--name", name, "--network", f"{project.name}_egress", "--network-alias", REGISTRY_HOST, base, "sleep", "infinity"
    )
    assert started.returncode == 0, started.stderr
    for source in ("stub.crt", "stub.key"):
        engine.put_file(name, certs / source, f"/tmp/{source}")
    engine.put_file(name, FIXTURES / "registry_tls.py", "/tmp/registry_tls.py")
    engine.exec(name, "python3", "/tmp/registry_tls.py", "/tmp/stub.crt", "/tmp/stub.key", upstream_host, str(upstream_port), detach=True)
    for _ in range(100):
        if engine.exec(name, "python3", "-c", "import socket; socket.create_connection(('127.0.0.1', 443), 1).close()").returncode == 0:
            return name
        time.sleep(0.2)
    engine.run("rm", "-f", name)
    raise AssertionError("the registry TLS front did not start")


def trust_test_ca(engine, project, image, ca_path):
    """Append the test CA to the project CA bundle agents mount, so the guest Docker daemon trusts the registry's TLS."""
    appended = engine.run(
        "run", "--rm", "-v", f"{project.name}_ca:/ca", image, "sh", "-c", "cat >> /ca/ca-bundle.crt", input="\n" + ca_path.read_text()
    )
    assert appended.returncode == 0, appended.stderr


@contextlib.contextmanager
def guest_with_registry(engine, project, egzo, request, kata):
    """The agent recipe up, with an image pushed to the test registry and a TLS front for the guest daemon to pull it through.

    The image is the specs' agent image, pushed on the host before the pull; the guest never reaches Docker Hub.
    """
    project.retire()
    image = engine.docker_harness_image("claude-code", egzo.binary)
    base = engine.agent_image()
    project.write(document(image, {"name": kata, "disk": "4GB"}, drop_capabilities=False, cap_add=CAP_ADD, security_opt=SECURITY_OPT))
    project.up(timeout=900)
    registry = request.getfixturevalue("registry")
    make_certificates(project.root, names=(REGISTRY_HOST,))
    repo = f"egzo-spec-{secrets.token_hex(4)}/alpine"
    registry.push(base, repo, "spec")
    upstream_host, upstream_port = registry_upstream(registry)
    tls_front = start_registry_tls(engine, project, project.root, upstream_host, upstream_port)
    try:
        trust_test_ca(engine, project, base, project.root / "stub-ca.pem")
        yield {"remote": f"{REGISTRY_HOST}/{repo}:spec", "base": base}
    finally:
        engine.run("rm", "-f", tls_front)


def in_agent(engine, project, name, script):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", script)


def log_of(engine, project, name):
    seen = in_agent(engine, project, name, "id; grep -E 'NoNewPrivs|Cap' /proc/self/status; cat /tmp/egzo-docker.log; sudo -n tail -n 40 /var/log/dockerd.log")
    return seen.stdout[-4000:] + seen.stderr[-2000:]


def test_an_agent_with_the_kata_recipe_runs_docker_in_its_guest_with_its_storage_on_its_home_disk(project, engine, egzo, kata, request):
    p = project
    with guest_with_registry(engine, p, egzo, request, kata) as guest:
        remote = guest["remote"]
        spawned = p.sh("agent spawn docker guest", timeout=300)
        assert spawned.returncode == 0, spawned.stderr

        deadline = time.monotonic() + 90
        while in_agent(engine, p, "guest", "docker version --format '{{.Server.Version}}'").returncode != 0:
            if time.monotonic() > deadline:
                pytest.fail(f"the daemon did not start:\n{log_of(engine, p, 'guest')}")
            time.sleep(1)

        root = in_agent(engine, p, "guest", "docker info --format '{{.DockerRootDir}} {{.Driver}}'")
        assert root.stdout.split()[:1] == ["/home/agent/.docker-data"] and root.stdout.split()[1:] in (["overlayfs"], ["overlay2"]), root
        # pulled from the controlled registry through egzo's proxy, which the daemon reaches with the agent's proxy settings
        # and trusts with the project CA (and the test CA appended to it)
        ran = in_agent(engine, p, "guest", f"docker run --rm {remote} echo 'Hello from Docker!'")
        assert ran.returncode == 0 and "Hello from Docker!" in ran.stdout, f"{ran.stderr[-3000:]}\n{log_of(engine, p, 'guest')}"
        # a container that runs as a user other than root: the daemon reads its /proc/<pid>/ns/net, which takes SYS_PTRACE
        ran = in_agent(engine, p, "guest", f"docker pull -q {remote} >/dev/null && docker run --rm --user 100 {remote} id -u")
        assert ran.returncode == 0 and ran.stdout.strip() == "100", f"{ran.stderr[-3000:]}\n{log_of(engine, p, 'guest')}"


def wait_for_daemon(engine, project, name):
    deadline = time.monotonic() + 90
    while in_agent(engine, project, name, "docker version --format '{{.Server.Version}}'").returncode != 0:
        if time.monotonic() > deadline:
            pytest.fail(f"the daemon did not start:\n{log_of(engine, project, name)}")
        time.sleep(1)


def docker_config(engine, project, name, wanted):
    """~/.docker/config.json once `wanted` holds of it."""
    deadline = time.monotonic() + 60
    while True:
        read = in_agent(engine, project, name, "cat ~/.docker/config.json")
        if read.returncode == 0 and wanted(config := json.loads(read.stdout or "{}")):
            return config
        if time.monotonic() > deadline:
            pytest.fail(f"~/.docker/config.json is {read.stdout!r}:\n{log_of(engine, project, name)}")
        time.sleep(1)


def test_the_containers_of_a_kata_agents_daemon_reach_the_world_through_its_proxy(project, engine, egzo, kata, request):
    p = project
    with guest_with_registry(engine, p, egzo, request, kata) as guest:
        remote = guest["remote"]
        assert p.sh("agent spawn docker guest", timeout=300).returncode == 0
        wait_for_daemon(engine, p, "guest")

        proxy = in_agent(engine, p, "guest", "echo $HTTPS_PROXY; getent ahostsv4 proxy").stdout.split()
        url, address = proxy[0], proxy[1]
        assert "@proxy:" in url, url
        # the proxy as the agent, with its password, at the address only the agent's /etc/hosts knows
        expected = url.replace("@proxy:", f"@{address}:")
        config = docker_config(engine, p, "guest", lambda c: "proxies" in c)
        assert config["proxies"]["default"]["httpsProxy"] == expected and config["proxies"]["default"]["httpProxy"] == expected, config
        assert "localhost" in config["proxies"]["default"]["noProxy"], config
        mode = in_agent(engine, p, "guest", "stat -c '%a %u' ~/.docker/config.json; id -u").stdout.split()
        assert mode[0] == "600" and mode[1] == mode[2], f"mode, owner and the agent's uid: {mode}"

        # the test CA inside the guest, for the container curl to check the controlled registry's certificate
        container = engine.instance(p.name, "guest").name
        copied = engine.run("exec", "-i", container, "sh", "-c", "cat > /home/agent/spec-ca.crt", input=(p.root / "stub-ca.pem").read_text())
        assert copied.returncode == 0, copied.stderr

        # HTTPS from a container the daemon runs, through the egress profile (it allows the controlled registry): a tunnelled host,
        # whose 200 from the local registry shows the container reached it through the proxy.
        reach = (f"docker pull -q {remote} >/dev/null && docker run --rm -v /home/agent/spec-ca.crt:/tmp/ca.crt:ro {remote} "
                 f"curl --cacert /tmp/ca.crt -sS -o /dev/null -w '%{{http_code}}' https://{REGISTRY_HOST}/v2/")
        ran = in_agent(engine, p, "guest", reach)
        assert ran.returncode == 0 and ran.stdout.strip() == "200", f"{ran.stdout}\n{ran.stderr[-3000:]}\n{log_of(engine, p, 'guest')}"

        # the home outlives the container, and the file is written again at the next start, keeping what the agent put in it
        kept = in_agent(engine, p, "guest", """jq 'del(.proxies) | .auths = {"registry.example": {"auth": "dXNlcjpwYXNz"}}' ~/.docker/config.json >/tmp/c \
            && cat /tmp/c >~/.docker/config.json""")
        assert kept.returncode == 0, kept.stderr
        p.ok("restart", "guest", timeout=300)
        wait_for_daemon(engine, p, "guest")
        config = docker_config(engine, p, "guest", lambda c: "proxies" in c)
        assert config["auths"] == {"registry.example": {"auth": "dXNlcjpwYXNz"}}, config
        assert config["proxies"]["default"]["httpsProxy"] == expected, config
        # the daemon starts again, though the pid files of the last start are still there
        ran = in_agent(engine, p, "guest", reach)
        assert ran.returncode == 0 and ran.stdout.strip() == "200", f"{ran.stdout}\n{ran.stderr[-3000:]}\n{log_of(engine, p, 'guest')}"


def test_under_kata_with_only_drop_capabilities_false_the_daemon_does_not_start(project, engine, egzo, kata):
    p = project
    image = engine.docker_harness_image("claude-code", egzo.binary)
    p.write(document(image, {"name": kata}, drop_capabilities=False))
    p.up(timeout=900)
    assert p.sh("agent spawn docker plain", timeout=300).returncode == 0

    deadline = time.monotonic() + 90
    while "no Docker daemon" not in in_agent(engine, p, "plain", "cat /tmp/egzo-docker.log").stdout:
        if time.monotonic() > deadline:
            pytest.fail(f"the entrypoint did not give up on the daemon:\n{log_of(engine, p, 'plain')}")
        time.sleep(1)
    assert in_agent(engine, p, "plain", "docker version").returncode != 0

