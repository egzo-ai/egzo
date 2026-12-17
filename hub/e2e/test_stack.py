"""The whole stack, for real: the hub image, Dex as its single sign-on, and a project made by the egzo CLI that links itself to the hub.

Run by `make hub-stack` (e2e/stack.sh), never by the plain `pytest`: it needs HUB_STACK_URL.
"""

import os
import re
from pathlib import Path

import pytest
from playwright.sync_api import expect

URL = os.environ.get("HUB_STACK_URL")
PROJECT = os.environ.get("HUB_STACK_PROJECT")
CODE_FILE = os.environ.get("HUB_STACK_CODE_FILE")
ADMIN_PASSWORD = os.environ.get("HUB_STACK_ADMIN_PASSWORD")
PREVIEW = os.environ.get("HUB_STACK_PREVIEW")
# /hub is the checkout's hub/ mounted into the browser container (stack.sh), so the host sees what is written here.
ARTIFACTS = Path(os.environ.get("HUB_E2E_ARTIFACTS", str(Path(__file__).parent / "artifacts")))

pytestmark = pytest.mark.skipif(not URL, reason="needs the stack of e2e/stack.sh (make hub-stack)")


@pytest.hookimpl(hookwrapper=True)
def pytest_runtest_makereport(item, call):
    outcome = yield
    report = outcome.get_result()
    setattr(item, "rep_" + report.when, report)


@pytest.fixture(autouse=True)
def failure_artifacts(request, context, page):
    """On a failed test, keep a Playwright trace, a screenshot, the console and failed requests, to explain the failure."""
    if not URL:
        yield
        return
    events = []
    page.on("console", lambda message: events.append(f"console[{message.type}]: {message.text}"))
    page.on("pageerror", lambda error: events.append(f"pageerror: {error}"))
    page.on("requestfailed", lambda req: events.append(f"requestfailed: {req.url}: {req.failure}"))
    context.tracing.start(screenshots=True, snapshots=True, sources=False)
    yield
    report = getattr(request.node, "rep_call", None)
    if not (report and report.failed):
        try:
            context.tracing.stop()
        except Exception:
            pass
        return
    ARTIFACTS.mkdir(parents=True, exist_ok=True)
    name = re.sub(r"[^A-Za-z0-9_.-]+", "_", request.node.name)
    try:
        page.screenshot(path=str(ARTIFACTS / f"{name}.png"), full_page=True)
    except Exception as error:
        events.append(f"screenshot failed: {error}")
    try:
        context.tracing.stop(path=str(ARTIFACTS / f"{name}-trace.zip"))
    except Exception as error:
        events.append(f"trace failed: {error}")
    try:
        events.append(f"url: {page.url}")
        events.append(f"signed-in-as: {page.get_by_test_id('signed-in-as').all_inner_texts()}")
    except Exception as error:
        events.append(f"page state failed: {error}")
    text = "\n".join(events) + "\n"
    (ARTIFACTS / f"{name}.log").write_text(text)
    print(f"\n--- failure artifacts in {ARTIFACTS} ({name}) ---\n{text}")


def section(page, name):
    """A section of the project, in its left nav."""
    return page.locator("nav.side").get_by_role("link", name=re.compile(rf"^{re.escape(name)}( \d+)?$"))


def password(page):
    """Sends the sign-in form."""
    page.get_by_label("Username").fill("admin")
    page.get_by_label("Password").fill(ADMIN_PASSWORD)
    page.get_by_role("button", name="Sign in", exact=True).click()


def sign_in(page):
    """The starter account, with the password the stack set."""
    page.goto(URL)
    password(page)
    expect(page.get_by_test_id("signed-in-as")).to_contain_text("admin · operator")


def dex_sign_in(page, failed):
    page.wait_for_load_state()
    assert not page.url.startswith("chrome-error:"), f"the browser could not load the page the hub sent it to; failed requests: {failed}"
    # Dex: the local account of dex.yaml
    if page.get_by_role("link", name="Log in with Email").count():  # Dex shows a chooser when it has several connectors
        page.get_by_role("link", name="Log in with Email").click()
    page.get_by_placeholder("email address").fill("admin@example.com")
    page.get_by_placeholder("password").fill("password")
    page.get_by_role("button", name="Login").click()


@pytest.fixture
def browser_context_args(browser_context_args):
    return {**browser_context_args, "ignore_https_errors": True}  # Caddy's own CA


def test_a_preview_through_a_real_proxy_opens_for_who_signed_in_and_keeps_its_cookie_to_itself(page):
    page.goto(PREVIEW)
    assert "/login" in page.url, "a preview is never open"
    password(page)
    page.wait_for_url(PREVIEW)
    expect(page.get_by_role("heading").first).to_contain_text("Directory listing")
    cookies = {c["name"]: c for c in page.context.cookies()}
    cookie = cookies["__Host-egzo_preview"]
    assert cookie["secure"] and cookie["httpOnly"] and cookie["path"] == "/" and cookie["domain"] == PREVIEW.split("/")[2].split(":")[0]
    assert "__Host-egzo_session" in cookies and cookies["__Host-egzo_session"]["domain"] == "hub.localhost"


