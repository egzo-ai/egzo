# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The `jobs:` section of the project file (#362, #363): a map of job templates, each a kind of one-off privileged job an agent
may ask to run, with the secrets and services a request of it may name, what each is, and how its container runs. An agent
template's own `jobs:` lists the job templates its agents may request, like `spawns:`. These specs are about the file and
`egzo project check`; requesting a job, approving one and running a container are the later specs of the jobs stack."""

import pytest

from support import SECRET_KEY, custom, spec

GH_TOKEN = {"GH_TOKEN": "a-token"}
JOB_ENV = {**GH_TOKEN, "DEPLOY_KEY": "a-key", "PROD_DB_URL": "postgres://db"}

PROD = {"services": {"db": {
    "hosts": ["db.example.com"], "placeholder": "DB_URL", "headers": ["X-Key"], "credential": "env/PROD_DB_URL"}}}


def document(**job):
    """A project with one job template, `prod-deploy`, that `coder` may request, and a `prod` profile it runs under. A spec
    changes one key of the job template (None removes it)."""
    section = {
        "image": "alpine:3",
        "egress": "prod",
        "secrets": {"env/DEPLOY_KEY": "SSH private key for deploy@prod, PEM"},
        "services": {"db": "the production database"},
    }
    for key, value in job.items():
        if value is None:
            section.pop(key, None)
        else:
            section[key] = value
    return spec(
        egress={"default": {"services": {"github": "env/GH_TOKEN"}}, "prod": PROD},
        agents={"coder": custom("alpine", jobs=["prod-deploy"])},
        jobs={"prod-deploy": section},
    )


@pytest.mark.smoke
def test_a_job_template_resolves_its_allowlists_and_defaults(project):
    resolved = project.resolved(document())
    job = resolved["jobs"]["prod-deploy"]
    assert job["image"] == "alpine:3"
    assert job["timeout"] == "10m", "timeout defaults to ten minutes"
    assert job["egress"] == "prod", "the job's own profile, which a request does not choose"
    assert job["secrets"] == {"env/DEPLOY_KEY": "SSH private key for deploy@prod, PEM"}
    assert job["services"] == {"db": "the production database"}
    assert "runtime" not in job, "none: the engine's default runtime"
    assert resolved["agents"]["coder"]["jobs"] == ["prod-deploy"], "what the template's agents may request"
    assert "jobs" not in project.resolved(spec(agents={"coder": custom("alpine")})), "no jobs section, no job"
    assert "jobs" not in project.resolved(spec(agents={"coder": custom("alpine")}))["agents"]["coder"], "none, none requested"


def test_a_job_template_takes_a_build_like_a_templates(project):
    context = project.mkdir("jobctx")
    (context / "Dockerfile").write_text("FROM alpine:3\n")
    resolved = project.resolved(document(image=None, build="./jobctx"))
    job = resolved["jobs"]["prod-deploy"]
    assert job["build"] == {"context": "./jobctx", "dockerfile": "Dockerfile"}
    assert "image" not in job, "the build makes the image"

    resolved = project.resolved(document(image=None, build={"context": "./jobctx", "target": "run", "args": {"A": "1"}}))
    assert resolved["jobs"]["prod-deploy"]["build"] == {"context": "./jobctx", "dockerfile": "Dockerfile", "args": {"A": "1"}, "target": "run"}


def test_a_job_template_refuses_build_and_image_together_and_a_missing_context(project):
    context = project.mkdir("jobctx")
    (context / "Dockerfile").write_text("FROM alpine:3\n")
    result = project.config(document(build="./jobctx"))
    assert result.returncode != 0, result.stdout
    assert 'job "prod-deploy": build and image exclude each other' in result.stderr, result.stderr

    result = project.config(document(image=None, build="./nowhere"))
    assert result.returncode != 0, result.stdout
    assert "./nowhere" in result.stderr, result.stderr


def test_a_job_template_resolves_and_validates_its_resources_like_a_templates(project):
    resolved = project.resolved(document(resources={"cpus": 1.5, "memory": "512m", "pids": 64}))
    assert resolved["jobs"]["prod-deploy"]["resources"] == {"cpus": 1.5, "memory": "512m", "pids": 64}
    assert "resources" not in project.resolved(document())["jobs"]["prod-deploy"]
    result = project.config(document(runtime="kata", resources={"cpus": 2}))
    assert result.returncode != 0, result.stdout
    assert 'job "prod-deploy": resources.cpus needs resources.memory when a template names a runtime (kata)' in result.stderr, result.stderr
    assert project.resolved(document(runtime="kata", resources={"cpus": 2, "memory": "2g"}))
    assert project.resolved(document(resources={"cpus": 2})), "without a runtime, a CPU limit alone is fine"


def test_a_job_template_defaults_to_the_default_egress_profile(project):
    resolved = project.resolved(document(egress=None, services={}))
    assert resolved["jobs"]["prod-deploy"]["egress"] == "default"


def test_a_jobs_secret_is_declared_by_its_list_and_read_like_every_other(project):
    """A job's secret needs no egress service to carry it: the job template's list is its declaration, so it is under the
    vault and `project check` reads it."""
    document_ = document()
    project.write(document_)
    resolved = project.resolved(document_)
    assert "DEPLOY_KEY" in resolved["vaults"]["env"]["secrets"]

    ok = project.sh("project check", env=JOB_ENV)
    assert ok.returncode == 0, ok.stdout + ok.stderr
    assert any(line.startswith("ok") and "env/DEPLOY_KEY" in line for line in ok.stdout.splitlines()), ok.stdout

    missing = project.sh("project check", env=GH_TOKEN)
    assert missing.returncode == 1
    [line] = [line for line in missing.stdout.splitlines() if "env/DEPLOY_KEY" in line]
    assert line.startswith("fail") and "missing" in line, line


def test_a_job_runtime_is_a_name_or_a_mapping_like_a_templates(project):
    for runtime in ("kata", {"name": "kata"}):
        resolved = project.resolved(document(runtime=runtime))
        assert resolved["jobs"]["prod-deploy"]["runtime"] == {"name": "kata"}, runtime


JOB_REFUSED = [
    ("no image", {"image": None}, "image is required"),
    ("an image with a space", {"image": "alpine 3"}, "not an image name"),
    ("a bad timeout", {"timeout": "soon"}, "timeout"),
    ("a negative timeout", {"timeout": "-1m"}, "timeout"),
    ("a runtime disk", {"runtime": {"name": "kata", "disk": "8GB"}}, "disk"),
    ("a negative CPU limit", {"resources": {"cpus": -1}}, "resources.cpus must not be negative"),
    ("an unreadable memory limit", {"resources": {"memory": "lots"}}, 'resources.memory "lots" is not a size like 512m or 4g'),
    ("a negative memory limit", {"resources": {"memory": "-4g"}}, 'resources.memory "-4g" is not a size like 512m or 4g'),
    ("a negative process limit", {"resources": {"pids": -1}}, "resources.pids must not be negative"),
    ("an unknown egress profile", {"egress": "ghost"}, 'egress profile "ghost"'),
    ("its own secret key", {"secrets": {SECRET_KEY["secret_key"]: "the key"}}, "secret key"),
    ("an unknown vault", {"secrets": {"ghost/K": "x"}}, 'unknown vault "ghost"'),
    ("a reference without a vault", {"secrets": {"DEPLOY_KEY": "x"}}, "invalid secret reference"),
    ("a secret without a description", {"secrets": {"env/DEPLOY_KEY": ""}}, "needs a description"),
    ("an unknown service", {"services": {"nope": "x"}}, '"nope" is not a service'),
    ("a service without a description", {"services": {"db": ""}}, "needs a description"),
    ("a service of another profile", {"egress": None}, 'is not a service the job\'s egress profile "default" declares'),
    # The capability settings are agent-only and are not for jobs.
    ("drop_capabilities", {"drop_capabilities": False}, 'unknown key "drop_capabilities"'),
    ("cap_add", {"cap_add": ["SYS_ADMIN"]}, 'unknown key "cap_add"'),
    ("security_opt", {"security_opt": ["seccomp=unconfined"]}, 'unknown key "security_opt"'),
    ("workspaces", {"workspaces": ["repo"]}, 'unknown key "workspaces"'),
    ("ports", {"ports": {"web": "8080/http"}}, 'unknown key "ports"'),
    ("the browser", {"browser": True}, 'unknown key "browser"'),
]


@pytest.mark.parametrize("name, change, says", JOB_REFUSED, ids=[case[0] for case in JOB_REFUSED])
def test_a_job_template_refuses_what_cannot_work(project, name, change, says):
    result = project.config(document(**change))
    assert result.returncode != 0, result.stdout
    assert says in result.stderr, result.stderr


def test_a_job_service_needs_a_credential(project):
    """A job gets a stand-in for a service, swapped for the service's credential: a service nothing binds would give it nothing."""
    profiles = {"default": {"services": {"github": "env/GH_TOKEN"}},
                "prod": {"services": {"bare": {"hosts": ["x.example.com"]}}}}
    result = project.config(spec(
        egress=profiles,
        agents={"coder": custom("alpine", jobs=["prod-deploy"])},
        jobs={"prod-deploy": {"secrets": {}, "services": {"bare": "a bare service"}, "image": "alpine:3", "egress": "prod"}},
    ))
    assert result.returncode != 0, result.stdout
    assert '"bare" is declared without a credential' in result.stderr, result.stderr


