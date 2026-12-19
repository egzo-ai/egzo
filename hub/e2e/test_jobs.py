"""Browser tests of job approvals in the hub (#367, #463): the inbox of admins and owners, the approval view with the bundle,
description and its descriptions, Approve/Deny (with a denied_reason), Kill, roles and the Graph's icon for an agent waiting on
an approval."""

import hashlib
import json
import re

import pytest
from playwright.sync_api import expect

from conftest import sign_in

DIGEST = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"


def job_hash(j):
    """The request hash Go's hublink.JobHash computes over a seeded job request, with its description and bundle."""
    payload = {
        "template": j["template"], "image": j["reference"], "egress": j["egress"], "timeout": j["timeout"],
        "resources": {k: j["resources"][k] for k in ("cpus", "memory", "pids") if k in j["resources"]},
        "runtime": j["runtime"], "command": j["command"],
        "files": {k: j["bundle"][k] for k in sorted(j["bundle"])},
        "secrets": sorted(j["secrets"]), "services": sorted(j["services"]), "description": j["description"],
    }
    return hashlib.sha256(json.dumps(payload, separators=(",", ":")).encode()).hexdigest()


def seed_job(hub, **fields):
    defaults = dict(project="web", agent="coder-1", job="job-1", template="prod-deploy",
                    image="docker.io/library/alpine:3", digest=DIGEST, reference=f"docker.io/library/alpine@{DIGEST}",
                    egress="prod", timeout="10m", runtime="kata",
                    resources={"cpus": 1.5, "memory": "512m", "pids": 64},
                    command=["./deploy.sh", "--now"], files=["deploy.sh", "notes/plan.txt"],
                    secrets=["env/DEPLOY_KEY"], services=["db"], description="deploy the release",
                    bundle={"deploy.sh": "#!/bin/sh\nset -eu\necho deploy\n", "notes/plan.txt": "# the plan\n"})
    defaults.update(fields)
    defaults.pop("request", None)
    defaults["request"] = job_hash(defaults)
    hub.world("job-request", **defaults)
    return defaults


def job_calls(hub, prefix, project="web"):
    return [c for c in hub.calls(project) if c.startswith(prefix)]


def test_a_job_request_waits_in_the_approvers_inbox_and_its_view_shows_everything(single_hub, page):
    job = seed_job(single_hub)
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + "/inbox")
    card = page.get_by_test_id("inbox-item")
    expect(card).to_have_count(1, timeout=10000)
    expect(card).to_contain_text("prod-deploy")
    expect(card).to_contain_text("coder-1")
    expect(card).to_contain_text("asks to run ./deploy.sh --now")
    expect(card.get_by_test_id("job-description")).to_contain_text("deploy the release")
    # It does not expire: it is still there after a reload.
    page.reload()
    expect(page.get_by_test_id("inbox-item")).to_have_count(1)

    card.get_by_test_id("review-job").click()
    expect(page).to_have_url(re.compile(r"/jobs/job-1$"))
    expect(page.get_by_role("heading", name="prod-deploy")).to_be_visible()
    expect(page.get_by_test_id("job-state")).to_have_text("waiting for approval")
    expect(page.get_by_test_id("job-image")).to_have_text("docker.io/library/alpine@" + DIGEST)
    expect(page.get_by_test_id("job-runtime")).to_have_text("kata")
    expect(page.get_by_test_id("job-timeout")).to_have_text("10m")
    expect(page.get_by_test_id("job-resources")).to_have_text("1.5 CPUs · memory 512m · pids 64")
    expect(page.get_by_test_id("job-egress")).to_have_text("prod")
    expect(page.get_by_test_id("job-hash")).to_have_text(job["request"])
    expect(page.get_by_test_id("job-description")).to_contain_text("deploy the release")
    expect(page.get_by_test_id("job-command").locator("button.main")).to_have_text("./deploy.sh")
    expect(page.get_by_text("Main file:").locator("code")).to_have_text("deploy.sh")
    expect(page.get_by_test_id("job-secrets")).to_contain_text("env/DEPLOY_KEY")
    expect(page.get_by_test_id("job-secrets")).to_contain_text("SSH private key for deploy@prod, PEM")
    expect(page.get_by_test_id("job-services")).to_contain_text("db")
    expect(page.get_by_test_id("job-services")).to_contain_text("the production database")
    expect(page.get_by_test_id("job-hosts")).to_contain_text("db.example.com")
    expect(page.get_by_test_id("job-hosts")).to_contain_text("github.com")
    expect(page.get_by_test_id("job-hosts")).to_contain_text("api.github.com")
    expect(page.get_by_test_id("job-hosts")).to_contain_text("via github")
    # The agent, and its recent job requests.
    expect(page.locator(f"a[href$='{single_hub.a('coder-1')}/chat']").first).to_contain_text("coder-1")
    expect(page.get_by_test_id("recent-jobs")).to_contain_text("prod-deploy")
    # The bundle opens on the main file, with syntax highlighting, and every file is readable.
    code = page.get_by_test_id("job-bundle-code")
    expect(code).to_contain_text("#!/bin/sh")
    expect(code).to_contain_text("echo deploy")
    expect(code.locator(".tok").first).to_be_visible()
    page.get_by_test_id("bundle").get_by_role("tab", name="notes/plan.txt").click()
    expect(code).to_contain_text("# the plan")

    page.get_by_test_id("approve-job").click()
    expect(page.get_by_test_id("job-state")).to_have_text("approved", timeout=8000)
    calls = job_calls(single_hub, f"approve_job job-1 {job['request']} user:")
    assert len(calls) == 1, single_hub.calls()
    assert "Approved by" in page.content()
    page.goto(single_hub.url + "/inbox")
    expect(page.get_by_test_id("inbox-item")).to_have_count(0)


