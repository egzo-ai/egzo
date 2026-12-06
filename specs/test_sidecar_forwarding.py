# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The sidecars an agent shares a network with route nothing for it. The proxy, the control sidecar and an instance's relay are each on
the agent's internal network and on one of their own (the egress network, which reaches the internet and the host, the control network,
the network for local ports). A sidecar that forwarded IP packets would be a router out of the agent's network: an agent that may send raw
frames (root in a template that keeps its capabilities, or any runtime that hands it NET_RAW) addresses one to the sidecar's MAC address
with a destination on the sidecar's other network, and the sidecar passes it on. Every sidecar starts with forwarding off.

One project for the module, with a template that keeps its capabilities and declares a port, so that its instance has a relay."""

import json
import secrets
import time

import pytest

from conftest import LABEL_PREFIX
from support import custom, spec

SIDECARS = ("proxy", "control", "relay")

# Sends one UDP datagram as a raw Ethernet frame: to the MAC address of a sidecar, for an address beyond it. argv: the agent's interface,
# its MAC and IPv4 address, the sidecar's MAC, the destination address and port, the payload. Prints "sent" or why it could not.
SEND_FRAME = r"""
import socket, struct, sys
ifname, src_mac, src_ip, dst_mac, dst_ip, port, payload = sys.argv[1:]
payload = payload.encode()
udp = struct.pack("!HHHH", 40000, int(port), 8 + len(payload), 0) + payload
header = struct.pack("!BBHHHBBH4s4s", 0x45, 0, 20 + len(udp), 0, 0x4000, 64, 17, 0, socket.inet_aton(src_ip), socket.inet_aton(dst_ip))
total = sum(struct.unpack("!10H", header))
while total >> 16:
    total = (total & 0xFFFF) + (total >> 16)
header = header[:10] + struct.pack("!H", ~total & 0xFFFF) + header[12:]
frame = bytes.fromhex(dst_mac.replace(":", "")) + bytes.fromhex(src_mac.replace(":", "")) + b"\x08\x00" + header + udp
try:
    s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
    s.bind((ifname, 0))
    for _ in range(3):
        s.send(frame)
    print("sent")
except OSError as e:
    print("not sent:", e)
"""

# Prints every UDP datagram it receives on port 9999, one per line.
LISTEN = r"""
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind(("0.0.0.0", 9999))
while True:
    data, _ = s.recvfrom(4096)
    print(data.decode(errors="replace"), flush=True)
"""


@pytest.fixture(scope="module")
def project(shared_project, engine):
    image = engine.agent_image()
    shared_project.up(spec(local_ports={"bind": "127.0.0.1", "max_exposed": 1}, agents={
        "router": custom(image, drop_capabilities=False, ports={"site": "8080/http"}),
    }))
    shared_project.spawn("router", "mallory")
    return shared_project


def sidecars(engine, project):
    found = {}
    for container in engine.containers(project.name):
        kind = container.labels.get(f"{LABEL_PREFIX}kind")
        if kind in SIDECARS:
            found[kind] = container
    assert sorted(found) == sorted(SIDECARS)
    return found


def networks(container):
    return container.raw["NetworkSettings"]["Networks"]


@pytest.fixture(scope="module")
def listener(project, engine):
    """A container on each sidecar's own network, which records what reaches it there. Not egzo's: removed before the project goes down."""
    own = {
        "proxy": f"{project.name}_egress",
        "control": f"{project.name}_control",
        "relay": f"{project.name}_local_ports",
    }
    name = f"{project.name}-listener-{secrets.token_hex(3)}"
    started = engine.run("run", "-d", "--name", name, "--network", own["proxy"], engine.agent_image(), "python3", "-u", "-c", LISTEN)
    assert started.returncode == 0, started.stderr
    try:
        for kind in ("control", "relay"):
            joined = engine.run("network", "connect", own[kind], name)
            assert joined.returncode == 0, joined.stderr
        yield name, own
    finally:
        engine.run("rm", "-f", name)


def test_no_sidecar_forwards_ip_packets(project, engine):
    for kind, container in sidecars(engine, project).items():
        # each interface's own setting too: proxy and control join an instance's network after they start, and an interface takes
        # its setting when it is added. One "path:value" line per file: sysbox serves some of /proc/sys without a final newline, which
        # cat would run into the next file's value
        read = engine.exec(container.name, "sh", "-c",
                           "grep -H . /proc/sys/net/ipv4/ip_forward /proc/sys/net/ipv4/conf/*/forwarding;"
                           " grep -H . /proc/sys/net/ipv6/conf/*/forwarding 2>/dev/null || true")
        assert read.returncode == 0, read.stderr
        settings = dict(line.rsplit(":", 1) for line in read.stdout.splitlines())
        assert "/proc/sys/net/ipv4/ip_forward" in settings, read.stdout
        forwarding = {path: value for path, value in settings.items() if value != "0"}
        assert not forwarding, f"{kind} forwards IP packets: {forwarding}"


def test_an_agent_that_sends_raw_frames_cannot_route_them_through_a_sidecar(project, engine, listener):
    name, own = listener
    agent = engine.instance(project.name, "mallory")
    agent_network = f"{project.name}_mallory"
    mine = networks(agent)[agent_network]
    seen_listener = engine.inspect(name)["NetworkSettings"]["Networks"]
    attempts = {}
    for kind, container in sidecars(engine, project).items():
        sidecar = json.loads(engine.run("inspect", container.name).stdout)[0]["NetworkSettings"]["Networks"][agent_network]
        token = f"through-{kind}-{secrets.token_hex(4)}"
        # as root in the agent's container: what an agent with sudo in a template that keeps its capabilities is
        sent = engine.run("exec", "-u", "0", agent.name, "python3", "-c", SEND_FRAME, "eth0", mine["MacAddress"], mine["IPAddress"],
                          sidecar["MacAddress"], seen_listener[own[kind]]["IPAddress"], "9999", token)
        attempts[kind] = (token, sent.stdout.strip() or sent.stderr.strip())
    time.sleep(2)
    received = engine.run("logs", name).stdout.split()
    routed = {kind: outcome for kind, (token, outcome) in attempts.items() if token in received}
    assert not routed, f"a sidecar routed the agent's frames to its other network: {routed}"
