"""The Rich UI (issue #227): the chat of an agent spawned in AHP mode, next to its terminal.

The project's side is the test server's scripted AHP server (server/ahp.go): it plays turns as opencode-ahp does, behind the link's real
filter (internal/ahp), so the page sees what a link lets through and the server hears only what the filter passed (`ahp-heard`)."""

import json
import re

from playwright.sync_api import expect

from conftest import sign_in
from test_hub import close_terminal, sign_in_phone, spawn, terminal_state


def heard(hub, agent):
    return [json.loads(line) if isinstance(line, str) else line for line in hub.world("ahp-heard", project="web", agent=agent)]


def dispatched(hub, agent):
    """The actions the page dispatched to the agent's chat, in order."""
    return [m["params"]["action"] for m in heard(hub, agent) if m.get("method") == "dispatchAction"]


def chat(page):
    return page.get_by_test_id("rich-chat")


def open_chat(page, hub, agent):
    page.goto(hub.url + hub.a(agent))
    expect(chat(page)).to_be_visible()


def test_the_spawn_form_enables_the_rich_ui_only_for_a_template_that_has_it_and_the_agent_opens_on_its_chat(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-ui", project="web", text="coder")
    page.goto(hub.url + hub.p("web"))
    page.get_by_role("link", name="Spawn agent").click()
    dialog = page.get_by_test_id("spawn-form")
    box = dialog.get_by_test_id("rich-ui")
    unsupported = "Agent Host Protocol is required for this feature. Currently unsupported for opencode."
    dialog.get_by_label("Template", exact=True).select_option("coder")
    expect(box).to_be_checked()  # the Rich UI is the default for a template that offers it
    expect(dialog.get_by_text(unsupported)).to_have_count(0)
    # a template whose harness has no AHP mode shows the box disabled and cleared, with why (the fake's reviewer runs opencode)
    dialog.get_by_label("Template", exact=True).select_option("reviewer")
    expect(box).to_be_disabled()
    expect(box).not_to_be_checked()
    expect(dialog.get_by_text(unsupported)).to_be_visible()
    expect(dialog.get_by_text("Control the agent without opening its terminal.")).to_be_visible()
    dialog.get_by_label("Template", exact=True).select_option("coder")
    expect(box).to_be_enabled()
    expect(box).to_be_checked()
    dialog.get_by_label("Name").fill("rich")
    dialog.get_by_role("button", name="Spawn", exact=True).click()
    expect(page.get_by_role("heading", name="rich", exact=True)).to_be_visible()
    assert hub.spawns()[-1]["AHP"] is True, hub.spawns()[-1]

    # the agent opens on its chat, not on a terminal
    hub.world("rich-agent", project="web", agent="rich")
    page.reload()
    expect(page.get_by_test_id("chat-tab")).to_have_attribute("aria-selected", "true")
    expect(chat(page).get_by_text("It is a recursive descent parser.")).to_be_visible()
    expect(page.locator(".tpane")).to_have_count(0)
    # and its row in the project's list has the one Terminal button, no Chat link
    page.goto(hub.url + hub.p("web"))
    row = page.locator("tr[data-agent=rich]")
    expect(row.get_by_role("link", name=re.compile("^Chat "))).to_have_count(0)
    terminal = row.get_by_role("button", name="Terminal rich")
    expect(terminal).to_be_visible()
    expect(terminal).to_have_text("Terminal")
    expect(terminal).not_to_have_attribute("data-variant", "primary")
    expect(terminal).not_to_have_attribute("data-icon-only", "")
    expect(terminal.locator("use")).to_have_attribute("href", "#i-term")


def test_rows_share_one_terminal_button_and_details_keep_it_first(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-ui", project="web", text="coder")
    hub.world("rich-agent", project="web", agent="rich")
    page.goto(hub.url + hub.p("web"))
    # a Rich UI agent and a non-rich one have the same button in their rows: no Chat link, no icon-only or primary style
    for name in ("coder-1", "rich"):
        row = page.locator(f"tr[data-agent={name}]")
        expect(row.get_by_role("link", name=re.compile("^Chat "))).to_have_count(0)
        terminal = row.get_by_role("button", name=f"Terminal {name}")
        expect(terminal).to_be_visible()
        expect(terminal).to_have_text("Terminal")
        expect(terminal).not_to_have_attribute("data-variant", "primary")
        expect(terminal).not_to_have_attribute("data-icon-only", "")
        expect(terminal.locator("use")).to_have_attribute("href", "#i-term")

    page.set_viewport_size({"width": 1440, "height": 900})
    for name in ("rich", "coder-1"):
        page.goto(hub.url + hub.a(name))
        panel = page.get_by_test_id("agent-panel")
        terminal = panel.get_by_test_id("panel-terminal")
        expect(terminal).to_be_visible()
        expect(terminal).to_have_text("Terminal")
        expect(terminal).to_have_attribute("aria-label", "Terminal")
        expect(terminal).not_to_have_attribute("data-variant", "primary")
        expect(terminal).not_to_have_attribute("data-icon-only", "")
        expect(terminal.locator("use")).to_have_attribute("href", "#i-term")
        expect(panel.get_by_test_id("panel-stop")).to_be_visible()
        # Terminal is always first, then the lifecycle button
        assert terminal.evaluate("el => el.nextElementSibling?.getAttribute('data-testid')") == "panel-stop"


def test_a_phone_cards_leave_out_the_terminal_and_hide_empty_terminals(single_hub, page, browser):
    hub = single_hub
    hub.world("rich-ui", project="web", text="coder")
    hub.world("rich-agent", project="web", agent="rich")
    context = browser.new_context(viewport={"width": 390, "height": 844})
    phone = context.new_page()
    sign_in_phone(phone, hub)
    phone.goto(hub.url + hub.p("web"))
    for name in ("rich", "coder-1"):
        card = phone.locator(f"li.agent-card[data-agent={name}]")
        expect(card.get_by_role("link", name=re.compile("^Chat "))).to_have_count(0)
        expect(card.get_by_role("button", name=re.compile("^Terminal"))).to_have_count(0)
    assert phone.evaluate("document.scrollingElement.scrollWidth") <= 390
    # a phone's menu does not spend room on empty terminals
    phone.get_by_role("button", name="Open menu").click()
    menu = phone.locator("nav.side")
    expect(menu).to_be_visible()
    expect(menu.get_by_text("Terminals", exact=True)).to_have_count(0)
    expect(menu.get_by_text("none", exact=True)).to_have_count(0)
    context.close()
    # the same sidebar on a desktop keeps Terminals, with a neutral empty state
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.p("web"))
    menu = page.locator("nav.side")
    expect(menu.get_by_text("Terminals", exact=True)).to_be_visible()
    expect(menu.get_by_text("none", exact=True)).to_be_visible()


def test_a_phone_reaches_the_terminal_from_details_and_the_chat_tab(single_hub, browser):
    hub = single_hub
    hub.world("rich-ui", project="web", text="coder")
    hub.world("rich-agent", project="web", agent="rich")
    context = browser.new_context(viewport={"width": 390, "height": 844})
    phone = context.new_page()
    sign_in_phone(phone, hub)
    # the details drawer of an agent on a phone offers the same Terminal button, first before Stop
    phone.goto(hub.url + hub.a("rich"))
    expect(chat(phone)).to_be_visible()
    phone.get_by_test_id("details-toggle").click()
    panel = phone.get_by_test_id("agent-panel")
    terminal = panel.get_by_test_id("panel-terminal")
    expect(terminal).to_be_visible()
    expect(terminal).to_be_enabled()
    expect(terminal).to_have_text("Terminal")
    expect(terminal).to_have_attribute("aria-label", "Terminal")
    expect(terminal).not_to_have_attribute("data-variant", "primary")
    expect(terminal).not_to_have_attribute("data-icon-only", "")
    expect(terminal.locator("use")).to_have_attribute("href", "#i-term")
    assert terminal.evaluate("el => el.nextElementSibling?.getAttribute('data-testid')") == "panel-stop"
    terminal.click()
    expect(terminal_state(phone, "rich")).to_have_text("connected")
    close_terminal(phone, "rich")
    # a non-rich agent's chat tab has the same Terminal button on a phone
    phone.goto(hub.url + hub.a("coder-1") + "/chat")
    blank = phone.get_by_test_id("chat-blank")
    terminal = blank.get_by_test_id("chat-terminal")
    expect(terminal).to_be_visible()
    expect(terminal).to_have_text("Terminal")
    expect(terminal).to_have_attribute("aria-label", "Terminal")
    expect(terminal).not_to_have_attribute("data-variant", "primary")
    expect(terminal).not_to_have_attribute("data-icon-only", "")
    expect(terminal.locator("use")).to_have_attribute("href", "#i-term")
    terminal.click()
    expect(terminal_state(phone, "coder-1")).to_have_text("connected")
    context.close()


def test_a_phone_spawn_opens_the_agents_page_and_never_a_terminal(single_hub, browser):
    hub = single_hub
    context = browser.new_context(viewport={"width": 390, "height": 844})
    phone = context.new_page()
    sign_in_phone(phone, hub)
    phone.goto(hub.url + hub.p("web"))
    spawn(phone, "mobile", made=False)
    expect(phone).to_have_url(re.compile(r"/a/[^/]+$"))  # once made: the spawn form went back to the agents, then the agent's page
    expect(phone).to_have_url(re.compile(re.escape(hub.a("mobile")) + "$"))
    expect(phone.locator(".tpane")).to_have_count(0)
    expect(phone.get_by_role("button", name=re.compile("^Section: Activity"))).to_be_visible()
    context.close()


def test_a_spawn_without_the_rich_ui_asks_for_none_and_its_chat_tab_says_it_was_not_enabled(single_hub, page):
    """A template whose harness has an AHP mode, spawned without it: the Chat tab is there, and says which of the two it is."""
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-ui", project="web", text="coder")
    page.goto(hub.url + hub.p("web"))
    spawn(page, "plain", template="coder", rich_ui=False)
    assert not hub.spawns()[-1].get("AHP"), hub.spawns()[-1]
    page.goto(hub.url + hub.a("plain"))
    expect(page.get_by_role("heading", name="plain", exact=True)).to_be_visible()
    page.get_by_test_id("chat-tab").click()
    blank = page.get_by_test_id("chat-blank")
    expect(blank).to_contain_text("This agent was created without enabling the rich chat interface.")
    expect(blank).to_contain_text("Rich UI: chosen at spawn")
    expect(blank.get_by_test_id("rich-hint")).to_have_attribute("title", re.compile("spawn", re.I))
    expect(blank).to_contain_text("Use Terminal to interact directly.")
    terminal = blank.get_by_test_id("chat-terminal")
    expect(terminal).to_be_enabled()
    expect(terminal).to_have_text("Terminal")
    expect(terminal).to_have_attribute("aria-label", "Terminal")


def test_a_harness_without_a_rich_ui_says_so_on_its_chat_tab(single_hub, page):
    """No AHP mode for its harness at all: the same tab, the other sentence."""
    hub = single_hub
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.a("coder-1"))
    page.get_by_test_id("chat-tab").click()
    blank = page.get_by_test_id("chat-blank")
    expect(blank).to_contain_text("This agent does not support a rich chat interface.")
    expect(blank).to_contain_text("Use Terminal to interact directly.")
    expect(blank.get_by_test_id("rich-hint")).to_have_count(0)
    expect(blank.get_by_test_id("chat-terminal")).to_be_enabled()
    # a stopped one offers what gets to a terminal — Start — rather than a button that cannot work
    page.goto(hub.url + hub.p("web"))
    page.locator("tr[data-agent=coder-1]").get_by_role("button", name="Stop coder-1").click()
    page.goto(hub.url + hub.a("coder-1") + "/chat")
    expect(blank.get_by_test_id("chat-start")).to_be_visible()
    expect(blank.get_by_test_id("chat-terminal")).to_have_count(0)


