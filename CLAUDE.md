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
  (compose, Dex, a real project that links itself). Docs in `docs/hub*.md`, part of the main docs. A change to core that the hub needs still gets specs and unit tests first.
- Docker is the engine to run the specs against day to day; do not run the whole suite more than needed
  (about 12 minutes).
- Commit when something meaningful works.

## Intended behaviour that surprises an agent

- **Auto-chosen instance names skip numbers.** In a project with a git workspace in worktree mode, every instance gets a branch `egzo/<name>` in the
  base clone, and `agent rm` / `project down` keep it so what the agent committed survives. A name is taken as long as its branch
  exists, so after `agent-1` and `agent-2` are removed, the next unnamed agent is `agent-3`, not `agent-1`. This is intended: do not
  "fix" it, and do not write a spec that expects a number to be reused. Specs that need a known name pass one. In clone mode there is
  no base and no clone volume: the clone lives in the instance's home, `agent rm` deletes it, and the name is free again.
