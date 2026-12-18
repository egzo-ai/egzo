# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""A job's proxy identity (#362, #365): the credential the proxy mints for one approved job, what it lets the job do under its
job template's egress profile, the one fetch of the secrets that request named, the stand-ins it gets for its approved services,
and its end. These specs drive the proxy's operator API themselves, the way the link will in #364/#366, and then make requests
from an agent's container with the job's credential: everything here is the proxy's behaviour. The spec that needs the link and
the job container says so and fails on them."""

import base64
import json

import pytest

from sitekit import make_certificates, serving, upstream
from support import custom, spec

# One id per spec: a job's credential lives in the proxy until the end of its run, and the module keeps the proxy up.
JOB = "01J00000000000000000000000"
HASH_JOB = "01J00000000000000000000010"
EGRESS_JOB = "01J00000000000000000000012"
REVOKED_JOB = "01J00000000000000000000013"
TWICE_JOB = "01J00000000000000000000014"
RELOAD_JOB = "01J00000000000000000000015"
LINK_JOB = "01J00000000000000000000016"
REQUEST = "a" * 64
OTHER_REQUEST = "b" * 64
JOB_SECRET = "deploy-key-value"
SERVICE_SECRET = "sk-spec-service-0123456789abcdef"
OTHER_SECRET = "sk-spec-other-0123456789abcdef"
SECRETS_PATH = "/v1/job/secrets"


def document(image, **job):
    """A project with a `coder` template that may request the job template `prod-deploy`, which runs under `jobnet` and may
    name the secret `env/DEPLOY_KEY` and the service `echo` (not `other`, though the profile has it)."""
    section = {
        "image": image,
        "egress": "jobnet",
        "secrets": {"env/DEPLOY_KEY": "SSH private key for deploy@prod, PEM"},
        "services": {"echo": "an echo service"},
        "timeout": "1m",
    }
    section.update(job)
    return spec(
        egress={"jobnet": {"services": {
            "echo": {"hosts": ["example.com"], "placeholder": "DEPLOY_TOKEN", "headers": ["X-Egzo-Secret"], "credential": "env/DEPLOY_TOKEN"},
            "other": {"hosts": ["example.org"], "placeholder": "OTHER_TOKEN", "headers": ["X-Other"], "credential": "env/OTHER_TOKEN"},
        }}},
        agents={"coder": custom(image, jobs=["prod-deploy"])},
        jobs={"prod-deploy": section},
        proxy=upstream(),  # example.com is the specs' own stand-in (sitekit.py)
    )


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    shared_project.env.update({"DEPLOY_KEY": JOB_SECRET, "DEPLOY_TOKEN": SERVICE_SECRET, "OTHER_TOKEN": OTHER_SECRET})
    make_certificates(shared_project.root)
    shared_project.up(document(engine.agent_image()))
    with serving(engine, shared_project):
        yield shared_project


@pytest.fixture(scope="module")
def coder(sandbox):
    """An agent's container, used here only as a place to make the HTTP requests a job's container will make."""
    return sandbox.spawn("coder")


def operator(engine, project, method, path, body=None):
    """One request to the proxy's operator API, the way the link calls it (inside the proxy's container)."""
    return engine.run("exec", "-i", f"{project.name}-proxy-1", "/egzo", "proxy", "request", method, path,
                      input=json.dumps(body) if body is not None else None)


def mint(engine, project, job=JOB, request=REQUEST, secrets=("env/DEPLOY_KEY",), services=("echo",), template="prod-deploy"):
    return operator(engine, project, "POST", "/jobs", {
        "job": job, "template": template, "request": request, "secrets": list(secrets), "services": list(services)})


def credential(engine, project, **kwargs):
    result = mint(engine, project, **kwargs)
    assert result.returncode == 0, f"mint failed: {result.stdout}{result.stderr}"
    return json.loads(result.stdout)


def fetch(engine, project, coder, token, job=JOB, request=REQUEST):
    """The job's one fetch, from a container: direct to the proxy with the job's credentials, the way HTTPS_PROXY would."""
    auth = base64.b64encode(f"{job}:{token}".encode()).decode()
    result = engine.exec(project.container(coder), "curl", "-sS", "-m", "25", "--noproxy", "*", "-X", "POST",
                         "-H", f"Proxy-Authorization: Basic {auth}", "-H", f"X-Egzo-Job-Request: {request}",
                         "-w", "\n%{http_code}", f"http://proxy:3128{SECRETS_PATH}")
    body, _, code = result.stdout.rpartition("\n")
    return int(code or 0), body


def audit(project, **match):
    """The proxy's audit events that match every named field, oldest first."""
    events = [json.loads(line) for line in project.ok("proxy log").stdout.splitlines() if line.startswith("{")]
    return [event for event in events if all(event.get(key) == value for key, value in match.items())]


