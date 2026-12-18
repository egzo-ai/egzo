# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""An agent as the control sidecar sees it, and a team of agents sharing one project.

A spec that talks to the control sidecar does it from inside an agent's container, with that agent's own credentials, the way
a harness's tool calls do. `Agent.call` is one such request, `Agent.calls` several in one `exec` (a flood of fifty requests
costs one docker call, not fifty). `Team` is a project brought up once for a whole module, with agents spawned in it."""

import json
import re
import shlex

from conftest import LABEL_PREFIX
from support import spec, custom

ID = re.compile(r"^m[0-9a-f]{32}$")
END = "@@END@@"


class Agent:
    def __init__(self, engine, project, name):
        self.engine = engine
        self.project = project
        self.name = name
        self._container_name = None

    def __repr__(self):
        return self.name

    @property
    def address(self):
        """The agent's address as a person or another agent types it: agent:<name>."""
        return f"agent:{self.name}"

    @property
    def id(self):
        """The instance's durable id (ai.egzo.instance-id)."""
        return self.container.labels[f"{LABEL_PREFIX}instance-id"]

    @property
    def id_address(self):
        """The agent's stored reference: agent:<instance id>."""
        return f"agent:{self.id}"

    @property
    def container(self):
        return self.engine.instance(self.project.name, self.name)

    def exec(self, script):
        # The container of an instance keeps its name for as long as the instance lives, so it is looked up once: finding it
        # lists and inspects every container of the project.
        if self._container_name is None:
            self._container_name = self.container.name
        return self.engine.exec(self._container_name, "sh", "-c", script)

    def token(self):
        return dict(i.split("=", 1) for i in self.container.raw["Config"]["Env"])["EGZO_TOKEN"]

    @staticmethod
    def _is_connect_timeout(result):
        """Whether curl could not connect or timed out talking to control (exit 7 or 28)."""
        return result.returncode in (7, 28) or bool(re.search(r"curl: \((?:7|28)\)|curl exit (?:7|28)\b", result.stderr))

    def _diagnostics(self):
        """What both sides looked like when an agent-to-control call timed out. Best effort: this never replaces the assertion."""
        sections = []

        def section(title, read):
            try:
                value = read()
            except Exception as error:  # noqa: BLE001 - a diagnostic must not replace the failure it explains
                value = f"(unreadable: {error!r})"
            sections.append(f"{title}:\n{value}")

        def inside_agent():
            script = (
                "echo '== ip neigh =='; ip neigh 2>&1 || cat /proc/net/arp 2>&1; "
                "echo '== ip route =='; (ip route 2>&1 || true); "
                "echo '== /etc/hosts =='; cat /etc/hosts 2>&1; "
                "echo '== curl -v control /healthz =='; curl -v -m 5 \"$EGZO_CONTROL_URL/healthz\" 2>&1"
            )
            result = self.exec(script)
            return f"exit {result.returncode}\nstdout:\n{result.stdout}\nstderr:\n{result.stderr}"

        def names():
            control_name = f"{self.project.name}-control-1"
            agent_name = self._container_name or self.project.container(self.name)
            try:
                for resource in self.engine.containers(self.project.name):
                    if resource.labels.get(f"{LABEL_PREFIX}service") == "control":
                        control_name = resource.name
                    elif resource.labels.get(f"{LABEL_PREFIX}kind") == "agent" and resource.labels.get(f"{LABEL_PREFIX}instance") == self.name:
                        agent_name = resource.name
            except Exception:  # noqa: BLE001 - fall back to the conventional names
                pass
            return control_name, agent_name

        try:
            control_name, agent_name = names()
        except Exception:  # noqa: BLE001 - still gather the inside-agent half
            control_name, agent_name = f"{self.project.name}-control-1", f"{self.project.name}-{self.name}"

        def agent_networks():
            raw = self.engine.inspect(agent_name)
            return json.dumps(raw.get("NetworkSettings", {}).get("Networks"), indent=2, sort_keys=True, default=str)

        def control_inspect():
            raw = self.engine.inspect(control_name)
            agent_raw = self.engine.inspect(agent_name)
            agent_nets = agent_raw.get("NetworkSettings", {}).get("Networks") or {}
            control_nets = raw.get("NetworkSettings", {}).get("Networks") or {}
            if isinstance(agent_nets, dict):
                net_names = list(agent_nets)
            elif isinstance(agent_nets, list):
                net_names = [entry.get("Name") for entry in agent_nets if isinstance(entry, dict) and entry.get("Name")]
            else:
                net_names = []
            lines = [
                "state: " + json.dumps(raw.get("State"), sort_keys=True, default=str),
                "control on the agent's network(s):",
            ]
            for net in net_names:
                if isinstance(control_nets, dict):
                    info = control_nets.get(net)
                elif isinstance(control_nets, list):
                    info = next((entry for entry in control_nets if isinstance(entry, dict) and entry.get("Name") == net), None)
                else:
                    info = None
                lines.append(f"  {net}: {json.dumps(info, sort_keys=True, default=str)}")
                if isinstance(info, dict):
                    lines.append(f"    ip={info.get('IPAddress')} mac={info.get('MacAddress')} gateway={info.get('Gateway')}")
            if not net_names:
                lines.append("  (agent has no networks) control networks: " + json.dumps(control_nets, sort_keys=True, default=str))
            return "\n".join(lines)

        def control_logs():
            result = self.engine.run("logs", control_name)
            lines = result.stdout.splitlines() + result.stderr.splitlines()
            text = "\n".join(lines[-50:]) if lines else "(empty)"
            if result.returncode != 0:
                text += f"\n(logs exited {result.returncode})"
            return text

        section("inside agent", inside_agent)
        section(f"agent networks ({agent_name})", agent_networks)
        section(f"control inspect ({control_name})", control_inspect)
        section(f"control logs, last 50 lines ({control_name})", control_logs)
        return "\n".join(sections)

    def _failure(self, result, base):
        if self._is_connect_timeout(result):
            return f"{base}\n{self._diagnostics()}"
        return base

    def calls(self, *requests):
        """Each request is (verb, path) or (verb, path, body); returns [(status, json or text)], all from one exec."""
        script = []
        for verb, path, *body in requests:
            data = f" -H 'content-type: application/json' -d {shlex.quote(json.dumps(body[0]))}" if body and body[0] is not None else ""
            curl = (
                f'curl -sS -m 10 -w "\\n%{{http_code}}\\n{END}\\n" -u "$EGZO_AGENT:$EGZO_TOKEN" -X {verb} "$EGZO_CONTROL_URL{path}"{data}'
            )
            script.append(f'{curl}; code=$?; [ $code -eq 0 ] || echo "curl exit $code" >&2')
        result = self.exec("\n".join(script))
        out = result.stdout
        results = []
        for chunk in out.split(f"{END}\n")[:-1]:
            text, _, code = chunk.rstrip("\n").rpartition("\n")
            try:
                results.append((int(code), json.loads(text)))
            except ValueError:
                results.append((int(code or 0), text))
        assert len(results) == len(requests), self._failure(result, f"{out}stderr:\n{result.stderr}" if result.stderr else out)
        return results

    def call(self, verb, path, body=None):
        return self.calls((verb, path, body))[0]

    def get(self, message_id):
        """Fetch a message, which must succeed (it marks it fetched)."""
        code, body = self.call("GET", f"/v1/messages/{message_id}")
        assert code == 200, body
        return body

    def send(self, to, text, subject="A request", **fields):
        """`POST /v1/messages`: a new message from this agent, with a subject unless it is None. Returns (status, body)."""
        body = {"to": to, "text": text, **fields}
        if subject is not None:
            body["subject"] = subject
        return self.call("POST", "/v1/messages", body)

    def resolve(self, message_id, text="done", outcome="done"):
        return self.call("POST", f"/v1/messages/{message_id}/resolve", {"text": text, "outcome": outcome})

    def mcp(self, method, params=None):
        """A JSON-RPC call to the control sidecar's MCP endpoint."""
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params or {}})
        command = (
            'curl -sS -m 10 -u "$EGZO_AGENT:$EGZO_TOKEN" -X POST "$EGZO_CONTROL_URL/mcp" '
            f"-H 'content-type: application/json' -H 'accept: application/json, text/event-stream' -d {shlex.quote(body)}"
        )
        reply = self.exec(command)
        assert reply.returncode == 0, self._failure(reply, reply.stderr)
        return json.loads(reply.stdout)

    def tool(self, name, /, **arguments):
        return self.mcp("tools/call", {"name": name, "arguments": arguments})["result"]