def test_a_rich_agent_that_is_not_running_says_so_in_its_chat_and_can_be_started(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="chatty")
    open_chat(page, hub, "chatty")
    # stopped from its row in the project's list, where the actions are
    page.goto(hub.url + hub.p("web"))
    page.locator("tr[data-agent=chatty]").get_by_role("button", name="Stop chatty").click()
    page.goto(hub.url + hub.a("chatty"))
    blank = page.get_by_test_id("chat-blank")
    expect(blank).to_contain_text("This agent is not currently running.")
    expect(blank.get_by_test_id("chat-start")).to_be_visible()
    blank.get_by_test_id("chat-start").click()
    expect(chat(page)).to_be_visible()


def test_a_prompt_starts_a_turn_that_streams_its_thinking_its_tools_and_its_answer_in_markdown(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="chatty")
    open_chat(page, hub, "chatty")
    # the history comes first, with the model and what each turn cost (the chat has no title of its own: its page names the agent)
    expect(chat(page).get_by_test_id("chat-model")).to_have_text("glm-5.3-flash")
    first = chat(page).locator("article.turn").first
    expect(first.locator("strong")).to_have_text("recursive descent")
    expect(first.get_by_test_id("turn-meta")).to_contain_text("glm-5.3-flash")
    expect(first.get_by_test_id("turn-meta")).to_contain_text("5.4k in · 120 out")
    expect(chat(page).get_by_test_id("chat-status")).to_have_text("Connected")

    box = chat(page).get_by_label("Prompt")
    box.fill("Read the README")
    box.press("Control+Enter")
    expect(box).to_have_value("")
    turn = chat(page).locator("article.turn").last
    expect(turn.locator(".prompt")).to_have_text("Read the README")
    expect(chat(page).get_by_test_id("chat-status")).to_have_text("Connected")
    expect(turn).to_have_attribute("data-state", "complete")
    # the answer is Markdown: bold, and a code block that can be copied
    answer = turn.locator(".answer")
    expect(answer.locator("strong")).to_have_text("build")
    expect(answer.locator("pre code")).to_have_text("make\n")
    expect(answer.get_by_role("button", name="Copy the code")).to_have_count(1)
    # what it did between answers folds into one block of steps once the turn is over, and opens
    steps = turn.locator(".steps")
    expect(steps.locator(".steps-head")).to_have_text("Thought, used 1 tool")
    expect(turn.get_by_test_id("tool")).to_have_count(0)
    steps.locator(".steps-head").click()
    # the tool call says what it did, and opens on what it was called with and what it gave back
    tool = turn.get_by_test_id("tool")
    expect(tool).to_have_attribute("data-status", "done")
    expect(tool.locator("summary")).to_contain_text("Read file")
    expect(tool.locator("summary")).to_contain_text("README.md")
    expect(tool.get_by_test_id("tool-output")).not_to_be_visible()
    tool.locator("summary").click()
    expect(tool.get_by_test_id("tool-input")).to_contain_text('"filePath": "README.md"')
    expect(tool.get_by_test_id("tool-output")).to_contain_text("Build with `make`.")
    # and so does its thinking
    turn.locator(".thought summary").click()
    expect(turn.locator(".thought")).to_contain_text("Looking at the repository first.")
    expect(turn.get_by_test_id("turn-meta")).to_contain_text("2s")
    expect(turn.get_by_test_id("turn-meta")).to_contain_text("12k in · 310 out")
    # the model and the connection sit under the composer, where they are read while writing
    expect(chat(page).get_by_test_id("chat-model")).to_have_text("glm-5.3-flash")
    # and the composer is one line while it is empty, with the keys in its placeholder, not on a line under it
    expect(chat(page).locator(".hint")).to_have_count(0)
    expect(box).to_have_attribute("placeholder", re.compile("Ctrl\\+Enter to send"))
    assert box.bounding_box()["height"] <= 32, "the empty composer is one line"
    # the chat names the agent by its name, not by the instance id its address goes by (#517)
    expect(box).to_have_attribute("placeholder", re.compile("^Message chatty…"))
    expect(chat(page)).to_have_attribute("aria-label", "Chat with chatty")

    started = [a for a in dispatched(hub, "chatty") if a["type"] == "chat/turnStarted"]
    assert started and started[-1]["message"]["text"] == "Read the README", started


