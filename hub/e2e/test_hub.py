import re
import time

import pytest

from playwright.sync_api import expect

from conftest import ADMIN_PASSWORD, sign_in


def projects_table(page):
    return page.get_by_test_id("projects")


def section(page, name):
    """A section of the project, in its left nav."""
    return page.locator("nav.side").get_by_role("link", name=re.compile(rf"^{re.escape(name)}( (✕ )?\d+( denied)?)?$"))


def manage(page, server, username):
    """Opens a person's profile from the Users list, where an operator manages them; returns its Manage panel."""
    page.goto(server.url + "/settings/users")
    page.get_by_test_id("users").get_by_role("link", name=f"Manage {username}").click()
    expect(page.get_by_test_id("profile")).to_be_visible()
    return page.get_by_test_id("manage")


def spawn(page, name, template=None, made=True, rich_ui=None):
    """Spawns from the project page: the dialog closes at once, and the project's list shows the agent being made. It has no page until
    it is made (an agent is its id, which the spawn gives it): then the page opens, and its terminal unless it has none to open.
    Rich UI is pre-checked for a template that offers it; rich_ui says to check or clear the box itself."""
    page.get_by_role("link", name="Spawn agent").click()
    dialog = page.get_by_test_id("spawn-form")
    if template:
        dialog.get_by_label("Template", exact=True).select_option(template)
    if rich_ui is not None:
        box = dialog.get_by_test_id("rich-ui")
        box.set_checked(rich_ui)
    dialog.get_by_label("Name").fill(name)
    dialog.get_by_role("button", name="Spawn", exact=True).click()
    expect(page.get_by_test_id("spawn-form")).to_have_count(0)
    if made:
        expect(page.locator(f"nav.side [data-testid=side-agent][data-agent='{name}']")).to_be_visible()
        expect(page).to_have_url(re.compile(r"/a/[^/]+(/[a-z]+)?$"))


def close_terminal(page, agent):
    """Closes the terminal that opened on a new agent once it was ready, back to its page."""
    expect(terminal_state(page, agent)).to_have_text("connected")
    page.locator(f".tpane[aria-label='Terminal of {agent}']").get_by_role("button", name="Close terminal").click()


def terminal_text(page, agent="coder-1"):
    return page.locator(f".tpane[aria-label='Terminal of {agent}'] .xterm-rows")


def terminal_state(page, agent="coder-1"):
    return page.locator(f".tpane[aria-label='Terminal of {agent}']").get_by_test_id("terminal-state")


def test_the_starter_account_is_the_operator_and_sees_every_project(hub, page):
    sign_in(page, hub, "admin")
    expect(page.get_by_test_id("signed-in-as")).to_contain_text("operator")
    expect(page.get_by_role("heading", name="Projects")).to_be_visible()
    expect(projects_table(page).locator("[data-project]")).to_have_count(4)  # web and data on local, web and ml on lab
    expect(projects_table(page).get_by_role("link", name="data")).to_be_visible()
    expect(projects_table(page).get_by_role("link", name="ml")).to_be_visible()
    expect(projects_table(page).locator("[data-project]").first).to_contain_text("owner")  # it made the codes, so it owns them, like anybody
    # two machines: each project says where it runs, and the two called web are two projects
    expect(projects_table(page).locator("[data-project=web]")).to_have_count(2)
    expect(projects_table(page).locator("[data-project=web]").filter(has_text="lab")).to_have_count(1)


def test_the_filter_finds_a_project_by_its_name_or_its_machine(hub, page):
    sign_in(page, hub, "admin")
    page.get_by_label("Filter projects").fill("lab")
    expect(projects_table(page).locator("[data-project]")).to_have_count(2)
    expect(projects_table(page).get_by_role("link", name="ml")).to_be_visible()
    expect(projects_table(page).get_by_role("link", name="data")).to_have_count(0)


def test_two_projects_of_one_name_are_two_projects(hub, page):
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.p("web", machine="lab"))
    expect(page.get_by_test_id("host")).to_have_text("lab")
    expect(page.locator("tr[data-agent=coder-1]")).to_contain_text("refactoring the parser on lab")
    page.goto(hub.url + hub.p("web"))
    expect(page.locator("tr[data-agent=coder-1]")).to_contain_text("refactoring the parser on local")


def test_a_preview_opens_from_its_panel_and_a_person_who_is_not_signed_in_signs_in_first(single_hub, page):
    single_hub.world("expose", project="web", agent="coder-1", port=3000, text="shop")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.a("coder-1"))
    page.get_by_test_id("details-toggle").click()  # the previews are one of its details
    panel = page.get_by_test_id("previews")
    expect(panel).to_contain_text("shop")
    expect(panel).to_contain_text("3000/http")
    expect(panel.get_by_role("button", name="Copy link")).to_be_visible()
    address = panel.get_by_role("link", name="Open").get_attribute("href")
    with page.context.expect_page() as opened:
        panel.get_by_role("link", name="Open").click()
    expect(opened.value.get_by_role("heading")).to_have_text("the demo of coder-1 at /")
    assert opened.value.url == address, "the ticket does not stay in the address"

    other = page.context.browser.new_context()
    stranger = other.new_page()
    stranger.goto(address + "shop?x=1")
    stranger.get_by_label("Username").fill("admin")
    stranger.get_by_label("Password").fill(ADMIN_PASSWORD)
    stranger.get_by_role("button", name="Sign in", exact=True).click()
    expect(stranger.get_by_role("heading")).to_have_text("the demo of coder-1 at /shop")
    other.close()


def test_a_port_on_the_project_s_machine_is_an_address_to_copy_and_no_link(single_hub, page):
    single_hub.world("expose-local", project="web", agent="coder-1", port=5432, text="db")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.a("coder-1"))
    page.get_by_test_id("details-toggle").click()  # the previews are one of its details
    row = page.get_by_test_id("previews").locator("li[data-where=local]")
    expect(row).to_contain_text("db")
    expect(row).to_contain_text("127.0.0.1:20417")
    expect(row.get_by_role("button", name="Copy the address")).to_be_visible()
    expect(row.get_by_role("link")).to_have_count(0)


def test_a_phone_card_shows_an_agent_s_ports_as_buttons_by_their_name(single_hub, browser):
    """A preview opens from its button; a port on the project's machine has a button that copies its address, never a link."""
    single_hub.world("expose", project="web", agent="coder-1", port=3000, text="shop")
    single_hub.world("expose-local", project="web", agent="coder-1", port=5432, text="db")
    context = browser.new_context(viewport={"width": 390, "height": 844})
    page = context.new_page()
    sign_in_phone(page, single_hub)
    page.goto(single_hub.url + single_hub.p("web"))
    card = page.locator("li.agent-card[data-agent=coder-1]")
    ports = card.get_by_test_id("port")
    expect(ports).to_have_count(2)
    expect(card.get_by_role("link", name="shop")).to_have_attribute("target", "_blank")
    db = card.get_by_role("button", name="db")
    expect(db).to_have_attribute("title", re.compile("127.0.0.1:20417"))
    expect(card.get_by_role("link", name="db")).to_have_count(0)
    # the previews are on the card: no section of their own under the agents on a phone
    expect(page.get_by_role("heading", name="Previews of coder-1")).to_have_count(0)
    context.close()