class Team:
    """One project, up once, with a template `worker` (the custom harness on the spec agent image). Specs that can share
    agents use `coder` and `reviewer`; a spec that counts things (open requests, a rate limit, rows of `ps`) takes fresh
    ones with `pair()` or `spawn()`, so what other specs did cannot show in it."""

    def __init__(self, engine, project, image):
        self.engine = engine
        self.project = project
        project.up(spec(agents={"worker": custom(image)}))
        self.coder = self.spawn("coder")
        self.reviewer = self.spawn("reviewer")

    def spawn(self, name=None, template="worker"):
        return Agent(self.engine, self.project, self.project.spawn(template, name))

    def pair(self):
        return self.spawn(), self.spawn()

    def send(self, to, text, *flags):
        """`egzo message send TO TEXT`, which must succeed; returns the message id it prints."""
        return self.project.ok("message send", *flags, to, text).stdout.split()[1]

    def messages(self, *args):
        """`egzo message ls`, as {id: row}."""
        from support import table

        return {row["ID"]: row for row in table(self.project.ok("message ls", *args).stdout)}

    def events(self, *args):
        output = self.project.run("events", *args).stdout
        return [json.loads(line) for line in output.splitlines() if line.startswith("{")]

    def events_of(self, message_id, *types):
        """The events about one message (its own, and those that refer to it), oldest first."""
        return [e for e in self.events() if (e.get("id") == message_id or e.get("data", {}).get("re") == message_id) and (not types or e["type"] in types)]

    def container(self, service):
        """A sidecar's container (`control`, `proxy`)."""
        return next(c for c in self.engine.containers(self.project.name) if c.labels.get(f"{LABEL_PREFIX}service") == service)