def test_enter_inserts_a_newline_and_ctrl_enter_sends(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="lines")
    open_chat(page, hub, "lines")
    box = chat(page).get_by_label("Prompt")
    box.fill("first line")
    box.press("Enter")
    expect(box).to_have_value("first line\n")
    box.press("Shift+Enter")
    box.press_sequentially("second line")
    expect(box).to_have_value("first line\n\nsecond line")
    expect(chat(page).locator("article.turn")).to_have_count(1)  # nothing was sent
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    expect(turn.locator(".prompt")).to_contain_text("first line")
    expect(turn.locator(".prompt")).to_contain_text("second line")
    expect(turn).to_have_attribute("data-state", "complete")
    expect(box).to_have_attribute("aria-keyshortcuts", "Control+Enter Meta+Enter Control+Alt+Enter Meta+Alt+Enter")
    expect(box).to_have_attribute("placeholder", re.compile("Ctrl\\+Enter to send"))
    # Cmd+Enter sends too, and on a phone Enter stays a newline while Send submits
    box.fill("meta send")
    box.press("Meta+Enter")
    expect(chat(page).locator("article.turn").last).to_have_attribute("data-state", "complete")
    expect(chat(page).locator("article.turn").last.locator(".prompt")).to_have_text("meta send")


def test_an_unsent_draft_survives_navigation_and_guards_a_reload(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="drafty")
    open_chat(page, hub, "drafty")
    box = chat(page).get_by_label("Prompt")
    box.fill("first line\nsecond line")
    # a full-page navigation or reload is guarded while a draft is unsent
    assert page.evaluate("""() => {
      const e = new Event('beforeunload', { cancelable: true });
      window.dispatchEvent(e);
      return e.defaultPrevented;
    }"""), "the browser is asked before losing an unsent draft"
    # going to another page inside the hub keeps the draft in memory, and the browser's back button brings it back
    page.get_by_role("navigation", name="Breadcrumb").get_by_role("link", name="web").click()
    expect(page.locator("tr[data-agent=drafty]")).to_be_visible()
    page.go_back()
    box = chat(page).get_by_label("Prompt")
    expect(box).to_have_value("first line\nsecond line")
    # sending clears it, so a reload is no longer guarded
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    expect(turn).to_have_attribute("data-state", "complete")
    expect(box).to_have_value("")
    assert not page.evaluate("""() => {
      const e = new Event('beforeunload', { cancelable: true });
      window.dispatchEvent(e);
      return e.defaultPrevented;
    }"""), "no draft left to guard"
    page.get_by_role("navigation", name="Breadcrumb").get_by_role("link", name="web").click()
    page.locator("tr[data-agent=drafty]").get_by_role("link", name="drafty", exact=True).click()
    expect(chat(page).get_by_label("Prompt")).to_have_value("")


def test_a_rejected_prompt_puts_its_text_back_in_the_draft(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="rejectdraft")
    open_chat(page, hub, "rejectdraft")
    hub.world("ahp-reject", project="web", agent="rejectdraft", text="a turn is already active")
    box = chat(page).get_by_label("Prompt")
    box.fill("please keep this text")
    box.press("Control+Enter")
    expect(chat(page).get_by_role("status").filter(has_text="The agent did not take it: a turn is already active")).to_be_visible()
    expect(box).to_have_value("please keep this text")
    expect(chat(page).locator("article.turn")).to_have_count(1)


def test_signing_out_clears_unsent_drafts(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="draftbye")
    open_chat(page, hub, "draftbye")
    box = chat(page).get_by_label("Prompt")
    box.fill("not for the next person")
    page.get_by_role("button", name="Sign out").click()
    expect(page).to_have_url(re.compile(r"/login"))
    sign_in(page, hub, "admin")
    page.goto(hub.url + hub.a("draftbye"))
    expect(chat(page).get_by_label("Prompt")).to_have_value("")


