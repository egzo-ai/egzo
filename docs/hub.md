# The hub

The hub is a web UI over the egzo projects that link to it. It shows what runs and what each agent is doing, lets people spawn, start,
stop, remove and open an agent's terminal (the agent's real TUI, in a terminal in the browser), and decides who may do what. It is optional and
separate from the CLI: a container of its own (`ghcr.io/egzo-ai/egzo-hub`). It holds no way into your machines. A project names its hub in
its own file and [dials out to it](managing-projects.md#linking-to-a-hub), so an agent spawned in the hub shows up in `egzo ps`, and one
spawned with the CLI shows up in the hub.

A project's **Agents** page (titled **Agent templates**) is by template: each template the project publishes, with its harness, model and egress profile, then the
agents made from it, or "none made from it yet". On a phone each agent is a card. **Template details** (the gear by its name, or the
template in an agent's details) opens the template's page (`/p/{project}/t/{template}`): what it gives each agent, as cards (harness,
model, image, runtime, and its [`settings:`](harnesses.md#settings): `default` when it has none, so the harness runs with its own defaults,
or how many keys it sets, each key and value in the tooltip; each workspace with its git repository, branch and whether its agents get git worktrees; the egress profile, every host it allows and the ports), its services as
the Services page shows them, the agents made from it, and **Spawn** of that template. The image is the template's own, the custom project
image `egzo project up` builds, or the harness's stock image (`ghcr.io/egzo-ai/egzo-harness-<harness>:<release>`). A user or password
written in a repository's address is never shown. A
template the project no longer publishes keeps a group, marked retired, while it has agents. Each agent says its
[resources](#resources): its memory and CPU. The runtime is the template's: its page says it (`default`, the engine's own, or
`microvm`, `gvisor`, `sysbox`, the project file's [`runtime:`](project-file.md#runtime) in its tooltip), and each agent's details.

What the hub does on a project (a spawn, a start, a stop, a removal) can take from a second to a minute, so it is a task: the hub
answers at once and runs it in the background, and the agent shows it while it runs (`spawning`, `stopping`, with the step it is
at), next to what the project says, for everyone who sees the project. One task at a time runs on an agent. A spawn needs a name,
and the dialog suggests one such as `coder-sunnycar2332`; the agent is in the list from then on, and its page shows the steps and
opens its terminal when it is ready (not for an unattended or Rich UI agent, and never on a phone, where its page opens instead). **Rich UI** is
checked by default for a template that offers it; on a phone it is the way in. A **task** is optional: it is typed as the agent's first prompt, as if you typed it. **Unattended**
needs one: the agent gets the task as a request from you, answers you there, and says on its status
line what it waits for ([who started an agent](messaging.md#who-started-an-agent)). A task that failed stays on its agent with why (a git branch left by an earlier agent of that
name, for instance) until whoever may operate the agent dismisses it, and the agent's **Activity** tab lists its tasks, who
asked and how they went. Whoever asked gets a toast when the agent is not on their screen, or when the task failed. Every task of the
project, with all else done on it, is in its **Audit log** (under **Advanced**, for admins and owners).

For a template with a git workspace, the spawn dialog ends with a **Git author** block. In view mode it shows your profile's name and
email as `Name <email>` and the co-author line `✓ Accept agent's Co-Authored-By` (muted `✗ Accept agent's Co-Authored-By` when
unchecked). **Edit** beside the heading opens edit mode in place: **Name:** and **Email:** fields and the checkbox
**Accept agent's Co-Authored-By** (checked by default). **Cancel** beside the heading returns to view mode and restores the defaults,
discarding edits. If the profile has only one of its name and email, or either is malformed, the block starts in edit mode with the
validation error and no **Cancel**. The link sets `user.name` and `user.email` through `GIT_CONFIG_*` in the agent's environment,
leaving the repository's own config alone. Checked, the agent's instructions allow a `Co-authored-by:` trailer; unchecked, they forbid
one. Either way they say to commit under the configured identity and not to change it. The identity is fixed at spawn (an agent spawned
by an agent inherits its parent's, including a spawn-time override) and an agent's details show it read-only. A spawn from the CLI
without a hub sets no identity; to change an agent's identity, spawn another. The link must have the `git-identity` feature
([Features](reference/hub-link.md#features)).

What is rarely needed is under **Advanced**, the last entry of the project's menu: the project's health, the **Spec** it last applied
and, for admins and owners, its **Audit log** of who did what on the project, allowed or refused (at `/p/{project}/audit`). The
project has no Activity page any more; its old address, `/p/{project}/activity`, opens the agents.

![Two agents' terminals side by side in the hub: one waiting on a question, one answering](../assets/hub-terminals.png)

It does not create or change projects: the project file and the `egzo` CLI stay the only way to do that (`egzo project up`,
secrets, recreate). This page is how to run it; [access](hub-access.md) is who may do what, and [the hub
API](hub-api.md) is what the web app talks to. The design and its reasons are in [DESIGN.md](../DESIGN.md), "The hub", and the [reference](README.md#reference).

## Quick start

[`hub/demo`](https://github.com/egzo-ai/egzo-examples/tree/main/hub/demo) in egzo-examples runs the hub on this machine in one `docker run`,
with a random admin password:

```sh
PW=$(openssl rand -hex 12); docker run -d --rm --name egzo-hub-demo -p 8080:8080 \
  -e EGZO_PUBLIC_URL=http://localhost:8080 \
  -e EGZO_ADMIN_PASSWORD="$PW" \
  -v egzo-hub-data:/data \
  ghcr.io/egzo-ai/egzo-hub:0.23.0 && echo "admin password: $PW"
```

Open http://localhost:8080 and sign in as `admin` with the password it printed ([the starter account](hub-access.md#the-starter-account)). `admin` is an
operator, who may connect projects and [invite people](hub-access.md#invites). The port is published on every address of this machine so a
project's link can reach it: anyone who reaches it can sign in, over plain `http://`. Stop it with `docker stop egzo-hub-demo`; the database stays
in the `egzo-hub-data` volume. Then link a project on this machine by adding the hub's address to its file:

```yaml
hub: http://localhost:8080
```

```console
$ egzo project up
...
link: not registered: run `egzo project register`
```

In the hub, open **Settings, Links** and click **Link a project**. Run `egzo project register` and paste the code it shows. See
[Linking a project](#linking-a-project). Over plain `http://` anyone on the way can pose as the hub and read the code, and `project check`
warns: use https for anything but a trial.

On rootless Podman, where Docker's `localhost` host-gateway alias does not apply, run the hub with
`-e EGZO_LINK_URL=http://host.containers.internal:8080` as well, and name that address in the project's `hub:`; `EGZO_PUBLIC_URL` stays
`http://localhost:8080`. The hub's other settings are in [Settings](#settings). For a team, see
[the example with Caddy and GitHub](#example-caddy-and-github).

## Example: Caddy and GitHub

The hub works behind any proxy that does [what has to be in front](#what-has-to-be-in-front), with any OpenID Connect provider.
[`hub/caddy-dex-github`](https://github.com/egzo-ai/egzo-examples/tree/main/hub/caddy-dex-github) in egzo-examples is one way to put it together, with tools egzo does not
ship: Caddy in front, its certificates from Let's Encrypt over Cloudflare's DNS challenge, and sign-in with GitHub through Dex, no
password. Its README has the whole setup: the DNS records, the Cloudflare token, the GitHub app, the first sign-in and updating.

## Linking a project

A project connects itself: nothing has to reach it, so a laptop or a box behind NAT works, and the hub lists only the projects whose owners
linked them. [Linking to a hub](managing-projects.md#linking-to-a-hub) is the project's side.

Each project is a **registration**: an id from the hub, the name the project gives, and the host it says it runs on. Two projects called
`web` on two machines are two projects, and addresses carry the id (`/p/p1a2b3c4d5e6/a/coder-1`).

A project registers with a **link code**. An operator makes one, and so does anybody with room in their
[project quota](hub-access.md#project-quotas): **Link a project** in Settings, Links shows it once, with the commands to run.
The project presents it with `egzo project register`, and is then approved, owned by whoever made the code, with no further step. From then on
its key is all it takes.

- A code registers one project, for 15 minutes, and can be cancelled until then. The hub keeps only its hash, and it is 128 random bits.
- **Whoever holds a live code gets in**, and nobody sees the project's name or host first. Hand a code over as you would a password. The audit
  log says who made it, and which project used it.
- A code made by someone who was disabled is worth nothing, and one that finds its maker's quota used up is refused until there is room.
- A link with neither a known key nor a good code hears it is not registered, and is closed. The hub stores nothing for it and keeps no
  connection: reaching the endpoint gets a stranger nothing.

**Settings, Links** lists every registration and its owners, and the codes still good, for operators; a person with a quota sees their own codes
there. An owner can [unlink](hub-access.md#roles) their project from its Members tab. **Revoke** takes a project off the hub: what runs over
its link ends and its link is refused from then on, while the project keeps running on its machine. **Forget** removes a project that was
revoked, so a new code can register it again, as a new project with no roles. Removing `hub:` and running `up`, or `egzo project down`, has the
hub forget a project that is linked too, with its roles, tasks and network history; the audit log stays. A project that was revoked cannot do
that for itself: only an operator can forget it.

**A project offline.** When its link goes away, the project shows as **offline since** that time, with what the hub last heard of it, until
the link dials again. Nothing can be done on it meanwhile. The terminals that ran over the link end, while the agents' sessions go on, and a
task that was running is **interrupted**: the hub cannot know how it ended, so look at the agent. After a restart of the hub, a project that
is offline shows only its name and host until it connects, since what it pushed is kept in memory.

**Which egzo a project runs.** The project list, each project's page (next to its host, and in Health) and Settings, Links show the egzo
release each project's link said it runs at its latest connection. One older than the hub's own release is marked **older**: upgrade egzo on
the project's machine and run `egzo project up` there. A development build (`dev`) is never marked. The project, in turn, shows which release
its hub runs: `egzo ps` and `egzo project check` say `linked to https://hub.example.org (egzo 0.5.0) as …`.

**A project of an incompatible egzo.** A hub and a link with no version of `core` in common, or of another protocol version, refuse each other at the
handshake ([Versions and features](reference/hub-link.md#versions-and-features)). The project is then marked **incompatible**, with a banner on its page that says which
side refused, why and which side to upgrade, until one of its connections is held again. The project's link says the same in `egzo ps` and
`egzo project check` (which fails), and dials again once a minute, so that an upgraded hub is found by itself; after upgrading the project,
`egzo project up` makes it dial at once. The mark is kept in the hub's memory: after a restart of the hub it comes back at the link's next dial.

**A feature that is off.** A hub and a link of different releases that do speak one protocol use the features both have, and only those
([Features](reference/hub-link.md#features)). A feature one side lacks is off, and nothing else is: the project's page shows a **Features
off** banner that names each one and which side to upgrade, Settings, Links shows **N off**, and what needs it says so instead of asking the
link: its button or field is disabled, and its tooltip says why (no Rich UI without `ahp-preview`, no git identity without `git-identity`, no files without `files`, no terminal
without `terminal`, no preview link without `previews`). A project can turn features off itself (`features: {off: [files]}` in its
file): those show as **turned off by this project**, which is its choice, and the banner leaves them out. The project's link says what the hub lacks in `egzo ps`: `…; off: files (the hub does
not have it: upgrade the hub)`.

## Reaching it

The UI is meant for a private network (a LAN, Tailscale, a tunnel), not the open internet. Projects must reach the hub too, which can be from
anywhere, but only the link endpoint has to be reachable for that: `EGZO_LINK_LISTEN` gives it a listener of its own, which serves registered
keys and links that present a code and no page of the hub, and `EGZO_LINK_URL` says the address projects name for it. Publish that port in
`compose.yaml`, on its own host name, and keep the UI where it is. A link proves its key for that exact address, so `hub:` in the project file
must say what the hub is told (a link that does not is logged as refused, saying which address it should name).

One address may have 8 handshakes going at once and 20 failed attempts a minute (a proof that does not verify, an unknown key, a bad code), then
it hears `429` until the minute is over. Projects that are registered and connected count for nothing, so many of them behind one NAT are fine.
Behind a reverse proxy, set `EGZO_TRUSTED_PROXIES` or every project counts as the proxy's address.

When a reverse proxy is in front, set `EGZO_PUBLIC_URL` and `EGZO_TRUSTED_PROXIES` so the redirects and cookies use the right address and
scheme. The link is a long WebSocket: Caddy passes it as it is, and nginx needs the upgrade, or the link reports `HTTP 426`:

```nginx
location /link/v1 {
    proxy_pass http://hub:8080;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 1h;
}
```

Over https the cookies are `Secure` and named `__Host-egzo_session` and `__Host-egzo_login`, which a browser takes from the hub's own host
only, so another host of the same site cannot plant one. Over plain http they are `egzo_session` and `egzo_login`.

## Signing in

`admin`, the starter account, signs in with a password. For a team, connect your OpenID Connect provider (Keycloak, Authentik,
Google, Entra ID...): people sign in there, with an invite, which is how anyone gets an account. See [access](hub-access.md).

## Install it as an app

The hub's web UI is a Progressive Web App: a browser can install it as a standalone desktop or mobile app, with its own icon
and window. It needs HTTPS, or `localhost` for development (see [Notifications](#notifications)).

- **Install.** In Chrome or Edge, use the install button in the address bar or the browser's menu; on iOS Safari, **Add to
  Home Screen**. The app starts at `/` with its own icon (`192`, `512` and maskable, built from the egzo mark) and the dark
  theme colour from the design tokens. The manifest, icons and service worker are public and served without a session: they are
  not secret.
- **Offline and updates.** A minimal service worker keeps only the hashed Vite assets of the app shell (under `/assets/`). It
  never caches `/api`, events, terminals, previews or anything behind a session: the hub is live data, and stale approvals would
  be dangerous. Offline, it shows a **Hub unreachable** page instead of stale data. When a new hub version is deployed, its new
  service worker takes over and drops the previous assets cache, so the next loaded page uses the new build.

## Notifications

The hub can send a Web Push notification when something enters a user's inbox, so a person does not have to keep a tab open.

- **Opt in per user and browser.** Enable notifications in your profile (your name in the top bar) → **Notifications**, on each browser or installed
  app where you want them. Notifications require **HTTPS**: service workers and Web Push only work in a secure context, though
  `localhost` counts as secure for development. On iPhone and iPad (**iOS 16.4 and later**), notifications reach only the hub
  added to the **Home Screen**, over HTTPS. Turning them off on your profile, or signing out on that browser, removes that
  browser's subscription.
- **Your devices.** Your profile lists every browser subscribed to your notifications, with a friendly name from its
  User-Agent (such as "Chrome on Android" or "Safari on iPhone", or "Unknown browser"), the subscribed date, its last delivery
  ("delivered …" or "failing since … (status)"), and **this browser** on the one you are using. **Send test** sends a test
  notification to one device; **Remove** deletes that device, and its browser unsubscribes locally the next time it opens the hub.
  Owners and operators see only the count for each person ("notifications: N devices" or "off") on the Users page and
  project Members; nobody else sees it.
- **When one is sent.** A notification fires when an agent sends a **question or request** addressed to you, and when a
  **pending job approval** waits for you (only on projects where you are an admin or owner, the `ApproveJob` permission). An
  update, a resolution, a message addressed to somebody else, or a job you cannot approve sends nothing.
- **Privacy.** The payload carries no secrets and no job details: only "something needs you" and a link to `/inbox` (plus the
  notification title and body text). Project names, agents, job templates, commands, files, secret references, job descriptions,
  bundles, output and message text are never in it. The app loads the details from the hub after you sign in.
- **Keys and subscriptions.** The hub generates a VAPID key pair on first use and keeps it in `hub.db`. Its VAPID contact subject
  is `EGZO_PUBLIC_URL` unless `EGZO_VAPID_SUBJECT` sets a `mailto:` or `https://` address; some push services (notably Apple's)
  reject a localhost subject, so set a mailto when the hub is reached at a non-public or HTTP address. If the effective subject is
  not a `mailto:` or `https://` address, the hub logs a clear error at startup and sends no pushes. Each browser's push endpoint
  and keys are stored in `hub.db` in `push_subscriptions`; a subscription is removed when you turn it off or sign out on that
  browser, when the user is removed, and when the push service reports the endpoint gone (`404` or `410`). A `401` or `403` is
  logged as a likely VAPID or configuration problem and does not delete the device. A disabled user receives no pushes.
  Subscriptions are per user and browser: another person signing in on the same browser sees notifications as off until they turn
  them on for their account, and a browser subscription made with another VAPID key (for example before `hub.db` was replaced) is
  replaced when you enable notifications again. Pushes carry the `Topic: egzo-inbox` header (so an offline device holds only the
  latest one) and `Urgency: normal`.
- **Endpoints.** The hub only sends pushes to `https` URLs and never follows redirects. Without a proxy it refuses private,
  loopback, link-local, multicast and unspecified addresses at dial time; behind an HTTP proxy it refuses private IP literals,
  localhost/.local names and names that resolve locally to a private address, while the proxy bounds where pushes can go and does
  its own name resolution (when local DNS is unavailable the request is left to the proxy).

## The terminal

Whoever may operate an agent can open its terminal with the **Terminal** button; there is no read-only view. It is the same button
everywhere: the terminal icon and **Terminal**, the default button style. Its label and accessible name stay `Terminal` when there is
one agent (its details panel and chat tab) and `Terminal {agent name}` in a list, even when that terminal is already open: clicking it
shows the terminal. One person holds a terminal at a time, and the agent page says who. Opening it while somebody else does offers
**Take over**, which ends their terminal ("taken over by ...") and gives it to you ("Take it back" does the same the other way).
Anyone who may open it may take it over. The terminal is sized to the pane that shows it.

On a computer, an agent's row in the project's list carries **Terminal** beside Stop/Start and Remove. A phone's agent card leaves it
out; there the terminal is reached from the agent's details panel or from its chat tab (its no-rich-chat page), by the same button. In
the details panel **Terminal** is always first, before **Stop**, whatever the agent's Rich UI.

You can have several terminals open at once, across projects. They are listed in the sidebar, stay connected while
you browse the pages, come back after a reload (the agent's session lives on its machine), and can be shown one at a time, side by
side, or four to a screen. Closing one detaches; the agent keeps running. Up to 12 can be open. On a phone the sidebar's
**Terminals** section is hidden while no terminal is open; on a desktop it stays, with `none` as its empty state.

Keys inside a terminal belong to the agent, with one exception: **Ctrl+]** is the leader, and the key after it is the hub's
(`1`-`9` go to a terminal, `s` changes the layout, `f` is full screen, `d` closes, `?` lists them all). The browser keeps a few
chords for itself (Ctrl+W, Ctrl+T, Ctrl+N): a page cannot take them, so they act on the browser tab and never reach the agent. On
pages, `:` or Ctrl+K opens the command menu; single-key shortcuts can be turned off in the shortcut reference.

## Rich UI

An agent spawned with **Rich UI** (a checkbox of the spawn form, checked by default for a template whose harness has an AHP mode: OpenCode,
Claude Code and pi; for any other the box is disabled, cleared, and says the Agent Host Protocol is unsupported for its harness) has a **Chat** tab,
its first section: the conversation of its main session, live, the agent's answers as it writes them. The choice is made at spawn and
kept for the agent's life; an agent [another agent spawned](messaging.md#agents-that-spawn-agents) has the Rich UI when its parent has
it and its harness offers it. An agent without it has the Chat tab too, which says the Rich UI is chosen at spawn and offers the **Terminal**
button as the fallback. It works at a phone's width. After a spawn the agent's page opens (its chat for a Rich UI agent), and no terminal
opens on its own on a phone.

- **What it shows.** The session's title; each prompt; the agent's answers, in Markdown (raw HTML is never rendered, images an answer
  names are links, not fetched); its reasoning, folded; its tool calls, one line each, which open on what the tool was called with (a
  shell command as the command), what it gave back and how it failed; and under each turn, how it ended, how long it took, the model and
  the tokens it used. A tool that waits for an approval has **Approve** and **Deny** buttons (pi asks for none). A question the agent asks (OpenCode's question tool, Claude Code's
  AskUserQuestion, or a consent a tool needs, such as using a web search provider) shows in its turn with its choices: one click answers a single choice,
  otherwise **Submit** sends the answers, and **Dismiss** declines it. It can still be answered in the terminal instead; the chat then
  says it was answered.
- **egzo's lines.** A message reaches the agent as egzo's line ("check egzo message m… and handle the request for me."). The chat shows
  the message instead, as a card: who sent it, its kind and its subject ([the record of messages](#the-record-of-messages)). A message
  the hub never had shows as what the line announces, in a person's words, with the message's id cut short.
- **Connection.** Under the prompt box, a green circle while the chat is connected; in any other state words say which.
- **Context.** Under the prompt box, beside the model and the connection status, a gauge shows the context of the agent's latest
  main-conversation model call: the input tokens it used against the model's context window (`12k / 200k`), amber from 70% and red
  from 90%, the exact counts and share in its tooltip. The window is the one the harness reports with the usage
  (`_meta.contextWindow`, as Claude Code does), or else the `maxContextWindow` of the model in the agent's catalog (OpenCode); when
  neither says it, only the tokens used are shown (`12k`). Only the main conversation's steps count, and the figure follows the latest
  call, so it drops after a compaction. The chat computes it from what it already receives, including the history it restores on load.
- **Sending.** Typing in the box sends a prompt into that session, as if it were typed in the agent's terminal. Enter writes a new line; on a
  desktop Ctrl+Enter (Cmd+Enter on a Mac) sends the prompt or steers the running turn, and on a phone the Send or Steer button does. While a
  turn runs, the box steers it (the agent reads it at its next step) or queues a message for after it (**Queue**, or Ctrl+Alt+Enter); both
  show above the box until the agent takes them. A steering message the agent took shows in the turn, where it took it. With OpenCode, a queued message cannot be taken back: OpenCode has no way to; with Claude Code, a queued message can, a steering message cannot. **Stop** cancels the turn that runs. A
  prompt the agent does not take is said, with its reason.
- **Reconnecting.** A dropped connection (a phone that slept, a network that changed) comes back on its own, and what happened meanwhile
  is replayed: no reload.
- **Who sees what.** Whoever may see what the project's agents did (a user or more) may watch the chat; whoever may operate the agent (its
  starter, an administrator) may also send prompts, stop turns, approve tools and answer questions. Several people can have it open at once: it is not a seat, unlike the
  terminal.
- **The terminal stays** for OpenCode, Claude Code and pi: the same session is open in both, and what is typed in one shows in the other. egzo's own lines (the
  messages announced to the agent) show in the chat as prompts, as above.
- **One session.** The chat is the agent's main session, which the terminal starts on too: it is there from the agent's start, so an
  agent spawned without a task takes its first prompt from the chat. A session opened later in the terminal (`/new`)
  works, but the hub does not show it, and the agent's activity follows the main session only (pi runs one session at a time: its activity
  is the session its terminal runs, and while that is another one the chat's prompts wait for the main one, and fail after 90 s). Answers stream, with OpenCode, Claude Code
  ([Claude Code in AHP mode](harnesses.md#claude-code-1)) and pi ([pi in AHP mode](harnesses.md#pi-1)).
- **What the hub reaches.** The chat and nothing else: through the link, the hub cannot read a file of the agent, open a terminal or touch
  another session ([AHP mode](reference/hub-link.md#ahp-mode)).

### Known issue: the CLI

The hub only knows the terminals it opened. `egzo agent attach` goes straight to the agent's session and the hub neither sees it nor can
end it. Attaching with the CLI to an agent that is open in the hub is risky: the session has one screen size, so each side's window
resize changes it for the other, and what both type reaches the program. Avoid it. Nothing in the hub prevents it.

## The record of messages

The hub keeps every message of a project, whoever sent it: a person, the operator, egzo or an agent, to whoever. Each project's link
pushes them with its events ([what the feed carries](reference/hub-link.md#messages)), and the hub keeps who sent each, to whom, its kind,
[subject](messaging.md#sending-a-task), text and choices, and how a request or question was resolved, for as long as it knows the
project: it is the record of who asked what.

- **An agent's Activity tab** lists what it sent (→) and received (←), newest first: when, with whom, the kind, the subject and, for a
  request or question, whether it is open or how it was resolved. A subject opens on the message's text. The tasks the hub ran on the
  agent are listed under it.
- **Its chat** ([Rich UI](#rich-ui)) shows a message egzo announced to it as a card: an envelope, who it is from, the kind, the subject and
  the short id. The text is in the agent's tool call that fetches it.
- **Who sees it:** whoever may see what the agent did (a user or more), as for its chat and its activity.

## The inbox

**Inbox** (in the common top bar, on every page and while a terminal is open, with the number waiting) is where a person answers what agents ask them, in every
project they see. It holds the open requests and questions agents sent them, newest first, with chips to filter by project (`/inbox?project=<id>`, and `&agent=<name>` for one agent's, as the
[Graph](#graph) links there); updates and results stay in the agent's Activity tab. The count comes with the session the app polls every 3 seconds, so the badge stays live.

Each one is a card: the project and the agent (links), the agent's activity and status line, when it asked, a `Re:` line naming the
person's own request when it is part of one, the subject, and the text as Markdown, folded when long. Its actions:

- **the choices** the agent offered, as buttons, its recommendation first and highlighted: a click answers with that text, outcome `done`;
- **Other answer…**: a text of the person's own;
- **Decline**: outcome `declined`, with an optional reason;
- **Dismiss**: it needs no answer any more, for example because the person answered in the chat. It resolves it with the reply
  `Dismissed`, which the agent understands;
- **Open chat**: the agent's page, on its chat (or its activity, for an agent without the Rich UI).

The **Archive** tab lists what was resolved, most recent first, with the answer and who gave it, wherever that happened: in the inbox, on
a chat platform, or by the agent [closing it](messaging.md#who-started-an-agent) itself. There is no read or unread state.

An agent that works for the person in the end (its principal: who spawned it, or for an agent's child the person its parent works for) that is **blocked** (its harness asked a question or a permission in its [Rich UI](#rich-ui) chat, such as
OpenCode's question tool or Claude Code's `AskUserQuestion`; a pi agent never is, since pi asks nothing) is a card too, for as long as it waits: the project and the agent, its status
line, since when it is blocked, the text *Needs you in its chat.*, and a single action, **Open chat**. The question stays in the chat, where
it is answered: the hub knows only the agent's activity, so the card has no answer buttons and no archive entry, and it leaves the inbox
once the agent is no longer blocked. It counts in the badge.

An answer is checked: the person must be enabled and may chat with the agent, and it is audited as
`agent.answer`, via `web`. API: `GET /api/v1/inbox` (`?archived=1` for the archive), and `POST /api/v1/inbox/{project}/{id}` with
`{text, outcome}` or `{choice}`.

### Not delivered

A message an agent sends a person who holds no role on the project, or is disabled, is kept from them: it stays out of their inbox, it
notifies nobody, and the agent gets a notice from egzo that names it, says `joe may not hear from this project`, and how to send it again.
A question or request is closed as `failed`; a result stays; an update gets no notice ([messages](../DESIGN.md#the-model)). The hub audits
it as `agent.undelivered`.

## Jobs

An agent can ask a person to run a **job**: a small bundle of files and one main command in a throwaway container, once
([jobs](project-file.md#jobs), [#362](https://github.com/egzo-ai/egzo/issues/362)). The hub is where its project's **admins and
owners** approve or deny that request; agents are never approvers.

- **The inbox.** A pending request appears as a card in the inbox of every admin and owner of the project, and counts in the
  badge. Its card shows the job template, the agent, the description, the main command and the files, secrets and services it names,
  and **Review job** opens the approval view. A user of the project does not see it, and neither does an operator who holds no
  role there. It waits until it is approved, denied or cancelled: there is no expiry.
- **The Jobs tab** of a project (for admins and owners, at `/p/{project}/jobs`) lists every job its agents asked to run: those
  waiting for approval, and the approved, denied, cancelled and killed ones with how each ran. The old address, `/approvals`, opens it.
- **The approval view and job page** (`/p/{project}/jobs/{job}`) show what
  the person decides on, and afterwards the job's audit record:
  - the agent's `description` of the request, covered by the request hash and recorded in the hub's audit log;
  - the bundle's files, readable one at a time, with syntax highlighting. The hub keeps the bundle for every request (including
    denied, cancelled and killed ones and those that failed to prepare), verified against the request hash before it is stored,
    and shows it after the run too;
  - the main command, with `command[0]` marked as the main file of the bundle;
  - the secret references and services the request names, each with the description the job template gives it;
  - the image as `repository@digest`, pinned when `egzo project up` ran, the runtime (or the engine's default), the timeout, the
    job's effective resource limits (CPU and memory when its template sets them, and processes, 4096 when the template sets
    none) and the egress profile with every host it reaches: its allow list, its SSH servers, and each service's hosts labelled
    by the service;
  - the requesting agent, its activity and status line, and its recent job requests;
  - after a run, its clipped output (the first 8 KB of each stream, in engine order), the `output_clipped` flag when a stream
    was cut, and the sha256 of all output. Only admins and owners see the output; it is never in a notification, inbox preview or
    a feed other roles read. egzo does not redact it, so a job that prints a secret puts it in the hub's database.
- **Approve and Deny.** Both are for the project's admins and owners. Each decision is bound to the request hash shown in the
  view and recorded with who made it, when, and that hash (and, for a denial, the optional `denied_reason`), in the job's record
  and the project's audit log. Approve calls the link's `approve_job`; Deny calls `deny_job` with the `denied_reason`, which goes
  back to the agent as a message. A link whose project does not have `jobs` on refuses both.
  The hub refuses to approve a request whose files it could not verify against the request hash, as when a newer egzo hashes
  something this hub does not know. Deny still works: upgrade the hub, and have the agent ask again.
- **Kill.** A running job has **Kill job**, which calls `kill_job` with the job id, the request hash it was approved with and the
  acting person; the link kills the container and the agent is told who stopped it. It is for admins and owners too. The
  approval (**who** and **when**) stays separate from the end: a job killed by a person or by its timeout records the killer
  (`user:<id>` or `timeout`) and the time it was stopped in their own fields.
- **On the Graph** an agent waiting on a job approval carries the envelope, marked for a job: its tooltip says how many job
  approvals wait for you, and clicking it opens your inbox on that agent's messages and requests. A person who is not an admin
  or owner of the project sees no job envelope.

API: `GET /api/v1/p/{id}/jobs`, `GET /api/v1/p/{id}/jobs/{job}`, and `POST` to `/approve`, `/deny` (with `{request}` and for a
denial `{denied_reason}`) and `/kill` (with `{request}`). See [the hub API](hub-api.md).

## Graph

The project's **Graph** page draws it as an org chart built from its messages: people on top, then each agent under whoever asks it the
most (egzo's notices are left out). Only requests and questions count, a recent one more (half as much every 6 hours). An agent nobody asked anything yet sits under who
spawned it (for an agent's child, its parent agent, else the person it works for), else under the project's owner. An agent moves to another
parent only when that one asks it 1.5 times more, and the chart never makes a loop. The line to its parent is thicker with more messages both
ways; every other pair that exchanged messages is a faint dashed arc (**Other messages** hides them). Hovering a card, or tapping a person,
keeps only its lines; clicking an agent opens it, and clicking a line opens the agent's Activity. A dot runs along a line when a new
message went through it (the page reads the counts every 3 seconds). **Network calls** puts each agent's top 3 hosts on its card: the
connections in the hub's latest 1000 events of the project, and the refusals not fixed since, in red. **List** shows the same as tables.

An agent that waits on your answer (it sent you requests or questions not resolved yet, or it works for you and is blocked in its chat)
shows an envelope on its card: clicking it opens your [inbox](#the-inbox) filtered to that agent's messages, or the agent's chat when it
waits on you there. Hovering or focusing an agent's card shows its full status line, its activity,
and its template and harness. People's cards show neither. The list has the agents' status lines and the same envelope.

It shows counts, never what was said, to whoever may see the agents' activity (a user or more); the hosts follow the rule of
[Network](#network). With the messages feature off, the chart is the spawn tree. Shared workspaces (notes, git branches) are a channel
neither the messages nor the proxy see.

## Network

When an agent cannot reach something, the **Network** tab of its page (and the **Traffic** tab of the project's **Network** page, for every agent, also in the
sidebar) says what the proxy refused, why, and how to fix it. An agent that was refused a host in the last hour shows **N denied** in the agents list.
The project counts them too, over the agents you may see the network of: on its **Network** entry in the sidebar, and on its tile and
row in the project list, which open its Network page. These marks count the hosts of the last hour that were not reached since; the
**Denied** panel lists every group not fixed since, of any age.

- **Denied** groups what the proxy refused or failed at by agent, host and reason, with how many times and when it was last
  seen. Wrong proxy credentials are grouped by the name they claimed, shown with `?`; **How to fix** says where the latest one
  came from. **How to fix** says what the reason means and what to change: for a host that is not in the profile, the YAML to add to
  that profile in `egzo.yaml`, then `egzo project up`. The hub never changes the project file. When several hosts under one
  domain were refused, it says which wildcard covers them. A group is marked **fixed** once the same agent gets through to the
  host, and opens again at the next refusal.
- **Connections** are the latest the hub heard, one row per connection: the host, how it was handled (tunnel, inject, inspect,
  intercept), its requests, the decision and the traffic. A green pill names each service whose credential went with its
  requests (a key: an OAuth token swapped in; arrows: a stand-in swapped), and a dashed one counts the requests that went without it,
  outside the service's `paths`. The steps show the same for each request, with why. A row opens on its steps, with the address it came from and what the
  client says it is (`curl/8.11.1`, Chrome's user agent, an ssh client's version). The agent is shown only when the proxy
  credentials proved it; a connection with wrong ones shows the name it claimed, marked with `?`. Filters keep the refused ones,
  a host or an agent.

A user sees the network of the agents they may operate; admins see every agent's, and the refusals the proxy could not
tie to an agent (wrong credentials). An agent whose name comes back is another instance and starts with an empty history.

The denials are kept in the hub's database for 30 days after they were last seen, at most 500 per project. The connections are
the hub's latest 1000 events of the project, in memory; further back, `egzo proxy log` reads the proxy's own log, as far as the
engine keeps it. The schema of the audit trail is in [sandboxing agents](sandboxing.md#see-what-happened).

## Services

The **Services** tab of the project's **Network** page lists the services of the project's egress profiles: what its agents reach with a
credential the proxy holds ([sandboxing agents](sandboxing.md)). The hub never sees a credential: the project tells it each service's
name and kind, the vault secret's name, and the state of each sign-in; the hub adds how the requests each credential went with were
answered. Per service:

- its hosts, and the paths its credential is limited to;
- its credential: a **sign-in**, a **vault secret** swapped for the agent's stand-in, by its name with its vault in a pill
  (`github/token` 🔒 `main` for `main/github/token`; the variable the agent sees in the tooltip), or none (an allow entry);
- its state:
  - a sign-in is **signed in** (the proxy renews it, and says until when the token is good), **not signed in** (new agents will ask to sign
    in, and the first one to do so signs in for every agent of the project), or **sign-in ended**, with why;
  - any credential is **rejected recently** when the latest 401 or 403 a request with it got back is newer than its latest success:
    "rejected", not "bad", since a 403 can be a permission the credential lacks. Otherwise a secret **works** (an answer under 400 since),
    is **used** (answers that were neither), or is **unused** (no request carried it since the hub keeps count);
- when a sign-in's token expires (the proxy renews it), when a request last carried the credential, the egress profiles that have it, and
  the templates whose profile has it.

The hub sends the states and these facts; the page says them in words.

`egzo project up` refuses a secret that is missing or empty, so a service never runs with an empty one.

A template's page shows the same table, for the services of its profile, without the profiles, with the other templates that share each, and with
the one its harness uses for the model marked **model**: the sign-in Claude Code or Codex signs in to, or the service that holds its key
(the project decides which, with the rule spawn uses). When that sign-in is not live, the template's header on the Agents page, and its page, say **new agents
will ask to sign in**.

How each credential went is kept in the hub's database, from the proxy's audit trail as the link pushes it (see [Network](#network)): a
request the proxy swapped a sign-in's token in (`injected`), or a stand-in for a secret (`substituted`), with the status it got. The
sign-ins' states are read from the project's proxy each time the page asks (every 15 seconds while it shows). Who sees the project's
network sees its services.

## Resources

Each agent's **Owner** is who spawned it: a person (a person icon and their username) or another agent (its box, coloured by its
status, and its name, linking to its page), never confused with each other whatever their names. An agent is always its box; the bot icon
is a template's. A removed agent's box is grey, hollow and crossed out, its name dimmed, and its page still opens on
what it did, with `Removed 4 min ago.` above it and when it was removed in its details: an agent is its id, so one spawned later under the same name is another agent and starts with an empty history. An agent spawned from the CLI has no
owner on the hub: `-`. Every page that names who did something shows it the same way.

The agents tables of the **Agents** page have a **Memory** and a **CPU** column for what a running agent uses, each a gauge of its limit
with the value on it, amber from 70% and red from 90%:

- **Memory** as `docker stats` counts it, without the page cache the kernel can take back: `312MiB`.
- **CPU** as a share of the CPUs the agent may use, 100% being all of them: `20%` for 0.4 of 2 CPUs (the gauge stops at 100%).

Their tooltips give each against its limit (the template's `resources.memory` and `resources.cpus`) with the share of it:
`312MiB / 4GiB`, `0.4 / 2 CPUs`, or `no limit`. An agent that does not run shows its limits: `limit 4GiB`, `limit 2 CPUs`, `no limit`.
Each agent's details say the same in full, and its runtime, by what isolates it: `docker` (runc or crun), `gvisor` (runsc), `sysbox`,
`microvm` (Kata) or `podman`, and a runtime egzo does not know by its own name, the engine's own (`docker/runc`, `docker/kata`) in its
tooltip. On Podman it is the default, the only one egzo lets an agent have there: `podman/crun`. Podman sends no earlier reading with a single one, which the CPUs used between two readings need, so on Podman
  the CPU usage is not shown, only its limit.

Only a running agent has usage; the others show their limits. The project's link reads them from the engine when the page asks,
in one request for all the project's agents, and the page asks again every minute while it is visible, not while it is hidden, and a
couple of seconds after an agent starts or stops. **Under
Kata** the usage is the container's inside the guest, not the virtual machine's footprint on the host; the memory limit is also the VM's
RAM. A project whose link is older than the hub has no such columns (the feature `resources`,
[Features](reference/hub-link.md#features)). Whoever sees the project's agents sees them.

## Files

The **Files** section of a project lists its [workspaces](workspaces.md). A directory workspace opens; a git workspace lists the worktree
of each of its agents, running, stopped or removed ([`agent rm` keeps it](workspaces.md#git-workspaces)), and a worktree opens. A git
workspace shows the remote and branch it clones from, as text. The base clone has no files checked out and does not open. In [clone mode](workspaces.md#clone-mode) a git
workspace lists the clone of each of its agents, running or stopped, instead: it does not open, because a clone belongs to its agent,
lives in its home, and is not readable by egzo. A folder opens
a folder at a time. A file opens in a viewer as plain text, with a download; that is all: no upload, no editing, no git.

- **Read only.** Nothing the hub sends can change a file: the project's link serves each workspace from a helper container that mounts
  its volume read only, with no network and no capability, and the server in it answers `GET` only. The helper goes once it has been
  idle for five minutes, and before its volume is deleted.
- **Nothing leaves the workspace.** A symbolic link is listed, never followed; pipes, sockets and devices are not listed. A folder of
  more than 10,000 entries is cut, and says so.
- **A file is a download, never a page.** What an agent wrote does not run on the hub's address: every file comes as
  `application/octet-stream`, `Content-Disposition: attachment`, under a policy that allows nothing.
- **The viewer shows text as text.** The hub reads the first 256 KB of the file and decides from its bytes, never its name, whether it is
  text: UTF-8 with no binary control character, and not a format such as PNG, zip or PDF. A `.md` that is an image is not shown, and says
  what it is. Text is shown as it is, never rendered: Markdown is its source, HTML its tags. A line past 10,000 characters is cut, and
  the characters that change the direction of text (which can make code read otherwise than it is) are marked where they stand.
- **Who.** A user, an admin or an owner of the project reads every workspace; a viewer and an operator with no role do not. Each
  view and each download is in the project's audit log, with who and what.

## How the hub keeps up

The hub does not poll. Each project's link pushes what changed, on one outbound connection, and the pages read what the hub already holds:

- **The project.** The link follows its engine's events and pushes the whole project when a container of it is made, started, stopped or
  removed, within a fraction of a second, and when its templates change, within a minute.
- **The status feed.** The control sidecar of every project writes the agents' status to its log, as JSON lines on standard output (a line
  when something changes, and one every 30 seconds). The link follows that log and pushes each line, and what the sidebar, Home and the
  project pages show an agent doing (working, idle, blocked, waiting on a question, its status line, the
  [background tasks](harnesses.md#background-tasks) of an idle one) is the newest one.
- **The audit trail.** The proxy of every project writes its audit trail to its log the same way, and the link pushes it for the **Network**
  tab. A link that connects again sends it from the time of the last event the hub handled.
- **A link retries** with a delay that grows from one second to a minute, and so do its feeds.
- **What a link says is data.** The hub keeps names egzo could make and bounded sizes, and holds back a link that pushes too fast. A project
  speaks for itself only.
- **A page that polls costs the project nothing.** What goes to the link is the timeline, log and spec tabs, only while they are open, and
  what people ask for.

This needs a log the link can stream back from its engine, which is the engine's default driver (egzo chooses none): `json-file`, `local` or
`journald` on Docker, `k8s-file` or `journald` on Podman. Run `egzo system check` on the machine. If the status cannot be read the
project page says why, and its agents show as **running**: the hub never says "starting" for a state it does not know. An old
control sidecar (made by an egzo before the status log) writes no status; run `egzo project up` again. See
[Troubleshooting](troubleshooting.md#container-logs).

## Settings

All settings are environment variables. The compose file passes the common ones from `.env`; add any other to its
`environment:`.

| Variable | Default | |
|---|---|---|
| `EGZO_PUBLIC_URL` | required, unless `EGZO_LINK_URL` is set | the address people use, and the one projects name unless `EGZO_LINK_URL` says another. Unset, the address people use is derived from the request |
| `EGZO_LINK_URL` | `EGZO_PUBLIC_URL` | the address projects name in `hub:`, exactly: a link's proof is for it |
| `EGZO_LINK_LISTEN` | none | a listener for the link endpoint alone, like `:8443`; the link endpoint then leaves the UI's port |
| `EGZO_ADMIN_PASSWORD` | none | the starter account's password, saved at every start; required until one is saved, unless `EGZO_LOCAL_LOGIN` is `false` |
| `EGZO_LOCAL_LOGIN` | `true` | the starter account's password sign-in; `false` needs single sign-on |
| `EGZO_OIDC_ISSUER` | none | single sign-on: the provider's issuer, exactly |
| `EGZO_OIDC_CLIENT_ID`, `EGZO_OIDC_CLIENT_SECRET` | | the client registered at the provider; the secret is optional (a public client uses PKCE) |
| `EGZO_OIDC_SCOPES` | `openid profile email` | replaces the scopes (some providers want `offline_access`, some refuse scopes they do not know) |
| `EGZO_OIDC_NAME` | `SSO` | what the sign-in button says |
| `EGZO_HUB_LISTEN` | `:8080` | the port of the UI, and of the link endpoint unless it has its own |
| `EGZO_HUB_DATA` | `/data` | the SQLite database (a volume) |
| `EGZO_TRUSTED_PROXIES` | none | addresses or CIDRs of the reverse proxy whose `X-Forwarded-Host` and `X-Forwarded-Proto` are believed |
| `EGZO_VAPID_SUBJECT` | `EGZO_PUBLIC_URL` | the Web Push VAPID contact claim: a `mailto:` or `https://` address (set it when the hub's public URL is not HTTPS; Apple rejects localhost subjects) |
| `EGZO_PREVIEW_DOMAIN` | none | turns [previews](#previews) on: the domain they live under, with a port if people reach them on one. It needs `EGZO_PUBLIC_URL` |
| `EGZO_PREVIEW_LISTEN` | `:8081` | the port of the previews |

The hub does not terminate TLS. Behind a proxy set `EGZO_TRUSTED_PROXIES`, so the login redirect and the cookies use the right
address and scheme.

The database records its schema version. Before 1.0 there are no migrations: a hub that finds a database made by an older version
refuses to start and says to remove `hub.db` (users and roles are then set up again, and every project registers again). One made by
a newer version, as after a rollback, it refuses too and leaves unchanged: upgrade the hub. This
release moves the schema to version 14 (every reference to an agent is its instance id, and the hub keeps the agents it has seen, removed
ones too), so an existing `hub.db` from an earlier release must be removed. Removing `hub.db` also drops the stored VAPID keys and push subscriptions: people sign in again and opt notifications in
again on each browser.

## Previews

An agent that starts a demo [opens a port it declares](messaging.md#ports-an-agent-opens) for the hub, and with `EGZO_PREVIEW_DOMAIN` set it gets an address to give
out, `https://k7f3q9x2m4ad3v8w-p1a2b3c4d5e6.egzo-preview.example.net/`. Only an `http` port can be opened for a hub. The person opens it in their browser, and the hub carries it over the project's link
to the agent's own loopback. Nothing is published, and the sandbox does not change. The agent's page and the project's page list the previews, with **Open**
and **Copy link**. A port the agent opened for the [local machine](managing-projects.md#opening-an-agents-dev-server) is listed too, as an address to copy and never a link: it works only
on that machine or its network, and it has no sign-in. Everyone who can see the project sees the address.

- **A preview is never public.** Every request needs a person signed in to the hub who holds a role on the project, any role. There is no anonymous preview
  and no setting for one. A person from outside gets the viewer role and an account from an [invite](hub-access.md). An operator with no role grants themselves one.
- **What opens is plain HTTP**: HTTP/1.1, WebSockets and event streams. The app sees `Host: localhost:<port>`, because dev servers refuse names they do not
  know, and `X-Forwarded-Host` and `X-Forwarded-Proto` say the real ones. An app that compares `Origin` with `Host` (a CSRF check, in Rails or Django) has
  to trust those headers.
- **`/_egzo/` is the hub's** on every preview host, and the hub's cookie for the preview never reaches the app. The app's own cookies and `Authorization` do.
- **Limits**: 32 connections per preview and 1024 in all. A request over them waits ten seconds, then the page says so. A server has a minute to start answering.
- Redeploying the hub drops open previews, as it drops terminals. A reload brings them back.

### What has to be in front

The hub does not terminate TLS, so something in front has to, on both the hub's address and the previews. It needs:

- **a wildcard certificate** for the domain: one host per project's preview means one certificate for all of them. The ACME DNS-01 challenge issues one with no
  public server, so a hub on a LAN or a tailnet can have it, and only the domain lands in the Certificate Transparency logs. A team with its own CA uses it
  instead, and every viewer's browser trusts its root;
- **a wildcard DNS record** to it, and the name forwarded to `EGZO_PREVIEW_LISTEN`, keeping `Host` or setting `X-Forwarded-Host`;
- **WebSockets passed through**, for hot reload. Caddy does it as it is; nginx needs the `Upgrade` and `Connection` lines above;
- **`EGZO_TRUSTED_PROXIES`** set to it.

Do not publish the hub's own ports past it.

**Use a domain of its own** (`egzo-preview.example.net`, not `preview.example.com` next to a hub at `hub.example.com`). Every preview is code an agent wrote,
running in somebody's browser. Over https the hub's cookies are out of reach of a sibling host, and a sibling domain works. Over plain http they are not, so the
hub refuses to start with one.

## Development

The hub is its own Go module (`hub/`); it imports core's protocol package, `internal/hublink`, and core never imports it. It does not link the
Docker client: `make hub-lint` fails if it does.

```sh
make hub-test           # go vet and go test -race
make hub-lint           # staticcheck and govulncheck
make hub-web            # the web app (Svelte, Vite) into internal/web/dist, which the binary embeds (node, or docker)
make hub-web-test       # its type check and unit tests
make hub-build          # bin/egzo-hub
make hub-e2e            # the browser tests (Playwright, in docker), against the hub with fake projects linked to it
make hub-stack          # the whole stack for real: image, Dex and Caddy (test fixtures, e2e/), a project that links itself, a real terminal and a real preview
make hub-image
```

Tests: ordinary Go unit tests (the seam is faked in `internal/links/fake`, and the link endpoint meets core's real link, the login provider in `internal/oidctest`; the
API is tested through HTTP in `internal/web`), Vitest for the web app's logic (`web/src/lib/*.test.ts`), Playwright tests of the app
in `e2e/`, and the integration and stack runs above. Core's specs-first rule does not apply here.

### The web app

`web/` is a Svelte 5 + TypeScript single-page app built by Vite. The hub serves it for every address that is not the API, so the
app's own routes (`/p/p1a2b3c4d5e6/a/coder-1`) survive a reload. The design it implements is in `hub/web/design/` (tokens,
components and the clickable prototype). The API it talks to is described in [the hub API](hub-api.md).

```sh
cd hub/web && npm ci && npm run dev     # the app on :5173, proxying /api and the login to a hub on :8080 (EGZO_HUB=...)
```

There is no node on some machines; `make hub-web` and `make hub-web-test` run in docker when `npm` is missing.