def test_a_job_without_explicit_pids_shows_the_default_process_limit(single_hub, page):
    seed_job(single_hub, job="job-default-pids", resources={"memory": "512m"})
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web") + "/jobs/job-default-pids")
    expect(page.get_by_test_id("job-resources")).to_have_text("memory 512m · pids 4096")


def test_the_approval_request_appears_in_the_approvers_inbox(single_hub, page, new_person):
    seed_job(single_hub, job="job-inbox")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + "/inbox")
    card = page.get_by_test_id("inbox-item")
    expect(card).to_have_count(1, timeout=10000)
    expect(card).to_contain_text("prod-deploy")
    expect(card).to_contain_text("coder-1")
    expect(card).to_contain_text("asks to run ./deploy.sh --now")
    card.get_by_test_id("review-job").click()
    expect(page).to_have_url(re.compile(r"/jobs/job-inbox$"))
    expect(page.get_by_test_id("job-state")).to_have_text("waiting for approval")

    # It is for the project's admins and owners, not for a user.
    alice = new_person("alice", single_hub)
    single_hub.world("grant", project="web", user="alice", role="user")
    alice.goto(single_hub.url + "/inbox")
    expect(alice.get_by_test_id("inbox-item")).to_have_count(0)


def test_a_job_is_denied_with_an_optional_reason_and_a_running_one_is_killed(single_hub, page):
    job2 = seed_job(single_hub, job="job-2")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web") + "/jobs/job-2")
    page.get_by_label("Reason for denying (optional)").fill("not on a Sunday")
    page.get_by_test_id("deny-job").click()
    expect(page.get_by_test_id("job-state")).to_have_text("denied", timeout=8000)
    expect(page.get_by_text("not on a Sunday").first).to_be_visible()
    calls = job_calls(single_hub, f"deny_job job-2 {job2['request']} user:")
    assert len(calls) == 1 and calls[0].endswith(" not on a Sunday"), single_hub.calls()

    job3 = seed_job(single_hub, job="job-3")
    page.goto(single_hub.url + single_hub.p("web") + "/jobs/job-3")
    page.get_by_test_id("approve-job").click()
    expect(page.get_by_test_id("job-state")).to_have_text("approved", timeout=8000)
    single_hub.world("job-event", project="web", agent="coder-1", job="job-3", request=job3["request"], state="running")
    page.goto(single_hub.url + single_hub.p("web") + "/jobs/job-3")
    expect(page.get_by_test_id("job-state")).to_have_text("running", timeout=8000)
    page.get_by_test_id("kill-job").click()
    expect(page.get_by_test_id("job-state")).to_have_text("killed", timeout=8000)
    calls = job_calls(single_hub, f"kill_job job-3 {job3['request']} user:")
    assert len(calls) == 1, single_hub.calls()
    expect(page.get_by_test_id("job-state")).not_to_have_text("running")
    decision = page.locator("section.card", has=page.get_by_role("heading", name="Decision"))
    expect(decision).to_contain_text("Approved by")
    end = page.locator("section.card", has=page.get_by_role("heading", name="End"))
    expect(end).to_contain_text("Killed by")
    expect(end).to_contain_text("admin")


def test_a_timeout_kill_keeps_the_approval_and_shows_the_timeout(single_hub, page):
    job6 = seed_job(single_hub, job="job-6")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web") + "/jobs/job-6")
    page.get_by_test_id("approve-job").click()
    expect(page.get_by_test_id("job-state")).to_have_text("approved", timeout=8000)
    single_hub.world("job-event", project="web", agent="coder-1", job="job-6", request=job6["request"], state="running")
    page.reload()
    expect(page.get_by_test_id("job-state")).to_have_text("running", timeout=8000)
    single_hub.world("job-event", project="web", agent="coder-1", job="job-6", request=job6["request"], state="killed",
                     actor="egzo", killed_by="timeout", reason="it reached the job template's timeout (10m)")
    page.reload()
    expect(page.get_by_test_id("job-state")).to_have_text("killed", timeout=8000)
    decision = page.locator("section.card", has=page.get_by_role("heading", name="Decision"))
    expect(decision).to_contain_text("Approved by")
    end = page.locator("section.card", has=page.get_by_role("heading", name="End"))
    expect(end).to_contain_text("Killed by")
    expect(end).to_contain_text("timeout")
    expect(end).not_to_contain_text("admin")
    expect(end).to_contain_text("it reached the job template's timeout (10m)")