def test_a_shell_command_shows_what_it_ran_its_output_and_how_it_failed(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="tester")
    open_chat(page, hub, "tester")
    box = chat(page).get_by_label("Prompt")
    box.fill("run the tests")
    box.press("Control+Enter")
    expect(chat(page).locator("article.turn")).to_have_count(2)
    turn = chat(page).locator("article.turn").nth(1)
    expect(turn).to_have_attribute("data-state", "complete")
    expect(turn.locator(".steps-head")).to_contain_text("one failed")
    turn.locator(".steps-head").click()
    shell = turn.get_by_test_id("tool").first
    expect(shell).to_have_attribute("data-status", "failed")
    expect(shell.locator("summary code")).to_have_text("go test ./...")
    shell.locator("summary").click()
    expect(shell.get_by_test_id("tool-command")).to_have_text("$ go test ./...")
    output = shell.get_by_test_id("tool-output")
    expect(output).to_contain_text("FAIL\tegzo/lexer")
    expect(output).to_contain_text("at the end of a long line")
    assert output.evaluate("e => getComputedStyle(e).whiteSpace") == "pre", "output keeps its lines"
    assert output.evaluate("e => e.scrollWidth > e.clientWidth"), "a long output line gets a horizontal scrollbar"
    assert output.evaluate("e => getComputedStyle(e).overflowX") == "auto", "the output scrolls sideways"
    expect(shell.get_by_test_id("tool-error")).to_have_text("exit status 1")
    expect(shell.get_by_test_id("tool-error")).to_have_css("white-space", "pre-wrap")
    # the expanded block stays within the chat column: nothing runs off the right edge
    assert shell.evaluate("e => { const b = e.getBoundingClientRect(), t = e.closest('article.turn').getBoundingClientRect(); return b.right <= t.right + 1; }")


def test_new_tool_call_lines_do_not_jump_the_scroll_position(single_hub, page):
    """The live steps block is closed while the turn runs, so the bottom of the chat (and what the reader sees there) stays put
    instead of jumping back and forth as thoughts and tool calls stream."""
    hub = single_hub
    page.set_viewport_size({"width": 900, "height": 500})
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="busy")
    open_chat(page, hub, "busy")
    box = chat(page).get_by_label("Prompt")
    box.fill("use several tools")
    box.press("Control+Enter")
    expect(chat(page).locator("article.turn")).to_have_count(2)
    motion = page.evaluate("""() => new Promise((resolve) => {
      const scroller = document.querySelector('.scroll');
      const turn = [...document.querySelectorAll('article.turn')].at(-1);
      let head = null, maxJump = 0, maxDist = 0, frames = 0;
      function tick() {
        if (turn.getAttribute('data-state') !== 'running') { resolve({maxJump, maxDist, frames}); return; }
        const steps = turn.querySelector('.steps-head');
        if (steps) {
          const y = steps.getBoundingClientRect().top;
          if (head !== null) maxJump = Math.max(maxJump, y - head);
          head = y;
        }
        maxDist = Math.max(maxDist, scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight);
        frames++;
        requestAnimationFrame(tick);
      }
      requestAnimationFrame(tick);
    })""")
    assert motion["frames"] > 10, motion
    assert motion["maxDist"] <= 2, motion
    assert motion["maxJump"] <= 8, motion
    summary = chat(page).locator("article.turn").last.locator(".steps-head")
    expect(summary).to_have_text(re.compile(r"Thought, used \d+ tools"))
    used = int(re.search(r"used (\d+) tools", summary.inner_text()).group(1))
    assert used >= 2, summary.inner_text()
    # every tool row has the same fixed name column, so the arguments line up; a long argument stays on one clipped line
    summary.click()
    rows = chat(page).locator("article.turn").last.locator("details.tool > summary")
    expect(rows).to_have_count(used)
    layout = rows.evaluate_all("""rs => rs.map(r => {
      const n = r.querySelector('.name'), s = r.querySelector('.said');
      return {w: Math.round(n.getBoundingClientRect().width), x: s ? Math.round(s.getBoundingClientRect().left) : null,
              one: Math.round(r.getBoundingClientRect().height), nowrap: s ? getComputedStyle(s).whiteSpace : null};
    })""")
    assert len({row["w"] for row in layout}) == 1, layout
    assert len({row["x"] for row in layout if row["x"] is not None}) == 1, layout
    assert all(row["nowrap"] in (None, "nowrap") for row in layout), layout
    assert all(row["one"] < 48 for row in layout), layout
    # at a phone's width the fixed columns still fit and a long thought (100 unbroken chars) wraps inside the open block
    page.set_viewport_size({"width": 390, "height": 700})
    thought = chat(page).locator("article.turn").last.locator("details.thought").filter(has_text="loremipsum").first
    thought.locator("summary").click()
    expect(thought).to_have_attribute("open", "")
    text = thought.locator(".thought-text")
    expect(text).to_contain_text("loremipsum")
    assert text.evaluate("e => getComputedStyle(e).whiteSpace") == "pre-wrap"
    assert text.evaluate("e => getComputedStyle(e).overflowWrap") in ("anywhere", "break-word")
    assert text.evaluate("e => e.scrollWidth <= e.clientWidth + 1")
    narrow = chat(page).locator("article.turn").last.locator("details.tool > summary").evaluate_all("rs => rs.map(r => Math.round(r.getBoundingClientRect().height))")
    assert all(h < 48 for h in narrow), narrow


def test_a_reader_can_toggle_a_thought_while_the_turn_streams(single_hub, page):
    """Clicking a thought keeps its open state: the next streamed token must not reset it."""
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="reader")
    open_chat(page, hub, "reader")
    box = chat(page).get_by_label("Prompt")
    box.fill("use several tools")
    box.press("Control+Enter")
    # the working block is closed while the turn runs: the reader opens it to follow the thoughts
    chat(page).locator("article.turn").last.locator(".steps[data-live] .steps-head").click()
    page.wait_for_function("""() => {
      const turn = [...document.querySelectorAll('article.turn')].at(-1);
      return turn?.getAttribute('data-state') === 'running' && turn.querySelectorAll('details.thought').length >= 2;
    }""", timeout=10000)
    first = chat(page).locator("article.turn").last.locator("details.thought").first
    summary = first.locator("summary")

    def wait_for_streamed_token():
        return page.evaluate("""async () => {
          const turn = [...document.querySelectorAll('article.turn')].at(-1);
          const before = [...turn.querySelectorAll('.thought-text')].map((e) => e.textContent);
          const start = performance.now();
          while (performance.now() - start < 3000) {
            await new Promise((r) => requestAnimationFrame(r));
            const now = [...turn.querySelectorAll('.thought-text')].map((e) => e.textContent);
            if (now.length !== before.length || now.some((t, i) => t !== before[i])) return true;
          }
          return false;
        }""")

    expect(first).to_have_attribute("open", "")
    summary.click()
    expect(first).not_to_have_attribute("open")
    assert wait_for_streamed_token()
    assert not first.evaluate("d => d.open"), "the thought stayed closed as the turn streamed on"
    summary.click()
    expect(first).to_have_attribute("open", "")
    assert wait_for_streamed_token()
    assert first.evaluate("d => d.open"), "the thought stayed open as the turn streamed on"
    # another thought toggles on its own, without reopening or closing the first
    second = chat(page).locator("article.turn").last.locator("details.thought").nth(1)
    second.locator("summary").click()
    expect(second).not_to_have_attribute("open")
    assert wait_for_streamed_token()
    assert not second.evaluate("d => d.open")
    assert first.evaluate("d => d.open")
    chat(page).get_by_role("button", name="Stop").click()
    expect(chat(page).locator("article.turn").last).to_have_attribute("data-state", "cancelled")