@pytest.mark.smoke
def test_an_approved_job_fetches_its_secrets_once_and_the_audit_names_them(sandbox, engine, coder):
    job = credential(engine, sandbox)

    status, body = fetch(engine, sandbox, coder, job["token"])
    assert status == 200, body
    assert json.loads(body) == {"job": JOB, "template": "prod-deploy", "secrets": {"env/DEPLOY_KEY": JOB_SECRET}}

    again, refused = fetch(engine, sandbox, coder, job["token"])
    assert again == 403 and "already fetched" in refused, (again, refused)
    assert JOB_SECRET not in sandbox.ok("proxy log").stdout, "the audit trail holds no secret value"

    [allowed] = audit(sandbox, event="fetch", decision="allow", job=JOB)
    assert allowed["job_template"] == "prod-deploy" and allowed["secrets"] == ["env/DEPLOY_KEY"] and "agent_id" not in allowed
    [denied] = audit(sandbox, event="fetch", decision="deny", job=JOB)
    assert denied["reason"]["code"] == "job-secrets" and not denied.get("secrets")


def test_the_proxy_checks_the_request_hash_itself(sandbox, engine, coder):
    job = credential(engine, sandbox, job=HASH_JOB)
    status, body = fetch(engine, sandbox, coder, job["token"], job=HASH_JOB, request=OTHER_REQUEST)
    assert status == 403 and "approved for" in body, (status, body)
    status, _ = fetch(engine, sandbox, coder, job["token"], job=HASH_JOB)
    assert status == 200, "a wrong hash does not use the one fetch"
    refusals = audit(sandbox, event="fetch", decision="deny", job=HASH_JOB)
    assert [event["reason"]["code"] for event in refusals] == ["job-hash"]


@pytest.mark.parametrize("change, says", [
    ({"secrets": ["env/NOT_ALLOWED"]}, "not one the job template allows"),
    ({"services": ["other"]}, "not one the job template allows"),
    ({"template": "nope"}, 'no job template "nope"'),
    ({"request": "soon"}, "the hash of the approved request"),
    ({"job": "job-1"}, "a job credential needs the job's id"),
], ids=["a secret outside the allowlist", "a service outside the allowlist", "an unknown job template", "a bad request hash", "a bad job id"])
def test_the_proxy_checks_the_allowlists_itself(sandbox, engine, change, says):
    result = mint(engine, sandbox, **change)
    assert result.returncode != 0, result.stdout
    assert says in result.stdout + result.stderr, result.stdout + result.stderr


def test_a_job_runs_under_its_templates_profile_and_gets_stand_ins_for_its_approved_services_only(sandbox, engine, coder):
    job = credential(engine, sandbox, job=EGRESS_JOB)
    stand_ins = json.loads(operator(engine, sandbox, "GET", f"/jobs/{EGRESS_JOB}/stand-ins").stdout)
    assert list(stand_ins) == ["echo"], "the profile's other service is not the job's"
    assert stand_ins["echo"] != SERVICE_SECRET and stand_ins["echo"].startswith("egzo-ph-")

    auth = f"{EGRESS_JOB}:{job['token']}"
    reached = engine.exec(sandbox.container(coder), "curl", "-sS", "-m", "25", "-o", "/dev/null", "-w", "%{http_code}",
                          "-x", f"http://{auth}@proxy:3128", "-H", f"X-Egzo-Secret: {stand_ins['echo']}",
                          "https://example.com/")
    assert reached.stdout.strip() == "200", reached.stderr
    refused = engine.exec(sandbox.container(coder), "curl", "-sS", "-m", "25",
                          "-x", f"http://{auth}@proxy:3128", "https://example.net/")
    assert refused.returncode != 0 and "403" in refused.stderr, "a host outside the job's profile is refused"

    [request] = [event for event in audit(sandbox, event="request", job=EGRESS_JOB, host="example.com") if event.get("substituted")]
    assert request["substituted"] == ["echo"] and request["profile"] == "jobnet"
    [denied] = audit(sandbox, event="connect", decision="deny", job=EGRESS_JOB, host="example.net")
    assert denied["reason"]["code"] == "not-in-profile" and "agent_id" not in denied


