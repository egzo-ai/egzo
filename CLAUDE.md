# Working on egzo

## Specs are the todo list: a spec for an unimplemented feature FAILS

`specs/` is the specification. A spec for something that is not built yet must be red. Never make it
green, hide it, or soften it:

- **Never** mark a spec `xfail` (marker or `pytest.xfail()`), `skip` or `todo` because the feature is not
  implemented, not decided, or blocked. A blocked spec fails with a message that says what it is blocked on
  (`pytest.fail("blocked on ...")`).
- `xfail` is for **unsupported platforms only**: a spec that uses a feature a reference platform lacks,
  marked as a strict xfail on that platform. It says "this platform cannot do it", never
  "we have not written it yet".
- `skip` is for specs that do not apply to the platform (a spec about Podman on Docker).
- A red suite after you add specs is the correct state. Say which specs fail and why; do not make them pass by
  loosening them. Implement the feature, or leave them failing and report it.
- When a spec starts passing because the feature landed, nothing else needs to change.

## Specs run on a reference platform

One run tests one platform (`--engine`, or chosen by `specs/select_platform.py`). A platform describes the
host; it does not ask egzo for anything. See `specs/README.md`.

## Other rules

- The specs-first model is for **core**. The hub and the adapters (`hub/`) are tested with ordinary Go unit tests.
  Core never imports anything from `hub/`; the hub imports core. See DESIGN.md, "The hub", "Code layout and rules".
- The hub: `make hub-test` (unit), `make hub-e2e` (Playwright in docker), `make hub-stack`
  (compose, Dex, a real project that links itself). A change of the hub's tables is a new migration in `hub/internal/store/migrate.go`;
  never edit one that was released, `initial.sql` included. Docs in `docs/hub*.md`, part of the main docs. A change to core that the hub needs still gets specs and unit tests first.
- Docker is the engine to run the specs against day to day; do not run the whole suite more than needed
  (about 12 minutes).
- Model providers and the first-project page's models are kept by hand: `make check-providers`, internal/config/PROVIDERS.md.
- Commit when something meaningful works.

## UI text in the hub: terse labels and values, not sentences

The hub's pages show facts as a label and a short value. Write the value, not a sentence about it, and leave the
explanation out, or put it in a tooltip (`title`) or the docs. No "the", no "its", no clause after a colon or a "·".
These were all asked for as fixes:

| Wrote | Should be |
|---|---|
| `branch: the default`, `model: the harness's default` | `branch: default`, `model: default` |
| `settings: 2 keys · the harness's own configuration` | `settings: 2 keys` |
| `a worktree for each agent, on its own branch` / `a clone of its own for each agent` | `git worktrees: on` / `off` (the meaning in a tooltip) |
| `signed in; the proxy renews the token, which expires at 2026-12-19 10:48 UTC` | `expires: in 6 h` and an `auto-renews` chip |
| `Agents made from it` (a heading on a template's page) | `Agents` |
| `none made from it yet` (under that heading) | `none` |
| `No terminal open in this project. Use Attach on an agent; it opens here and stays open while you browse.` | `No terminal open. Use Attach on an agent.` |
| `no request has carried its credential since the hub keeps count` (next to an `unused` pill) | `never used`; nothing at all where the pill and the Last answer column already say it |
| `operator · oversees every project` | an `operator` badge, "oversees every project" in its tooltip |
| `Operator: Yes: manages the hub and oversees every project` | `Operator: yes` |
| `The harness's own image.` (a whole card) | the image's name, as one row: `ghcr.io/egzo-ai/egzo-harness-claude-code:0.5.0`, or `custom project image` |
| every role on every project, in the Users list | a count in a Roles column, `2`: the profile lists them |
| `The project removed this agent just now. What it did stays here; another agent may have its name now.` | `Removed 4 min ago.`, and a `removed` row in its details |
| `Everyone with an account on this hub. Access is on how many projects… Operators have no limit.` (above a table) | nothing: one fact a column under a plain title (Operator ✓, Roles, Linked projects, Max) |
| `The projects connected to this hub. To connect another one, click Link a project and follow the steps.` | nothing: the button says it |
| `0.4 / 2 CPUs` beside a gauge | the value on the gauge, CPU as a share of its CPUs (`20%`); the full figure in the tooltip |
| `Joined: Dec 19, 2026` next to `Last signed in: 2026-12-19 03:52:32` | one date format: `3 days ago`, the full timestamp in the tooltip (`When.svelte`); audit logs keep the full timestamp |

- One fact once on a page: do not repeat a line (`claude-code · claude-sonnet-5-5 · default`) the cards below already show.
- No card in a card: a section of a page is a heading and its table, not one more bordered box around the table's own.
- A tooltip adds what the text does not say (`agent template: coder` on an agent's name), never the text again.
- Do not give a single value a card or a panel of its own: make it a row of the card it belongs to (ports in Network).
- Do not repeat what is always the same (a workspace's mount at `/workspace/<name>`): show it only when it differs.
- Name real settings by what the person sees, with the project-file key in the tooltip (`git worktrees` for `layout:`).
- A label and its value line up in a grid (`dl.facts`); controls go on the row of the fact they change, not loose on the page.
- The API sends states and facts (`state: "rejected"`, `rejectedStatus: 401`, `expires`), never sentences; the page words them
  (`lib/services.ts`, `stateNote`). Do not patch a server's sentence in the page.
- A paragraph explaining a table's columns means the columns are wrong: split them and title them plainly instead.
- A yes/no column is a ✓ or blank, not its own title repeated as a badge.
- A table crowded with facts in one cell gets more columns (Expires, Last used), not longer cells. One component per table: the Services
  page and a template's page share `ServicesTable.svelte`, with props for what differs (no Profiles column on a template's page, and not
  that template among the ones sharing each service).
- Icons: an agent is always its coloured box (`StatusDot`: its status, empty where unknown, crossed out once removed), never the
  bot; the bot is a template. A person is the person icon, wherever a username is shown (Links' Owners and Connected by too).
  - An agent instance's name is always prefixed with its square box (`StatusDot.svelte`; `Actor.svelte` does it for an agent actor),
    in lists, cards, headings, breadcrumbs and wherever else the name is shown.
  - An agent template's name is always prefixed with the template icon (`<Icon name="bot" />`, as `.tpl-h` and `.tpl-link` do), on
    every layout, the phone's included: the icon is how a reader tells a template from an agent.
- **Never show a username without a link to the person's profile page** (`Actor.svelte`, `PersonCell.svelte`), in dialogs too
  (`ConfirmLine`). The API sends a person with their id, not a bare name. What cannot hold a link (a toast, a tooltip, an error's text)
  leaves the person out, unless naming them is what it is for (an option of a list, an accessible name).
- Name a secret by its name, its vault in a pill: `github/token` 🔒 `main`, not `vault secret main/github/token for the placeholder GH_TOKEN`.

## Intended behaviour that surprises an agent

- **Auto-chosen instance names skip numbers that have data.** `agent rm` deletes all an instance has, its branch `egzo/<name>` in the base
  clone included, and its name is free again. With `--keep-data`, and after `project down`, all of it stays, and a name is taken
  as long as anything does: after `agent-1` was removed with `--keep-data`, the next unnamed agent is `agent-2`. This is intended: do not
  "fix" it. Specs that need a known name pass one.