def test_an_earlier_turns_thought_stays_open_while_another_turn_streams(single_hub, page):
    """Opening a thought from an earlier turn while a new turn streams must not be undone by the next token (issue #442)."""
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="past")
    open_chat(page, hub, "past")
    box = chat(page).get_by_label("Prompt")
    box.fill("first turn")
    box.press("Control+Enter")
    expect(chat(page).locator("article.turn")).to_have_count(2)
    first = chat(page).locator("article.turn").nth(1)
    expect(first).to_have_attribute("data-state", "complete")
    first.locator(".steps-head").click()
    old = first.locator("details.thought").first
    expect(old).not_to_have_attribute("open")
    box.fill("use several tools")
    box.press("Control+Enter")
    page.wait_for_function("""() => {
      const t = [...document.querySelectorAll('article.turn')].at(-1);
      return document.querySelectorAll('article.turn').length >= 3 && t?.getAttribute('data-state') === 'running';
    }""", timeout=10000)
    old.locator("summary").click()
    expect(old).to_have_attribute("open", "")
    page.wait_for_timeout(800)  # several streamed tokens arrive in this time
    assert old.evaluate("d => d.open"), "the earlier turn's thought stayed open while the new turn streamed"
    chat(page).get_by_role("button", name="Stop").click()
    expect(chat(page).locator("article.turn").last).to_have_attribute("data-state", "cancelled")


def test_stop_cancels_the_turn_that_runs(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="slow")
    open_chat(page, hub, "slow")
    box = chat(page).get_by_label("Prompt")
    box.fill("wait for the build")
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    # while it runs, only the closed Working box shows; opened, it shows the tool at work
    live = turn.locator(".steps[data-live]")
    expect(live.locator(".steps-head")).to_contain_text("Working")
    expect(live.locator(".steps-head")).to_have_attribute("aria-expanded", "false")
    expect(turn.get_by_test_id("tool")).to_have_count(0)
    live.locator(".steps-head").click()
    expect(turn.get_by_test_id("tool")).to_contain_text("README.md")
    expect(turn).to_have_attribute("data-state", "running")
    chat(page).get_by_role("button", name="Stop").click()
    expect(turn).to_have_attribute("data-state", "cancelled")
    expect(turn.get_by_test_id("turn-meta")).to_contain_text("Stopped")
    expect(turn.get_by_test_id("tool")).to_have_attribute("data-status", "cancelled")  # the reader opened it: it stays open
    expect(chat(page).get_by_role("button", name="Stop")).to_have_count(0)
    assert [a["type"] for a in dispatched(hub, "slow")][-1] == "chat/turnCancelled"


def test_while_a_turn_runs_a_message_steers_it_or_waits_for_the_next_one(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="steer")
    open_chat(page, hub, "steer")
    box = chat(page).get_by_label("Prompt")
    box.fill("wait for the build")
    box.press("Control+Enter")
    expect(chat(page).get_by_role("button", name="Steer")).to_be_visible()
    # Ctrl+Enter steers the running turn: the agent takes it at its next step, and the turn shows where
    box.fill("use the v2 API")
    box.press("Control+Enter")
    waiting = chat(page).get_by_test_id("chat-pending")
    running_turn = chat(page).locator("article.turn").nth(1)
    expect(running_turn.get_by_test_id("chat-steer")).to_contain_text("use the v2 API")
    expect(waiting.locator("li[data-kind=steering]")).to_have_count(0)
    # Queue waits for the turn to end
    box.fill("then read the README")
    chat(page).get_by_role("button", name="Queue").click()
    expect(waiting.locator("li[data-kind=queued]:not([data-pending])")).to_contain_text("then read the README")
    # when the turn ends, the queued message starts the next turn
    chat(page).get_by_role("button", name="Stop").click()
    expect(chat(page).locator("article.turn")).to_have_count(3)
    nxt = chat(page).locator("article.turn").last
    expect(nxt.locator(".prompt")).to_have_text("then read the README")
    expect(nxt).to_have_attribute("data-state", "complete")
    expect(waiting).to_have_count(0)
    kinds = [(a["type"], a.get("kind")) for a in dispatched(hub, "steer")]
    assert kinds == [("chat/turnStarted", None), ("chat/pendingMessageSet", "steering"), ("chat/pendingMessageSet", "queued"), ("chat/turnCancelled", None)], kinds


def test_what_the_agent_asks_shows_in_its_turn_and_one_click_answers_it(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="asks")
    open_chat(page, hub, "asks")
    box = chat(page).get_by_label("Prompt")
    box.fill("search the web for egzo")
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    question = turn.get_by_test_id("chat-question")
    expect(question).to_contain_text("Allow OpenCode to search the web for up-to-date information?")
    expect(question.get_by_role("button")).to_have_text(["Allow search via Exa", "Choose another provider", "Disable web search", "Dismiss"])
    question.get_by_role("button", name="Allow search via Exa").click()
    expect(question.get_by_test_id("question-outcome")).to_have_text("Answered: Allow search via Exa")
    expect(turn.locator(".answer")).to_contain_text("Searched the web (allow)")
    expect(turn).to_have_attribute("data-state", "complete")
    answers = [a for a in dispatched(hub, "asks") if a["type"] == "chat/inputCompleted"]
    assert answers == [{"type": "chat/inputCompleted", "requestId": "frm-ws", "response": "accept",
                        "answers": {"choice": {"state": "submitted", "value": {"kind": "selected", "value": "allow"}}}}], answers


def test_a_question_can_be_dismissed(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="dismiss")
    open_chat(page, hub, "dismiss")
    box = chat(page).get_by_label("Prompt")
    box.fill("search the web for egzo")
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    turn.get_by_test_id("chat-question").get_by_role("button", name="Dismiss").click()
    expect(turn.get_by_test_id("question-outcome")).to_have_text("Dismissed.")
    expect(turn.locator(".answer")).to_contain_text("The search was declined.")


def test_a_tool_that_waits_for_an_approval_runs_when_approved(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="approve")
    open_chat(page, hub, "approve")
    box = chat(page).get_by_label("Prompt")
    box.fill("approve deleting the build directory")
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    approval = turn.get_by_test_id("tool-approval")
    expect(approval).to_contain_text("Delete the build directory?")
    approval.get_by_role("button", name="Approve").click()
    expect(turn.locator(".answer")).to_contain_text("Deleted the build directory.")
    expect(turn.get_by_test_id("tool-approval")).to_have_count(0)
    confirmed = [a for a in dispatched(hub, "approve") if a["type"] == "chat/toolCallConfirmed"]
    assert confirmed == [{"type": "chat/toolCallConfirmed", "turnId": confirmed[0]["turnId"], "toolCallId": "call-rm", "approved": True, "confirmed": "user-action"}], confirmed


