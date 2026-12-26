# Supported harnesses

A harness is the coding agent that runs inside the container. Egzo runs the real TUI of each one behind a small
session holder (`egzo agent run`), so what you see on `egzo agent attach` is the tool itself.

| `harness:` | Tool | Status |
|---|---|---|
| `claude-code` | Claude Code (`claude`) | built, with hooks and MCP |
| `opencode` | OpenCode (`opencode`) | built, with hooks (a plugin) and MCP |
| `codex` | Codex (`codex`) | built, with hooks and MCP; a ChatGPT sign-in or an OpenAI API key |
| `pi` | pi (`pi`) | built, with an extension and MCP; no approval prompts |
| `custom` | any image | runs as given; no integration (see [images](images.md)) |

## What every integration does

- **The harness's own defaults.** egzo picks no permission mode: each harness asks, or not, as it does out of the box.
  A template's [`settings:`](#settings) set the harness's own permission settings, and any other setting it documents.
- **No first-run friction.** Onboarding, theme and workspace-trust dialogs are pre-answered, so a fresh instance
  starts at a prompt.
- **Credentials stay out.** The harness gets the agent's own stand-in where it reads its key, and the proxy swaps it for
  the real one ([how](security.md#how-secret-injection-works)). A request without the stand-in gets no credential.
- **Status and messages.** Each harness reports (Claude Code and Codex through hooks, OpenCode through a plugin, pi through an extension)
  when the agent is working or idle, and an `egzo` MCP server gives it the tools to answer requests, ask a person, and message another agent.
  Messages ([messaging](messaging.md)) are announced by a short line typed into the terminal; the agent fetches the content with a tool.
- **A browser.** Chromium and the Playwright MCP server are in the image and registered with the harness ([browsing](browser.md)).
  The harnesses keep an MCP server's tools off the model's tool list unless told otherwise: Claude Code behind tool search (`ToolSearch`),
  OpenCode 2 behind Code Mode (one `execute` tool that runs a script), pi behind its codemode tool. egzo keeps its own tools on the list by
  name (`alwaysLoad` for Claude Code, `codemode: false` for OpenCode, `exposure: "direct"` for pi), and leaves the browser's behind them.
- **Persistent home.** Each instance has a home volume, so conversations survive recreating the container.

## Background tasks

An agent can end its turn with work it started still running: a shell in the background, a subagent. It is idle, and gets its messages as
any idle agent. Where the harness reports that work, the [hub](hub.md) shows it: the icon of the idle agent is half full and its level
moves (it stays still for a person whose system asks for reduced motion), `1 task running` is beside `idle` in the agent list and on the
agent's page, but not at a phone's width, and the agent's details list each task last, with its type and its description, or its command when
it has none.

| harness | reports background tasks |
|---|---|
| `claude-code` | yes, at the end of each turn; scheduled wake-ups are not tasks |
| `opencode` | yes, at the end of each turn and when a task starts or ends between turns |
| `codex`, `pi`, `custom` | no: the agent shows plain `idle` |

- **A task's command can be shown to anyone who can see the agent** in the hub, and it is in the control sidecar's log and in `egzo events`.
  Keep secrets off command lines; an egzo agent has only stand-ins for its credentials.
- egzo shows what the harness reports and looks for no process itself. Up to 32 tasks are shown, each cut at 200 characters.
- With Claude Code, a turn that is interrupted reports no tasks, and a task stopped between two turns stays listed until the next turn ends.

## Settings

`settings:` on a template is written into the harness's own configuration, with the keys exactly as that harness documents
them. egzo does not translate or check what is inside: a key the harness does not know is the harness's to ignore or refuse.
egzo promises nothing about what goes in `settings:`, since that follows each harness's version (the image pins it), not
egzo's.

```yaml
agents:
  coder:
    harness: claude-code
    settings:
      permissions: { defaultMode: bypassPermissions }
      skipDangerousModePermissionPrompt: true
  reviewer:
    harness: codex
    settings: { approval_policy: never, model_reasoning_effort: high }
  open:
    harness: opencode
    settings:
      permissions: [{ action: "*", resource: "*", effect: allow }]
  thinker:
    harness: pi
    settings: { defaultThinkingLevel: high, retry: { maxRetries: 5 } }
```

| harness | the file egzo generates | its defaults without them |
|---|---|---|
| `claude-code` | `~/.claude/settings.json` (its MCP servers in `~/.egzo/claude-mcp.json`, given with `--mcp-config`) | auto mode: Claude Code checks each tool call and asks for the risky ones |
| `codex` | `~/.codex/config.toml` | `approval_policy` as Codex defaults it: it asks before running commands it does not trust |
| `opencode` | `~/.config/opencode/opencode.json` (with the AHP plugin in [AHP mode](#ahp-mode)) | OpenCode's permission defaults |
| `pi` | `~/.pi/agent/settings.json` (its MCP servers in `~/.pi/agent/mcp.json`) | no approval prompts: pi runs every tool call unasked |

- **The file is generated whole at every start.** egzo writes the harness's config file from its own keys and the template's
  `settings:`, merged in memory, and writes nothing over it (no `--settings`, no `-c`, no `OPENCODE_CONFIG_CONTENT`). What you read in
  that file is what the harness runs with, and a key taken out of `settings:` is gone at the next start of the agent.
- **The template wins.** A change made in the TUI that the harness saves to that file (Claude Code's or Codex's `/model`, a theme), an
  edit by the agent or a person, and a config file a [custom image](images.md) ships at that path are all replaced at the next start.
  Put what should last in `settings:`. The harness's state files are not config: Claude Code's `~/.claude.json` keeps its account and
  history, and egzo only pre-answers its first-run questions there: onboarding done, the workspaces trusted, the agent's API key
  approved, and the offer to make auto mode the default (which Claude Code makes once when `settings.json` names another mode) seen. Codex's `auth.json`
  keeps its sign-in. pi's `trust.json` and its sessions are pi's, and egzo leaves them alone.
- **An unattended agent needs them.** Codex and Claude Code ask before some tool calls out of the box (pi never asks), and an agent spawned
  with nobody watching (by another agent, from the hub, by a script) then waits in its terminal, reported as blocked. Give
  such a template the settings above, which let the harness run every tool without asking: the container is the sandbox
  ([security](security.md)). Only Claude Code's questions can be answered from the hub's chat ([AHP mode](#claude-code-1)).
- **Bypass mode for Claude Code.** egzo always sets `IS_SANDBOX=1`, so `defaultMode: bypassPermissions` works when the agent
  runs as root. Claude Code asks once whether to enable bypass mode unless `skipDangerousModePermissionPrompt: true` is
  set: that one is yours to set, as above.
- **The keys egzo owns** are refused by `egzo project check`, which says what to use instead. Some of them egzo writes only in
  one mode, and they are refused in every mode, so that a template stays valid whatever its agents run with: OpenCode's `plugins`
  and `experimental.location_idle_timeout` (AHP mode), the `playwright` MCP server (an image with the browser), Claude Code's
  `permissions.additionalDirectories` (two workspaces or more).
  - Claude Code: `hooks`, `model` (use `model:`), `permissions.additionalDirectories` (egzo lists the workspaces there).
  - Codex: `mcp_servers.egzo`, `mcp_servers.playwright`, `hooks`, `developer_instructions` (use `prompt:`), `projects`
    (egzo trusts the workspaces there), `model` (use `model:`), `features.use_agent_identity`.
  - OpenCode: `mcp.servers.egzo`, `mcp.servers.playwright`, `instructions` (use `prompt:`), `plugins`,
    `experimental.location_idle_timeout`, `model` (use `model:`).
  - pi: `defaultModel` and `defaultProvider` (use `model:`, in pi's `provider/model` form). egzo writes no key of its own in pi's
    `settings.json`: its MCP servers are in `mcp.json`, its extensions are files in `~/.pi/agent/extensions/`, and its instructions
    are `--append-system-prompt`. `extensions` is yours, but an entry that turns off `builtin:mcp` or excludes egzo's
    extension files cuts the agent off from egzo's tools or its status.

  An object on the way to one of them may still be set (`mcp_servers.mine` for Codex, `permissions.allow` for Claude Code),
  but not replaced by something else. egzo's other values give way: Codex's `sandbox_mode`, `analytics.enabled` and
  `check_for_update_on_startup`, and OpenCode's `update` and `share`, are egzo's defaults, and a template that sets them wins.
- **No variable egzo wires.** Claude Code's `env` and Codex's `shell_environment_policy.set` set environment variables, and
  refuse the ones `env:` does (`HTTPS_PROXY`, `SSL_CERT_FILE`, `EGZO_*` and the others): they connect the agent to its sidecars.
- **Keys are strings.** YAML reads `1:`, `true:` or `null:` as something else: quote such a key (`"1":`).
- **Numbers stay as written**: `1.0` reaches the harness as a float, `1` as an integer.
- **No secrets.** A value that looks like a secret is refused, as in `env:`: settings travel in the agent's environment
  (`EGZO_SETTINGS`) and the published template. Bind a credential through an [egress profile](sandboxing.md) instead.
- **Codex has no null.** Its config is TOML: `egzo project check` refuses a `null` in a Codex template's settings.
- `custom` refuses `settings:`.
- **Agents from before generated config files** must be re-spawned: `egzo agent rm NAME` (which removes the home), then
  `egzo agent spawn`. Their home keeps Claude Code's MCP servers egzo used to write in `~/.claude.json`, which take precedence over
  the ones egzo now gives it with `--mcp-config`. (A `~/.egzo/claude-settings.json` an earlier version wrote may also be left there,
  unused.)

## Claude Code

Claude Code reaches `api.anthropic.com` with one of three credentials, each a built-in service. A profile takes one of
them: two that cover `api.anthropic.com` are refused at `egzo project check`.

| service | the credential | in a vault | for |
|---|---|---|---|
| `claude` | a Claude subscription (Pro, Max, Team, Enterprise), signed in from Claude Code | nothing | the default: sign in once, every agent after the first starts signed in |
| `anthropic-oauth` | a Claude subscription token from `claude setup-token`, valid for a year | the token | agents that start with nobody there to sign in |
| `anthropic` | an API key from the Anthropic Console, billed per use | the key | API billing |

```yaml
egress:
  default:
    services:
      claude: { credential: { method: oauth } }   # a Claude subscription: sign in with /login
      # anthropic-oauth: env/CLAUDE_TOKEN           # or a `claude setup-token` token
      # anthropic: env/ANTHROPIC_API_KEY            # or an API key

agents:
  coder:
    harness: claude-code
    model: claude-sonnet-5-5
```

- **`claude`, a sign-in.** An [OAuth service](sandboxing.md#oauth-services): no vault secret, and nothing to renew. The
  first Claude Code agent of the project starts signed out, and `egzo agent spawn` says so. Attach (`egzo agent attach
  coder-1`), run `/login`, choose *Claude account with subscription*, open the link it shows in your browser and paste
  the code back. The proxy keeps the sign-in, renews it, and answers Claude Code's own refreshes. An agent spawned after
  that runs `claude auth login` with the sign-in's stand-in refresh token (`CLAUDE_CODE_OAUTH_REFRESH_TOKEN`) before its
  TUI starts, so it starts signed in. No agent holds a token that works without the proxy.
  - Sign in before spawning more agents: the stand-in reaches an agent when it is spawned. While the project is signed
    in, a `/login` in another agent is refused (no agent can replace the project's sign-in): run `egzo proxy logout
    claude` first to sign in with another account.
  - `egzo proxy logout claude` ends the project's sign-in. Claude Code's own `/logout` only forgets its stand-ins.
- **`anthropic-oauth`, a subscription token.** Run `claude setup-token` on your own machine: it signs in in your browser
  and prints a token valid for a year, which goes in a vault. The agent gets its stand-in in `CLAUDE_CODE_OAUTH_TOKEN`.
  Nobody has to sign in from an agent, which suits agents spawned with nobody watching, such as from the hub or a
  script. Make a new token before the year is out.
- **`anthropic`, an API key.** The agent gets its stand-in in `ANTHROPIC_API_KEY`, which Claude Code is set up to accept
  without asking.
- With `anthropic` or `anthropic-oauth`, allow `platform.claude.com`, which Claude Code calls without a credential. The
  `claude` service reaches it already: its token URL is there.

Extra workspaces become additional directories with workspace trust pre-seeded.

## OpenCode

```yaml
egress:
  default:
    allow: [models.opencode.ai]
    services:
      anthropic: env/ANTHROPIC_API_KEY      # or whichever provider you configure

agents:
  reviewer:
    harness: opencode
    workspaces: [repo]
```

OpenCode reports idle through a plugin egzo installs. Its provider host must be reachable through the profile like
any other.

The image carries OpenCode 2 (`@opencode/cli`). Bind the key of an OpenCode Go (or Console) workspace to the built-in
`opencode` service; the agent only holds its stand-in in `OPENCODE_API_KEY`:

```yaml
vaults:
  main: { backend: pass }

egress:
  opencode:
    allow: [models.opencode.ai]            # the model list; the model calls go to opencode.ai, which the service covers
    services:
      opencode: main/opencode/go-key

agents:
  open: { harness: opencode, egress: opencode, model: opencode-go/glm-5.3-flash }
```

OpenCode talks to two hosts: `models.opencode.ai` (the model list) and `opencode.ai` (the model calls, under
`/inference/`, and the Console, for the workspace's config and web search). The service sends the key there only, not to the
rest of `opencode.ai`, which is also the website.

### Getting the key for an OpenCode Go subscription

The Console has no page that shows a key to copy. A key is a *service account* of your workspace:

1. In the [Console](https://opencode.ai/console), in the workspace that holds the Go subscription (a Go workspace has one
   member), create a service account. The one this was tested with had *models: request* and *providers: write*; *models: request* alone is the safer
   choice, and has not been tested.
2. The service account gives you an API key (it starts with `oc_s`). Store it in your password manager:
   `pass insert opencode/go-key`, as in the example above.

You can also get a feel for it first with OpenCode itself, in a test agent: `egzo exec <agent> -- opencode auth login opencode`
offers *OpenCode Console account* (a browser login) and *API key (service account)*. The browser login stores a session in
the agent's home, which egzo cannot keep out of the agent; use the key.

## Codex

The image carries Codex (`@openai/codex`). It works with a ChatGPT Plus or Pro account or with an OpenAI API key.

```yaml
egress:
  codex:
    services:
      chatgpt: { credential: { method: oauth } }   # a ChatGPT sign-in: chatgpt.com, under /backend-api/ only
  codex-key:
    services:
      openai: main/openai/api-key                 # or an API key for api.openai.com

agents:
  codex: { harness: codex, egress: codex, workspaces: [repo] }
```

- **A ChatGPT account** is an [OAuth service](sandboxing.md#oauth-services): no vault secret. The first Codex agent shows
  Codex's own sign-in screen: attach (`egzo agent attach codex-1`) and pick *Sign in with Device Code*, the option that
  works from a container. The proxy keeps the sign-in for every agent of the project, renews it, and gives each new
  Codex agent an `auth.json` of stand-ins, so it starts signed in. Codex never holds a token that works without the proxy.
  Codex's sign-in is the OAuth service of its profile that covers `chatgpt.com`: the built-in `chatgpt`, or a service of
  yours that replaces it and covers that host. Another OAuth service of the profile, such as `claude` in a profile shared
  with Claude Code agents, is not Codex's: its stand-ins never reach a Codex agent, and spawn notes only Codex's own.
  A profile with OAuth services and none for `chatgpt.com` gives Codex no sign-in: `egzo project check` warns, unless the
  profile has an API key for `api.openai.com`.
- **An API key** goes to the built-in `openai` service; the agent's `auth.json` holds its stand-in, the one in `OPENAI_API_KEY`.
- **egzo's settings.** egzo writes them into `~/.codex/config.toml`, which it generates at every start ([settings](#settings)): Codex's
  own sandbox off (the container is the sandbox), the workspaces trusted, the `egzo` MCP server, the state hooks, egzo's instructions as
  `developer_instructions`, no update check, and `features.use_agent_identity = false` (an identity Codex registers and signs with
  would be a credential the agent holds). No `approval_policy`: Codex asks with its own default unless the template's
  [`settings:`](#settings) say `approval_policy: never`, as an unattended agent needs. Codex writes some state of its own into that
  file (a notice it showed, a model it migrated): the next start resets it.
- **Hooks.** Codex runs a hook only once a person has reviewed it, unless it is started with
  `--dangerously-bypass-hook-trust`. egzo starts it so, for the hooks it writes into `config.toml`.
- `model:` is written as `model` in `config.toml`; effort is Codex's `model_reasoning_effort`, which goes in `settings:`.

## pi

The image carries pi. It works with the providers pi supports, with the provider's key through the matched service; egzo passes `model:`
as `--model`, in pi's `provider/model` form.

```yaml
egress:
  default:
    allow: [platform.claude.com]
    services:
      anthropic: env/ANTHROPIC_API_KEY

agents:
  coder:
    harness: pi
    model: anthropic/claude-sonnet-5-5
```

- **Tools, status and the browser.** pi has built-in MCP. egzo writes `~/.pi/agent/mcp.json`: the `egzo` server with the agent's
  credentials on the model's own tool list (`exposure: "direct"`), and the `playwright` server when the image has the browser, behind pi's
  codemode. A user-level extension (`~/.pi/agent/extensions/egzo.js`) reports working and idle to control, answers project trust (the
  workspaces are the person's own, as for the other harnesses). A template's `env:` can set `PI_OFFLINE: "1"` to quiet its catalog
  refresh and version check on a restricted profile.
- **`settings.json` is generated at every start**, from the template's [`settings:`](#settings) alone (egzo writes none of its keys
  there), and `mcp.json` with it. What pi saves there from the TUI lasts until the next start: a default model or thinking level set
  from `/model` or the thinking selector, `/settings` (the theme and the rest), the notices dismissed, and the packages `pi install`
  adds. Install packages in the [image](images.md), or list them in `settings:` (`packages`), which pi installs at start when the
  agent's profile reaches their registry. pi records the version it last showed
  the changelog for in the same file, so a fresh file at each start means pi never shows its changelog. Project trust
  (`trust.json`) and sessions are in files of their own, which egzo leaves alone.
- **What pi does not do.**
  - **No approval prompts.** pi runs every tool call without asking, and egzo adds no prompt of its own: the container is the
    sandbox ([security](security.md)). An agent never shows as blocked on a tool call, and the hub's chat has nothing to approve.
  - **No background tasks reported.** A command pi leaves running in the background does not keep the agent working: when its turn
    ends the agent reports idle (#550).

## AHP mode

`egzo agent spawn <template> --ahp` (or **Rich UI** in the hub) serves the chat of the agent's main session over the Agent Host Protocol,
inside its container, on its loopback, with a token made anew at each start. `egzo agent ahp`, inside the container, carries it over stdin
and stdout; the project's link runs it for the hub ([AHP mode](reference/hub-link.md#ahp-mode)). OpenCode, Claude Code and pi have an AHP
mode, and keep their terminal in it; the hub sees the same protocol from all three. A harness without one (Codex, custom) refuses `--ahp`.

### OpenCode

`egzo agent spawn open --ahp` (or **Rich UI** in the hub) starts OpenCode with egzo's fork of the
[opencode-ahp](https://github.com/egzo-ai/opencode-ahp) plugin, which serves the agent's chat over the Agent Host Protocol inside
OpenCode's own server, on the container's loopback, with a token made anew at each start. It is in the `opencode.json` egzo generates,
which only the agent can read. The TUI stays, on the same sessions. The agent has one main session,
named when it first starts and kept in `~/.egzo/main-session`: egzo starts OpenCode's background server, makes the session in it, then
starts the TUI on it (`opencode -s`), so an agent spawned without a task has a chat to send its first prompt to, and the TUI shows what is
said there. A restart continues it. The task and egzo's lines (the announcements of messages) are not typed into the TUI in AHP mode:
egzo starts them as turns of the main session through the AHP server (`egzo agent ahp --prompt`), as soon as it is up, queued when a
turn is under way. The chat has them from their first event, and the TUI shows them, since it is on that session. In AHP
mode the plugin reports the agent's state from that session only. A template whose command already picks a session (`-s`,
`--continue`) keeps its own choice.
The stock image carries the plugin; an image without it has no AHP server, and `egzo agent ahp` says so.

### Claude Code

Claude Code has no AHP server: egzo's harness-agnostic AHP helper is one ([#233](https://github.com/egzo-ai/egzo/issues/233)). It is part
of the `egzo` binary (`egzo agent ahp-helper`), which `egzo agent run` starts next to the TUI and starts again if it stops. The TUI
stays, and is the agent. The helper reaches into it through egzo's Claude Code mod: a plugin egzo writes to
`~/.egzo/claude-mod` and the TUI loads (`claude --plugin-dir`), which runs inside Claude Code's own process and talks to the helper over
a Unix socket. The mod adds only `--plugin-dir` and its own state under `~/.egzo`; `~/.claude/settings.json` is the one egzo generates
from the template ([settings](#settings)), and plugins it enables still load.

- **The main session** is named when the agent first starts and kept in `~/.egzo/main-session`. The TUI is started on it
  (`claude --session-id`), and continues it after a restart (`claude --resume`). A template whose command already picks a session
  (`--continue`, `--resume`, `--session-id`) keeps its own choice; one that does not run the TUI (`-p`, a subcommand) has no mod.
  After `/clear` in the terminal the chat goes on with what the TUI does; a restart goes back to the main session.
- **The chat streams.** The mod tells the helper what happens as it happens: the answer and the thinking as the model writes them, a
  tool call's arguments as they stream, then the call and its result, the tokens, each turn with its end (answered, stopped, failed), and
  every prompt with where it came from: typed in the terminal, sent from the hub, egzo's own lines, steering typed during a turn, a
  background task's notification (shown by its summary). The helper keeps the chat's finished turns and title in
  `~/.egzo/ahp-state.json`: after a restart the chat has its history back.
- **Approvals and questions.** A tool call that waits for a permission (in a mode that asks), and every question Claude Code
  asks (`AskUserQuestion`, in any mode), wait in the chat and in the TUI at once: the mod answers Claude Code's PermissionRequest from
  the chat, the TUI's dialog stays open meanwhile, and the first answer wins. One answered in the terminal shows in the chat as answered.
- **Subagents.** A subagent's tool calls are in the turn, under the subagent's task (`Explore the parser › Shell`, and in the call's
  `_meta`), and their approvals wait in the chat too. Claude Code runs subagents in the background: work a subagent does after the turn
  that started it ended is shown in the next turn, or in one of its own (`Subagent at work: …`) while Claude Code is idle (the chat's own:
  after a restart, the chat has the session's turns back, not these).
- **Sending.** A prompt from the hub goes into the TUI's own prompt box, and Enter submits it, so Claude Code takes it as typed: the
  terminal shows it as the person's own, a steering message sent during a turn is Claude Code's own steering (it reaches the model at the
  turn's next step), and what a person had half typed in the box is put back. Enter waits while an approval or a question is open in the
  TUI. A queued message waits in the helper until the turn ends. **Stop** presses Esc, which stops the turn and the tools it runs.
  egzo's own lines (the task, the announcements of messages) are typed as they are without AHP mode, and are in the chat the same way.
- **Versions.** The mod uses Claude Code's mod API, which is newer than its settings hooks and not yet a stable contract. The specs drive
  all of the above with the real TUI and a scripted model on every pull request, with the version egzo's image pins, and every night with
  the newest release (`.github/workflows/claude-code-canary.yml`), so a release that breaks it is known before the pin moves.

### pi

pi has no AHP server: egzo's harness-agnostic AHP helper runs next to its TUI (`egzo agent ahp-helper serve`), and egzo's pi extension
(`~/.pi/agent/extensions/egzo-ahp.js`) inside the TUI reaches the helper over a Unix socket. The helper serves AHP and owns the chat; the
extension maps pi's session events to it and turns its commands into `pi.sendUserMessage` (a prompt, or steering during a turn) and
`ctx.abort()` (Stop). No terminal keys are forwarded.

- **The main session** is named when the agent first starts and kept in `~/.egzo/main-session` as `egzo-<id>`; pi starts on it
  (`pi --session-id`) and continues it after a restart. A template whose command already picks a session keeps its choice; a command that
  does not run pi's TUI is left alone.
- **Other sessions are not the chat's.** A session opened in the terminal (`/new`, `/resume`, a fork) works, but the extension reports
  nothing of it, and the hub's prompts wait for the main session: pi runs one session at a time, so a prompt sent while the terminal is
  on another fails after 90 seconds. Coming back to the main session (`/resume`, or a restart of the agent) brings the chat back.
- **The chat streams and is kept across restarts.** The extension reports prompts, thinking, answers, tool calls and results, usage and
  turn ends as they happen; the helper keeps the finished chat and title in `~/.egzo/ahp-state.json`. A restart restores it and goes on
  in the same session.
- **Sending and stopping.** Prompts from the hub and egzo's own lines enter through AHP. A prompt while pi is busy is steering
  (`deliverAs: "steer"`) or queued behind the turn; Stop calls pi's abort, which stops the turn and the tools it runs.
- **Tool calls** show in the chat as they run, with their input and result, including calls a tool makes itself (a codemode script's,
  shown under the codemode call); none waits for an approval, since pi asks for none.
- **Versions.** The extension uses pi's extension API, so the specs drive pi's chat with the real TUI and a scripted model on every pull
  request, with the version egzo's image pins, and every night with the newest release (`.github/workflows/pi-canary.yml`), so a release
  that breaks it is known before the pin moves.

## Trying two side by side

```yaml
agents:
  claude: { harness: claude-code, workspaces: [repo], settings: { permissions: { defaultMode: bypassPermissions }, skipDangerousModePermissionPrompt: true } }
  open:   { harness: opencode,    workspaces: [repo], settings: { permissions: [{ action: "*", resource: "*", effect: allow }] } }
```

```console
$ egzo agent spawn claude -m "Add pagination to the orders endpoint" 
$ egzo agent spawn open   -m "Add pagination to the orders endpoint"
$ egzo ps
```

Each gets its own worktree, so the two results can be compared as branches.

## Images

Each harness has an image, `ghcr.io/egzo-ai/egzo-harness-<name>:<egzo version>`. Build them from the repository with
`make images`, or point egzo at another registry with `EGZO_HARNESS_PREFIX`. If an image cannot be pulled, `egzo agent spawn`
stops and names the image and the `image:` override. See [Overriding base images](images.md), and [installing](install.md)
for building them.

## A harness needs MCP

egzo's agent-facing verbs (`list_messages`, `get_message`, `resolve`, `update`, `ask`, `message`, `status`, `expose`, `unexpose`,
`agents`, `access`) reach the agent as **MCP tools** served by the control
sidecar at `http://control:7777/mcp`. So a harness has to be able to talk MCP over streamable HTTP, with a
fixed header for the agent's credentials, to be integrated.

- **Claude Code**, **OpenCode**, **Codex** and **pi**, the integrated harnesses, all do, and the specs cover it
  (`harness/test_harness_integrations.py`: the `egzo` MCP server is in each one's configuration). pi has built-in MCP over stdio and
  streamable HTTP since 1.11; its servers are in `~/.pi/agent/mcp.json`.
- `custom` runs any image and has no MCP guarantee: the image author provides whatever the agent needs.