def test_only_admins_and_owners_approve_and_see_the_jobs(single_hub, page, new_person):
    job4 = seed_job(single_hub, job="job-4")
    sign_in(page, single_hub, "admin")
    alice = new_person("alice", single_hub)
    single_hub.world("grant", project="web", user="alice", role="user")
    alice.goto(single_hub.url + single_hub.p("web"))
    expect(alice.get_by_role("navigation", name="Project").get_by_role("link", name="Jobs")).to_have_count(0)
    alice.goto(single_hub.url + "/inbox")
    expect(alice.get_by_test_id("inbox-item")).to_have_count(0)
    answer = alice.request.get(single_hub.url + "/api/v1" + single_hub.p("web") + "/jobs/job-4")
    assert answer.status == 403
    answer = alice.request.post(single_hub.url + "/api/v1" + single_hub.p("web") + "/jobs/job-4/approve", data={"request": job4["request"]})
    assert answer.status == 403

    # An owner sees the Jobs tab, the job waits in their inbox, and they can approve it.
    single_hub.world("grant", project="web", user="alice", role="owner")
    alice.goto(single_hub.url + single_hub.p("web"))
    expect(alice.get_by_role("navigation", name="Project").get_by_role("link", name="Jobs")).to_be_visible()
    alice.goto(single_hub.url + "/inbox")
    expect(alice.get_by_test_id("inbox-item")).to_have_count(1, timeout=10000)
    alice.goto(single_hub.url + single_hub.p("web") + "/jobs/job-4")
    alice.get_by_test_id("approve-job").click()
    expect(alice.get_by_test_id("job-state")).to_have_text("approved", timeout=8000)
    calls = job_calls(single_hub, f"approve_job job-4 {job4['request']} user:")
    assert len(calls) == 1, single_hub.calls()


def test_the_graph_shows_an_agent_waiting_on_a_job_approval(single_hub, page):
    seed_job(single_hub, job="job-5")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web") + "/graph")
    icon = page.locator('[data-card="coder-1"]').get_by_test_id("waiting-on-you")
    expect(icon).to_be_visible(timeout=10000)
    expect(icon).to_have_attribute("data-kind", "job")
    expect(icon).to_have_attribute("aria-label", re.compile("job approval"))
    icon.click()
    expect(page).to_have_url(re.compile(r"/inbox\?project="))
    expect(page.get_by_test_id("inbox-item")).to_have_count(1)
    # The project's Jobs tab lists it too, with its clipboard icon, not the inbox's envelope.
    page.goto(single_hub.url + single_hub.p("web"))
    jobs_link = page.get_by_role("navigation", name="Project").get_by_role("link", name="Jobs")
    expect(jobs_link.locator("use")).to_have_attribute("href", "#i-clipboard")
    jobs_link.click()
    expect(page).to_have_url(re.compile(r"/jobs$"))
    expect(page.get_by_role("heading", level=1)).to_have_text("Jobs")
    expect(page.get_by_test_id("jobs").locator("tr[data-job=job-5]")).to_contain_text("prod-deploy")
    expect(page.get_by_test_id("jobs").locator("tr[data-job=job-5]")).to_contain_text("waiting for approval")
    # its old address, from before it was Jobs, still opens it, under the new one
    page.goto(single_hub.url + single_hub.p("web") + "/approvals")
    expect(page).to_have_url(re.compile(r"/jobs$"))
    page.goto(single_hub.url + single_hub.p("web") + "/approvals/job-5")
    expect(page).to_have_url(re.compile(r"/jobs/job-5$"))


def test_the_job_page_keeps_the_description_bundle_and_output_after_the_run(single_hub, page):
    job = seed_job(single_hub, job="job-audit", description="rotate the staging key")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web") + "/jobs/job-audit")
    page.get_by_test_id("approve-job").click()
    expect(page.get_by_test_id("job-state")).to_have_text("approved", timeout=8000)
    output = "rotated\n"
    single_hub.world("job-event", project="web", agent="coder-1", job="job-audit", request=job["request"], state="done",
                     exit=0, stdout=output, stderr="", output=output, output_hash=hashlib.sha256(output.encode()).hexdigest(),
                     description="rotate the staging key")
    page.reload()
    expect(page.get_by_test_id("job-state")).to_have_text("done", timeout=8000)
    expect(page.get_by_test_id("job-description")).to_contain_text("rotate the staging key")
    expect(page.get_by_test_id("job-bundle-code")).to_contain_text("#!/bin/sh")
    expect(page.get_by_test_id("job-stdout")).to_contain_text("rotated")
    expect(page.get_by_text("Output is kept as the job wrote it")).to_be_visible()