def test_a_tool_that_waits_for_an_approval_can_be_denied(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="deny")
    open_chat(page, hub, "deny")
    box = chat(page).get_by_label("Prompt")
    box.fill("approve deleting the build directory")
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    turn.get_by_test_id("tool-approval").get_by_role("button", name="Deny").click()
    expect(turn.locator(".answer")).to_contain_text("It was denied")
    expect(turn.get_by_test_id("tool-approval")).to_have_count(0)
    assert [a["approved"] for a in dispatched(hub, "deny") if a["type"] == "chat/toolCallConfirmed"] == [False]


def test_a_prompt_the_agent_does_not_take_says_why(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="picky")
    open_chat(page, hub, "picky")
    expect(chat(page).get_by_test_id("chat-status")).to_have_text("Connected")
    hub.world("ahp-reject", project="web", agent="picky", text="a turn is already active")
    box = chat(page).get_by_label("Prompt")
    box.fill("a prompt")
    box.press("Control+Enter")
    expect(chat(page).get_by_role("status").filter(has_text="The agent did not take it: a turn is already active")).to_be_visible()
    expect(chat(page).locator("article.turn")).to_have_count(1)  # nothing of it stays


def test_a_turn_that_fails_says_why(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="fails")
    open_chat(page, hub, "fails")
    box = chat(page).get_by_label("Prompt")
    box.fill("please fail")
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    expect(turn).to_have_attribute("data-state", "error")
    expect(turn.get_by_role("alert")).to_have_text("the model refused the request")
    expect(turn.get_by_test_id("turn-meta")).to_contain_text("Failed")


def test_what_is_typed_in_the_terminal_shows_in_the_chat(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="both")
    open_chat(page, hub, "both")
    expect(chat(page).get_by_text("Explain the parser", exact=True).first).to_be_visible()
    hub.world("ahp-say", project="web", agent="both", text="tidy up the tests")
    turn = chat(page).locator("article.turn").last
    expect(turn.locator(".prompt")).to_have_text("tidy up the tests")
    expect(turn).to_have_attribute("data-state", "complete")


def test_a_message_egzo_announces_shows_as_what_the_person_sent(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="inbox")
    open_chat(page, hub, "inbox")
    expect(chat(page).get_by_test_id("chat-status")).to_have_text("Connected")
    hub.world("ahp-message", project="web", agent="inbox", user="admin", code="m0a1b2c3d4", subject="The login page", text="Please **fix** the login page")
    turn = chat(page).locator("article.turn").last
    message = turn.get_by_test_id("prompt-message")
    expect(message.locator(".from")).to_have_text("admin")
    expect(message).to_contain_text("From:")
    expect(message.locator(".kind")).to_have_text("· request")
    # a person: the person icon, never the agent's
    expect(message.locator(".from .actor")).to_have_attribute("data-kind", "user")
    expect(message.get_by_test_id("prompt-message-subject")).to_have_text("The login page")
    expect(message).not_to_contain_text("Please fix", ignore_case=True)  # the subject only: the agent's tool call shows the text
    expect(turn).not_to_contain_text("check egzo message")
    expect(turn).to_have_attribute("data-state", "complete")
    # a message the hub does not know (from the operator, at the CLI) shows as egzo's line
    hub.world("ahp-say", project="web", agent="inbox", text="check egzo message m384b9c214b8eda15ae885bd930cce178 and handle the request for me.")
    line = chat(page).locator("article.turn").last.get_by_test_id("prompt-egzo")
    expect(line).to_contain_text("A message from a person.")
    expect(line.locator(".id")).to_have_text("m384b9c21")
    expect(line.locator(".id")).to_have_attribute("title", "m384b9c214b8eda15ae885bd930cce178")


def test_a_message_from_another_agent_shows_who_sent_it_and_its_subject(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="peer")
    open_chat(page, hub, "peer")
    expect(chat(page).get_by_test_id("chat-status")).to_have_text("Connected")
    code = "m5d0c3b2a19f8e7d6c5b4a39281706f5e"
    hub.world("set-agent", project="web", agent="reviewer")
    hub.world("ahp-message", project="web", agent="peer", actor="agent:reviewer", code=code, subject="Rebase your branch", text="It conflicts with main")
    turn = chat(page).locator("article.turn").last
    message = turn.get_by_test_id("prompt-message")
    expect(message).to_have_attribute("data-from-agent", "true")
    expect(message).to_contain_text("From:")
    expect(message.locator(".from")).to_have_text("reviewer")
    expect(message.locator(".from .actor")).to_have_attribute("data-kind", "agent")
    expect(message.locator(".kind")).to_have_text("· request")
    expect(message.locator(".id")).to_have_text("m5d0c3b2a")
    expect(message.get_by_test_id("prompt-message-subject")).to_have_text("Rebase your branch")
    expect(turn).not_to_contain_text("from another agent is waiting")


def test_the_activity_tab_lists_what_the_agent_sent_and_was_sent(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="worker")
    hub.world("message-event", project="web", agent="worker", code="m1aaaaaaaaaaaaaaa", actor="operator", role="agent:worker", subject="Check the logs", text="the logs of last night")
    hub.world("set-agent", project="web", agent="helper")
    hub.world("message-event", project="web", agent="helper", code="m2bbbbbbbbbbbbbbb", actor="agent:worker", role="agent:helper", subject="Count the files", text="in src/, please")
    page.goto(hub.url + hub.a("worker") + "/activity")
    rows = page.get_by_test_id("messages").locator("tbody tr[data-message]")
    expect(rows).to_have_count(2)
    sent, received = rows.nth(0), rows.nth(1)
    expect(sent).to_have_attribute("data-out", "true")
    expect(sent).to_contain_text("→")
    expect(sent).to_contain_text("helper")
    expect(sent).to_contain_text("Count the files")
    expect(sent).to_contain_text("open")
    expect(received).to_contain_text("←")
    expect(received).to_contain_text("operator")
    received.get_by_role("button", name="Check the logs").click()
    expect(page.get_by_test_id("message-text")).to_contain_text("the logs of last night")
    # resolved: where it stands follows
    hub.world("message-event", project="web", agent="helper", code="m2bbbbbbbbbbbbbbb", actor="agent:helper", state="done")
    expect(sent).to_contain_text("done", timeout=10000)