def test_the_files_of_the_workspaces_open_a_folder_at_a_time_and_a_file_downloads(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    section(page, "Files").click()
    workspaces = page.get_by_test_id("workspaces")
    expect(workspaces.locator("tr[data-worktree=coder-0]")).to_contain_text("agent removed")
    expect(workspaces.locator("tr[data-workspace=repo] [data-remote]")).to_have_text("github.com/egzo-ai/egzo.git · main")
    expect(workspaces.locator("tr[data-workspace=repo] a")).to_have_count(0)  # the remote is text, never a link
    workspaces.get_by_role("link", name="docs").click()
    files = page.get_by_test_id("files")
    expect(files.locator("tr[data-entry='report.html']")).to_be_visible()
    files.get_by_role("link", name="notes/").click()
    expect(page).to_have_url(re.compile(r"/files\?w=docs&path=notes%2F$"))
    # a file opens in the viewer as text, never as a page, and downloads from there; its bytes decide, not its name
    page.on("dialog", lambda d: pytest.fail(f"a file ran: {d.message}"))
    page.get_by_test_id("files").get_by_role("link", name="plan.md", exact=True).click()
    expect(page).to_have_url(re.compile(r"/files\?w=docs&path=notes%2F&file=plan.md$"))
    expect(page.get_by_test_id("viewer")).to_have_text("# The plan")
    with page.expect_download() as download:
        page.get_by_role("link", name="Download").click()
    assert download.value.suggested_filename == "plan.md"
    with open(download.value.path()) as saved:
        assert saved.read() == "# The plan\n"
    page.get_by_label("Folder").get_by_role("link", name="notes").click()
    page.get_by_test_id("files").get_by_role("link", name="image.md", exact=True).click()
    expect(page.get_by_test_id("not-text")).to_contain_text("image/png")
    expect(page.get_by_test_id("viewer")).to_have_count(0)
    page.get_by_label("Folder").get_by_role("link", name="docs").click()
    page.get_by_test_id("files").get_by_role("link", name="report.html", exact=True).click()
    viewer = page.get_by_test_id("viewer")
    expect(viewer).to_have_text("<script>alert(1)</script>")
    assert viewer.locator("script").count() == 0, "the text is text nodes"

    page.get_by_label("Folder").get_by_role("link", name="Workspaces").click()
    page.get_by_test_id("workspaces").get_by_role("link", name="coder-0").click()
    expect(page.get_by_test_id("files").locator("tr[data-entry='wip.txt']")).to_be_visible()


def test_a_project_whose_link_went_away_is_offline_with_what_was_last_known_and_comes_back(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    expect(page.locator("tr[data-agent=coder-1]")).to_be_visible()
    single_hub.world("down", project="web")
    banner = page.get_by_test_id("offline")
    expect(banner).to_contain_text("Offline since", timeout=8000)
    expect(page.get_by_text("Spawn agent", exact=True)).to_have_count(0)
    expect(page.locator("tr[data-agent=coder-1]")).to_be_visible()
    expect(page.get_by_role("button", name="Stop coder-1")).to_have_count(0)
    page.goto(single_hub.url)
    expect(projects_table(page).locator("[data-project=web]")).to_contain_text("offline")
    expect(projects_table(page).get_by_role("link", name="data")).to_be_visible()
    single_hub.world("up", project="web")
    expect(projects_table(page).locator("[data-project=web]")).not_to_contain_text("offline", timeout=8000)


def test_a_task_that_ran_when_the_link_dropped_is_interrupted(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    single_hub.world("hold", project="web")
    page.get_by_role("button", name="Stop coder-1").click()
    row = page.locator("tr[data-agent=coder-1]")
    expect(row.get_by_test_id("task")).to_contain_text("stopping")
    single_hub.world("down", project="web")
    expect(row.get_by_test_id("task-error")).to_contain_text("link dropped", timeout=8000)
    single_hub.world("release", project="web")


def test_a_terminal_says_when_the_link_drops(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    page.get_by_role("button", name="Terminal coder-1").click()
    expect(terminal_state(page)).to_have_text("connected")
    single_hub.world("down", project="web")
    expect(page.locator(".tpane[aria-label='Terminal of coder-1'] .tcard")).to_contain_text("link", timeout=8000)


def make_code(page, hub):
    page.goto(hub.url + "/settings/links")
    page.get_by_role("button", name="Link a project").click()
    return page.get_by_test_id("link-code").inner_text()


def test_an_operator_makes_a_code_and_a_project_registers_with_it(single_hub, page):
    sign_in(page, single_hub, "admin")
    code = make_code(page, single_hub)
    assert code.startswith("egzo-link-")
    shown = page.get_by_test_id("new-code")
    expect(shown).to_contain_text("shown only once")
    expect(shown).to_contain_text("hub: ")
    expect(page.get_by_test_id("link-command")).to_contain_text("egzo project register")
    expect(page.get_by_test_id("link-codes").locator("tr[data-code]")).to_have_count(1)

    single_hub.world("register", project="fresh", machine="laptop", code=code)
    verdict = single_hub.world("verdict", project="fresh", machine="laptop")
    assert verdict["State"] == "approved" and verdict["Owner"] == "admin"
    expect(page.get_by_test_id("links").locator("tr[data-link=fresh]")).to_contain_text("approved", timeout=8000)
    # who connected it and who owns it are people: each with the person icon
    expect(page.get_by_test_id("links").locator("tr[data-link=fresh] .actor[data-kind=user]")).to_have_count(2)
    expect(page.get_by_test_id("link-codes")).to_have_count(0)  # the code is spent

    page.reload()
    expect(page.get_by_test_id("new-code")).to_have_count(0)  # and it is never shown again


def test_the_first_project_is_set_up_from_an_empty_hub(empty_hub, page):
    sign_in(page, empty_hub, "admin")
    page.get_by_role("link", name="Set up your first project").click()
    expect(page).to_have_url(empty_hub.url + "/new")

    # the default needs no account: nothing to fill in
    project_file, env = page.get_by_test_id("file-egzo.yaml"), page.get_by_test_id("file-.env")
    expect(project_file).to_contain_text(f"hub: {empty_hub.url}")
    expect(project_file).to_contain_text("harness: opencode")
    expect(page.get_by_test_id("to-fill")).to_have_count(0)
    key = re.search(r"^EGZO_PROJECT_SECRET_KEY=([0-9a-f]{64})$", env.inner_text(), re.M).group(1)

    # the files follow the form
    page.get_by_text("Claude Code", exact=True).click()
    expect(project_file).to_contain_text("credential: { method: oauth }")
    page.get_by_label("Credential").select_option("key")
    expect(project_file).to_contain_text("credential: env/ANTHROPIC_API_KEY")
    expect(page.get_by_test_id("to-fill")).to_have_text("1 to fill in")
    page.locator("#np-model").fill("anthropic/claude-sonnet-5")
    expect(page.get_by_role("alert")).to_have_text("Without anthropic/")
    expect(project_file).not_to_contain_text("model:")
    page.locator("#np-model").fill("claude-sonnet-5")
    expect(project_file).to_contain_text("model: claude-sonnet-5")
    expect(page.get_by_role("alert")).to_have_count(0)
    page.get_by_label("Project name").fill("Not a name")
    expect(page.get_by_role("alert")).to_be_visible()
    page.get_by_label("Project name").fill("shop")
    expect(project_file).to_contain_text("name: shop")

    # what is copied is the file, without the marks of what to fill in
    page.context.grant_permissions(["clipboard-read", "clipboard-write"])
    page.get_by_role("button", name="Copy .env").click()
    expect(page.get_by_text("Copied")).to_be_visible()
    copied = page.evaluate("navigator.clipboard.readText()")
    assert copied.endswith("\nANTHROPIC_API_KEY=\n") and f"\nEGZO_PROJECT_SECRET_KEY={key}\n" in copied

    # no request takes the secret key to the hub
    sent = []
    page.on("request", lambda request: sent.append(request.url + (request.post_data or "")))
    page.get_by_role("button", name="Get link code").click()
    code = page.get_by_test_id("link-code").inner_text()
    expect(page.get_by_text("waiting for project")).to_be_visible()

    # somebody else's project links first: it is not the one this page waits for
    other = page.context.new_page()
    empty_hub.world("register", project="another", machine="desk", code=make_code(other, empty_hub))
    page.bring_to_front()
    for _ in range(2):  # the first may have been asked before the other project was there
        page.wait_for_event("response", lambda response: "/links/codes/" in response.url)
    expect(page.get_by_text("waiting for project")).to_be_visible()

    empty_hub.world("register", project="shop", machine="laptop", code=code)
    expect(page.get_by_test_id("linked")).to_be_visible(timeout=8000)
    assert sent and not [s for s in sent if key in s]
    page.get_by_role("main").get_by_role("link", name="shop").click()
    expect(page).to_have_url(empty_hub.url + empty_hub.p("shop", "laptop"))
    expect(page.get_by_role("link", name="Spawn agent")).to_be_visible()


def test_a_used_code_is_not_shown_again_when_its_project_goes(empty_hub, page):
    sign_in(page, empty_hub, "admin")
    page.goto(empty_hub.url + "/new")
    page.get_by_role("button", name="Get link code").click()
    empty_hub.world("register", project="shop", machine="laptop", code=page.get_by_test_id("link-code").inner_text())
    expect(page.get_by_test_id("linked")).to_be_visible(timeout=8000)
    empty_hub.world("unlink", project="shop", machine="laptop")
    expect(page.get_by_test_id("linked")).to_have_count(0, timeout=8000)
    expect(page.get_by_test_id("link-code")).to_have_count(0)
    page.get_by_role("button", name="Get link code").click()
    expect(page.get_by_text("waiting for project")).to_be_visible()


def test_a_code_that_is_gone_stops_the_wait(empty_hub, page):
    sign_in(page, empty_hub, "admin")
    page.goto(empty_hub.url + "/new")
    page.get_by_role("button", name="Get link code").click()
    expect(page.get_by_test_id("link-code")).to_be_visible()
    other = page.context.new_page()
    other.goto(empty_hub.url + "/settings/links")
    other.get_by_role("button", name=re.compile("^Cancel code")).click()
    page.bring_to_front()
    expect(page.get_by_test_id("expired")).to_be_visible(timeout=8000)
    expect(page.get_by_role("button", name="Get link code")).to_be_enabled()


def test_a_person_with_no_quota_is_not_offered_a_new_project(empty_hub, page):
    sign_in(page, empty_hub, "alice")
    expect(page.get_by_text("You don't have a role on any project")).to_be_visible()
    expect(page.get_by_role("link", name="Set up your first project")).to_have_count(0)
    page.goto(empty_hub.url + "/new")
    expect(page.get_by_text("You cannot link projects to this hub")).to_be_visible()
    expect(page.get_by_test_id("new-project")).to_have_count(0)


def test_a_code_that_is_cancelled_registers_nobody(single_hub, page):
    sign_in(page, single_hub, "admin")
    code = make_code(page, single_hub)
    page.get_by_test_id("link-codes").get_by_role("button", name=re.compile("^Cancel code")).click()
    expect(page.get_by_test_id("link-codes")).to_have_count(0)
    expect(page.get_by_test_id("new-code")).to_have_count(0)
    single_hub.world("register", project="fresh", machine="laptop", code=code)
    assert single_hub.world("verdict", project="fresh", machine="laptop")["State"] == "unregistered"
    expect(page.get_by_test_id("links").locator("tr[data-link=fresh]")).to_have_count(0)


def test_a_person_with_no_quota_makes_no_code(single_hub, page):
    sign_in(page, single_hub, "alice")
    answer = page.request.post(single_hub.url + "/api/v1/links/codes", data={}, headers={"Origin": single_hub.url})
    assert answer.status == 409


def test_the_address_a_link_used_to_show_is_gone(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + "/link/QXRB-7KPM")
    expect(page.get_by_test_id("signed-in-as")).to_be_visible()
    expect(page.get_by_role("button", name="Approve")).to_have_count(0)


def test_a_revoked_project_can_be_forgotten(single_hub, page):
    sign_in(page, single_hub, "admin")
    single_hub.world("add-project", project="fresh")
    page.goto(single_hub.url + "/settings/links")
    row = page.get_by_test_id("links").locator("tr[data-link=fresh]")
    row.get_by_role("button", name="Revoke fresh").click()
    dialog = page.get_by_role("dialog")
    dialog.get_by_label("Type").fill("fresh")
    dialog.get_by_role("button", name="Revoke").click()
    expect(row).to_contain_text("revoked")
    row.get_by_role("button", name="Forget fresh").click()
    page.get_by_role("dialog").get_by_role("button", name="Forget").click()
    expect(row).to_have_count(0)


def test_an_operator_revokes_a_project_and_it_leaves_the_hub(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.get_by_role("link", name=re.compile("^Settings")).click()
    expect(page.get_by_role("tab", name="Links")).to_have_attribute("aria-selected", "true")
    links = page.get_by_test_id("links")
    expect(links.locator("tr[data-link=web]")).to_contain_text("approved")
    links.get_by_role("button", name="Revoke web").click()
    dialog = page.get_by_role("dialog")
    expect(dialog.get_by_role("button", name="Revoke")).to_be_disabled()
    dialog.get_by_label("Type").fill("web")
    dialog.get_by_role("button", name="Revoke").click()
    expect(links.locator("tr[data-link=web]")).to_contain_text("revoked")
    assert single_hub.world("verdict", project="web")["State"] == "revoked"
    page.goto(single_hub.url)
    expect(projects_table(page).get_by_role("link", name="web")).to_have_count(0)


def test_a_project_that_unlinks_leaves_the_hub(single_hub, page):
    sign_in(page, single_hub, "admin")
    single_hub.world("unlink", project="data")
    expect(projects_table(page).get_by_role("link", name="data")).to_have_count(0, timeout=8000)


def test_a_newcomer_sees_nothing_until_an_owner_adds_them(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    expect(alice.get_by_text("have a role on any project")).to_be_visible()
    alice.goto(hub.url + hub.p("web"))
    expect(alice.get_by_role("heading", name="Not found")).to_be_visible()

    page.goto(hub.url + hub.p("web") + "/members")
    page.get_by_label("Person", exact=True).select_option(label="alice (alice@example.com)")
    page.get_by_label("Role", exact=True).select_option("user")
    page.get_by_role("button", name="Add", exact=True).click()
    expect(page.get_by_role("status")).to_contain_text("Roles updated")
    expect(page.locator("tr[data-user]")).to_have_count(2)

    alice.goto(hub.url + "/")
    expect(projects_table(alice).locator("[data-project]")).to_have_count(1)
    projects_table(alice).get_by_role("link", name="web").click()
    # a user does not see the other projects, nor the owner's tools
    expect(section(alice, "Members")).to_have_count(0)
    section(alice, "Advanced").click()
    expect(alice.get_by_role("tab", name="Spec")).to_be_visible()
    expect(alice.get_by_role("tab", name="Audit log")).to_have_count(0)


def test_an_owner_cannot_remove_themselves(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    hub.world("grant", project="web", user="alice", role="owner")
    alice.goto(hub.url + hub.p("web") + "/members")
    mine = alice.locator("tr[data-user]").filter(has_text="alice@example.com")
    expect(mine.get_by_role("button", name="Remove")).to_have_count(0)
    expect(mine.get_by_role("combobox")).to_be_disabled()
    # the operator who connected it is an owner like any other, and a co-owner can change that
    other = alice.locator("tr[data-user]").filter(has_text="admin")
    expect(other.get_by_role("button", name="Remove admin")).to_be_visible()


def test_removing_a_member_asks_first(hub, page, new_person):
    sign_in(page, hub, "admin")
    new_person("alice")
    hub.world("grant", project="web", user="alice", role="user")
    page.goto(hub.url + hub.p("web") + "/members")
    expect(page.locator("tr[data-user]")).to_have_count(2)
    page.get_by_role("button", name="Remove alice").click()
    expect(page.get_by_role("dialog").get_by_role("link", name="alice")).to_be_visible()
    page.get_by_role("dialog").get_by_role("button", name="Cancel").click()
    expect(page.locator("tr[data-user]")).to_have_count(2)
    page.get_by_role("button", name="Remove alice").click()
    page.get_by_role("dialog").get_by_role("button", name="Remove from the project").click()
    expect(page.locator("tr[data-user]")).to_have_count(1)


def test_spawn_stop_start_and_remove_an_agent(single_hub, page):
    sign_in(page, single_hub, "admin")
    projects_table(page).get_by_role("link", name="web").click()
    spawn(page, "fix-bug", "reviewer")
    # once made, its terminal opens: the user asked for an agent to work with
    close_terminal(page, "fix-bug")
    expect(page.get_by_test_id("activity")).to_have_text("idle")
    expect(page.get_by_test_id("task")).to_have_count(0)

    # it is stopped, started and removed from its row in the project's list: its page carries no action, only its details
    page.get_by_role("navigation", name="Breadcrumb").get_by_role("link", name="web").click()
    row = page.locator("tr[data-agent=fix-bug]")
    row.get_by_role("button", name="Stop fix-bug").click()
    expect(row).to_contain_text("stopped")
    expect(row.get_by_role("button", name=re.compile("^Terminal"))).to_be_disabled()
    row.get_by_role("button", name="Start fix-bug").click()
    expect(row).to_contain_text("idle")

    row.get_by_role("button", name="Remove fix-bug").click()
    page.get_by_role("dialog").get_by_role("button", name="Cancel").click()
    expect(row).to_be_visible()  # still here: the confirmation was refused
    row.get_by_role("button", name="Remove fix-bug").click()
    page.get_by_role("dialog").get_by_role("button", name="Remove", exact=True).click()
    # the project's list, where the agent is until it is gone; that was seen, so no toast says it
    expect(page.locator("tr[data-agent=fix-bug]")).to_have_count(0)
    expect(page.locator("tr[data-agent=coder-1]")).to_be_visible()
    expect(page.get_by_role("status").filter(has_text="Removed fix-bug")).to_have_count(0)
    assert single_hub.calls()[:1] and single_hub.calls()[0].startswith("spawn fix-bug user:")


def test_an_agent_removed_with_its_data_kept_is_listed_and_its_data_deleted(hub, page, new_person):
    alice = new_person("alice")
    hub.world("grant", project="web", user="alice", role="user")
    hub.world("leave", project="web", agent="old", user="alice")
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.p("web"))
    removed = page.get_by_test_id("removed-agents")
    old = removed.locator("tr[data-removed=old]")
    expect(old).to_contain_text("home, worktree repo, branch repo")
    expect(old.locator("td").nth(3)).to_have_text("2")  # not pushed
    expect(old).to_contain_text("alice")

    # a removal deletes the data unless Keep data is ticked
    page.locator("tr[data-agent=coder-1]").get_by_role("button", name="Remove coder-1").click()
    dialog = page.get_by_role("dialog")
    keep = dialog.get_by_label("Keep data")
    expect(keep).not_to_be_checked()
    expect(dialog).to_contain_text("Its container, home, worktrees and branches are deleted.")
    keep.check()
    expect(dialog).to_contain_text("Its home, worktrees and branches stay")
    dialog.get_by_role("button", name="Remove", exact=True).click()
    expect(removed.locator("tr[data-removed=coder-1]")).to_contain_text("home")
    assert hub.calls()[0] == "rm coder-1 keep-data"

    # any user of the project may delete it, told whose it was
    page.goto(hub.url + hub.p("web"))
    old.get_by_role("button", name="Delete the data of old").click()
    expect(dialog).to_contain_text("old (made by alice): home, worktree repo, branch repo, 2 unpushed")
    expect(dialog.get_by_role("link", name="alice")).to_have_attribute("href", re.compile("^/u"))
    dialog.get_by_role("button", name="Cancel").click()
    expect(old).to_be_visible()
    hub.world("fail-next", project="web", state="the volume is in use")
    old.get_by_role("button", name="Delete the data of old").click()
    dialog.get_by_role("button", name="Delete", exact=True).click()
    expect(old.get_by_test_id("task-error")).to_have_text("the volume is in use")
    old.get_by_role("button", name="Dismiss the failure on old").click()
    expect(old.get_by_test_id("task-error")).to_have_count(0)
    removed.get_by_role("button", name="Delete all data").click()
    expect(dialog).to_contain_text("Delete the data of 2 agents?")
    dialog.get_by_role("button", name="Delete", exact=True).click()
    expect(removed).to_have_count(0)


def test_a_user_who_operates_no_removed_agent_sees_and_deletes_their_data(hub, new_person):
    bob, _ = new_person("bob"), new_person("alice")
    hub.world("grant", project="web", user="bob", role="user")
    hub.world("leave", project="web", agent="old", user="alice")
    bob.goto(hub.url + hub.p("web"))
    bob.get_by_role("button", name="Delete the data of old").click()
    expect(bob.get_by_role("dialog")).to_contain_text("old (made by alice)")
    bob.get_by_role("dialog").get_by_role("button", name="Delete", exact=True).click()
    expect(bob.get_by_test_id("removed-agents")).to_have_count(0)


def test_a_long_list_of_removed_agents_can_be_deleted_on_a_phone(hub, page):
    sign_in(page, hub, "admin")
    page.set_viewport_size({"width": 390, "height": 844})
    items = [{"kind": "home", "name": "h"}, {"kind": "worktree", "workspace": "repo", "name": "w"}, {"kind": "branch", "workspace": "repo", "name": "b"}]
    page.route("**/removed", lambda route: route.fulfill(json={"removed": [{"name": f"agent-{n}", "template": "coder", "items": items} for n in range(20)]}))
    page.goto(hub.url + hub.p("web"))
    removed = page.get_by_test_id("removed-agents")
    first = removed.locator("[data-removed=agent-0]")
    expect(first).to_contain_text("branch repo, unpushed unknown")
    box = first.get_by_role("button", name="Delete the data of agent-0").bounding_box()
    assert box["x"] + box["width"] <= 390, "no scrolling sideways for it"
    removed.get_by_role("button", name="Delete all data").click()
    dialog = page.get_by_role("dialog")
    expect(dialog.get_by_role("button", name="Delete", exact=True)).to_be_in_viewport(ratio=1)
    expect(dialog.get_by_role("heading")).to_be_in_viewport(ratio=1)


def test_what_is_not_possible_with_removed_agents_says_why(hub, page):
    sign_in(page, hub, "admin")
    page.route("**/removed", lambda route: route.fulfill(status=502, json={"code": "link_error", "message": "no answer"}))
    page.goto(hub.url + hub.p("web") + "/spawn")
    expect(page.get_by_test_id("removed-error")).to_contain_text("no answer")
    expect(page.get_by_test_id("spawn-form").get_by_role("button", name="Spawn", exact=True)).to_be_enabled()  # the project checks too

    def older(route):
        project = route.fetch().json()
        project["features"] = [f for f in project["features"] if not f.startswith("agent-data")]
        route.fulfill(json=project)

    page.route(re.compile(r"/api/v1/p/[^/]+$"), older)
    page.goto(hub.url + hub.p("web"))
    page.get_by_role("button", name="Remove coder-1").click()
    dialog = page.get_by_role("dialog")
    expect(dialog.get_by_label("Keep data")).to_be_disabled()
    expect(dialog.locator(".help")).to_be_visible()


def test_data_that_is_being_deleted_is_not_re_used(hub, page, new_person):
    new_person("alice")
    hub.world("leave", project="web", agent="old", user="alice")
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.p("web") + "/spawn")
    form = page.get_by_test_id("spawn-form")
    form.get_by_label("Name").fill("old")
    form.get_by_label("Re-use").check()
    expect(form.get_by_role("button", name="Spawn", exact=True)).to_be_enabled()

    def deleting(route):
        body = route.fetch().json()
        body["removed"][0]["task"] = {"id": "t", "verb": "prune", "state": "running", "step": "", "agent": {"kind": "agent", "name": "old"}}
        route.fulfill(json=body)

    page.route("**/removed", deleting)
    page.route("**/removed/old", lambda route: route.fulfill(status=409, json={"code": "busy", "message": "busy"}))
    form.get_by_role("button", name="Delete them").click()
    page.get_by_role("dialog").get_by_role("button", name="Delete", exact=True).click()
    expect(form.get_by_role("button", name="Deleting…")).to_be_disabled()
    expect(form.get_by_role("button", name="Spawn", exact=True)).to_be_disabled()


def test_removed_agents_are_listed_when_no_template_and_no_agent_is_left(hub, page, new_person):
    new_person("alice")
    hub.world("leave", project="web", agent="old", user="alice")
    sign_in(page, hub, "admin")
    page.route(re.compile(r"/api/v1/p/[^/]+$"), lambda route: route.fulfill(json={**route.fetch().json(), "templates": [], "agents": []}))
    page.goto(hub.url + hub.p("web"))
    expect(page.get_by_role("heading", name="No agent yet")).to_be_visible()
    expect(page.get_by_test_id("removed-agents")).to_contain_text("old")


def test_a_name_that_has_data_waits_for_re_use_or_deletion_in_the_spawn_form(hub, page, new_person):
    new_person("alice")
    hub.world("grant", project="web", user="alice", role="user")
    hub.world("leave", project="web", agent="old", user="alice")
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.p("web") + "/spawn")
    form = page.get_by_test_id("spawn-form")
    left, submit = form.get_by_test_id("left-data"), form.get_by_role("button", name="Spawn", exact=True)
    name = form.get_by_label("Name")
    expect(name).to_have_value(re.compile("^coder-"))
    expect(left).to_have_count(0)
    name.fill("old")  # said as it is typed
    expect(left).to_contain_text("The following items are already using this agent name. Re-use them?")
    for item in ("home", "worktree repo", "branch repo, 2 unpushed", "alice", "coder"):
        expect(left).to_contain_text(item)
    expect(submit).to_be_disabled()
    name.fill("older")
    expect(left).to_have_count(0)
    expect(submit).to_be_enabled()
    name.fill("old")
    expect(submit).to_be_disabled()
    left.get_by_label("Re-use").check()
    expect(submit).to_be_enabled()
    submit.click()
    close_terminal(page, "old")
    expect(page.get_by_role("heading", name="old")).to_be_visible()
    assert [(s["Name"], s["Reuse"]) for s in hub.spawns()] == [("old", True)]

    # or it is deleted, and the name is free
    hub.world("leave", project="web", agent="older", user="alice")
    page.goto(hub.url + hub.p("web") + "/spawn")
    expect(name).to_have_value(re.compile("^coder-"))
    name.fill("older")
    left.get_by_role("button", name="Delete them").click()
    page.get_by_role("dialog").get_by_role("button", name="Delete", exact=True).click()
    expect(left).to_have_count(0)
    expect(submit).to_be_enabled()
    submit.click()
    close_terminal(page, "older")
    expect(page.get_by_role("heading", name="older")).to_be_visible()
    assert hub.spawns()[-1]["Reuse"] is False


def test_the_spawn_form_prefills_and_fixes_the_commit_identity_for_a_git_template(hub, page, new_person):
    alice = new_person("alice")
    hub.world("grant", project="web", user="alice", role="user")
    alice.goto(hub.url + hub.p("web"))
    alice.get_by_role("link", name="Spawn agent").click()
    dialog = alice.get_by_test_id("spawn-form")
    summary = dialog.get_by_test_id("git-identity-summary")
    expect(summary.get_by_role("heading", name="Git author")).to_be_visible()
    expect(summary.get_by_test_id("git-author")).to_have_text("alice <alice@example.com>")
    expect(summary.get_by_test_id("co-author")).to_have_text("✓ Accept agent's Co-Authored-By")
    expect(summary.get_by_role("button", name="Edit", exact=True)).to_be_visible()
    expect(dialog.locator('input[data-testid="git-author"]')).to_have_count(0)
    # a template without a git workspace shows no block and no fields
    dialog.get_by_label("Template", exact=True).select_option("reviewer")
    expect(dialog.locator(".git-block")).to_have_count(0)
    expect(dialog.get_by_test_id("git-author")).to_have_count(0)
    expect(dialog.get_by_test_id("co-author")).to_have_count(0)
    dialog.get_by_label("Template", exact=True).select_option("coder")
    expect(dialog.get_by_test_id("git-identity-summary")).to_be_visible()
    # Edit reveals the fields with the profile defaults
    dialog.get_by_test_id("git-edit").click()
    expect(dialog.get_by_test_id("git-identity-summary")).to_have_count(0)
    expect(dialog.get_by_test_id("git-cancel")).to_be_visible()
    author = dialog.get_by_test_id("git-author")
    email = dialog.get_by_test_id("git-email")
    coauthor = dialog.get_by_label("Accept agent's Co-Authored-By")
    expect(author).to_have_value("alice")
    expect(email).to_have_value("alice@example.com")
    expect(coauthor).to_be_checked()
    # Cancel discards the edits and restores the profile defaults in view mode
    author.fill("Someone Else")
    email.fill("else@example.com")
    coauthor.uncheck()
    dialog.get_by_test_id("git-cancel").click()
    expect(dialog.get_by_test_id("git-identity-summary")).to_be_visible()
    expect(dialog.get_by_test_id("git-author")).to_have_text("alice <alice@example.com>")
    expect(dialog.get_by_test_id("co-author")).to_have_text("✓ Accept agent's Co-Authored-By")
    # Edit again: the fields start from the restored defaults; a custom identity spawns
    dialog.get_by_test_id("git-edit").click()
    author = dialog.get_by_test_id("git-author")
    email = dialog.get_by_test_id("git-email")
    coauthor = dialog.get_by_label("Accept agent's Co-Authored-By")
    expect(author).to_have_value("alice")
    expect(email).to_have_value("alice@example.com")
    expect(coauthor).to_be_checked()
    author.fill("Ada Lovelace")
    email.fill("ada@example.com")
    coauthor.uncheck()
    dialog.get_by_label("Name", exact=True).fill("ada-agent")
    dialog.get_by_role("button", name="Spawn", exact=True).click()
    expect(alice.get_by_test_id("spawn-form")).to_have_count(0)
    expect(alice).to_have_url(re.compile(r"/a/[^/]+(/[a-z]+)?$"))
    close_terminal(alice, "ada-agent")
    toggle = alice.get_by_test_id("details-toggle")
    if toggle.get_attribute("aria-expanded") != "true":
        toggle.click()
    expect(alice.get_by_test_id("git-identity")).to_contain_text(re.compile(r"author\s*Ada Lovelace\s*email\s*ada@example\.com"))
    expect(alice.get_by_test_id("co-author")).to_contain_text("not allowed")
    asked = hub.spawns()
    assert len(asked) == 1 and (asked[0]["Template"], asked[0]["Name"]) == ("coder", "ada-agent")
    assert asked[0]["Actor"].startswith("user:")
    assert (asked[0]["GitName"], asked[0]["GitEmail"], asked[0]["GitCoAuthor"]) == ("Ada Lovelace", "ada@example.com", False)


def test_the_spawn_form_starts_editing_when_the_profile_cannot_prefill_the_commit_identity(hub, page, new_person):
    for user, name, email, error in (
        ("noemail", "No Email", "", "Enter both a git author name and a git email."),
        ("badmail", "Bad Mail", "not-an-email", "A git author email must look like name@example.com."),
    ):
        person = new_person(user)
        hub.world("grant", project="web", user=user, role="user")
        person.goto(hub.url + hub.p("web"))
        person.get_by_role("link", name="Spawn agent").click()
        dialog = person.get_by_test_id("spawn-form")
        expect(dialog.get_by_test_id("git-identity-summary")).to_have_count(0)
        expect(dialog.get_by_test_id("git-identity-edit")).to_be_visible()
        expect(dialog.get_by_test_id("git-cancel")).to_have_count(0)
        expect(dialog.get_by_test_id("git-author")).to_have_value(name)
        expect(dialog.get_by_test_id("git-email")).to_have_value(email)
        expect(dialog.get_by_role("alert")).to_have_text(error)
        dialog.get_by_role("link", name="Cancel", exact=True).click()


def test_the_spawn_dialog_suggests_a_name_that_is_not_a_number(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    page.get_by_role("link", name="Spawn agent").click()
    name = page.get_by_test_id("spawn-form").get_by_label("Name")
    expect(name).to_have_value(re.compile(r"^coder-[a-z]+[0-9]{4}$"))
    first = name.input_value()
    page.get_by_test_id("spawn-form").get_by_label("Template", exact=True).select_option("reviewer")
    expect(name).to_have_value(re.compile(r"^reviewer-[a-z]+[0-9]{4}$"))  # a suggestion follows the template
    page.get_by_test_id("spawn-form").get_by_role("button", name="Another suggestion").click()
    expect(name).not_to_have_value(first)
    name.fill("mine")
    page.get_by_test_id("spawn-form").get_by_label("Template", exact=True).select_option("coder")
    expect(name).to_have_value("mine")  # a name the user typed stays
    # a name of the wrong form says what is wrong as it is typed, and is not sent
    error = page.get_by_test_id("spawn-form").get_by_role("alert")
    name.fill("-mine")
    expect(error).to_have_text("Start with a lowercase letter or a digit.")
    name.fill("my agent")
    expect(error).to_have_text("Use only lowercase letters, digits, - and _.")
    page.get_by_test_id("spawn-form").get_by_role("button", name="Spawn", exact=True).click()
    expect(name).to_be_visible()
    assert not single_hub.spawns(), "a name of the wrong form reaches no project"
    name.fill("coder-1")
    expect(error).to_have_count(0)
    page.get_by_test_id("spawn-form").get_by_role("button", name="Spawn", exact=True).click()
    expect(page.get_by_test_id("spawn-form").get_by_role("alert")).to_contain_text("There is already an agent named coder-1")


def test_an_agent_can_start_on_a_task_and_an_unattended_one_needs_a_task(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    page.get_by_role("link", name="Spawn agent").click()
    dialog = page.get_by_test_id("spawn-form")
    dialog.get_by_label("Name").fill("alone")
    dialog.get_by_test_id("unattended").check()
    expect(dialog.get_by_label(re.compile("^Initial task"))).to_have_attribute("required", "")
    dialog.get_by_label(re.compile("^Initial task")).fill("deploy to staging")
    dialog.get_by_role("button", name="Spawn", exact=True).click()
    expect(page.get_by_role("heading", name="alone")).to_be_visible()
    asked = single_hub.spawns()
    assert len(asked) == 1 and (asked[0]["Name"], asked[0]["Task"], asked[0]["Unattended"], asked[0]["StarterName"]) == \
        ("alone", "deploy to staging", True, "admin")


def test_a_slow_spawn_is_one_agent_from_the_start_and_its_page_shows_the_steps(single_hub, page):
    sign_in(page, single_hub, "admin")
    projects_table(page).get_by_role("link", name="web").click()
    single_hub.world("hold", project="web")
    spawn(page, "slow-one", made=False)
    # the project lists it once, as the agent it will be, with what it is doing and who asked; it has no page before it is made
    row = page.locator("tr[data-agent=slow-one]")
    expect(row.get_by_test_id("task")).to_have_text("spawning")
    expect(row.get_by_test_id("task-step")).to_contain_text("create network web-slow-one")
    expect(row).to_contain_text("admin")
    expect(row).to_have_attribute("aria-busy", "true")
    expect(row.get_by_role("link", name="slow-one")).to_have_count(0)

    # once made, its page opens, with its terminal, as the user is still on the list
    single_hub.world("release", project="web")
    expect(page).to_have_url(re.compile(re.escape(single_hub.a("slow-one")) + "(/chat)?$"))
    close_terminal(page, "slow-one")
    expect(page.get_by_role("heading", name="slow-one")).to_be_visible()
    page.get_by_role("navigation", name="Breadcrumb").get_by_role("link", name="web").click()
    expect(row.get_by_test_id("task")).to_have_count(0)
    expect(row).to_contain_text("idle")
    expect(page.locator("tr[data-agent=slow-one]")).to_have_count(1)


def test_a_task_away_from_its_agent_has_a_toast_and_a_failure_stays_on_the_agent(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    single_hub.world("hold", project="web")
    page.locator("tr[data-agent=coder-1]").get_by_role("button", name="Stop coder-1").click()
    row = page.locator("tr[data-agent=coder-1]")
    expect(row.get_by_test_id("task")).to_have_text("stopping")
    expect(row.locator("td").nth(1).locator(".pill")).to_have_count(1)  # the task is the one status
    expect(row.get_by_role("button", name="Remove coder-1")).to_be_disabled()  # one task at a time
    # away from the agent, a toast says what runs, then how it ended
    page.get_by_role("link", name="Projects").first.click()
    expect(page.get_by_role("status").filter(has_text="Stopping coder-1")).to_be_visible()
    single_hub.world("release", project="web")
    expect(page.get_by_role("status").filter(has_text="Stopped coder-1")).to_be_visible()

    # a failure is on the agent, with why, until somebody who may dismisses it; the activity keeps it
    page.goto(single_hub.url + single_hub.p("web"))
    single_hub.world("fail-next", project="web", state="no room on the machine")
    page.locator("tr[data-agent=coder-1]").get_by_role("button", name="Start coder-1").click()
    expect(row.get_by_test_id("task")).to_have_text("start failed")
    expect(row.get_by_test_id("task-error")).to_have_text("no room on the machine")
    expect(page.get_by_role("alert").filter(has_text="Could not start coder-1: no room on the machine")).to_be_visible()
    row.get_by_role("button", name="Dismiss the failure on coder-1").click()
    expect(row.get_by_test_id("task")).to_have_count(0)
    # the project has no Activity page any more: its old address lands on the agents, and the agent's Activity tab keeps its tasks
    expect(section(page, "Activity")).to_have_count(0)
    page.goto(single_hub.url + single_hub.p("web") + "/activity")
    expect(page).to_have_url(re.compile(re.escape(single_hub.p("web")) + "$"))
    expect(section(page, "Agents")).to_have_attribute("aria-current", "page")
    page.goto(single_hub.url + single_hub.a("coder-1") + "/activity")
    activity = page.get_by_test_id("tasks")
    expect(activity.locator("tr").nth(1)).to_contain_text("start failed")
    expect(activity.locator("tr").nth(2)).to_contain_text("done")


def test_the_page_follows_the_agent_without_reloading(single_hub, page):
    sign_in(page, single_hub, "admin")
    projects_table(page).get_by_role("link", name="web").click()
    row = page.locator("tr[data-agent=coder-1]")
    expect(row).to_contain_text("refactoring the parser on local")
    single_hub.world("set-agent", project="web", agent="coder-1", state="working", text="writing the tests", waiting=True)
    expect(row).to_contain_text("writing the tests", timeout=8000)
    expect(row).to_contain_text("waiting for you")
    row.get_by_role("link", name="coder-1").click()
    expect(page.get_by_test_id("activity")).to_have_text("waiting for you")
    expect(page.locator(".pill[data-s=waiting]")).to_have_count(1)
    page.get_by_test_id("details-toggle").click()  # its status line is one of its details
    expect(page.get_by_test_id("status")).to_have_text("writing the tests")
    single_hub.world("set-agent", project="web", agent="coder-1", state="idle", text="done")
    expect(page.get_by_test_id("activity")).to_have_text("idle", timeout=8000)
    expect(page.get_by_test_id("status")).to_have_text("done", timeout=8000)
    expect(page.locator(".pill[data-s=waiting]")).to_have_count(0)


def test_an_idle_agent_shows_what_it_left_running(single_hub, page):
    long = "docker run --rm " + "--volume /a/long/path:/another/long/path " * 4 + "specs"
    tasks = [{"type": "shell", "text": long}, {"type": "subagent", "text": "Review the parser"}]
    single_hub.world("set-agent", project="web", agent="coder-1", state="idle", tasks=tasks, gitName="Ada Lovelace", gitEmail="ada@example.com")
    single_hub.world("expose", project="web", agent="coder-1", port=3000, text="shop")
    sign_in(page, single_hub, "admin")
    projects_table(page).get_by_role("link", name="web").click()
    row = page.locator("tr[data-agent=coder-1]")
    expect(row.locator(".pill[data-s=idle-tasks]")).to_have_text("idle")
    expect(row.get_by_test_id("background-tasks")).to_have_text("2 tasks running")
    expect(row.get_by_test_id("background-tasks")).to_have_attribute("title", f"shell: {long}\nsubagent: Review the parser")
    dot = page.locator("[data-testid=side-agent][data-agent=coder-1] .dot")
    expect(dot).to_have_attribute("data-s", "idle-tasks")
    row.get_by_role("link", name="coder-1").click()
    expect(page.get_by_test_id("activity")).to_have_text("idle")
    expect(page.get_by_test_id("background-tasks")).to_have_text("2 tasks running")
    page.get_by_test_id("details-toggle").click()
    # the tasks are last: they come and go, and must not move the rest
    panel, listed = page.get_by_test_id("agent-panel"), page.get_by_test_id("background-task")
    expect(panel.locator(".h-section")).to_have_text(["Details", "Status", "Origin", "Git", "Previews", "Resources", "Background tasks"])
    expect(listed.locator(".t")).to_have_text([long, "Review the parser"])
    # the icon's level and the light under each task move, but not for someone who asked for less motion
    light = "e => getComputedStyle(e, '::after').animationName"
    expect(dot).to_have_css("animation-name", "level")
    assert listed.first.evaluate(light) == "task-running"
    page.emulate_media(reduced_motion="reduce")
    expect(dot).to_have_css("animation-name", "none")
    assert listed.first.evaluate(light) == "none"

    # on a phone the list has the icon and no count, and a long text wraps in the drawer
    page.set_viewport_size({"width": 390, "height": 844})
    page.goto(single_hub.url + single_hub.p("web"))
    card = page.locator("li.agent-card[data-agent=coder-1]")
    expect(card.locator(".dot[data-s=idle-tasks]")).to_be_visible()
    expect(card).not_to_contain_text("running")
    page.goto(single_hub.url + single_hub.a("coder-1"))
    page.get_by_test_id("details-toggle").click()
    assert listed.first.bounding_box()["height"] > 2 * listed.last.bounding_box()["height"]
    assert panel.evaluate("e => e.scrollWidth <= e.clientWidth"), "the details scroll sideways"

    single_hub.world("set-agent", project="web", agent="coder-1", state="idle")
    expect(listed).to_have_count(0, timeout=8000)
    expect(panel.get_by_text("Background tasks")).to_have_count(0)
    expect(page.get_by_test_id("mbar-agent-status").locator(".dot")).to_have_attribute("data-s", "idle")


def test_there_is_no_messaging_in_the_web_ui(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.a("coder-1"))
    expect(page.get_by_role("heading", name="coder-1")).to_be_visible()
    expect(page.locator("textarea")).to_have_count(0)
    expect(page.get_by_role("button", name=re.compile("send", re.I))).to_have_count(0)


def test_the_terminal_types_into_the_agent_and_a_second_person_can_take_it_over(hub, page, new_person):
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.p("web"))
    row = page.locator("tr[data-agent=coder-1]")
    expect(row.get_by_test_id("presence")).to_have_count(0)
    row.get_by_role("button", name="Terminal coder-1").click()
    expect(terminal_state(page)).to_have_text("connected")
    terminal = terminal_text(page)
    expect(terminal).to_contain_text("attached to web/coder-1")
    page.locator(".tpane .xterm").click()
    page.keyboard.type("hello egzo")
    page.keyboard.press("Enter")
    expect(terminal).to_contain_text("you said: hello egzo")
    # the terminal is in the sidebar and the agent page says who holds it
    expect(page.get_by_role("option", name=re.compile("^coder-1, web"))).to_be_visible()
    page.get_by_role("link", name="Agent page").click()
    page.get_by_test_id("details-toggle").click()  # who holds it is one of its details
    expect(page.get_by_test_id("presence")).to_contain_text(re.compile(r"terminal\s*you"), timeout=8000)
    # an open terminal marks its Terminal button, never the agent's row
    page.goto(hub.url + hub.p("web"))
    row = page.locator("tr[data-agent=coder-1]")
    expect(row.get_by_role("button", name="Terminal coder-1")).to_have_attribute("data-open", "true")
    expect(row).not_to_have_attribute("aria-selected", "true")
    expect(page.locator("tr[data-agent=reviewer-1]").get_by_role("button", name="Terminal reviewer-1")).not_to_have_attribute("data-open", "true")

    alice = new_person("alice")
    hub.world("grant", project="web", user="alice", role="admin")
    alice.goto(hub.url + hub.p("web"))
    alice.locator("tr[data-agent=coder-1]").get_by_role("button", name="Terminal coder-1").click()
    expect(terminal_state(alice)).to_have_text("in use by someone else")
    expect(alice.get_by_role("status")).to_contain_text("admin is at this terminal")
    expect(alice.get_by_role("status").get_by_role("link", name="admin")).to_have_attribute("href", re.compile("^/u/"))
    expect(terminal_text(alice)).not_to_contain_text("attached to")
    alice.get_by_role("button", name="Take over").click()
    expect(terminal_text(alice)).to_contain_text("attached to web/coder-1")
    expect(terminal_state(page)).to_have_text("taken over")
    expect(page.get_by_role("option", name=re.compile("taken over"))).to_be_visible()
    alice.locator(".tpane .xterm").click()
    alice.keyboard.type("mine")
    alice.keyboard.press("Enter")
    expect(terminal_text(alice)).to_contain_text("you said: mine")
    expect(terminal_text(page)).not_to_contain_text("you said: mine")

    alice.get_by_role("button", name="Close terminal").click()
    expect(alice.locator(".tpane")).to_have_count(0)
    expect(alice.get_by_role("status")).to_contain_text("Detached from coder-1")


def test_several_terminals_stay_open_while_you_browse_and_the_leader_key_switches_them(single_hub, page):
    sign_in(page, single_hub, "admin")
    single_hub.world("set-agent", project="web", agent="coder-2", state="idle", text="second")
    page.goto(single_hub.url + single_hub.p("web"))
    page.locator("tr[data-agent=coder-1]").get_by_role("button", name="Terminal coder-1").click()
    expect(terminal_text(page, "coder-1")).to_contain_text("attached to web/coder-1")
    expect(page.locator("nav.side .back")).to_be_hidden()  # a desktop goes back with the top bar
    page.get_by_role("link", name="egzo hub, all projects").click()  # a page is shown; the terminal stays open
    expect(page.get_by_role("heading", name="Projects")).to_be_visible()
    page.goto(single_hub.url + single_hub.p("web"))  # even a reload brings it back
    expect(page.get_by_role("option", name=re.compile("^coder-1"))).to_be_visible()
    page.locator("tr[data-agent=coder-2]").get_by_role("button", name="Terminal coder-2").click(timeout=15000)
    expect(terminal_text(page, "coder-2")).to_contain_text("attached to web/coder-2")
    expect(page.locator(".side [role=option]")).to_have_count(2)

    # Ctrl+] then 1 goes to the first terminal; the keys go to the agent otherwise
    page.keyboard.press("Control+]")
    expect(page.locator(".leader")).to_be_visible()
    page.keyboard.press("1")
    expect(page.locator(".tpane[aria-label='Terminal of coder-1']")).to_be_visible()
    expect(page.locator(".tpane[aria-label='Terminal of coder-2']")).to_be_hidden()
    page.locator(".tpane[aria-label='Terminal of coder-1'] .xterm").click()
    page.keyboard.type("one")
    page.keyboard.press("Enter")
    expect(terminal_text(page, "coder-1")).to_contain_text("you said: one")
    # split: both are shown
    page.keyboard.press("Control+]")
    page.keyboard.press("s")
    expect(page.locator(".tpane:visible")).to_have_count(2)
    # Ctrl+] then d closes the focused one
    page.keyboard.press("Control+]")
    page.keyboard.press("d")
    expect(page.locator(".side [role=option]")).to_have_count(1)
    # and the page comes back with the leader and h
    page.keyboard.press("Control+]")
    page.keyboard.press("h")
    expect(page.get_by_role("heading", name="coder-1").or_(section(page, "Agents"))).to_be_visible()


def test_a_user_who_may_not_operate_the_agent_has_no_terminal(hub, page, new_person):
    sign_in(page, hub, "admin")
    bob = new_person("bob")
    hub.world("grant", project="web", user="bob", role="user")
    bob.goto(hub.url + hub.p("web"))
    expect(bob.get_by_role("heading", name="Agents", exact=True)).to_be_visible()
    expect(bob.locator("tr[data-agent=coder-1]").get_by_role("button", name="Terminal coder-1")).to_have_count(0)


def test_a_user_cannot_touch_an_agent_the_operator_spawned(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    hub.world("grant", project="web", user="alice", role="user")
    alice.goto(hub.url + hub.p("web"))
    expect(alice.locator("tr[data-agent=coder-1]")).to_be_visible()
    expect(alice.get_by_role("button", name="Stop coder-1")).to_have_count(0)
    expect(alice.get_by_role("button", name="Remove coder-1")).to_have_count(0)
    # but a user's own agent is theirs
    spawn(alice, "alices")
    alice.goto(hub.url + hub.p("web"))
    mine = alice.locator("tr[data-agent=alices]")
    expect(mine.get_by_role("button", name="Stop alices")).to_be_visible()
    expect(mine.get_by_role("button", name="Remove alices")).to_be_visible()
    alice.goto(hub.url + hub.p("web"))
    expect(alice.locator("tr[data-agent=alices]").get_by_role("button", name="Stop alices")).to_be_visible()
    expect(alice.locator("tr[data-agent=coder-1]").get_by_role("button", name="Stop coder-1")).to_have_count(0)


def test_an_operator_holds_a_project_as_soon_as_it_is_registered(single_hub, page):
    sign_in(page, single_hub, "admin")
    single_hub.world("add-project", project="fresh")
    expect(projects_table(page).get_by_role("link", name="fresh")).to_be_visible(timeout=10000)  # the page asks every three seconds


def test_a_project_whose_sidecar_logs_no_status_says_so_and_shows_its_agents_as_running(single_hub, page):
    sign_in(page, single_hub, "admin")
    single_hub.world("add-project", project="mute", state="silent")
    single_hub.world("set-agent", project="mute", agent="coder-1", state="working")
    page.goto(single_hub.url + single_hub.p("mute"))
    agent = page.get_by_test_id("agents").locator("tr[data-agent=coder-1]")
    expect(agent).to_be_visible()
    # nothing has been heard yet: the agent is not called "starting", and there is nothing to warn about yet
    expect(agent).not_to_contain_text("starting")
    # after a while of silence the page says why it cannot tell what the agent is doing
    expect(page.get_by_test_id("feed-banner")).to_contain_text("can't see what the agents are doing", timeout=15000)
    expect(page.get_by_test_id("feed-banner")).to_have_attribute("title", re.compile("writes no status"))
    expect(agent).to_contain_text("running")
    expect(agent).not_to_contain_text("starting")


def test_a_project_with_a_status_log_shows_what_its_agents_do_and_no_banner(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    expect(page.locator("tr[data-agent=coder-1]")).to_contain_text("working")
    expect(page.get_by_test_id("feed-banner")).to_have_count(0)


def test_only_an_operator_sees_the_settings(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    expect(alice.get_by_role("link", name=re.compile("^Settings"))).to_have_count(0)
    for path in ("/settings/links", "/settings/users"):
        alice.goto(hub.url + path)
        expect(alice.get_by_role("heading", name="Forbidden")).to_be_visible()
    # settings alone lands on the first tab
    page.goto(hub.url + "/settings")
    expect(page).to_have_url(hub.url + "/settings/links")
    expect(page.get_by_test_id("links")).to_be_visible()


def test_an_operator_makes_another_person_an_operator_and_the_last_one_stays(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    expect(alice.get_by_role("link", name=re.compile("^Settings"))).to_have_count(0)

    page.get_by_role("link", name=re.compile("^Settings")).click()
    page.get_by_role("tab", name="Users").click()
    users = page.get_by_test_id("users")
    expect(users.locator("tr[data-user]")).to_have_count(2)
    # the only operator cannot be removed
    expect(manage(page, hub, "admin").get_by_role("button", name="Remove operator")).to_be_disabled()

    panel = manage(page, hub, "alice")
    head = page.get_by_test_id("profile")
    expect(head.get_by_test_id("operator-badge")).to_have_count(0)
    panel.get_by_role("button", name="Make operator").click()
    page.get_by_role("dialog").get_by_role("button", name="Cancel").click()
    expect(head.get_by_test_id("operator-badge")).to_have_count(0)
    panel.get_by_role("button", name="Make operator").click()
    page.get_by_role("dialog").get_by_role("button", name="Make operator").click()
    expect(page.get_by_role("status")).to_contain_text("Now an operator")
    expect(head.get_by_test_id("operator-badge")).to_be_visible()

    # alice now has the settings, and oversees every project
    alice.goto(hub.url + "/")
    expect(alice.get_by_role("link", name=re.compile("^Settings"))).to_be_visible()
    expect(projects_table(alice).locator("[data-project]")).to_have_count(4)  # every project of both machines, none of them granted
    expect(projects_table(alice).locator("[data-project]").first).to_contain_text("operator")

    # with two operators, admin may step down, and is then no operator: their own profile has nothing to manage any more
    panel = manage(page, hub, "admin")
    expect(panel.get_by_role("button", name="Remove operator")).to_be_enabled()
    panel.get_by_role("button", name="Remove operator").click()
    page.get_by_role("dialog").get_by_role("button", name="Remove operator").click()
    expect(page.get_by_role("status")).to_contain_text("No longer an operator")
    expect(page.get_by_test_id("manage")).to_have_count(0)
    expect(page.get_by_role("link", name=re.compile("^Settings"))).to_have_count(0)

    # alice is the last one
    expect(manage(alice, hub, "alice").get_by_role("button", name="Remove operator")).to_be_disabled()


def test_the_users_list_shows_each_persons_roles_and_searches_by_name(hub, page, new_person):
    sign_in(page, hub, "admin")
    new_person("alice")
    new_person("bob")
    hub.world("grant", project="web", user="alice", role="user")
    hub.world("grant", project="web", machine="lab", user="alice", role="viewer")

    page.goto(hub.url + "/settings/users")
    users = page.get_by_test_id("users")
    expect(users.locator("tr[data-user]")).to_have_count(3)
    alice_row = users.locator("tr[data-user]").filter(has_text="alice@example.com")
    bob_row = users.locator("tr[data-user]").filter(has_text="bob@example.com")
    root_row = users.locator("tr[data-user]").filter(has=page.locator("b", has_text=re.compile("^admin$")))
    # one fact a column, under its title: no sentence above the table says what each means
    expect(users.locator("thead")).to_contain_text("OperatorRolesNotificationsLinked projectsMax")
    # on how many projects each holds a role; the profile says which
    expect(alice_row.get_by_test_id("held-roles")).to_have_text("2")
    expect(bob_row.get_by_test_id("held-roles")).to_have_text("–")
    expect(alice_row.get_by_test_id("operator-badge")).to_have_count(0)
    expect(bob_row.get_by_test_id("connected")).to_have_text("–")
    # admin connected every project, so owns each, and oversees them as an operator besides, as the mark's tooltip says
    expect(root_row.get_by_test_id("held-roles")).to_have_text("4")
    expect(root_row.get_by_test_id("operator-badge")).to_have_attribute("title", re.compile("oversees every project"))
    expect(root_row.get_by_test_id("connected")).to_have_text("4")
    expect(root_row.get_by_test_id("quota")).to_have_text("no limit")
    # by project name; the host tells two projects of one name apart
    alice_row.get_by_role("link", name="Manage alice").click()
    roles = page.get_by_test_id("profile-projects").locator("tr[data-project]")
    expect(roles).to_have_text([re.compile(r"web\s+lab\s*viewer"), re.compile(r"web\s+local\s*user")])

    page.goto(hub.url + "/settings/users")
    search = page.get_by_test_id("user-search")
    search.fill("ALI")
    expect(users.locator("tr[data-user]")).to_have_count(1)
    expect(users.locator("tr[data-user]")).to_contain_text("alice@example.com")
    search.fill("nobody-here")
    expect(users.locator("tr[data-user]")).to_have_count(0)
    expect(users).to_contain_text("Nobody matches")
    search.fill("")
    expect(users.locator("tr[data-user]")).to_have_count(3)


def test_a_persons_name_opens_their_profile_which_shows_each_viewer_only_what_they_see_elsewhere(hub, page, new_person):
    sign_in(page, hub, "admin")
    bob = new_person("bob")
    carol = new_person("carol")  # no role anywhere
    new_person("alice")
    hub.world("grant", project="web", user="alice", role="user")
    hub.world("grant", project="web", user="bob", role="user")
    hub.world("set-agent", project="web", agent="alice-1", template="coder", user="alice", state="working")

    # a member: alice's name on her agent opens her profile, with the project they share and nothing a member does not see
    bob.goto(hub.url + hub.p("web"))
    bob.get_by_test_id("agents").locator("tr", has_text="alice-1").get_by_test_id("owner").get_by_role("link", name="alice").click()
    profile = bob.get_by_test_id("profile")
    expect(profile.get_by_role("heading", name="alice")).to_be_visible()
    alice_url = bob.url
    row = bob.get_by_test_id("profile-projects").locator("tr[data-project]")
    expect(row).to_have_count(1)
    expect(row).to_contain_text("web")
    expect(row.get_by_test_id("profile-role")).to_have_text("-")  # only owners see who holds what
    expect(profile.get_by_test_id("profile-email")).to_have_count(0)
    for hidden in ("manage", "profile-account", "profile-activity"):
        expect(bob.get_by_test_id(hidden)).to_have_count(0)

    # the operator, who owns web: her role, her address, what she did, and the controls
    page.goto(alice_url)
    expect(page.get_by_test_id("profile-projects").locator("tr[data-project]").get_by_test_id("profile-role")).to_have_text("user")
    expect(page.get_by_test_id("profile-email")).to_have_text("alice@example.com")
    expect(page.get_by_test_id("profile-account")).to_be_visible()
    expect(page.get_by_test_id("profile-activity")).to_be_visible()
    expect(page.get_by_test_id("manage")).to_be_visible()

    # somebody who shares no project with her: who she is, and nothing else
    carol.goto(alice_url)
    expect(carol.get_by_test_id("profile").get_by_role("heading", name="alice")).to_be_visible()
    expect(carol.get_by_test_id("profile-projects").locator("tr[data-project]")).to_have_count(0)
    for hidden in ("profile-email", "manage", "profile-account", "profile-activity"):
        expect(carol.get_by_test_id(hidden)).to_have_count(0)
    carol.goto(hub.url + "/u/u000000000000")
    expect(carol.get_by_text("There is no such person")).to_be_visible()

    # an invite's reader who is signed in, and shares no project with the inviter yet: the name opens the inviter's profile
    page.goto(hub.url + hub.p("web") + "/members")
    page.get_by_role("button", name="Make an invite").click()
    carol.goto(page.get_by_test_id("invite-link").inner_text())
    carol.get_by_test_id("invite-grants").get_by_role("link", name="admin").click()
    expect(carol.get_by_test_id("profile").get_by_role("heading", name="admin")).to_be_visible()

    # your own profile, from your name in the top bar, is where you change how you sign in and your notifications
    bob.get_by_test_id("signed-in-as").click()
    expect(bob.get_by_test_id("profile").get_by_role("heading", level=1)).to_contain_text("(you)")
    expect(bob).to_have_url(re.compile("/u/"))
    expect(bob.get_by_test_id("profile-account")).to_be_visible()
    expect(bob.get_by_test_id("account")).to_be_visible()
    expect(bob.get_by_test_id("notifications")).to_be_visible()
    expect(bob.get_by_test_id("manage")).to_have_count(0)
    # the old address of the account page opens it too
    bob.goto(hub.url + "/settings/account")
    expect(bob).to_have_url(re.compile("/u/"))
    expect(bob.get_by_test_id("account")).to_be_visible()


def test_the_audit_log_shows_who_did_what_and_what_was_refused(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    hub.world("grant", project="web", user="alice", role="user")
    alice.goto(hub.url + hub.p("web"))
    spawn(alice, "alices")
    expect(alice.get_by_test_id("activity")).to_have_text("idle")  # made
    alice.request.post(hub.url + "/api/v1" + hub.a("coder-1") + "/rm", data={}, headers={"Origin": hub.url})  # refused: not alice's
    # the project's Audit log is a tab of Advanced, and keeps its address
    page.goto(hub.url + hub.p("web"))
    expect(section(page, "Audit log")).to_have_count(0)
    section(page, "Advanced").click()
    page.get_by_role("tab", name="Audit log").click()
    expect(page).to_have_url(re.compile(re.escape(hub.p("web")) + "/audit$"))
    expect(section(page, "Advanced")).to_have_attribute("aria-current", "page")
    audit = page.get_by_test_id("audit")
    expect(audit).to_contain_text("agent.spawn")
    expect(audit.locator("tr.refused")).to_contain_text("agent.rm")
    expect(audit.locator("tr.refused")).to_contain_text("alice")


def test_an_operator_reads_what_was_done_on_the_whole_hub(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    alice.goto(hub.url + "/settings/audit")
    expect(alice.get_by_role("heading", name="Forbidden")).to_be_visible()

    page.goto(hub.url + "/settings/audit")
    audit = page.get_by_test_id("audit")
    expect(audit).to_contain_text("user.signin")
    expect(audit.locator("tbody tr").first).to_be_visible()


def test_the_spec_and_the_logs_are_read_only_text(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    section(page, "Advanced").click()
    page.get_by_role("tab", name="Spec").click()
    expect(page.get_by_test_id("text")).to_contain_text("name: web")
    page.goto(single_hub.url + single_hub.a("coder-1"))
    page.get_by_role("tab", name="Logs").click()
    expect(page.get_by_test_id("text")).to_contain_text("log of coder-1")


def test_the_command_menu_opens_an_agent_terminal(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.keyboard.press("Control+k")
    page.get_by_role("combobox", name="Command").fill("coder-1")
    # an agent is listed once its link has pushed it, which can be after the sign-in, and Enter on an empty list only closes the menu
    expect(page.get_by_role("dialog", name="Command menu")).to_contain_text("web/coder-1")
    page.keyboard.press("Enter")
    expect(terminal_text(page, "coder-1")).to_contain_text("attached to web/coder-1")


def test_signing_out_ends_the_session(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.get_by_role("button", name="Sign out").click()
    expect(page.get_by_role("link", name="Sign in")).to_be_visible()
    page.goto(single_hub.url + "/")
    expect(page).to_have_url(re.compile(r"/login\?next="))


def test_the_pages_fit_a_phone(single_hub, browser):
    context = browser.new_context(viewport={"width": 390, "height": 800})
    page = context.new_page()
    sign_in_phone(page, single_hub)
    assert page.evaluate("document.documentElement.scrollWidth") <= 392, "the page scrolls sideways on a phone"
    # the project list has no left nav; a project's own nav opens from the menu button
    projects_table(page).get_by_role("link", name="web").first.click()
    expect(page.get_by_role("heading", name="Agents", exact=True)).to_be_visible()
    page.get_by_role("button", name="Open menu").click()
    expect(section(page, "Files")).to_be_visible()
    page.get_by_role("button", name="Close menu").click()
    assert page.evaluate("document.documentElement.scrollWidth") <= 392, "the project page scrolls sideways on a phone"
    # a menu item closes the drawer, so the page it opens is what you see
    page.get_by_role("button", name="Open menu").click()
    section(page, "Files").click()
    expect(page.get_by_role("heading", name="Files")).to_be_visible()
    expect(page.locator("nav.side")).not_to_be_visible()
    context.close()


def sign_in_phone(page, server):
    page.goto(server.url + "/login")
    page.get_by_label("Username").fill("admin")
    page.get_by_label("Password").fill(ADMIN_PASSWORD)
    page.get_by_role("button", name="Sign in", exact=True).click()
    expect(page.get_by_role("heading", name="Projects")).to_be_visible()


def test_a_wrong_password_is_refused_and_the_right_one_signs_in(hub, page):
    page.goto(hub.url + "/login")
    page.get_by_label("Password").fill("not the password")
    page.get_by_role("button", name="Sign in", exact=True).click()
    expect(page.get_by_role("alert")).to_contain_text("Wrong username or password")
    page.get_by_label("Password").fill(ADMIN_PASSWORD)
    page.get_by_role("button", name="Sign in", exact=True).click()
    expect(page.get_by_test_id("signed-in-as")).to_contain_text("admin")
    expect(page.get_by_role("heading", name="Projects")).to_be_visible()


def test_the_starter_account_links_single_sign_on_and_then_signs_in_with_it(hub, page, browser):
    sign_in(page, hub, "admin")
    page.get_by_test_id("signed-in-as").click()
    account = page.get_by_test_id("account")
    account.get_by_role("button", name="Link Test login").click()
    page.get_by_label("Who are you?").fill("boss")
    page.get_by_role("button", name="Sign in").click()
    expect(page.get_by_test_id("linked-as")).to_contain_text("boss@example.com")
    # unlinking is allowed: the password is still a way in
    expect(page.get_by_test_id("linked-as").get_by_role("button", name="Unlink")).to_be_enabled()

    context = browser.new_context()
    other = context.new_page()
    other.goto(hub.url + "/login")
    other.get_by_role("link", name="Sign in with Test login").click()
    other.get_by_label("Who are you?").fill("boss")
    other.get_by_role("button", name="Sign in").click()
    expect(other.get_by_test_id("signed-in-as")).to_contain_text("admin · operator")
    context.close()


def test_a_disabled_person_is_signed_out_and_cannot_sign_in_again(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    manage(page, hub, "alice").get_by_role("button", name="Disable").click()
    page.get_by_role("dialog").get_by_role("button", name="Disable").click()
    expect(page.get_by_role("status")).to_contain_text("Sign-in disabled")
    expect(page.get_by_test_id("profile").get_by_test_id("disabled-badge")).to_be_visible()
    # disabled users are hidden behind a filter
    page.goto(hub.url + "/settings/users")
    row = page.get_by_test_id("users").locator("tr[data-user]").filter(has_text="alice@example.com")
    expect(row).to_have_count(0)
    page.get_by_label(re.compile("Show disabled users")).check()
    expect(row.get_by_test_id("disabled-badge")).to_be_visible()

    alice.reload()
    expect(alice.get_by_role("link", name="Sign in with Test login")).to_be_visible()
    alice.get_by_role("link", name="Sign in with Test login").click()
    alice.get_by_label("Who are you?").fill("alice")
    alice.get_by_role("button", name="Sign in").click()
    expect(alice.get_by_role("alert")).to_contain_text("Sign-in refused")


def test_the_network_tab_says_why_a_host_was_denied_how_to_fix_it_and_when_it_is_fixed(single_hub, page):
    for _ in range(2):
        single_hub.world("audit", project="web", agent="coder-1", host="registry.npmjs.org", decision="deny", code="not-in-profile",
                         text="not allowed by the agent's egress profile")
    single_hub.world("audit", project="web", agent="coder-1", host="example.com", decision="allow", mode="tunnel")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    denied = page.locator('tr[data-agent="coder-1"]').get_by_test_id("denied")
    expect(denied).to_have_text("1 denied")
    denied.click()
    expect(page).to_have_url(single_hub.url + single_hub.a("coder-1") + "/network")

    row = page.get_by_test_id("denials").locator('tr[data-host="registry.npmjs.org"]')
    expect(row).to_contain_text("not in the profile")
    expect(row.locator("td").nth(2)).to_have_text("2")
    row.get_by_role("button", name="How to fix").click()
    expect(page.get_by_test_id("fix-yaml")).to_have_text("egress:\n  default:\n    allow: [registry.npmjs.org]")
    expect(page.get_by_test_id("fix")).to_contain_text("egzo project up")
    connections = page.get_by_test_id("connections")
    expect(connections.locator('tr[data-host="example.com"]')).to_contain_text("allow")
    page.get_by_label("denied and failed only").check()
    expect(connections.locator('tr[data-host="example.com"]')).to_have_count(0)

    # the profile was changed and the agent got through: the denial is fixed, and the list stops counting it
    single_hub.world("audit", project="web", agent="coder-1", host="registry.npmjs.org", decision="allow", mode="tunnel")
    expect(page.get_by_test_id("denials")).to_contain_text("Nothing was denied that is not fixed since")
    page.get_by_label("show fixed").check()
    expect(row).to_contain_text("fixed")
    page.goto(single_hub.url + single_hub.p("web"))
    expect(page.locator('tr[data-agent="coder-1"]').get_by_test_id("denied")).to_have_count(0)


def test_the_graph_puts_each_agent_under_who_asks_it_the_most_and_its_list_says_the_same(single_hub, page):
    single_hub.world("set-agent", project="web", agent="po-1", template="planner")
    single_hub.world("set-agent", project="web", agent="coder-2", actor="agent:po-1")
    for i in range(3):
        single_hub.world("message-event", project="web", agent="coder-1", code=f"m{i}", actor="agent:po-1", role="agent:coder-1", subject="s", text="t")
    single_hub.world("message-event", project="web", agent="coder-1", code="m9", actor="agent:coder-2", role="agent:coder-1", kind="update", subject="s", text="t")
    single_hub.world("audit", project="web", agent="coder-1", host="pypi.org", decision="deny", code="not-in-profile")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    page.get_by_role("navigation", name="Project").get_by_role("link", name="Graph").click()
    graph = page.get_by_test_id("graph")
    expect(graph.locator('[data-card="po-1"]')).to_be_visible()
    expect(graph.locator('[data-line="po-1→coder-1"]')).to_have_class(re.compile(r"\btree\b"))  # asked the most
    expect(graph.locator('[data-line="po-1→coder-2"]')).to_have_class(re.compile(r"\btree\b"))  # spawned it, asked nothing
    expect(graph.locator('[data-line="coder-2→coder-1"]')).to_have_class(re.compile(r"\bpeer\b"))
    page.get_by_test_id("net").check()
    expect(graph.locator('[data-card="coder-1"]')).to_contain_text("pypi.org: 1 refused")

    page.get_by_role("button", name="List").click()
    expect(page.get_by_test_id("graph-agents").locator("tr", has_text="coder-1").locator("td").nth(1)).to_have_text("po-1")
    expect(page.get_by_test_id("graph-messages").locator("tr", has_text="update")).to_contain_text("coder-2")
    page.get_by_role("button", name="Chart").click()
    graph.locator('[data-card="coder-2"]').click()
    expect(page).to_have_url(single_hub.url + single_hub.a("coder-2") + "/chat")


def test_the_graph_marks_the_agents_waiting_on_you_and_says_each_agents_status_line_on_hover(single_hub, page):
    status = "waiting on the admin to choose the branch to push the parser refactoring to, then running the whole test suite again"
    single_hub.world("set-agent", project="web", agent="coder-1", text=status)
    single_hub.world("set-agent", project="web", agent="coder-2", actor="agent:coder-1")
    for code, agent in (("m1", "coder-1"), ("m2", "coder-2")):
        single_hub.world("message-event", project="web", agent=agent, code=code, actor="agent:" + agent, user="admin", kind="question",
                         subject="Which branch " + agent, text="?")
    single_hub.world("message-event", project="web", agent="coder-1", code="m3", actor="agent:coder-1", role="agent:coder-2", subject="s", text="t")
    sign_in(page, single_hub, "admin")
    web = single_hub.p("web")
    page.goto(single_hub.url + web + "/graph")
    graph = page.get_by_test_id("graph")
    card = graph.locator('[data-card="coder-1"]')
    expect(card.get_by_test_id("waiting-on-you")).to_have_count(1)
    expect(graph.locator('[data-card="admin"]').get_by_test_id("waiting-on-you")).to_have_count(0)  # people's cards do not change
    graph.locator('[data-card="admin"] a').click()
    expect(page).to_have_url(re.compile("/u/"))
    page.go_back()

    # the hover card: the whole status line, inside the chart, on hover and on keyboard focus
    tip = page.get_by_test_id("graph-tip")
    card.hover()
    expect(tip).to_contain_text(status)
    expect(tip).to_contain_text("coder")
    box, fig = tip.bounding_box(), page.locator(".fig").bounding_box()
    assert fig["x"] <= box["x"] and box["x"] + box["width"] <= fig["x"] + fig["width"] + 1, (box, fig)
    assert fig["y"] <= box["y"] and box["y"] + box["height"] <= fig["y"] + fig["height"] + 1, (box, fig)
    page.mouse.move(0, 0)
    expect(tip).to_have_count(0)
    card.focus()
    expect(tip).to_contain_text(status)

    page.get_by_role("button", name="List").click()
    row = page.get_by_test_id("graph-agents").locator("tr").filter(has=page.locator("td:first-child").get_by_role("link", name="coder-1", exact=True))
    expect(row).to_contain_text(status)
    coder = single_hub.world("agent-id", project="web", agent="coder-1")
    expect(row.get_by_test_id("waiting-on-you")).to_have_attribute("href", "/inbox?project=" + web[3:] + "&agent=" + coder)
    page.get_by_role("button", name="Chart").click()

    # the envelope opens the inbox, on that agent's messages only; the card elsewhere still opens the agent
    card.get_by_test_id("waiting-on-you").click()
    expect(page).to_have_url(single_hub.url + "/inbox?project=" + web[3:] + "&agent=" + coder)
    expect(page.get_by_test_id("inbox-item")).to_have_count(1)
    expect(page.locator('[data-message="m1"]')).to_be_visible()
    page.get_by_test_id("inbox-agent").click()
    expect(page.get_by_test_id("inbox-item")).to_have_count(2)
    page.goto(single_hub.url + web + "/graph")
    page.locator('[data-card="coder-2"]').click(position={"x": 20, "y": 30})
    expect(page).to_have_url(single_hub.url + single_hub.a("coder-2") + "/chat")


def test_an_agent_blocked_in_its_chat_waits_in_its_principals_inbox_and_on_the_graph_until_it_is_unblocked(single_hub, page):
    # coder-1 was spawned by an agent working for the admin: it is the admin it needs
    single_hub.world("set-agent", project="web", agent="po-1", user="admin")
    single_hub.world("set-agent", project="web", agent="coder-1", state="blocked", actor="agent:po-1", user="admin", text="asking which branch to push to")
    sign_in(page, single_hub, "admin")
    web = single_hub.p("web")
    page.goto(single_hub.url + "/inbox")
    card = page.get_by_test_id("inbox-item")
    expect(card).to_have_count(1)
    expect(card).to_contain_text("coder-1")
    expect(card).to_contain_text("asking which branch to push to")
    expect(card).to_contain_text("Needs you in its chat.")
    expect(card.get_by_role("button")).to_have_count(0)  # no answer buttons: the answer happens in the chat
    expect(card.get_by_role("link", name="Open chat")).to_have_attribute("href", single_hub.a("coder-1") + "/chat")
    page.get_by_role("tab", name="Archive").click()
    expect(page.get_by_text("Nothing archived yet")).to_be_visible()

    # on the Graph, its envelope opens its chat
    page.goto(single_hub.url + web + "/graph")
    page.locator('[data-card="coder-1"]').get_by_test_id("waiting-on-you").click()
    expect(page).to_have_url(single_hub.url + single_hub.a("coder-1") + "/chat")

    # unblocked, it leaves the inbox and the envelope goes
    page.goto(single_hub.url + "/inbox")
    expect(page.get_by_test_id("inbox-item")).to_have_count(1)
    single_hub.world("set-agent", project="web", agent="coder-1", state="working", actor="agent:po-1", user="admin")
    expect(page.get_by_test_id("inbox-item")).to_have_count(0)
    page.goto(single_hub.url + web + "/graph")
    expect(page.locator('[data-card="coder-1"]')).to_be_visible()
    expect(page.locator('[data-card="coder-1"]').get_by_test_id("waiting-on-you")).to_have_count(0)


def test_the_network_tab_is_in_the_sidebar_and_says_where_a_connection_came_from_and_who_it_only_claimed_to_be(single_hub, page):
    single_hub.world("audit", project="web", agent="coder-1", host="example.com", decision="allow", mode="tunnel")
    single_hub.world("audit", project="web", agent="coder-1", host="api.example.com", decision="deny", code="credentials",
                     text="invalid proxy credentials")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    section(page, "Network").click()
    expect(page).to_have_url(single_hub.url + single_hub.p("web") + "/network")

    connections = page.get_by_test_id("connections")
    proved = connections.locator('tr[data-host="example.com"]')
    expect(proved.locator("td").nth(1)).to_have_text("coder-1")
    proved.click()
    expect(page.get_by_test_id("from")).to_contain_text("From 10.89.3.2, curl/8.11.1")
    proved.click()

    claimed = connections.locator('tr[data-host="api.example.com"]')
    expect(claimed.locator("td").nth(1)).to_have_text("coder-1?")
    claimed.click()
    expect(page.get_by_test_id("from")).to_contain_text("claimed to be coder-1, not proved")
    denial = page.get_by_test_id("denials").locator('tr[data-host="api.example.com"]')
    expect(denial).to_contain_text("coder-1? (unauthenticated)")
    denial.get_by_role("button", name="How to fix").click()
    expect(page.get_by_test_id("denial-from")).to_have_text("Latest from 10.89.3.2, curl/8.11.1, claimed to be coder-1, not proved.")


def test_the_network_tab_shows_which_requests_carried_a_credential_and_why_the_others_did_not(single_hub, page):
    outside = "not under the paths of service \"opencode\", so sent without its credential"
    single_hub.world("audit", project="web", agent="coder-1", host="opencode.ai", decision="allow", mode="inject", service="opencode",
                     requests=[{"path": "/zen/v1/chat", "injected": "opencode"}, {"path": "/inference/v1", "injected": "opencode"},
                               {"path": "/docs", "code": "outside-paths", "text": outside}])
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web") + "/network")

    row = page.get_by_test_id("connections").locator('tr[data-host="opencode.ai"]')
    expect(row.get_by_test_id("injected")).to_have_text("opencode")
    expect(row.get_by_test_id("injected")).to_have_attribute("title", "the proxy set the credential of service opencode on 2 of 3 requests")
    expect(row.get_by_test_id("without-credential")).to_have_text("1 without credential")
    row.click()
    steps = page.get_by_test_id("step")
    expect(steps.nth(0)).to_contain_text("service opencode")
    expect(steps.nth(1)).to_contain_text("GET /zen/v1/chat")
    expect(steps.nth(1)).to_contain_text("opencode")
    expect(steps.nth(3)).to_contain_text("[outside-paths] " + outside)


def test_the_services_tab_says_each_credential_by_name_and_whether_it_works_and_the_templates_say_it_too(single_hub, page):
    single_hub.world("audit", project="web", agent="coder-1", host="api.github.com", decision="allow", mode="inject", service="github",
                     requests=[{"path": "/user", "injected": "github", "status": 401}])
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web") + "/network")
    page.get_by_role("tab", name="Services").click()
    expect(page).to_have_url(re.compile(r"/services$"))
    expect(page.get_by_role("link", name="Network")).to_have_attribute("aria-current", "page")

    services = page.get_by_test_id("services")
    github = services.locator('tr[data-service="github"]')
    # the secret by its name, its vault in a pill; never a value
    expect(github.get_by_test_id("credential")).to_have_text(re.compile(r"^\s*github/token\s*main\s*$"))
    expect(github.get_by_test_id("vault")).to_have_text("main")
    expect(github.get_by_test_id("state")).to_have_text("rejected recently")
    expect(github.get_by_test_id("state-text")).to_have_text("answered 401")
    expect(github.get_by_test_id("last-used")).not_to_have_text("never")
    expect(github).to_contain_text("coder")
    claude = services.locator('tr[data-service="claude"]')
    expect(claude.get_by_test_id("state")).to_have_text("signed in")
    expect(claude.get_by_test_id("expires")).to_contain_text("auto-renews")
    expect(services.locator('tr[data-service="anthropic"]').get_by_test_id("state")).to_have_text("unused")

    # the templates: each service of the profile with its state, the model's marked, and a warning when its sign-in ended
    single_hub.world("sign-in", project="web", service="claude", state="ended", text="the provider refused the refresh")
    try:
        page.goto(single_hub.url + single_hub.p("web"))
        coder = page.locator('[data-testid="template"][data-template="coder"]')
        expect(coder.get_by_test_id("signin-warning")).to_have_text("new agents will ask to sign in")
        coder.get_by_role("link", name="Template details of coder").click()
        chips = page.get_by_test_id("template-services")
        expect(chips.locator('[data-service="claude"]')).to_have_attribute("data-model", "")
        expect(chips.locator('[data-service="github"]').get_by_test_id("state")).to_have_text("rejected recently")
        expect(chips.locator('[data-service="anthropic"]')).to_have_count(0)  # another template's
        expect(page.get_by_test_id("template-page").get_by_test_id("signin-warning")).to_have_text("new agents will ask to sign in")
        page.goto(single_hub.url + single_hub.p("web"))
        expect(page.locator('[data-testid="template"][data-template="reviewer"]').get_by_test_id("signin-warning")).to_have_count(0)
    finally:
        single_hub.world("sign-in", project="web", service="claude", state="live")


def test_a_stranger_at_the_provider_is_refused_without_an_invite(hub, page):
    page.goto(hub.url + "/login")
    page.get_by_role("link", name="Sign in with Test login").click()
    page.get_by_label("Who are you?").fill("stranger")
    page.get_by_role("button", name="Sign in").click()
    expect(page.get_by_role("alert")).to_contain_text("takes an invite")


def test_an_owner_invites_somebody_with_a_link_that_works_once(hub, page, browser):
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.p("web") + "/members")
    page.get_by_label("Invite as").select_option("user")
    page.get_by_role("button", name="Make an invite").click()
    link = page.get_by_test_id("invite-link").inner_text()
    assert "/invite#egzo-invite-" in link
    expect(page.get_by_test_id("invites").locator("tr[data-invite]")).to_have_count(1)

    context = browser.new_context()
    guest = context.new_page()
    guest.goto(link)
    expect(guest.get_by_test_id("invite-grants")).to_contain_text("admin invites you to web as user")
    guest.get_by_role("button", name="Continue with Test login").click()
    guest.get_by_label("Who are you?").fill("guest")
    guest.get_by_role("button", name="Sign in").click()
    expect(guest.get_by_test_id("signed-in-as")).to_contain_text("guest")
    expect(projects_table(guest).get_by_role("link", name="web")).to_be_visible()

    second = context.new_page()
    second.goto(link)
    expect(second.get_by_test_id("invite-gone")).to_contain_text("no longer good")
    context.close()
    page.reload()
    expect(page.locator("tr[data-user]").filter(has_text="guest")).to_be_visible()
    expect(page.get_by_test_id("invites")).to_have_count(0)


def test_a_person_from_outside_makes_a_local_account_from_an_invite(hub, page, browser):
    sign_in(page, hub, "admin")
    page.goto(hub.url + "/settings/invites")
    page.get_by_label("Projects they may connect").fill("2")
    page.get_by_role("button", name="Make an invite").click()
    link = page.get_by_test_id("invite-link").inner_text()

    context = browser.new_context()
    guest = context.new_page()
    guest.goto(link)
    expect(guest.get_by_test_id("invite-grants")).to_contain_text("to connect up to 2 projects")
    guest.get_by_label("Choose a username").fill("guest")
    guest.get_by_label("Choose a password").fill("correct horse battery")
    guest.get_by_role("button", name="Create account").click()
    expect(guest.get_by_test_id("signed-in-as")).to_contain_text("guest")
    # a quota is what lets a person connect a project
    guest.goto(hub.url + "/settings/links")
    expect(guest.get_by_test_id("quota")).to_have_text("0 of 2 projects")
    guest.get_by_role("button", name="Link a project").click()
    expect(guest.get_by_test_id("link-code")).to_contain_text("egzo-link-")
    expect(guest.get_by_test_id("links")).to_have_count(0)
    context.close()


def test_a_person_signed_in_accepts_an_invite(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    page.goto(hub.url + hub.p("web") + "/members")
    page.get_by_role("button", name="Make an invite").click()
    link = page.get_by_test_id("invite-link").inner_text()
    alice.goto(link)
    alice.get_by_role("button", name="Accept").click()
    expect(alice.get_by_role("heading", name="Agents", exact=True)).to_be_visible()
    expect(alice.get_by_role("navigation", name="Breadcrumb")).to_contain_text("web")


def test_an_invite_can_be_revoked(hub, page, browser):
    sign_in(page, hub, "admin")
    page.goto(hub.url + "/settings/invites")
    page.get_by_role("button", name="Make an invite").click()
    link = page.get_by_test_id("invite-link").inner_text()
    page.get_by_test_id("invites").get_by_role("button", name=re.compile("^Revoke invite")).click()
    expect(page.get_by_text("No invite is waiting")).to_be_visible()
    context = browser.new_context()
    guest = context.new_page()
    guest.goto(link)
    expect(guest.get_by_test_id("invite-gone")).to_be_visible()
    context.close()


def test_an_operator_quota_and_a_person_over_it(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    alice.goto(hub.url + "/settings/links")
    expect(alice.get_by_role("heading", name="Forbidden")).to_be_visible()
    panel = manage(page, hub, "alice")
    panel.get_by_label("Project quota of alice").fill("1")
    panel.get_by_role("button", name="Save").click()
    expect(page.get_by_role("status")).to_contain_text("Project quota: 1")
    alice.reload()
    expect(alice.get_by_role("button", name="Link a project")).to_be_enabled()


def test_an_operator_goes_further_only_with_a_role_they_give_themselves(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    manage(page, hub, "alice").get_by_role("button", name="Make operator").click()
    page.get_by_role("dialog").get_by_role("button", name="Make operator").click()
    expect(page.get_by_role("status")).to_contain_text("Now an operator")

    alice.goto(hub.url + hub.p("web"))
    expect(section(alice, "Network")).to_have_count(0)
    alice.goto(hub.url + hub.p("web") + "/advanced")
    expect(alice.get_by_role("tab", name="Spec")).to_have_count(0)
    alice.goto(hub.url + hub.p("web"))
    expect(alice.get_by_text("Spawn agent", exact=True)).to_have_count(0)
    expect(alice.get_by_test_id("agents").get_by_role("button", name=re.compile("^Terminal"))).to_have_count(0)
    expect(alice.get_by_role("cell", name="coder-1")).to_be_visible()
    section(alice, "Members").click()
    alice.get_by_label("Your role").select_option("admin")
    alice.get_by_role("button", name="Give me the role").click()
    alice.get_by_role("dialog").get_by_role("button", name="Give me the role").click()
    expect(alice.get_by_role("status")).to_contain_text("Your role is set")
    expect(alice.get_by_test_id("members")).to_contain_text("alice")
    alice.goto(hub.url + hub.p("web") + "/audit")
    expect(alice.get_by_test_id("audit")).to_contain_text("role.set")
    expect(alice.get_by_test_id("audit").locator("tr", has_text="role.set").first.locator("td.wrap a[href^='/u/']")).to_have_text("alice")
    alice.goto(hub.url + hub.p("web"))
    expect(section(alice, "Network")).to_be_visible()


def test_an_owner_unlinks_and_the_project_is_not_touched(hub, page):
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.p("data") + "/advanced")
    page.get_by_role("button", name="Unlink data").click()
    dialog = page.get_by_role("dialog")
    dialog.get_by_role("textbox").fill("data")
    dialog.get_by_role("button", name="Unlink").click()
    expect(page.get_by_role("status")).to_contain_text("Unlinked data")
    expect(projects_table(page).get_by_role("link", name="data")).to_have_count(0)
    assert not [c for c in (hub.calls("data") or []) if c.startswith(("rm", "stop"))]
    assert hub.world("verdict", project="data")["State"] == "unregistered"


def test_a_project_left_without_an_owner_is_shown_to_the_operators(hub, page, new_person):
    sign_in(page, hub, "admin")
    alice = new_person("alice")
    hub.world("grant", project="web", user="alice", role="owner")
    hub.world("grant", project="web", user="admin", role="user")
    manage(page, hub, "alice").get_by_role("button", name="Disable").click()
    page.get_by_role("dialog").get_by_role("button", name="Disable").click()
    expect(page.get_by_role("status")).to_contain_text("Sign-in disabled")
    page.goto(hub.url + "/")
    expect(page.get_by_test_id("ownerless")).to_contain_text("web")
    page.goto(hub.url + "/settings/links")
    page.get_by_test_id("links").get_by_test_id("no-owner").first.click()
    expect(page.get_by_test_id("ownerless")).to_be_visible()


def test_each_project_says_what_egzo_it_runs_and_one_that_is_older_or_refused_says_so(single_hub, page):
    single_hub.world("egzo-release", project="web", text="0.4.0")
    single_hub.world("egzo-release", project="data", text="0.5.0")  # what the test hub runs
    sign_in(page, single_hub, "admin")
    web, data = (projects_table(page).locator(f"[data-project={name}]") for name in ("web", "data"))
    expect(web.get_by_test_id("release")).to_have_text("egzo 0.4.0")
    expect(web.get_by_test_id("older-release")).to_be_visible()
    expect(data.get_by_test_id("release")).to_have_text("egzo 0.5.0")
    expect(data.get_by_test_id("older-release")).to_have_count(0)
    expect(web.get_by_test_id("refused")).to_have_count(0)

    page.goto(single_hub.url + single_hub.p("web"))
    crumbs = page.get_by_role("navigation", name="Breadcrumb")
    expect(crumbs.get_by_test_id("release")).to_have_text("egzo 0.4.0")
    expect(crumbs.get_by_test_id("older-release")).to_be_visible()
    page.goto(single_hub.url + single_hub.p("web") + "/advanced")
    expect(page.get_by_test_id("release-row")).to_contain_text("egzo 0.4.0")
    expect(page.get_by_test_id("release-row")).to_contain_text("compatible")
    expect(page.get_by_test_id("refused-banner")).to_have_count(0)

    # the project's link dials with another protocol, and the hub refuses it: the project says so, and why, until it connects again
    single_hub.world("refuse", project="web")
    banner = page.get_by_test_id("refused-banner")
    expect(banner).to_contain_text("This hub refused the project's link")
    expect(banner).to_contain_text("upgrade the hub")
    expect(page.get_by_test_id("release-row")).to_contain_text("refused")
    expect(crumbs.get_by_test_id("refused")).to_be_visible()
    page.goto(single_hub.url + "/settings/links")
    expect(page.get_by_test_id("links").locator("tr[data-link=web]").get_by_test_id("refused")).to_be_visible()
    expect(page.get_by_test_id("links").locator("tr[data-link=web]").get_by_test_id("release")).to_have_text("egzo 0.4.0")
    page.goto(single_hub.url + "/")
    expect(web.get_by_test_id("refused")).to_be_visible()

    single_hub.world("up", project="web")
    expect(web.get_by_test_id("refused")).to_have_count(0)
    page.goto(single_hub.url + single_hub.p("web"))
    expect(page.get_by_test_id("refused-banner")).to_have_count(0)


def test_the_agents_page_is_by_template_and_the_templates_page_is_gone(single_hub, page):
    single_hub.world("set-agent", project="web", agent="old-1", template="legacy")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    groups = page.get_by_test_id("template")
    # the published templates in their order, then the retired one that still has an agent
    expect(groups).to_have_count(4)
    assert [groups.nth(i).get_attribute("data-template") for i in range(4)] == ["coder", "planner", "reviewer", "legacy"]
    coder = page.locator("[data-testid=template][data-template=coder]")
    expect(coder.get_by_test_id("template-line")).to_have_text(re.compile(r"claude-code.*claude-sonnet-5-5.*default"))
    expect(coder.get_by_test_id("agents").locator("tr[data-agent=coder-1]")).to_contain_text("refactoring the parser")
    expect(coder.locator("tr[data-agent=reviewer-1]")).to_have_count(0)
    # what else the template gives an agent is on its own page
    expect(page.get_by_test_id("template-facts")).to_have_count(0)
    planner = page.locator("[data-testid=template][data-template=planner]")
    expect(planner.locator(".tg-none")).to_have_text("none")
    expect(planner.get_by_test_id("agents")).to_have_count(0)
    legacy = page.locator("[data-testid=template][data-template=legacy]")
    expect(legacy).to_contain_text("retired")
    expect(legacy.locator("tr[data-agent=old-1]")).to_be_visible()
    # one Spawn button, the page's: a template has none of its own, its template is picked in the form
    expect(page.locator("[data-testid=template]").get_by_text(re.compile("^Spawn"))).to_have_count(0)
    page.get_by_role("link", name="Spawn agent", exact=True).click()
    expect(page.get_by_test_id("spawn-form").get_by_label("Template", exact=True)).to_be_visible()
    page.get_by_test_id("spawn-form").get_by_role("link", name="Cancel").click()
    # the template's name opens its page: what it gives an agent, the agents made from it, and a Spawn of that template
    coder.get_by_role("link", name="Template details of coder").click()
    expect(page).to_have_url(re.compile(r"/p/[^/]+/t/coder$"))
    expect(page.get_by_role("heading", level=1)).to_have_text("coder")
    facts = page.get_by_test_id("template-facts")
    # Harness and Network, then Workspaces last, the widest: repository addresses are long
    expect(facts.locator("section h3")).to_have_text(["Harness", "Network", "Workspaces"])
    expect(facts).to_contain_text("claude-sonnet-5-5")
    expect(facts).to_contain_text("5173/http")
    # a git workspace says its repository, never a password written in its address, and the stock image is named
    expect(facts.locator("[data-workspace=repo]")).to_contain_text(re.compile(r"github\.com/acme/shop\s*branch: main\s*git worktrees: on"))
    expect(facts.locator("[data-workspace=docs]")).to_contain_text("git worktrees: off")
    expect(facts).not_to_contain_text("s3cret")
    expect(page.get_by_test_id("template-image")).to_contain_text("egzo-harness-claude-code")
    # the template's settings: as a count, every key and value in the tooltip
    expect(page.get_by_test_id("template-settings")).to_have_text("2 keys")
    expect(page.get_by_test_id("template-settings")).to_have_attribute("title", "permissions.defaultMode: bypassPermissions\nskipDangerousModePermissionPrompt: true")
    # the runtime is the template's: the engine's default here, a microVM for reviewer
    expect(page.get_by_test_id("template-runtime")).to_have_text("default")
    expect(facts).to_contain_text(re.compile(r"ports\s*web 5173/http"))  # in the Network card
    # a live sign-in says when its token expires, and that it renews
    claude = page.get_by_test_id("template-services").locator("tr[data-service=claude]")
    expect(claude.get_by_test_id("expires")).to_contain_text("auto-renews")
    # the templates that share it, but this one; no egress profiles here
    expect(claude).to_contain_text("planner")
    expect(claude.get_by_role("link", name="coder", exact=True)).to_have_count(0)
    expect(page.get_by_test_id("template-services").get_by_role("columnheader", name="Profiles")).to_have_count(0)
    expect(page.get_by_test_id("template-page").get_by_test_id("agents").locator("tr[data-agent=coder-1]")).to_be_visible()
    page.get_by_role("link", name="Spawn coder").click()
    expect(page).to_have_url(re.compile(r"/p/[^/]+/t/coder/spawn$"))
    expect(page.get_by_test_id("spawn-form").get_by_label("Template", exact=True)).to_have_value("coder")
    page.get_by_test_id("spawn-form").get_by_role("link", name="Cancel").click()
    # a template that names another runtime, runs its harness with its defaults, and has an image of its own
    page.goto(single_hub.url + single_hub.p("web") + "/t/reviewer")
    expect(page.get_by_test_id("template-runtime")).to_have_text("microvm")
    expect(page.get_by_test_id("template-settings")).to_have_text("default")
    expect(page.get_by_test_id("template-image")).to_contain_text("registry.example/team/reviewer:1")
    # a template built by egzo project up
    page.goto(single_hub.url + single_hub.p("web") + "/t/planner")
    expect(page.get_by_test_id("template-image")).to_contain_text("custom project image")
    # a retired template has a page, and no Spawn
    page.goto(single_hub.url + single_hub.p("web") + "/t/legacy")
    expect(page.get_by_role("heading", level=1)).to_contain_text("retired")
    expect(page.get_by_text(re.compile("^Spawn"))).to_have_count(0)
    page.goto(single_hub.url + single_hub.p("web") + "/t/nope")
    expect(page.get_by_role("heading", name="No such template")).to_be_visible()
    # an agent's details name its template, with a link to its page
    page.goto(single_hub.url + single_hub.a("coder-1"))
    page.get_by_test_id("details-toggle").click()
    details = page.get_by_test_id("agent-panel")
    # in groups: its status line whole, without a label; where it comes from; what it uses, its terminal first
    expect(details.get_by_role("heading", level=3)).to_have_text(["Status", "Origin", "Resources"])
    expect(details.get_by_test_id("status")).to_be_visible()
    expect(details.get_by_test_id("presence")).to_have_text(re.compile(r"terminal\s*free"))
    details.get_by_role("link", name="coder").click()
    expect(page).to_have_url(re.compile(r"/p/[^/]+/t/coder$"))
    # a project the user does not see has no left nav: there is nothing of it to show
    page.goto(single_hub.url + "/p/pnosuchproject")
    expect(page.locator("nav.side")).to_have_count(0)
    # no Templates entry, and its old address shows the Agents page
    expect(section(page, "Templates")).to_have_count(0)
    page.goto(single_hub.url + single_hub.p("web") + "/templates")
    expect(page.get_by_role("heading", name="Agents", exact=True)).to_be_visible()
    expect(page).to_have_url(re.compile(r"/p/[^/]+$"))


def test_an_agents_owner_is_a_person_or_an_agent_by_its_icon_and_the_cli_owns_nothing(single_hub, page):
    """Who spawned an agent, as every page shows an actor: a person or a bot icon and the name, so the two never pass for each other."""
    single_hub.world("set-agent", project="web", agent="planner-1", template="coder", user="admin", state="working")
    single_hub.world("set-agent", project="web", agent="helper-1", template="coder", user="admin", actor="agent:planner-1")
    single_hub.world("set-agent", project="web", agent="gone-1", template="coder", user="admin")
    single_hub.world("set-agent", project="web", agent="orphan-1", template="coder", user="admin", actor="agent:gone-1")
    gone_page = single_hub.a("gone-1")
    single_hub.world("rm-agent", project="web", agent="gone-1")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    agents = page.locator("[data-testid=template][data-template=coder]").get_by_test_id("agents")
    person = agents.locator("tr[data-agent=planner-1]").get_by_test_id("owner").locator(".actor")
    expect(person).to_have_attribute("data-kind", "user")
    expect(person).to_have_text("admin")
    agent = agents.locator("tr[data-agent=helper-1]").get_by_test_id("owner").locator(".actor")
    expect(agent).to_have_attribute("data-kind", "agent")
    expect(agent).to_have_text("planner-1")
    expect(agent).to_have_attribute("title", "agent template: coder")  # its template, not its name again
    # an agent is its box, coloured by what it does; the bot is a template's
    expect(agent.locator(".dot")).to_have_attribute("data-s", "working")
    expect(agent.locator("svg")).to_have_count(0)
    expect(agent.get_by_role("link", name="planner-1")).to_have_attribute("href", single_hub.a("planner-1") + "/chat")
    # an agent's link opens its chat
    agent.get_by_role("link", name="planner-1").click()
    expect(page).to_have_url(single_hub.url + single_hub.a("planner-1") + "/chat")
    page.go_back()
    # a parent the project no longer has: its name, dimmed, and its page, which keeps its history
    gone = agents.locator("tr[data-agent=orphan-1]").get_by_test_id("owner").locator(".actor")
    expect(gone).to_have_text("gone-1")
    expect(gone).to_have_attribute("data-removed", "true")
    expect(gone.locator(".dot")).to_have_attribute("data-s", "gone")
    expect(gone.get_by_role("link", name="gone-1")).to_have_attribute("href", gone_page + "/chat")
    gone.get_by_role("link", name="gone-1").click()
    expect(page.get_by_test_id("removed")).to_have_text(re.compile(r"^Removed .+\.$"))
    page.get_by_test_id("details-toggle").click()
    expect(page.get_by_test_id("removed-at")).to_contain_text("removed")
    page.go_back()
    # the CLI is nobody on the hub: a dash
    cli = agents.locator("tr[data-agent=coder-1]").get_by_test_id("owner").locator(".actor")
    expect(cli).to_have_attribute("data-kind", "cli")
    expect(cli).to_have_text("-")


def test_a_phone_lists_each_agent_as_a_card_with_its_buttons_in_reach(single_hub, browser):
    """A table of seven columns does not fit a phone: each agent is a card, nothing scrolls sideways and its buttons are on screen."""
    context = browser.new_context(viewport={"width": 390, "height": 844})
    page = context.new_page()
    sign_in_phone(page, single_hub)
    page.goto(single_hub.url + single_hub.p("web"))
    coder = page.locator("[data-testid=template][data-template=coder]")
    expect(coder.locator("table")).to_have_count(0)
    # a template is a heading: its bot, its name and its harness, its details a link
    head = coder.locator(".tg-head-sm")
    expect(head.locator(".icon")).to_have_count(1)
    expect(head.get_by_test_id("template-line")).to_have_text("claude-code")
    expect(head.get_by_role("link", name="Details ›")).to_have_attribute("href", re.compile(r"/t/coder$"))
    card = coder.locator("li.agent-card[data-agent=coder-1]")
    expect(card).to_contain_text("refactoring the parser")
    expect(card.get_by_role("progressbar", name="mem")).to_contain_text("312MiB")
    # its box says it runs: no pill until the hub does something to it; its owner is always there
    expect(card.locator(".pill")).to_have_count(0)
    expect(card.get_by_test_id("owner")).to_be_visible()
    # a stopped agent uses nothing: no resources on its card
    reviewer = page.locator("li.agent-card[data-agent=reviewer-1]")
    expect(reviewer).to_be_visible()
    expect(reviewer.get_by_test_id("memory")).to_have_count(0)
    # a phone card has no Terminal button: Stop/Start and Remove are its actions
    expect(card.get_by_role("button", name=re.compile("^Terminal"))).to_have_count(0)
    stop = card.get_by_role("button", name="Stop coder-1")
    expect(stop).to_be_visible()
    box = stop.bounding_box()
    assert box and box["x"] + box["width"] <= 390, box
    assert page.evaluate("document.scrollingElement.scrollWidth") <= 390
    context.close()


def test_the_agents_table_keeps_its_buttons_in_view_as_it_narrows(single_hub, page):
    """Short of room the table tightens and Terminal becomes its icon; narrower still it scrolls under a sticky actions column."""
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    wrap = page.locator("[data-testid=template][data-template=coder] .table-wrap")
    expect(wrap.locator("table[data-testid=agents]")).to_be_visible()

    def metrics():
        return wrap.evaluate("""wrap => {
          const actions = wrap.querySelector("tbody td.actions");
          const buttons = [...actions.querySelectorAll(".btn")];
          const label = actions.querySelector(".lbl");
          const rect = e => e.getBoundingClientRect();
          const wrapRect = rect(wrap), actionsRect = rect(actions);
          const inside = r => r.left >= wrapRect.left - 1 && r.right <= wrapRect.right + 1 && r.width > 0;
          return {
            scrolls: wrap.scrollWidth > wrap.clientWidth + 1,
            position: getComputedStyle(actions).position,
            label: label ? getComputedStyle(label).display !== "none" : false,
            actionsInView: inside(actionsRect),
            buttonsInView: buttons.length > 0 && buttons.every(b => inside(rect(b))),
          };
        }""")

    page.set_viewport_size({"width": 1280, "height": 800})
    page.wait_for_timeout(50)
    wide = metrics()
    assert not wide["scrolls"] and wide["label"] and wide["position"] == "static" and wide["actionsInView"] and wide["buttonsInView"], wide

    page.set_viewport_size({"width": 1100, "height": 800})
    page.wait_for_timeout(50)
    tight = metrics()
    assert not tight["scrolls"] and not tight["label"] and tight["position"] == "static" and tight["actionsInView"] and tight["buttonsInView"], tight

    page.set_viewport_size({"width": 768, "height": 800})
    page.wait_for_timeout(50)
    narrow = metrics()
    assert narrow["scrolls"] and not narrow["label"] and narrow["position"] == "sticky" and narrow["actionsInView"] and narrow["buttonsInView"], narrow
    # scrolling the table sideways leaves the actions beside the rows, still inside the table's box
    wrap.evaluate("wrap => { wrap.scrollLeft = wrap.scrollWidth; }")
    page.wait_for_timeout(50)
    assert wrap.evaluate("wrap => wrap.scrollLeft") > 0
    scrolled = metrics()
    assert scrolled["position"] == "sticky" and scrolled["actionsInView"] and scrolled["buttonsInView"], scrolled


def test_each_agent_says_what_it_uses_of_its_memory_and_cpu_on_the_agents_page_and_its_runtime_on_its_own(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    agents = page.locator("[data-testid=template][data-template=coder]").get_by_test_id("agents")
    # memory and CPU a column each; the runtime is the template's, on its page and the agent's details
    expect(agents.locator("thead")).to_contain_text("MemoryCPUOwner")
    expect(agents.locator("thead")).not_to_contain_text("Runtime")
    # no Terminal column: the Terminal button's disabled state says whether the terminal is free
    expect(agents.locator("thead")).not_to_contain_text("Terminal")
    coder = agents.locator("tr[data-agent=coder-1]")
    # what it uses: the value on a gauge of its limit, CPU as a share of the CPUs it may use, each in full in the tooltip
    memory = coder.get_by_test_id("memory")
    expect(memory.get_by_role("progressbar", name="mem")).to_have_attribute("aria-valuenow", "8")
    expect(memory).to_have_text("312MiB")
    expect(memory).to_have_attribute("title", re.compile(r"^memory 312MiB / 4GiB"))
    cpu = coder.get_by_test_id("cpu")
    expect(cpu.get_by_role("progressbar", name="cpu")).to_have_attribute("aria-valuenow", "20")
    expect(cpu).to_have_text("20%")
    expect(cpu).to_have_attribute("title", re.compile(r"^CPU 0\.4 / 2 CPUs"))
    # a status line is one line, whole in its tooltip
    expect(coder.locator(".status")).to_have_attribute("title", "refactoring the parser on local")
    # an agent that does not run has its limits, and no usage
    reviewer = page.locator("[data-testid=template][data-template=reviewer]").locator("tr[data-agent=reviewer-1]")
    expect(reviewer.get_by_test_id("memory")).to_have_text("no limit")
    expect(reviewer.get_by_test_id("cpu")).to_have_text("limit 1 CPU")
    # the same on the agent's own page
    page.goto(single_hub.url + single_hub.a("coder-1"))
    page.get_by_test_id("details-toggle").click()
    details = page.get_by_test_id("agent-panel")
    expect(details.get_by_test_id("runtime")).to_have_text("runtime docker")
    expect(details.get_by_test_id("runtime")).to_have_attribute("title", "docker/runc")
    memory = details.get_by_test_id("memory")
    expect(memory).to_have_text("memory 312MiB / 4GiB")
    expect(memory.get_by_role("progressbar")).to_have_attribute("aria-valuenow", "8")
    expect(memory.get_by_role("progressbar")).to_have_attribute("data-tone", "ok")
    cpu = details.get_by_test_id("cpu")
    expect(cpu).to_have_text("CPU 0.4 / 2 CPUs")
    expect(cpu.get_by_role("progressbar")).to_have_attribute("aria-valuenow", "20")
    expect(cpu.get_by_role("progressbar")).to_have_attribute("data-tone", "ok")


@pytest.mark.parametrize("width", [1280, 390])
def test_the_agents_keep_their_height_and_place_when_late_resources_come(single_hub, browser, width):
    """Until the project answers, a running agent has empty gauges of the same size: nothing moves when they fill."""
    single_hub.world("set-agent", project="web", agent="coder-2", template="coder", text="after the first")
    single_hub.world("set-agent", project="web", agent="coder-1", state="working", text="a task",
                     tasks=[{"type": "bash", "text": "make test"}])
    context = browser.new_context(viewport={"width": width, "height": 844})
    page = context.new_page()
    sign_in_phone(page, single_hub)
    held = []
    page.route("**/resources", lambda route: held.append(route))

    def boxes(selector):
        return page.locator(selector).evaluate_all("els => els.map(e => { const r = e.getBoundingClientRect(); return [r.x, r.y, r.width, r.height] })")

    # the list: coder-1 gets its usage, coder-2 is one the project does not report
    listed = "[data-testid=agents] [data-agent], [data-testid=agents] .c-res"
    page.goto(single_hub.url + single_hub.p("web"))
    coder, other = (page.locator(f"[data-testid=agents] [data-agent={name}]") for name in ("coder-1", "coder-2"))
    expect(coder.locator(".vgauge[data-loading]")).to_have_count(2)
    expect(other.locator(".vgauge[data-loading]")).to_have_count(2)
    expect(page.locator("[data-testid=agents] [data-agent=reviewer-1] [data-loading]")).to_have_count(0)
    # an empty gauge has no value to announce
    expect(page.locator("[data-testid=agents]").locator("[role=progressbar], [aria-valuenow]")).to_have_count(0)
    before = boxes(listed)
    assert len(before) >= 7, before
    held.pop().continue_()
    expect(coder.get_by_role("progressbar", name="mem")).to_contain_text("312MiB")
    assert boxes(listed) == before
    # nothing more is on its way for coder-2: a dash, not a gauge that loads forever
    expect(page.locator("[data-testid=agents] [data-loading]")).to_have_count(0)
    expect(other.locator(".c-res").first).to_contain_text("—")

    # the details: what is under the gauges stays where it is
    rows = "[data-testid=agent-panel] .group, [data-testid=agent-panel] .metaline > span, [data-testid=background-task]"
    # a stopped agent has its limits, and no gauge
    for agent, gauges, memory in (("coder-1", 2, "memory 312MiB / 4GiB"), ("reviewer-1", 0, "memory no limit")):
        page.goto(single_hub.url + single_hub.a(agent) + "/activity")
        details = page.get_by_test_id("agent-panel")
        page.get_by_test_id("details-toggle").wait_for()
        if not details.is_visible():
            page.get_by_test_id("details-toggle").click()
        expect(details.locator(".blank[data-loading]")).to_have_count(3)
        expect(details.locator(".gauge[data-loading]")).to_have_count(gauges)
        expect(details.locator("[role=progressbar], [aria-valuenow]")).to_have_count(0)
        before = boxes(rows)
        held.pop().continue_()
        expect(details.get_by_test_id("memory")).to_have_text(memory)
        assert boxes(rows) == before, agent
    context.close()


def test_a_failed_read_of_the_resources_does_not_look_like_loading(single_hub, page):
    sign_in(page, single_hub, "admin")
    page.route("**/resources", lambda route: route.fulfill(status=502, json={"error": "no answer"}))
    page.goto(single_hub.url + single_hub.p("web"))
    coder = page.locator("[data-testid=agents] [data-agent=coder-1]")
    expect(coder.locator(".c-res")).to_have_text(["—", "—"])
    expect(page.locator("[data-loading]")).to_have_count(0)


def test_the_details_are_a_column_beside_a_wide_page_and_a_drawer_on_a_phone(single_hub, page):
    """The details are beside the page where there is room for a column, open by default; on a phone they are a drawer behind an icon, shut."""
    sign_in(page, single_hub, "admin")
    url = single_hub.url + single_hub.a("coder-1") + "/chat"
    page.set_viewport_size({"width": 1440, "height": 900})
    page.goto(url)
    details = page.get_by_test_id("details")
    expect(details).to_be_visible()
    expect(page.get_by_test_id("details-toggle")).to_have_attribute("aria-expanded", "true")
    page.get_by_test_id("details-toggle").click()
    expect(details).to_be_hidden()
    page.get_by_test_id("details-toggle").click()
    expect(details).to_be_visible()
    # the page keeps its room for the conversation: the column is beside it, not over it
    chat = page.get_by_test_id("chat-blank")
    expect(chat).to_be_visible()
    expect(page.get_by_test_id("agent-panel")).to_be_visible()

    page.set_viewport_size({"width": 390, "height": 844})
    page.goto(url)
    expect(details).to_be_hidden()
    # the top bar names the agent once and carries the details icon; the page does not repeat either
    expect(page.get_by_role("heading", name="coder-1")).to_have_count(0)
    # the agent's status is the short icon beside its name in the top bar, taking no extra row
    expect(page.get_by_test_id("mbar-agent-status")).to_be_visible()
    expect(page.get_by_test_id("mbar-agent-status")).to_have_attribute("data-s", "working")
    expect(page.get_by_test_id("alerts")).to_have_count(0)
    expect(page.get_by_test_id("details-toggle")).to_be_visible()
    # it is the right-most icon; the agent's page has no search, so its name and section keep the room
    expect(page.get_by_role("button", name="Go to")).to_have_count(0)
    icon = page.get_by_test_id("details-toggle").bounding_box()
    inbox = page.locator("header.topbar").get_by_role("link", name="Inbox").bounding_box()
    assert icon and inbox and icon["x"] > inbox["x"], (icon, inbox)
    page.get_by_test_id("details-toggle").click()
    expect(details).to_be_visible()
    page.get_by_test_id("agent-panel").get_by_role("button", name="Hide details").click()
    expect(details).to_be_hidden()


def test_every_section_has_the_same_compact_tabs_in_the_same_place(single_hub, page):
    """One compact strip on Chat, Activity, Network and Logs: a 26 px pill for the current section, at the same place on each."""
    sign_in(page, single_hub, "admin")
    base = single_hub.url + single_hub.a("coder-1")
    page.goto(base + "/chat")
    tabs = page.get_by_role("tablist")
    first = tabs.bounding_box()
    assert first, "the tabs are laid out"
    expect(tabs.get_by_role("tab", name="Chat")).to_have_css("height", "26px")
    expect(tabs.get_by_role("tab", name="Chat")).to_have_css("border-radius", "999px")
    expect(page.get_by_test_id("activity")).to_be_visible()  # the header carries the agent's status, and the chat its connection
    for section in ("activity", "network", "logs"):
        page.goto(base + "/" + section)
        box = page.get_by_role("tablist").bounding_box()
        assert box, section
        assert (round(box["y"]), round(box["height"])) == (round(first["y"]), round(first["height"])), (section, box, first)
        expect(page.get_by_role("tab", name="Chat")).to_have_css("height", "26px")
    expect(page.get_by_test_id("activity")).to_be_visible()


def test_a_phone_switches_an_agents_section_from_the_top_bar_and_the_chat_starts_under_it(single_hub, browser):
    """On a phone the section tabs are not a row of their own: the agent's name is the title, its section a button beside it with a menu."""
    context = browser.new_context(viewport={"width": 390, "height": 844})
    page = context.new_page()
    sign_in_phone(page, single_hub)
    page.goto(single_hub.url + single_hub.a("coder-1") + "/chat")
    topbar = page.locator("header.topbar")
    expect(page.get_by_role("tablist")).to_have_count(0)
    # the status, then the name
    status = page.get_by_test_id("mbar-agent-status").bounding_box()
    name = topbar.get_by_text("coder-1", exact=True).bounding_box()
    assert status and name and status["x"] < name["x"], (status, name)
    section = topbar.get_by_role("button", name=re.compile("^Section: Chat"))
    expect(section).to_have_text("Chat")
    section.click()
    sections = page.get_by_role("navigation", name="Agent sections")
    expect(sections.get_by_role("link", name="Chat")).to_have_attribute("aria-current", "page")
    sections.get_by_role("link", name="Logs").click()
    expect(page).to_have_url(re.compile(re.escape(single_hub.a("coder-1")) + "/logs$"))
    expect(sections).to_have_count(0)
    expect(topbar.get_by_role("button", name=re.compile("^Section: Logs"))).to_be_visible()
    # Escape and a tap beside the menu close it
    topbar.get_by_role("button", name=re.compile("^Section:")).click()
    page.keyboard.press("Escape")
    expect(sections).to_have_count(0)
    context.close()


def test_a_touch_screen_gets_44px_targets_in_the_top_bar_and_the_menu(single_hub, browser):
    """Apple's 44 pt and Material's 48 dp: on a touch phone every control of the top bar and of the open menu is at least 44×44."""
    context = browser.new_context(viewport={"width": 390, "height": 844}, has_touch=True, is_mobile=True)
    page = context.new_page()
    sign_in_phone(page, single_hub)
    page.goto(single_hub.url + single_hub.a("coder-1") + "/chat")
    topbar = page.locator("header.topbar")
    expect(topbar.get_by_role("button", name="Open menu")).to_be_visible()
    assert round(topbar.bounding_box()["height"]) == 44
    for control in (topbar.get_by_role("button", name="Open menu"), topbar.get_by_role("link", name="Inbox"), page.get_by_test_id("details-toggle")):
        box = control.bounding_box()
        assert box and box["width"] >= 44 and box["height"] >= 44, box
    topbar.get_by_role("button", name="Open menu").click()
    menu = page.locator("nav.side")
    for control in (menu.get_by_role("link", name="All projects"), menu.get_by_role("button", name="Close menu"),
                    menu.get_by_role("link", name=re.compile("^Agents")), menu.locator("[data-testid=side-agent][data-agent=coder-1]"),
                    menu.get_by_role("button", name="Switch theme"), menu.get_by_role("button", name="Sign out")):
        box = control.bounding_box()
        assert box and box["width"] >= 44 and box["height"] >= 44, box
    # a project's name under Projects has the row's width, not an icon's column
    menu.get_by_role("link", name="All projects").click()
    row = menu.get_by_role("group", name="Projects").get_by_role("link", name="web on local")
    label = row.get_by_text("web", exact=True).bounding_box()
    assert label and label["width"] > 24, label
    context.close()


def test_its_details_are_a_full_height_column_whatever_the_page_holds(single_hub, page):
    """The panel is a column of the app, not a card in the page: it takes the app's height even on a page with little in it."""
    sign_in(page, single_hub, "admin")
    page.set_viewport_size({"width": 1440, "height": 900})
    page.goto(single_hub.url + single_hub.a("coder-1") + "/activity")
    panel = page.get_by_test_id("agent-panel")
    expect(panel).to_be_visible()
    box = panel.bounding_box()
    topbar = page.locator("header.topbar").bounding_box()
    assert box and topbar, "the panel and top bar are laid out"
    assert round(box["y"]) == round(topbar["y"] + topbar["height"]), box
    assert round(box["height"]) == page.viewport_size["height"] - round(topbar["y"] + topbar["height"]), box


def test_a_phone_keeps_the_warnings_that_have_no_banner_of_their_own(single_hub, page):
    """The page's header is the top bar on a phone; a denied agent still says so, in a slim row above the tabs."""
    hub = single_hub
    hub.world("audit", project="web", agent="coder-1", host="registry.npmjs.org", decision="deny", code="not-in-profile",
              text="not allowed by the agent's egress profile")
    sign_in(page, hub, "admin")
    page.set_viewport_size({"width": 390, "height": 844})
    page.goto(hub.url + hub.a("coder-1") + "/chat")
    alerts = page.get_by_test_id("alerts")
    expect(alerts).to_be_visible()
    expect(alerts).to_contain_text("1 denied")
    # the agent is named once, in the top bar: the warning row is not a second header
    expect(page.get_by_role("heading", name="coder-1")).to_have_count(0)


def test_narrowing_the_window_hides_the_details_instead_of_laying_them_over_the_chat(single_hub, page):
    """A column that no longer fits goes away on a resize; it comes back as a drawer only when the header's icon asks for it."""
    sign_in(page, single_hub, "admin")
    page.set_viewport_size({"width": 1440, "height": 900})
    page.goto(single_hub.url + single_hub.a("coder-1") + "/chat")
    expect(page.get_by_test_id("details")).to_be_visible()
    page.set_viewport_size({"width": 1100, "height": 800})
    expect(page.get_by_test_id("details")).to_be_hidden()
    expect(page.get_by_test_id("details-toggle")).to_have_attribute("aria-expanded", "false")
    page.get_by_test_id("details-toggle").click()
    expect(page.get_by_test_id("details")).to_be_visible()


def test_the_details_panel_carries_the_agents_actions(single_hub, page):
    """Terminal, Stop/Start and Remove are in the panel too, and each does what its button in the project's list does."""
    sign_in(page, single_hub, "admin")
    page.set_viewport_size({"width": 1440, "height": 900})
    page.goto(single_hub.url + single_hub.a("coder-1"))
    panel = page.get_by_test_id("agent-panel")
    expect(panel).to_be_visible()
    terminal = panel.get_by_test_id("panel-terminal")
    expect(terminal).to_be_visible()
    expect(terminal).to_have_text("Terminal")
    expect(terminal).to_have_attribute("aria-label", "Terminal")
    expect(terminal).not_to_have_attribute("data-variant", "primary")
    expect(terminal).not_to_have_attribute("data-icon-only", "")
    expect(panel.get_by_test_id("panel-remove")).to_be_visible()

    panel.get_by_test_id("panel-stop").click()
    expect(page.get_by_test_id("activity")).to_have_text("stopped", timeout=20000)
    # stopped: Start is the way to a terminal, as on the chat's blank state
    panel.get_by_test_id("panel-start").click()
    expect(page.get_by_test_id("activity")).to_have_text("idle", timeout=20000)

    # Terminal opens the terminal; the panel goes with the page, and comes back when the terminal closes
    panel.get_by_test_id("panel-terminal").click()
    expect(terminal_state(page)).to_have_text("connected")
    expect(page.get_by_test_id("agent-panel")).to_have_count(0)
    close_terminal(page, "coder-1")
    expect(panel).to_be_visible()

    # Remove asks first, and lands on the project's page, where the agent ends
    panel.get_by_test_id("panel-remove").click()
    page.get_by_role("dialog").get_by_role("button", name="Cancel").click()
    expect(page.get_by_role("heading", name="coder-1")).to_be_visible()
    panel.get_by_test_id("panel-remove").click()
    page.get_by_role("dialog").get_by_role("button", name="Remove", exact=True).click()
    expect(page).to_have_url(single_hub.url + single_hub.p("web"))
    expect(page.locator("tr[data-agent=coder-1]")).to_have_count(0, timeout=20000)


def test_the_projects_section_tabs_are_the_same_compact_strip(single_hub, page):
    """Network's Traffic/Services and Advanced's sections use the one tab look: a 26 px pill."""
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web") + "/network")
    network = page.get_by_role("tablist", name="Network sections")
    expect(network.get_by_role("tab", name="Traffic")).to_have_css("height", "26px")
    expect(network.get_by_role("tab", name="Traffic")).to_have_css("border-radius", "999px")
    page.goto(single_hub.url + single_hub.p("web") + "/advanced")
    advanced = page.get_by_role("tablist", name="Advanced sections")
    expect(advanced.get_by_role("tab", name="Health")).to_have_css("height", "26px")
    expect(advanced.get_by_role("tab", name="Health")).to_have_css("border-radius", "999px")


def test_the_sidebar_lists_every_agent_whatever_its_template_and_opens_the_one_clicked(single_hub, page):
    """One list of agents under Agents, not one group per template: the quick way from one conversation to another. A box says what each
    is doing, and the one on screen is the one marked."""
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.a("coder-1"))
    side = page.get_by_role("navigation", name="Project")
    agents = side.get_by_test_id("side-agent")
    expect(agents).to_have_count(2)
    expect(agents.nth(0)).to_contain_text("coder-1")
    expect(agents.nth(1)).to_contain_text("reviewer-1")  # another template, same list
    expect(side.locator("[data-agent=coder-1]")).to_have_attribute("aria-current", "page")
    expect(side.locator("[data-agent=reviewer-1]")).not_to_have_attribute("aria-current", "page")
    expect(side.locator("[data-agent=coder-1] .dot")).to_have_attribute("data-s", "working")
    expect(side.locator("[data-agent=reviewer-1] .dot")).to_have_attribute("data-s", "stopped")
    side.locator("[data-agent=reviewer-1]").click()
    expect(page).to_have_url(re.compile(re.escape(single_hub.a("reviewer-1")) + "/chat$"))
    expect(side.locator("[data-agent=reviewer-1]")).to_have_attribute("aria-current", "page")


def test_a_denied_host_shows_on_the_project_s_network_entry_and_in_the_project_list_until_it_is_fixed(single_hub, page):
    single_hub.world("audit", project="web", agent="coder-1", host="registry.npmjs.org", decision="deny", code="not-in-profile",
                     text="not allowed by the agent's egress profile")
    sign_in(page, single_hub, "admin")
    tile = projects_table(page).locator("[data-project=web]")
    expect(tile.get_by_test_id("denied")).to_have_text("1 denied")
    expect(projects_table(page).locator("[data-project=data]").get_by_test_id("denied")).to_have_count(0)
    tile.get_by_test_id("denied").click()
    expect(page).to_have_url(single_hub.url + single_hub.p("web") + "/network")
    expect(section(page, "Network").get_by_test_id("denied")).to_have_text("1 denied")
    expect(page.get_by_test_id("denied-covers")).to_contain_text("of any age")

    page.goto(single_hub.url + "/")
    page.get_by_role("button", name="List").click()
    row = projects_table(page).locator("tr[data-project=web]")
    expect(row.get_by_test_id("denied")).to_have_attribute("href", single_hub.p("web") + "/network")

    # the agent got through: the marks go
    single_hub.world("audit", project="web", agent="coder-1", host="registry.npmjs.org", decision="allow", mode="tunnel")
    expect(row.get_by_test_id("denied")).to_have_count(0, timeout=10000)  # the list is read every three seconds
    page.goto(single_hub.url + single_hub.p("web"))
    expect(section(page, "Network")).to_be_visible()
    expect(section(page, "Network").get_by_test_id("denied")).to_have_count(0)


def test_the_inbox_holds_what_agents_ask_and_answers_it_in_one_click(single_hub, page):
    single_hub.world("set-agent", project="web", agent="coder-1")
    single_hub.world("message-event", project="web", agent="coder-1", code="m1", actor="agent:coder-1", user="admin", kind="question",
                     subject="Which branch", text="Push to **which** branch?", choices=["main", "dev"])
    single_hub.world("message-event", project="web", agent="coder-1", code="m2", actor="agent:coder-1", user="admin",
                     subject="Rename the repo", text="May I rename it?")
    sign_in(page, single_hub, "admin")
    expect(page.get_by_role("navigation", name="Hub").get_by_test_id("inbox-count")).to_have_text("2")
    page.get_by_role("navigation", name="Hub").get_by_role("link", name=re.compile("Inbox")).click()
    expect(page).to_have_url(single_hub.url + "/inbox")

    cards = page.get_by_test_id("inbox-item")
    expect(cards).to_have_count(2)
    question = page.locator('[data-message="m1"]')
    expect(question).to_contain_text("web")
    expect(question).to_contain_text("coder-1")
    expect(question.locator("strong")).to_have_text("which")  # the text is markdown
    expect(question.get_by_role("button", name="main")).to_have_attribute("data-variant", "primary")  # the agent's recommendation
    question.get_by_role("button", name="dev").click()
    expect(cards).to_have_count(1)
    assert any(c.startswith("resolve m1 user:") and c.endswith(" dev ") for c in single_hub.calls()), "a choice is its text, outcome done"
    single_hub.world("message-event", project="web", agent="coder-1", code="m1-answer", fromUser="admin", role="agent:coder-1", kind="resolution", re="m1", text="dev")
    single_hub.world("message-event", project="web", agent="coder-1", code="m1", actor="agent:coder-1", state="done")  # the project says it is resolved
    expect(page.get_by_role("navigation", name="Hub").get_by_test_id("inbox-count")).to_have_text("1")

    request = page.locator('[data-message="m2"]')
    request.get_by_role("button", name="Archive").click()
    expect(page.get_by_text("Nothing waits for you")).to_be_visible()
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline and not any(c.startswith("archive m2 user:") for c in single_hub.calls()):
        page.wait_for_timeout(100)
    assert any(c.startswith("archive m2 user:") for c in single_hub.calls()), "archive reaches the project without notifying the agent"
    assert not any(c.startswith("resolve m2 ") for c in single_hub.calls()), "archiving does not answer the agent"
    expect(page.get_by_role("navigation", name="Hub").get_by_test_id("inbox-count")).to_have_count(0)

    # the archive shows an archived request as archived, with when
    page.get_by_role("tab", name="Archive").click()
    expect(page.locator('[data-message="m2"]').get_by_test_id("inbox-answer")).to_contain_text("archived")
    # and who answered a question, their name a link to their profile
    expect(page.locator('[data-message="m1"]').get_by_test_id("inbox-answer").get_by_role("link", name="admin")).to_have_attribute("href", re.compile("^/u/"))
    page.get_by_role("tab", name="Waiting for you").click()
    single_hub.world("message-event", project="web", agent="coder-1", code="m3", actor="agent:coder-1", user="admin", subject="One more", text="?")
    expect(page.locator('[data-message="m3"]')).to_be_visible()  # the 3 s poll brings it in
    page.locator('[data-message="m3"]').get_by_role("link", name="Open chat").click()
    expect(page).to_have_url(single_hub.url + single_hub.a("coder-1") + "/chat")


def test_an_agent_reply_and_update_are_inbox_messages_with_an_archive_button(single_hub, page):
    single_hub.world("set-agent", project="web", agent="coder-1")
    single_hub.world("message-event", project="web", agent="coder-1", code="m1", fromUser="admin", role="agent:coder-1",
                     subject="Fix it", text="fix it")
    single_hub.world("message-event", project="web", agent="coder-1", code="m2", actor="agent:coder-1", user="admin", kind="update",
                     re="m1", subject="Re: Fix it", text="working")
    sign_in(page, single_hub, "admin")
    expect(page.get_by_role("navigation", name="Hub").get_by_test_id("inbox-count")).to_have_text("1")
    page.goto(single_hub.url + "/inbox")
    update = page.locator('[data-message="m2"]')
    expect(update.get_by_test_id("agent-update")).to_have_text("agent update")
    expect(update).to_contain_text("working")
    single_hub.world("message-event", project="web", agent="coder-1", code="m3", actor="agent:coder-1", user="admin", kind="resolution",
                     re="m1", subject="Re: Fix it", text="fixed")
    reply = page.locator('[data-message="m3"]')
    expect(reply.get_by_test_id("agent-reply")).to_have_text("agent reply", timeout=10000)
    expect(reply).to_contain_text("fixed")
    expect(update).to_have_count(0)
    reply.get_by_role("button", name="Archive").click()
    page.get_by_role("tab", name="Archive").click()
    archived = page.locator('[data-message="m3"]')
    expect(archived).to_be_visible()
    expect(archived.get_by_test_id("inbox-answer")).to_contain_text("archived")
    expect(page.locator('[data-message="m2"]').get_by_test_id("agent-update")).to_have_text("agent update")
    expect(page.locator('[data-message="m2"]').get_by_test_id("inbox-answer")).to_contain_text("archived")


def test_an_unreachable_inbox_shows_one_error_and_no_toast_pile(single_hub, page):
    single_hub.world("set-agent", project="web", agent="coder-1")
    sign_in(page, single_hub, "admin")
    page.route("**/api/v1/inbox*", lambda route: route.abort())
    page.goto(single_hub.url + "/inbox")
    alert = page.get_by_role("alert")
    expect(alert).to_contain_text("The hub cannot be reached")
    expect(alert).to_have_count(1)
    page.wait_for_timeout(7000)  # several failed poll loads
    expect(page.get_by_role("alert")).to_have_count(1)
    expect(page.locator(".toast")).to_have_count(0)


def test_the_same_top_bar_holds_the_inbox_on_hub_and_project_pages(single_hub, page):
    single_hub.world("message-event", project="web", agent="coder-1", code="m1", actor="agent:coder-1", user="admin", kind="question",
                     subject="Which branch", text="?")
    sign_in(page, single_hub, "admin")
    inbox = page.locator("header.topbar").get_by_role("link", name="Inbox, 1 open")
    expect(inbox).to_be_visible()
    expect(inbox).to_have_attribute("href", "/inbox")
    expect(inbox).to_have_attribute("title", "Inbox: what agents ask you, in every project")
    expect(inbox.get_by_test_id("inbox-count")).to_have_text("1")
    page.goto(single_hub.url + single_hub.p("web"))
    expect(inbox).to_be_visible()
    expect(page.locator("nav.side").get_by_role("link", name=re.compile("Inbox"))).to_have_count(0)
    expect(page.locator("header.topbar").get_by_role("navigation", name="Hub").get_by_role("link", name="Projects", exact=True)).to_be_visible()
    inbox.click()
    expect(page).to_have_url(single_hub.url + "/inbox")
    expect(inbox).to_be_visible()


def test_the_top_bar_stays_on_one_line_at_every_width(single_hub, page):
    """When the window narrows the search becomes its icon first, then labels give way: nothing in the bar overlaps or overflows."""
    single_hub.world("down", project="data")
    sign_in(page, single_hub, "admin")
    page.goto(single_hub.url + single_hub.p("web"))
    page.get_by_role("button", name="Terminal coder-1").click()
    expect(terminal_state(page)).to_have_text("connected")
    page.get_by_role("link", name="egzo hub, all projects").click()
    expect(page.get_by_role("heading", name="Projects")).to_be_visible()
    expect(page.locator("header.topbar .warn")).to_be_visible(timeout=8000)
    bar = page.locator("header.topbar")
    for width in (721, 768, 820, 1024, 1200, 1201, 1280):
        page.set_viewport_size({"width": width, "height": 800})
        page.wait_for_timeout(50)
        layout = bar.evaluate("""bar => {
          const shown = [...bar.children].filter(e => getComputedStyle(e).display !== "none");
          const boxes = shown.map(e => {
            const r = e.getBoundingClientRect();
            return { name: e.className || e.tagName, left: r.left, right: r.right };
          });
          const overlaps = [];
          for (let i = 0; i < boxes.length; i++) {
            for (let j = i + 1; j < boxes.length; j++) {
              if (boxes[i].left < boxes[j].right - 0.5 && boxes[j].left < boxes[i].right - 0.5) overlaps.push([boxes[i].name, boxes[j].name]);
            }
          }
          return {
            overflows: bar.scrollWidth > bar.clientWidth + 1,
            overlaps,
            searchLabel: getComputedStyle(bar.querySelector(".goto .t")).display !== "none",
          };
        }""")
        assert not layout["overflows"], (width, layout)
        assert layout["overlaps"] == [], (width, layout)
        assert layout["searchLabel"] == (width > 1200), (width, layout)


def test_a_phone_has_the_same_minimal_top_bar_on_every_page_and_terminal(single_hub, browser):
    single_hub.world("message-event", project="web", agent="coder-1", code="m1", actor="agent:coder-1", user="admin", kind="request",
                     subject="Rename the repo", text="May I rename it?")
    context = browser.new_context(viewport={"width": 390, "height": 800})
    page = context.new_page()
    sign_in_phone(page, single_hub)
    topbar = page.locator("header.topbar")
    inbox = topbar.get_by_role("link", name="Inbox, 1 open")
    expect(topbar).to_be_visible()
    expect(topbar.get_by_role("button", name="Open menu")).to_be_visible()
    expect(inbox).to_be_visible()
    expect(inbox).to_have_attribute("title", "Inbox: what agents ask you, in every project")
    # the hub menu opens the same drawer, and stays open on its top level
    topbar.get_by_role("button", name="Open menu").click()
    menu = page.locator("nav.side")
    home_menu_head = menu.locator(".side-head").bounding_box()
    # the menu's header is the top bar's height to the pixel: opening the menu moves nothing on that line
    assert home_menu_head and topbar.bounding_box() and home_menu_head["height"] == topbar.bounding_box()["height"], (home_menu_head, topbar.bounding_box())
    expect(menu.get_by_role("link", name="Projects", exact=True)).to_be_visible()
    expect(menu.get_by_role("link", name="Inbox, 1 open", exact=True)).to_be_visible()
    expect(menu.get_by_role("link", name="Settings", exact=True)).to_be_visible()
    # clicking the selected top-level item closes the menu, like Inbox and Settings
    menu.get_by_role("link", name="Projects", exact=True).click()
    expect(menu).not_to_be_visible()
    topbar.get_by_role("button", name="Open menu").click()
    # each project is a sub-item under Projects; opening one closes the menu
    projects = menu.get_by_role("group", name="Projects")
    expect(projects.get_by_role("link", name="web on local")).to_be_visible()
    expect(projects.get_by_role("link", name="data on local")).to_be_visible()
    projects.get_by_role("link", name="web on local").click()
    expect(page).to_have_url(single_hub.url + single_hub.p("web"))
    expect(page.locator("nav.side")).not_to_be_visible()
    page.goto(single_hub.url + single_hub.a("coder-1"))
    expect(topbar).to_be_visible()
    expect(topbar.get_by_role("button", name="Open menu")).to_be_visible()
    expect(inbox).to_be_visible()
    # going back to the project list keeps the menu open on the top level, with the same header height (no jump)
    topbar.get_by_role("button", name="Open menu").click()
    project_menu_head = menu.locator(".side-head").bounding_box()
    assert home_menu_head and project_menu_head and home_menu_head["height"] == project_menu_head["height"]
    # back says where it goes
    expect(menu.get_by_role("link", name="All projects", exact=True)).to_contain_text("Projects")
    menu.get_by_role("link", name="All projects", exact=True).click()
    expect(page).to_have_url(single_hub.url + "/")
    expect(menu.get_by_role("link", name="Projects", exact=True)).to_be_visible()
    back_menu_head = menu.locator(".side-head").bounding_box()
    assert back_menu_head and back_menu_head["height"] == home_menu_head["height"]
    expect(menu.get_by_role("link", name="Inbox, 1 open", exact=True)).to_be_visible()
    expect(menu.get_by_role("link", name="Settings", exact=True)).to_be_visible()
    page.get_by_role("button", name="Close menu").click()
    # beside the search button, on the same row
    search = topbar.get_by_role("button", name="Go to")
    assert search.bounding_box() and inbox.bounding_box()
    assert abs(inbox.bounding_box()["y"] - search.bounding_box()["y"]) < 20
    # a terminal open over the page keeps the same top bar; on a phone it is opened from the agent's chat tab
    page.goto(single_hub.url + single_hub.p("web"))
    page.locator("li.agent-card[data-agent=coder-1]").get_by_role("link", name="coder-1", exact=True).click()
    terminal_btn = page.get_by_role("button", name="Terminal", exact=True)
    expect(terminal_btn).to_be_visible()
    terminal_btn.click()
    expect(terminal_state(page)).to_have_text("connected")
    expect(inbox).to_be_visible()
    expect(page.get_by_test_id("inbox-count")).to_have_text("1")
    inbox.click()
    expect(page).to_have_url(single_hub.url + "/inbox")
    expect(inbox).to_be_visible()
    context.close()