def test_revoking_a_job_ends_its_credential(sandbox, engine, coder):
    job = credential(engine, sandbox, job=REVOKED_JOB)
    revoked = operator(engine, sandbox, "DELETE", f"/jobs/{REVOKED_JOB}")
    assert revoked.returncode == 0, revoked.stderr
    assert REVOKED_JOB not in json.loads(operator(engine, sandbox, "GET", "/jobs").stdout)
    status, _ = fetch(engine, sandbox, coder, job["token"], job=REVOKED_JOB)
    assert status == 407, "a revoked credential reaches nothing"
    [denied] = audit(sandbox, event="fetch", decision="deny", claimed_job=REVOKED_JOB)
    assert denied["reason"]["code"] == "job" and "job" not in denied, "the denial names the claimed job id, not a proved one"
    missing = operator(engine, sandbox, "GET", f"/jobs/{REVOKED_JOB}/stand-ins")
    assert missing.returncode != 0, "a revoked job has no stand-ins"
    # A job id names one run: the id is spent, so an approval retried after the end cannot mint it again.
    again = mint(engine, sandbox, job=REVOKED_JOB)
    assert again.returncode != 0 and "409" in again.stdout + again.stderr, "a revoked id cannot be approved again"


def test_the_same_approval_minted_twice_keeps_one_credential_and_one_fetch(sandbox, engine, coder):
    first = credential(engine, sandbox, job=TWICE_JOB)
    second = credential(engine, sandbox, job=TWICE_JOB)
    assert first["token"] == second["token"], "a retried mint returns the credential already minted"
    assert fetch(engine, sandbox, coder, first["token"], job=TWICE_JOB)[0] == 200
    assert fetch(engine, sandbox, coder, second["token"], job=TWICE_JOB)[0] == 403, "one approval, one fetch"

    other = mint(engine, sandbox, job=TWICE_JOB, request=OTHER_REQUEST)
    assert other.returncode != 0 and "409" in other.stdout + other.stderr, "another request for the same job is refused"


def test_a_restarted_proxy_reloads_the_job_templates_and_their_profiles(sandbox, engine, coder):
    """A restarted proxy rebuilds its policy from the published templates: the jobs section, a profile only jobs use, and the
    values of a job's secrets must all still be there. The file's job template is renamed before the restart (the env vault
    declares only secret references the file uses, so the file must still name one), so the `prod-deploy` this restart mints can
    only come from what `up` published."""
    stripped = document(engine.agent_image())
    stripped["jobs"] = {"prod-deploy-edited": stripped["jobs"]["prod-deploy"]}
    stripped["agents"]["coder"].pop("jobs", None)
    sandbox.write(stripped)
    restarted = sandbox.ok("restart proxy", timeout=300)
    assert "load egress policy into proxy" in restarted.stdout, (
        f"restart proxy did not load the policy:\n{restarted.stdout}{restarted.stderr}")
    job = credential(engine, sandbox, job=RELOAD_JOB)
    status, body = fetch(engine, sandbox, coder, job["token"], job=RELOAD_JOB)
    assert status == 200 and json.loads(body)["secrets"]["env/DEPLOY_KEY"] == JOB_SECRET, (status, body)
    stand_ins = json.loads(operator(engine, sandbox, "GET", f"/jobs/{RELOAD_JOB}/stand-ins").stdout)
    assert list(stand_ins) == ["echo"], "the services of a profile only jobs use survived the reload"


def test_the_link_mints_a_job_credential_at_approval_and_revokes_it_at_the_end(sandbox, engine, coder):
    """The link's two calls around a run, made here as the rest of this module makes them: mint at approval, revoke at the end.
    The credential serves the job in between and reaches nothing after; that the link makes these calls, and that a restarted
    proxy is given a missing binding again, is its own side of #364/#366."""
    job = credential(engine, sandbox, job=LINK_JOB)
    status, _ = fetch(engine, sandbox, coder, job["token"], job=LINK_JOB)
    assert status == 200, "the job's credential fetches its secrets while its run is live"
    revoked = operator(engine, sandbox, "DELETE", f"/jobs/{LINK_JOB}")
    assert revoked.returncode == 0, revoked.stderr
    assert LINK_JOB not in json.loads(operator(engine, sandbox, "GET", "/jobs").stdout)
    status, _ = fetch(engine, sandbox, coder, job["token"], job=LINK_JOB)
    assert status == 407, "the credential reaches nothing once the run ended"