def test_the_chat_comes_back_on_its_own_after_the_connection_drops(single_hub, page):
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="flaky")
    open_chat(page, hub, "flaky")
    expect(chat(page).get_by_test_id("chat-status")).to_have_text("Connected")
    hub.world("ahp-drop", project="web", agent="flaky")
    # what happens while it is away is replayed when it is back, without a reload
    hub.world("ahp-say", project="web", agent="flaky", text="tidy up the tests")
    turn = chat(page).locator("article.turn").last
    expect(turn.locator(".prompt")).to_have_text("tidy up the tests", timeout=10000)
    expect(turn).to_have_attribute("data-state", "complete")
    expect(turn.locator(".answer strong")).to_have_text("build")
    expect(chat(page).get_by_test_id("chat-status")).to_have_text("Connected")
    reconnects = [m for m in heard(hub, "flaky") if m.get("method") == "reconnect"]
    assert reconnects, " ".join(m.get("method") for m in heard(hub, "flaky"))
    assert reconnects[-1]["params"]["subscriptions"] == ["ahp-root://", "ahp-session:/ses_flaky", "ahp-chat:/ses_flaky"], reconnects
    initializes = [m for m in heard(hub, "flaky") if m.get("method") == "initialize"]
    assert len(initializes) == 1, initializes


def test_a_person_who_may_only_watch_sees_the_chat_live_and_cannot_prompt(hub, page, new_person):
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="shared")
    bob = new_person("bob")
    hub.world("grant", project="web", user="bob", role="user")  # a user may watch the operator's agents, not operate them
    open_chat(page, hub, "shared")
    box = chat(page).get_by_label("Prompt")
    box.fill("wait while bob looks")
    box.press("Control+Enter")
    expect(chat(page).get_by_test_id("chat-status")).to_have_text("Connected")

    open_chat(bob, hub, "shared")
    expect(bob.get_by_test_id("chat-readonly")).to_be_visible()
    expect(chat(bob).get_by_label("Prompt")).to_have_count(0)
    expect(chat(bob).get_by_role("button", name="Stop")).to_have_count(0)
    # the turn that runs is in the snapshot bob gets, and its end reaches him live
    turn = chat(bob).locator("article.turn").last
    expect(turn.locator(".prompt")).to_have_text("wait while bob looks")
    chat(page).get_by_role("button", name="Stop").click()
    expect(turn).to_have_attribute("data-state", "cancelled")
    # the link was told bob only watches: it would refuse whatever he dispatched
    assert any(re.fullmatch(r"ahp shared read-only=true", c) for c in hub.calls()), hub.calls()


def test_the_chat_fits_a_phone(single_hub, page):
    hub = single_hub
    page.set_viewport_size({"width": 390, "height": 844})
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="pocket")
    open_chat(page, hub, "pocket")
    box = chat(page).get_by_label("Prompt")
    box.fill("Read the README, and tell me")
    box.press("Enter")  # a phone Enter writes a newline instead of sending
    box.press_sequentially("what it says about building the project on a machine that has no network at all")
    expect(box).to_have_value(re.compile("Read the README, and tell me\nwhat it says"))
    expect(chat(page).locator("article.turn")).to_have_count(1)
    chat(page).get_by_role("button", name="Send").click()
    expect(chat(page).locator("article.turn").last).to_have_attribute("data-state", "complete")
    expect(box).to_be_in_viewport()
    expect(chat(page).get_by_role("button", name="Send")).to_be_in_viewport()
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth"), "the page scrolls sideways on a phone"


def leave_running(hub, agent, tasks):
    """The rich agent is idle with these background tasks. set-agent makes the agent anew, without its chat: rich-agent gives it back."""
    hub.world("set-agent", project="web", agent=agent, state="idle", tasks=tasks)
    hub.world("rich-agent", project="web", agent=agent)


def test_the_chat_shows_what_an_idle_agent_left_running_under_its_prompt(hub, page, new_person):
    long = "docker run --rm " + "--volume /a/long/path:/another/long/path " * 4 + "specs"
    two = [{"type": "shell", "text": long}, {"type": "subagent", "text": "Review the parser"}]
    sign_in(page, hub, "admin")
    leave_running(hub, "tasked", two)
    prompt, tasks = chat(page).get_by_label("Prompt"), chat(page).get_by_test_id("chat-task")
    for width, height in ((1280, 800), (390, 844)):
        page.set_viewport_size({"width": width, "height": height})
        open_chat(page, hub, "tasked")
        expect(tasks).to_have_text([f"shell {long}", "subagent Review the parser"])
        expect(tasks.first).to_have_attribute("title", long)
        form, rows, status = prompt.locator("xpath=ancestor::form").bounding_box(), chat(page).get_by_test_id("chat-tasks").bounding_box(), chat(page).get_by_test_id("chat-status").bounding_box()
        assert form["y"] + form["height"] <= rows["y"] and rows["y"] + rows["height"] <= status["y"], (form, rows, status)
        # the long one is cut to a line, as high as the short one, and the page is no wider for it
        assert tasks.first.bounding_box()["height"] == tasks.last.bounding_box()["height"]
        assert tasks.first.locator(".t").evaluate("e => e.scrollWidth > e.clientWidth")
        assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth"), f"the page scrolls sideways at {width}"
        # the details have them too: a column on a desktop, a drawer on a phone
        panel = page.get_by_test_id("agent-panel")
        if not panel.is_visible():
            page.get_by_test_id("details-toggle").click()
        details = panel.get_by_test_id("background-task")
        expect(details).to_have_text([f"shell {long}", "subagent Review the parser"])
        for row in details.all():
            expect(row).to_be_in_viewport(ratio=1)
        panel.get_by_role("button", name="Hide details").click()

    # someone who may only watch has them under the line that says so
    bob = new_person("bob")
    hub.world("grant", project="web", user="bob", role="user")
    open_chat(bob, hub, "tasked")
    expect(chat(bob).get_by_test_id("chat-task")).to_have_count(2)
    line, rows = chat(bob).get_by_test_id("chat-readonly").bounding_box(), chat(bob).get_by_test_id("chat-tasks").bounding_box()
    assert line["y"] + line["height"] <= rows["y"], (line, rows)

    # as many as an agent can report leave the prompt on a phone's screen, and the list scrolls to the last
    leave_running(hub, "tasked", [{"type": "shell", "text": f"job {i}"} for i in range(32)])
    expect(tasks).to_have_count(32, timeout=8000)
    expect(prompt).to_be_in_viewport(ratio=1)
    assert chat(page).get_by_test_id("chat-tasks").bounding_box()["height"] < 100
    expect(tasks.last).not_to_be_in_viewport()
    tasks.last.scroll_into_view_if_needed()
    expect(tasks.last).to_be_in_viewport()
    expect(prompt).to_be_in_viewport(ratio=1)

    # none: nothing is left of the list
    leave_running(hub, "tasked", [])
    expect(chat(page).get_by_test_id("chat-tasks")).to_have_count(0, timeout=8000)
    expect(prompt).to_be_visible()


