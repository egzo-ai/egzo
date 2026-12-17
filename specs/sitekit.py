# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The public sites the specs reach through the proxy, served by the specs themselves, so that no spec needs the internet (#105, #451).

`fixtures/local_site.py` runs in a container on the project's egress network, under the names HOSTS (network aliases), with a
certificate of a test CA. The project trusts that CA for the TLS the proxy makes upstream and lets those names resolve to a private
address (`proxy.upstream`, a setting operators use for an internal CA and internal hosts), so the proxy reaches the stand-in exactly as it
would reach the real site: through its policy, its audit trail and its certificate check. Nothing in egzo knows it is a spec.

    make_certificates(p.root)  # before `up`: stub-ca.pem, stub.crt, stub.key in the project's directory
    p.up(spec(proxy=upstream(), ...))
    with serving(engine, p) as site:  # after `up`: the egress network exists
        ...

The site must be gone before `project down`, which removes the egress network: `serving` removes it when its block ends, before the
project fixture's own teardown."""

import json
import time
from contextlib import contextmanager
from pathlib import Path

import pytest

import oauthkit

FIXTURES = Path(__file__).parent / "fixtures"
HOSTS = ("example.com", "www.example.com", "example.org", "httpbin.org", "httpbingo.org")
LOG = "/tmp/site.log"


def make_certificates(root, also=()):
    """The test CA and the site's certificate, for HOSTS and the names in also (another stand-in of the same project, which then
    serves the same stub.crt)."""
    oauthkit.make_certificates(root, (*HOSTS, *also))


def upstream(also=()):
    """The project's `proxy` section: trust the test CA upstream, and let HOSTS (and also) be private addresses."""
    return {"upstream": {"ca": "./stub-ca.pem", "private_hosts": [*HOSTS, *also]}}


class Site:
    def __init__(self, engine, project, name="local-site"):
        self.engine, self.project = engine, project
        self.container = f"{project.name}-{name}"

    def start(self):
        engine = self.engine
        aliases = [flag for host in HOSTS for flag in ("--network-alias", host)]
        started = engine.run("run", "-d", "--name", self.container, "--network", f"{self.project.name}_egress", *aliases,
                             engine.agent_image(), "sleep", "infinity")
        assert started.returncode == 0, started.stderr
        for source in ("stub.crt", "stub.key"):
            engine.put_file(self.container, self.project.root / source, f"/tmp/{source}")
        engine.put_file(self.container, FIXTURES / "local_site.py", "/tmp/local_site.py")
        engine.exec(self.container, "python3", "/tmp/local_site.py", "/tmp/stub.crt", "/tmp/stub.key", LOG, detach=True)
        for _ in range(100):
            if engine.exec(self.container, "python3", "-c", "import socket; socket.create_connection(('127.0.0.1', 443), 1).close()").returncode == 0:
                return self
            time.sleep(0.2)
        pytest.fail("the local HTTPS site did not start")

    def stop(self):
        self.engine.run("rm", "-f", self.container)

    def requests(self):
        """What reached the site, in order: method, host, path, headers and form of each request."""
        log = self.engine.exec(self.container, "cat", LOG).stdout
        return [json.loads(line) for line in log.splitlines() if line.strip()]


@contextmanager
def serving(engine, project, name="local-site"):
    site = Site(engine, project, name).start()
    try:
        yield site
    finally:
        site.stop()