def test_an_agents_jobs_list_names_job_templates_of_the_project(project):
    for jobs, says in (
        (["mail"], 'agent "coder": jobs "mail", which is not a job template of this project'),
        (["prod-deploy", "prod-deploy"], 'agent "coder": jobs "prod-deploy" twice'),
    ):
        document_ = document()
        document_["agents"]["coder"]["jobs"] = jobs
        result = project.config(document_)
        assert result.returncode != 0, result.stdout
        assert says in result.stderr, result.stderr


@pytest.mark.parametrize("jobs", [{}, None], ids=["an empty map", "null"])
def test_no_jobs_section_means_no_job(project, jobs):
    """`jobs: {}` and `jobs:` are no jobs section: nothing resolves, and no agent may request one."""
    resolved = project.resolved(spec(agents={"coder": custom("alpine")}, jobs=jobs))
    assert "jobs" not in resolved, "no jobs section, no job"
    assert "jobs" not in resolved["agents"]["coder"]


def test_an_agents_jobs_list_needs_a_top_level_jobs_section(project):
    result = project.config(spec(agents={"coder": custom("alpine", jobs=["deploy"])}))
    assert result.returncode != 0, result.stdout
    assert 'agent "coder": jobs "deploy", which is not a job template of this project' in result.stderr