def test_a_prompt_works_on_a_hub_served_over_plain_http(single_hub, page):
    # A hub on a private network is often plain http at a LAN address, which is not a secure context: crypto.randomUUID is not there.
    # The test server is on 127.0.0.1, which is one, so the page is made to look like the other.
    hub = single_hub
    page.add_init_script("delete Crypto.prototype.randomUUID")
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="lan")
    open_chat(page, hub, "lan")
    assert page.evaluate("typeof crypto.randomUUID") == "undefined"
    box = chat(page).get_by_label("Prompt")
    box.fill("Read the README")
    box.press("Control+Enter")
    turn = chat(page).locator("article.turn").last
    expect(turn.locator(".prompt")).to_have_text("Read the README")
    expect(turn).to_have_attribute("data-state", "complete")
    assert [a["type"] for a in dispatched(hub, "lan")] == ["chat/turnStarted"]


def test_the_chat_waits_for_the_harness_to_know_the_main_session(single_hub, page):
    # opencode-ahp registers a session the TUI made 250 ms after it was made, and egzo may name it the main one before that: a subscribe
    # then is refused, and the chat tries again rather than staying empty
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="early", state="late")
    open_chat(page, hub, "early")
    expect(chat(page).get_by_text("It is a recursive descent parser.")).to_be_visible(timeout=10000)
    expect(chat(page).get_by_role("alert")).to_have_count(0)
    subscribes = [m for m in heard(hub, "early") if m.get("method") == "subscribe" and m["params"]["channel"].startswith("ahp-chat:")]
    assert len(subscribes) == 3, subscribes


def test_a_chat_keeps_its_height_and_its_details_are_a_panel_of_their_own(single_hub, page):
    """The chat fills the page: its details, and any preview, are in a panel of their own, shut where there is no room beside the page."""
    hub = single_hub
    sign_in(page, hub, "admin")
    hub.world("rich-agent", project="web", agent="chatty")
    hub.world("expose", project="web", agent="chatty", port=8000, text="demo")
    open_chat(page, hub, "chatty")
    # the page's header is one row: no metaline above the conversation
    expect(page.get_by_test_id("details")).to_be_hidden()
    # the details are behind the toggle, with the previews that are open
    page.get_by_test_id("details-toggle").click()
    details = page.get_by_test_id("details")
    expect(details).to_be_visible()
    expect(details).to_contain_text("template")
    previews = page.get_by_test_id("previews")
    expect(previews).to_be_visible()
    link = previews.locator("li[data-port='8000']").get_by_role("link", name="Open")
    expect(link).to_be_visible()
    assert link.get_attribute("href"), "a preview keeps its address"
    # and its X hides it again
    page.get_by_test_id("agent-panel").get_by_role("button", name="Hide details").click()
    expect(page.get_by_test_id("details")).to_be_hidden()


def test_a_phone_keyboard_keeps_the_composer_above_it(single_hub, page):
    """A phone's keyboard shrinks only the visual viewport: the app follows it, so the composer stays where it is typed."""
    page.add_init_script("""
      const vv = new EventTarget();
      vv.height = 844;
      vv.offsetTop = 0;
      vv.scale = 1;
      Object.defineProperty(window, "__vv", { configurable: true, get: () => vv });
      Object.defineProperty(window, "visualViewport", { configurable: true, get: () => vv });
    """)
    hub = single_hub
    sign_in(page, hub, "admin")
    page.set_viewport_size({"width": 390, "height": 844})
    hub.world("rich-agent", project="web", agent="chatty")
    open_chat(page, hub, "chatty")
    expect(chat(page)).to_be_visible()
    page.evaluate("window.__vv.height = 500; window.__vv.dispatchEvent(new Event('resize'))")
    expect(page.locator("html")).to_have_attribute("data-keyboard", "")
    app = page.locator(".app").bounding_box()
    assert app and round(app["height"]) == 500, app
    composer = page.locator(".composer").bounding_box()
    assert composer and 400 < composer["y"] + composer["height"] <= 500, composer
    # closing the keyboard gives the page its height back
    page.evaluate("window.__vv.height = 844; window.__vv.dispatchEvent(new Event('resize'))")
    expect(page.locator("html")).not_to_have_attribute("data-keyboard", "")
    expect(page.locator(".app")).to_have_css("height", "844px")


def test_context_usage_is_a_gauge_under_the_composer_from_the_chat_stream(single_hub, page):
    """The Rich UI computes context usage in the page: opencode from the model catalog, Claude Code from _meta, else used only."""
    hub = single_hub
    sign_in(page, hub, "admin")

    # opencode: the window comes from the root catalog's maxContextWindow for the usage's model
    hub.world("rich-agent", project="web", agent="catalog")
    open_chat(page, hub, "catalog")
    context = chat(page).get_by_test_id("context")
    expect(context).to_have_text("5.4k / 200k")
    gauge = context.get_by_role("progressbar")
    expect(gauge).to_have_attribute("aria-valuenow", "3")
    expect(gauge).to_have_attribute("data-tone", "ok")
    expect(context).to_have_attribute("title", "context 5400 / 200000 tokens (3%)")
    # it sits in the meta row under the composer, beside the model and the connection status
    composer = chat(page).locator(".composer").bounding_box()
    model = chat(page).get_by_test_id("chat-model").bounding_box()
    status = chat(page).get_by_test_id("chat-status").bounding_box()
    box = context.bounding_box()
    assert composer and model and status and box, (composer, model, status, box)
    assert box["y"] >= composer["y"] + composer["height"] - 1, (box, composer)
    middle = box["y"] + box["height"] / 2
    assert abs(middle - (model["y"] + model["height"] / 2)) <= 4, (box, model)
    assert abs(middle - (status["y"] + status["height"] / 2)) <= 4, (box, status)
    # the next model call replaces the figure
    input_box = chat(page).get_by_label("Prompt")
    input_box.fill("Read the README")
    input_box.press("Control+Enter")
    expect(chat(page).locator("article.turn").last).to_have_attribute("data-state", "complete")
    expect(context).to_have_text("12k / 200k")
    expect(context.get_by_role("progressbar")).to_have_attribute("aria-valuenow", "6")

    # Claude Code: the usage report carries context.window in _meta.contextWindow, and there is no model catalog window
    hub.world("rich-agent", project="web", agent="meta", window=100000, catalog=0)
    open_chat(page, hub, "meta")
    context = chat(page).get_by_test_id("context")
    expect(context).to_have_text("5.4k / 100k")
    expect(context.get_by_role("progressbar")).to_have_attribute("aria-valuenow", "5")
    expect(context).to_have_attribute("title", "context 5400 / 100000 tokens (5%)")

    # no window anywhere: the used tokens only, with no gauge
    hub.world("rich-agent", project="web", agent="nowin", catalog=0)
    open_chat(page, hub, "nowin")
    context = chat(page).get_by_test_id("context")
    expect(context).to_have_text("5.4k")
    expect(context.get_by_role("progressbar")).to_have_count(0)
    expect(context).to_have_attribute("title", "context 5400 tokens")
    # and nothing in the agent's details pane (the gauge is the chat's)
    expect(page.get_by_test_id("details").get_by_test_id("context")).to_have_count(0)