def test_the_admin_makes_a_link_code(page):
    sign_in(page)
    expect(page.get_by_text("No project has linked to this hub yet")).to_be_visible()
    page.goto(URL + "/settings/links")
    page.get_by_role("button", name="Link a project").click()
    # stack.sh hands it to a real `egzo project register`, through a file only that script reads
    Path(CODE_FILE).write_text(page.get_by_test_id("link-code").inner_text())


def test_a_real_project_that_registered_links_dex_and_works_with_the_project(page):
    failed = []
    page.on("requestfailed", lambda request: failed.append(f"{request.url}: {request.failure}"))
    sign_in(page)
    page.goto(URL + "/settings/links")
    row = page.get_by_test_id("links").locator(f"tr[data-link={PROJECT}]")
    expect(row).to_contain_text("approved")
    expect(row).to_contain_text("admin")
    page.goto(URL)

    # link the account at Dex, sign out, and sign in with Dex: the same user
    page.get_by_test_id("signed-in-as").click()
    page.get_by_role("button", name="Link Dex").click()
    dex_sign_in(page, failed)
    expect(page.get_by_test_id("linked-as")).to_contain_text("admin@example.com")
    page.get_by_role("button", name="Sign out").click()
    page.get_by_role("link", name="Sign in with Dex").click()
    dex_sign_in(page, failed)
    expect(page.get_by_test_id("signed-in-as")).to_contain_text("admin · operator")

    # the project that linked is the admin's: it made the code
    page.get_by_test_id("projects").get_by_role("link", name=PROJECT).click()
    expect(page.get_by_role("navigation", name="Breadcrumb")).to_contain_text(PROJECT)
    # the Agents page is by template: the project's templates, none with an agent yet
    expect(page.get_by_test_id("template").first).to_contain_text("none made from it yet")
    expect(page.get_by_test_id("agents")).to_have_count(0)

    page.get_by_role("button", name="Spawn agent").click()
    agent = page.get_by_role("dialog").get_by_label("Name").input_value()  # the name it suggests
    page.get_by_role("dialog").get_by_role("button", name="Spawn", exact=True).click()
    # the hub answers at once and runs the spawn: the agent's page shows it while the link makes it on the real engine (how fast is the engine's)
    expect(page.get_by_role("heading", name=agent)).to_be_visible()

    # once made, the terminal of the real session holder opens by itself
    expect(page.get_by_test_id("terminal-state")).to_have_text("connected", timeout=120000)
    terminal = page.locator(".tpane .xterm-rows")
    expect(terminal).to_contain_text("READY", timeout=20000)
    page.locator(".tpane .xterm").click()
    page.keyboard.type("hello from the browser")
    expect(terminal).to_contain_text("hello from the browser", timeout=10000)
    page.get_by_role("button", name="Close terminal").click()
    expect(page.get_by_test_id("activity")).not_to_have_text("stopped")

    # the actions are on its row in the project's list, not on its page
    page.get_by_role("navigation", name="Breadcrumb").get_by_role("link", name=PROJECT).click()
    row = page.locator(f"tr[data-agent={agent}]")
    row.get_by_role("button", name=f"Stop {agent}").click()
    expect(row).to_contain_text("stopped", timeout=20000)
    row.get_by_role("button", name=f"Remove {agent}").click()
    page.get_by_role("dialog").get_by_role("button", name="Remove", exact=True).click()
    expect(page.get_by_test_id("agents")).to_have_count(0, timeout=60000)
    expect(page.get_by_test_id("template").first).to_contain_text("none made from it yet")
    # the agent is gone with its Activity tab: what was done on it is in the project's Audit log, a tab of Advanced
    section(page, "Advanced").click()
    page.get_by_role("tab", name="Audit log").click()
    audit = page.get_by_test_id("audit")
    for action in ("agent.spawn", "agent.attach", "agent.stop", "agent.rm"):
        expect(audit).to_contain_text(action)


def test_a_project_whose_link_stopped_is_offline_since_and_can_only_be_looked_at(page):
    sign_in(page)
    row = page.get_by_test_id("projects").locator(f"[data-project={PROJECT}]")
    expect(row).to_contain_text("offline", timeout=60000)  # the hub notices at the next keep-alive at the latest
    row.click()  # a tile is a link to its project
    expect(page.get_by_test_id("offline")).to_contain_text("Offline since")
    expect(page.get_by_role("button", name="Spawn agent")).to_have_count(0)


def test_a_project_that_came_back_is_the_same_project(page):
    sign_in(page)
    row = page.get_by_test_id("projects").locator(f"[data-project={PROJECT}]")
    expect(row).to_have_count(1)
    expect(row).not_to_contain_text("offline", timeout=30000)
    row.click()  # a tile is a link to its project
    expect(page.get_by_role("button", name="Spawn agent")).to_be_enabled(timeout=30000)
    section(page, "Advanced").click()
    page.get_by_role("tab", name="Audit log").click()
    expect(page.get_by_test_id("audit")).to_contain_text("agent.spawn")  # what it did before is still its history


def test_a_project_that_unlinked_is_forgotten(page):
    sign_in(page)
    expect(page.get_by_text("No project has linked to this hub yet")).to_be_visible(timeout=10000)
    page.goto(URL + "/settings/links")
    expect(page.get_by_test_id("links")).to_contain_text("No project has linked to this hub yet")