def test_a_job_refuses_an_oauth_service(project):
    """A job has no sign-in, so the proxy would have no token to put in its stand-in's place."""
    document_ = document(services={"login": "the team's sign-in"})
    document_["egress"]["prod"]["services"]["login"] = {
        "hosts": ["example.com"], "credential": {"method": "oauth", "token_url": "https://example.com/token"}}
    result = project.config(document_)
    assert result.returncode != 0, result.stdout
    assert "is an OAuth service" in result.stderr, result.stderr


def test_check_warns_about_a_job_runtime_the_engine_does_not_have(project, engine):
    if engine.cli == "podman":
        pytest.skip("on Podman egzo refuses a runtime instead (the spec below)")
    project.write(document(runtime="egzo-spec-no-such-runtime"))
    result = project.sh("project check", env=JOB_ENV)
    assert result.returncode == 0, result.stdout + result.stderr
    lines = [line for line in result.stdout.splitlines()
             if line.startswith("warn") and "egzo-spec-no-such-runtime" in line and "prod-deploy" in line]
    assert len(lines) == 1 and lines[0].startswith('warn job "prod-deploy":'), result.stdout


def test_on_podman_check_and_up_refuse_a_job_runtime(live_project, engine):
    if engine.cli != "podman":
        pytest.skip("a spec of Podman, whose Docker API ignores the runtime a container asks for")
    p = live_project
    p.write(document(runtime="runc"))
    check = p.sh("project check", env=JOB_ENV)
    assert check.returncode == 1, check.stdout
    refused = [line for line in check.stdout.splitlines() if line.startswith('fail job "prod-deploy":')]
    assert refused and "Podman" in refused[0] and "containers/podman#30082" in refused[0], check.stdout
    up = p.run("project", "up", timeout=300)
    assert up.returncode != 0
    assert "prod-deploy" in up.stderr and "containers/podman#30082" in up.stderr, up.stderr
