# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Stale instances: an instance whose template changed since it was spawned.

Stale is judged by the CLI against the templates in egzo.yaml (what `up` would publish); a tool that has no file (the hub) judges
against the templates `up` last published. Spawn always uses the published ones. `ps` marks a stale instance, and `project up` recreates
it on its data (test_agent_recreate.py): it stays the same instance. What an instance would lose by it, because it runs or would not see all its
files any more, takes `--force`, and without it `up` changes nothing. `agent rm --stale` removes them instead. The project is up for the whole module with templates `coder` and `reviewer`;
a spec changes the file, looks, and after it the file and the instances are as they were."""

import json

import pytest

from conftest import LABEL_PREFIX
from support import custom, spec


class Templates:
    """The project file of the module, with a change that a spec applies and the module takes back."""

    def __init__(self, project, image):
        self.project = project
        self.image = image
        project.mkdir("prompts")
        (project.root / "prompt.md").write_text("be brief\n")
        self.original()
        project.up(self.document())

    def document(self, coder_env="1", reviewer_env=None, prompt=True, egress="example.com", scratch=("scratch",), coder=True, services=None, profile=None):
        agents = {"reviewer": custom(self.image, env={"R": reviewer_env} if reviewer_env else {})}
        if coder:
            agents["coder"] = custom(self.image, env={"V": coder_env}, workspaces=list(scratch), **({"prompt": "./prompt.md"} if prompt else {}))
        workspaces = {name: {} for name in ("scratch", "docs")}
        profiles = {"default": {"allow": [egress], **({"services": services} if services else {})}}
        if coder and profile:  # one that no other template names
            agents["coder"]["egress"], profiles[profile] = profile, {"allow": [egress]}
        return spec(egress=profiles, workspaces=workspaces, agents=agents)

    def original(self):
        (self.project.root / "prompt.md").write_text("be brief\n")
        self.project.write(self.document())

    def change(self, **fields):
        self.project.write(self.document(**fields))

    def stale(self):
        return sorted(name for name, row in self.project.ps().items() if row["STALE"] == "stale")


@pytest.fixture(scope="module")
def templates(shared_project, engine):
    return Templates(shared_project, engine.agent_image())


@pytest.fixture(autouse=True)
def as_the_module_left_it(templates):
    templates.project.retire()
    templates.original()
    templates.project.up()
    yield


def variable(engine, project, name, key):
    return dict(item.split("=", 1) for item in engine.instance(project.name, name).raw["Config"]["Env"]).get(key)


def ids(engine, project):
    return {name: engine.instance(project.name, name).raw["Id"] for name in project.instance_names()}


def test_editing_a_template_makes_its_instances_stale_and_up_recreates_them_on_their_data(templates, engine):
    p = templates.project
    p.spawn("coder")
    p.spawn("coder", "resting")
    p.spawn("reviewer")
    assert engine.exec(p.container("coder-1"), "sh", "-c", "echo kept > /home/agent/note").returncode == 0
    p.ok("message send coder-1", "still to do")
    p.ok("stop resting")
    assert templates.stale() == [] and "recreate" not in p.ok("project up --dry-run").stdout

    templates.change(coder_env="2")
    assert templates.stale() == ["coder-1", "resting"], "only the instances of the edited template"
    assert p.ps_json()["coder-1"]["stale"] is True and p.ps_json()["reviewer-1"]["stale"] is False
    before, labels = ids(engine, p), engine.instance(p.name, "coder-1").labels
    dry = p.sh("project up --dry-run")
    assert dry.returncode == 1, dry.stderr
    assert [line for line in dry.stdout.splitlines() if "recreate" in line] == ["would recreate coder-1 (running)", "would recreate resting"]
    assert "--force" in dry.stderr
    assert ids(engine, p) == before

    drift = p.sh("project check", env={"ANTHROPIC_API_KEY": "a", "GITHUB_TOKEN": "b", "DEPLOY_TOKEN": "c"})
    assert drift.returncode == 0, "drift is shown but is not an error"
    assert any(line.startswith("warn") and "up --dry-run" in line for line in drift.stdout.splitlines()), drift.stdout

    refused = p.sh("project up")
    assert refused.returncode != 0 and "coder-1: running" in refused.stderr and "resting" not in refused.stderr
    assert "--force" in refused.stderr and "--no-recreate" in refused.stderr
    assert ids(engine, p) == before and "would publish" in p.sh("project up --dry-run").stdout, "nothing is changed"

    said = p.up(None, "--force").stdout
    assert "recreate coder-1" in said and "recreate resting" in said and "reviewer-1" not in said
    after = ids(engine, p)
    assert after["reviewer-1"] == before["reviewer-1"] and after["coder-1"] != before["coder-1"] and after["resting"] != before["resting"]
    assert templates.stale() == [] and variable(engine, p, "coder-1", "V") == "2" == variable(engine, p, "resting", "V")
    assert engine.exec(p.container("coder-1"), "cat", "/home/agent/note").stdout == "kept\n"
    now = engine.instance(p.name, "coder-1").labels
    assert now[f"{LABEL_PREFIX}instance-id"] == labels[f"{LABEL_PREFIX}instance-id"], "the same instance"
    assert now[f"{LABEL_PREFIX}template-hash"] != labels[f"{LABEL_PREFIX}template-hash"], "the template hash changes when the template does"
    assert "still to do" in p.ok("message ls").stdout
    assert p.ps()["resting"]["STATE"] != "running", "a stopped instance stays stopped"
    assert "nothing to do" in p.up().stdout


def test_up_recreates_a_stopped_instance_that_keeps_all_its_files_without_asking(templates, engine):
    p = templates.project
    p.spawn("coder")
    p.ok("stop coder-1")
    before = ids(engine, p)
    templates.change(coder_env="2")
    assert "--force" not in p.sh("project up --dry-run").stderr
    p.up()
    assert ids(engine, p) != before and templates.stale() == []


def test_an_instance_up_leaves_reaches_what_its_template_allows_now(templates, engine):
    """Its template names another egress profile, and no template the one it was bound to."""
    p = templates.project

    def reaches():
        reached = engine.exec(p.container("coder-1"), "curl", "-sS", "-m", "20", "-o", "/dev/null", "-w", "%{http_connect}", "https://example.com/")
        return reached.stdout

    templates.change(profile="former")
    p.up()
    p.spawn("coder")
    assert reaches() == "200"
    templates.change(profile="latter", coder_env="2")
    p.up(None, "--no-recreate")
    assert templates.stale() == ["coder-1"] and reaches() == "200"


def test_no_recreate_leaves_stale_instances_and_the_filters_of_rm_clear_them(templates, engine):
    p = templates.project
    p.spawn("coder")
    p.spawn("reviewer")
    p.spawn("reviewer")
    before = ids(engine, p)
    templates.change(coder_env="2")
    p.ok("project up --no-recreate", timeout=300)
    assert ids(engine, p) == before and templates.stale() == ["coder-1"]
    assert engine.instance(p.name, "coder-1").raw["State"]["Running"], "it runs on beside the new templates"
    assert variable(engine, p, p.spawn("coder"), "V") == "2", "which a spawn uses"

    p.ok("stop reviewer-1")
    why = p.ok("agent rm --stopped --stale --dry-run").stdout
    assert "would remove coder-1" in why and "stale" in why and p.instance_names() == ["coder-1", "coder-2", "reviewer-1", "reviewer-2"]
    p.ok("agent rm --stopped --stale --yes")
    assert p.instance_names() == ["coder-2", "reviewer-2"], "the filters add up"


def test_an_instance_that_cannot_be_recreated_is_left_as_it_was_and_the_others_are_recreated(templates, engine):
    p = templates.project
    p.spawn("coder")
    p.spawn("reviewer")
    before = ids(engine, p)
    document = templates.document(reviewer_env="2")
    document["agents"]["coder"]["image"] = f"{p.name}-no-such-image:spec"
    p.write(document)
    failed = p.sh("project up --force", timeout=300)
    assert failed.returncode != 0 and "coder-1" in failed.stderr and "no-such-image" in failed.stderr
    after = ids(engine, p)
    assert after["coder-1"] == before["coder-1"] and engine.instance(p.name, "coder-1").raw["State"]["Running"]
    assert after["reviewer-1"] != before["reviewer-1"] and variable(engine, p, "reviewer-1", "R") == "2"


def test_what_makes_an_instance_stale_and_what_does_not(templates, engine):
    p = templates.project
    p.spawn("coder")
    p.spawn("reviewer")

    templates.change(reviewer_env="2")
    assert templates.stale() == ["reviewer-1"], "changing another template does not make coder-1 stale"
    templates.original()

    (p.root / "prompt.md").write_text("be verbose\n")
    assert templates.stale() == ["coder-1"], "a changed prompt"
    (p.root / "prompt.md").write_text("be brief\n")

    templates.change(egress="example.org")
    assert templates.stale() == [], "the policy is the proxy's: allowing another host leaves the instances as they are"
    templates.change(services={"docs": {"hosts": ["example.net"], "inspect": True}})
    assert templates.stale() == [], "nor does a service that gives the agent nothing of its own"
    templates.change(services={"site": {"hosts": ["example.net"], "credential": "env/SITE_SECRET", "placeholder": "SITE_PASSWORD", "fields": ["password"]}})
    assert sorted(templates.stale()) == ["coder-1", "reviewer-1"], "a placeholder is a variable in the container: it has to be made again"
    templates.original()

    templates.change(scratch=("scratch", "docs"))
    assert templates.stale() == ["coder-1"], "a changed list of workspaces, for the template that lists them"
    templates.original()
    assert templates.stale() == []

    templates.change(coder=False)
    assert templates.stale() == ["coder-1"], "an instance of a template that left the file"
    left = p.up()
    assert "coder-1" in left.stderr and "--remove-orphans" in left.stderr and "reviewer-1" not in left.stderr
    assert engine.instance(p.name, "coder-1").raw["State"]["Running"], "an orphan stays, with a warning"
    assert "would remove coder-1 (running)" in p.sh("project up --remove-orphans --dry-run").stdout
    refused = p.sh("project up --remove-orphans")
    assert refused.returncode != 0 and "coder-1: running" in refused.stderr and "coder-1" in p.instance_names()
    assert "--no-recreate" not in refused.stderr, "it would not help"
    p.ok("project up --remove-orphans --force", timeout=300)
    assert p.instance_names() == ["reviewer-1"] and engine.volume_exists(p.home_volume("coder-1")), "its data stays"
    p.ok("agent rm coder-1")
    gone = p.sh("agent spawn coder")
    assert gone.returncode != 0 and "coder" in gone.stderr, "the template is gone"
    assert p.ps()["reviewer-1"]["STALE"] == ""


def test_down_clears_what_was_stale_and_a_name_that_was_an_instance_starts_clean(live_project, engine, agent_image):
    p = live_project
    p.up(spec(agents={"coder": custom(agent_image, env={"V": "1"}, workspaces=[])}, workspaces={}))
    p.spawn("coder", "coder-1")
    p.spawn("coder", "ghost")
    assert engine.exec(engine.instance(p.name, "coder-1").name, "sh", "-c", "echo gone > /tmp/marker").returncode == 0
    p.ok("message send ghost", "unfinished business")
    token = dict(i.split("=", 1) for i in engine.instance(p.name, "ghost").raw["Config"]["Env"])["EGZO_TOKEN"]

    p.write(spec(agents={"coder": custom(agent_image, env={"V": "2"}, workspaces=[])}, workspaces={}))  # coder-1 is stale now
    p.ok("stop control")
    p.ok("project down --force --volumes")  # control is not running: nothing could unregister the agents
    assert engine.resources(p.name) == []
    p.up()
    assert engine.instances(p.name) == []
    assert not [r for r in engine.resources(p.name) if r.name.endswith("-home")], "down --volumes left a home volume"

    refused = p.sh("message send coder-1 anyone there?")
    assert refused.returncode != 0 and "coder-1" in refused.stderr, "a name that was an instance no longer takes messages"
    assert p.spawn("coder", "coder-1") == "coder-1"
    p.spawn("coder", "ghost")
    assert engine.exec(engine.instance(p.name, "coder-1").name, "sh", "-c", "test ! -e /tmp/marker").returncode == 0
    assert "unfinished business" not in p.ok("message ls").stdout
    new = dict(i.split("=", 1) for i in engine.instance(p.name, "ghost").raw["Config"]["Env"])
    assert new["EGZO_TOKEN"] != token and new["V"] == "2", "the new instance has a token of its own and the new template"
    assert "stale" not in p.ok("project up --dry-run").stdout
