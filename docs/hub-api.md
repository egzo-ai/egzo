# The hub API

The web app is a client of this API and nothing else: everything under `/api/v1`, JSON in and out. The shapes are in
`hub/internal/web/api.go` and, as the front end sees them, `hub/web/src/lib/types.ts`. Times are RFC 3339.

**Authentication.** Two ways in, both ending in the same session cookie (12 hours; `__Host-egzo_session` over https,
`egzo_session` over plain http):

- **The starter account's password**: `POST /auth/login` `{username, password}` (outside `/api/v1`) answers `{ok}` and sets the
  cookie. Every failure is 401 `bad_login` "Wrong username or password." After three failures in a row an account waits, longer
  after each further one (429 `too_many`, with `Retry-After`). 404 while local login is off.
- **Single sign-on**: `/login/start?next=`, then `/auth/callback`, which sets the cookie and redirects to `next`; a failed sign-in
  redirects to `/login?error=...`.

`GET /signin` needs no session and says which ways exist: `{local, sso, redirect}` (`sso` is the button's name, "" without single
sign-on; `redirect` is the callback address to register at the provider). Every other API call without a valid session answers
401. A call that changes anything must send `Content-Type: application/json` and the `Origin` of the hub's own address (a browser
does); anything else is refused (415, 403).

**Errors** are `{"code": "...", "message": "..."}` with a real status: `unauthorized` (401), `forbidden` (403), `not_found` (404; also
for a project the person has no role on, so its existence is not leaked; and for a project that is not approved), `bad_request`, `invalid` (422), `expired` (410),
`conflict`, `busy` and `offline` (409), and `link_error` (502).

| Call | Answer |
|---|---|
| `GET /session` | `{user, identities: [identity], hasPassword, sso, issuer, hub, canLink, connectedProjects}`, `hub` being the address projects name in `hub:`, `canLink` whether they may make a link code now, and `connectedProjects` what their quota is measured against. A `user` is `{id, username, name, email, emailVerified, picture, isOperator, disabled, projectQuota}`: the username is the hub's; name, email and picture (https only, fetched by the browser) come from the provider, for display. An `identity` is `{id, issuer, email, name, current, lastLoginAt}`; `current` is false for an account of a former provider |
| `POST /logout` | `{ok}`; the session's terminals close. An optional `{endpoint}` removes that browser's push subscription at sign-out |
| `GET /me/push` | `{publicKey, subscriptions}`: the hub's VAPID application server key for `PushManager.subscribe`, and how many browsers the user subscribed |
| `POST /me/push/status` `{endpoint}` | `{ownership}`: `me` if that browser endpoint belongs to the signed-in user, `other` if it belongs to another user on this browser, `none` if unknown to the hub. The endpoint is in the body so the capability URL stays out of access logs |
| `GET /me/push/devices` | `{devices: [{id, name, subscribedAt, lastSuccessAt, lastFailureAt, lastFailureStatus, thisBrowser}]}`: the signed-in user's subscribed devices, oldest first. `name` is a friendly name from the stored User-Agent; `lastFailureStatus` is the last HTTP status (0 for a transport error) |
| `POST /me/push/devices` `{endpoint}` | `{devices}`: the same list with `thisBrowser` true on the endpoint given. The endpoint is in the body so the capability URL stays out of access logs |
| `DELETE /me/push/devices/{id}` | `{ok}`: removes one of the signed-in user's devices by id. 404 for an unknown id or another user's |
| `POST /me/push/devices/{id}/test` | `{ok}`: sends a test notification to one of the signed-in user's devices; 404 for another user's or unknown, 429 `too_many` within 10 s of the previous test or when the hub is busy, 502 `push_failed` when the push service did not accept it. The delivery is recorded on the device |
| `POST /me/push` `{endpoint, keys: {p256dh, auth}}` | `{ok}`: opts this browser in for Web Push notifications. 400 for an unusable endpoint or keys, or past 20 subscriptions per user |
| `DELETE /me/push` `{endpoint}` | `{ok}`: turns notifications off for that browser (every browser when `endpoint` is empty) |
| `POST /me/link` | `{url}`: send the browser there to sign in at the provider; the callback links that account to the signed-in user and returns to `/settings/account?linked=1` (or `?error=` with a code, which the app turns into words: an address never says anything it shows). Refused when the account belongs to somebody else, or when the user already has one at that provider |
| `DELETE /me/identities/{id}` | `{ok}`; the sessions made with it end. 409 `conflict` when it is the last way to sign in |
| `GET /projects` | `{projects: [{id, name, host, role, ownerless, offlineSince, release, refused, feed, up, agents: [{id, name, template, running, activity, status, waiting}], denied}]}` from what the links pushed (the agents' status from the control sidecars' logs); it feeds the home page and the sidebar and calls no engine. A viewer's projects are not in it. `role` is `overseer` for an operator with no role on the project; `ownerless`, told to operators, says nobody who can sign in owns it. `release` is the egzo the project's link said it runs at its latest connection; `refused`, present while it lasts, is why its latest connection was refused at the handshake: `{reason, by, protocol, at}`, `by` being `hub` or `link` and `protocol` the link's. `denied` is how many hosts the proxy refused the project's agents in the last hour that they have not reached since, over the agents whose network the user sees (every agent for an administrator, the ones they may operate otherwise): the sum of the agents' `denied` on `GET /p/{id}` |
| `GET /p/{id}` | the project, from what its link pushed: `{id, name, host, role, ownerless, offlineSince, release, refused, feed, up, templates, specHash, services, agents: [{id, name, template, state, running, activity, status, waiting, stale, creator, createdAt, canOperate, gitIdentity, holder, denied, task}], denied, canSpawn, canManage, canUnlink, canMembers, canAudit, ignored}`. `task` is what the hub does on the agent (a task, below), or the failure of what it did that nobody dismissed; absent when neither. An agent with a `task` and an empty `state` is one the engine does not have: a spawn that runs or failed, or a removal that is ending; a spawn that has not made its agent yet has an empty `id`. `gitIdentity`, when the spawn gave one and the template has a git workspace or can spawn one that has, is `{name, email, coAuthor}`: the commit identity fixed at spawn, read-only. `holder` is the actor who holds its terminal, null when nobody. `ignored` (for whoever may audit) lists the containers that carry the project's label with labels egzo never writes, and why: they are not shown as part of it. `denied` is how many hosts the proxy refused the agent in the last hour and that it has not reached since (0 for an agent the user may not operate), and the project's `denied` their sum. `specHash` is the hash of the spec snapshot the latest `egzo project up` stored: it changes with any change to the project (a template's harness or model, a profile's allow list), and the Agents page then reads what the templates give an agent again |
| `GET .../events?agent=&limit=` | `{events: [{time, type, agent, actor, text}]}`, newest first |
| `POST .../spawn` `{template, name, task, unattended, richUI, gitName, gitEmail, gitCoAuthor}` | `202 {task}`, at once: the hub runs the spawn as a task, in the background (it goes on if the request goes away), and the agent is in the project from then on. `name` is required (400 without); 409 `conflict` when an agent has it, `busy` when a task runs on that name. `gitName`, `gitEmail` and `gitCoAuthor` are the commit identity fixed at spawn for a template with a git workspace, or that can spawn one that has (both or neither, validated: 400 `bad_request` for a malformed name or email); a link without `git-identity` answers 409 `feature_off`. Spawns and removals of a project run one at a time, in order |
| `GET .../tasks?agent={id}` | the project's activity, or one agent's: `{tasks: [task]}`, the latest 100, newest first. A task is `{id, verb, agent, template, creator, state, step, error, startedAt, endedAt, canDismiss}`: `verb` is `spawn`, `start`, `stop` or `rm`; `state` is `running`, `done`, `failed`, or `interrupted` (it ran when the hub stopped); `agent` is an actor (below): a spawn that has not made its agent yet has its name and no `id`; `step` is what it does now, or did last (`create container ...`); `creator` is who asked. The hub keeps tasks for 30 days, and a failure nobody dismissed until it is |
| `GET .../tasks/{id}` | `{task}`: whoever asked for it follows it until it ends |
| `DELETE .../tasks/{id}` | takes an ended task off its agent (a failure, once read); the activity keeps it. For who may operate its agent (`403` otherwise), `409` while it runs, `404` once it is off. Recorded in the audit log as `task.dismiss`. A new task on the agent takes the failure off by itself |
| `GET .../spec` | `{text}`: the spec snapshot the latest `egzo project up` applied |
| `GET .../members` (owner, operator) | `{members: [{user, role, pushDevices}], candidates: [user], roles, me}`; `pushDevices` is how many browsers get that member's notifications (staff only); `candidates`, the users with no role on it, are for an operator and empty for anybody else |
| `POST .../members` `{user, role}` | `{ok}`; `role` is `viewer`, `user`, `admin`, `owner` or `none`. An owner may for who holds a role already, but not to lower or remove themselves: a person with none comes by an invite, or an owner who is an operator adds them. An operator may set their own role, and make somebody the owner of a project with none. 409 `conflict` when it would leave the project without a valid owner |
| `GET .../invites` (owner, operator) | `{invites: [invite]}`: those of the project that are still good |
| `POST .../invites` `{role}` (owner) | `{id, url, expiresAt}`: this is the only time `url` is seen |
| `POST .../unlink` `{}` (owner) | `{ok}`: the hub forgets the project and its link hears it is not registered. The project keeps running on its machine |
| `GET .../audit` (admin) | `{entries: [{at, actor, action, agent, detail, allowed, client}]}`; `agent` is an actor, null when the entry is about no agent; `client` is the address the request came from, as far as the hub can tell |
| `GET .../network?agent={id}` | what the project's proxy recorded, or one agent's (404 for an id the project never had): `{feed, denials: [{agent, claimedAgent, client, userAgent, creator, protocol, host, server, code, event, decision, profile, text, count, first, last, fixed}], events: [{time, conn, protocol, event, decision, mode, agent, profile, claimedAgent, client, userAgent, host, server, method, path, status, command, reason: {code, text}, bytesUp, bytesDown, durationMs}], ignored: {count, last}}`. `ignored`, for an admin and only when there are any, counts the lines of the proxy's log that are not events the proxy writes (a name or a text out of its rules), and says why the last one was not: they are not shown or counted. `denials` are the groups, the most recently seen first, `fixed` null while open; `events` are the hub's latest, newest first. A user gets the agents they may operate; an admin every agent, and the refusals with no proved `agent`. A denial's and an event's `agent` is the actor its credentials proved (null when none did) and `claimedAgent` the one they named. The codes are those of [the proxy's audit trail](sandboxing.md#reason-codes) |
| `GET .../services` | the project's services and whether their credentials work ([the hub](hub.md#services)): `{services: [{name, hosts, paths, kind, secret, placeholder, profiles, templates, signIn: {state, ended, expires}, use: {lastUsed, lastOk, lastRejected, rejectedStatus}, state}], templates: [{name, profile, services, model, signIn}], signInError}`. `kind` is `oauth`, `placeholder` or `none`; `secret` is the vault secret's reference, never its value. `state` is `live`, `signed-out`, `ended` or `unknown` for a sign-in, `ok`, `used` or `unused` for a secret, `rejected` for either when the last 401 or 403 is newer than the last success, `none` for no credential. The hub sends states and facts, never sentences: the page words them. `use` is absent for a service no request carried. A template's `model` is the service its harness uses for the model, and `signIn` is `signed-out` or `ended` when that is a sign-in that is not live. `signInError` says why the project's proxy could not tell the sign-ins' states (their `signIn` is then absent). Whoever may inspect the project; `offline` (409) when the project is not connected |
| `GET .../a/{agent}` | `{project, agent}` (the project without its other agents). `{agent}` is the agent's id, in this route and those below; a removed agent still answers, with `state` `removed` and `removedAt`, so its page keeps its history; the logs and terminal of a removed agent are 404 |
| `POST .../a/{agent}/{start,stop,rm}` | `202 {task}`, at once, like a spawn: the agent shows the task while it runs. 409 `busy` while another task runs on the agent, saying which and who asked |
| `GET .../a/{agent}/logs` | `{text}` |
| `GET .../a/{agent}/terminal[?takeover=1]` | the terminal websocket (below) |
| `GET .../jobs` (admin, owner) | `{jobs: [job]}`, newest request first: the project's job requests (#367, #463). A `job` is `{id, agent, agentName, template, image, digest, reference, request, egress, timeout, runtime, resources, command, files, secrets, services, state, reason, deniedReason, description, actor, actorName, decidedAt, killedBy, killedByName, killedAt, exit, outputHash, created, updated, activity, status, canDecide, canKill}`: names, the command, the request hash, `description` (the agent's description of what the job does and why), `deniedReason` (the approver's or egzo's reason when denied), the non-denial end `reason` (a kill/timeout or why a done job did not run), the job's effective `resources` (`{cpus, memory, pids}`: CPU and memory when its template sets them, and `pids` always present with 4096 when the template sets none) and the decision. `actor`/`decidedAt` are the approval, denial or cancellation; `killedBy` (`timeout` or `user:<id>`), `killedByName` and `killedAt` are the end of a killed run. `state` is `pending`, `approving`, `approved`, `running`, `done`, `denied`, `cancelled` or `killed`; `canDecide` (pending) and `canKill` (running) are true for admins and owners. A user gets 403 |
| `GET .../jobs/{job}` (admin, owner) | `{job}`: the job with what its approval view and audit page show: `bundle` (path -> contents, kept for every request once verified against its hash), `secretDescriptions`, `serviceDescriptions`, `allowedHosts` (every host the egress profile reaches: its allow list, SSH servers and services' hosts, deduped) and `serviceHosts` (service -> the hosts it grants) from the project's spec snapshot (`specError` says why when it could not be read), the clipped run output (`stdout`, `stderr`, `output`, `outputClipped`: only admins and owners see it, and a job can print a secret into it), and `recentJobs` (the requesting agent's latest requests) |
| `POST .../jobs/{job}/approve` `{request}` (admin, owner) | `{ok}`: approves the pending request, bound to the request hash the person saw; calls the link's `approve_job`. 409 `conflict` for another hash, a job not pending or one whose files the hub could not verify; 409 `feature_off` when the link does not offer `jobs` |
| `POST .../jobs/{job}/deny` `{request, denied_reason}` (admin, owner) | `{ok}`: denies the pending request, bound to the hash, with an optional `denied_reason` that reaches the agent; calls `deny_job`. The same refusals as approve, except that unverified files can be denied |
| `POST .../jobs/{job}/kill` `{request}` (admin, owner) | `{ok}`: stops a running job, bound to the hash it was approved with; calls `kill_job`. 409 `conflict` when it is not running or the hash differs |
| `GET /links` (operator) | `{links: [link]}`: every registration, the newest first. A link is `{id, name, host, release, templates, state, owner, owners, message, createdAt, offlineSince, refused}`; `state` is `approved` or `revoked`, `owner` is who connected it, `owners` the owners who can sign in now, and `offlineSince` is null while it is connected |
| `POST /links/{id}/revoke` `{message}` (operator) | `{ok}`: the project leaves the hub, what runs over its link ends, its link is refused and shows `message` |
| `DELETE /links/{id}` (operator) | `{ok}`: forgets a project that was revoked. 409 `conflict` for one that is not |
| `POST /links/codes` | `{id, code, expiresAt, hub}`: a link code, for `egzo project register`. This is the only time `code` is seen. `hub` is the address projects name in `hub:`. 409 `over_quota` for a person with no room in their quota; an operator is not held to one |
| `GET /links/codes` | `{codes: [{id, createdBy, createdAt, expiresAt}]}`: the codes still good, the newest first, without their values: everyone's for an operator, one's own otherwise |
| `DELETE /links/codes/{id}` | `{ok}`: cancels a code, one's own or, for an operator, anyone's. 404 for one that was used, cancelled or has expired |
| `GET /invites` (operator) | `{invites: [invite]}`: every invite still good, the newest first. An invite is `{id, createdBy, createdAt, expiresAt, project, projectName, role, operator, projectQuota}`, without its code: `project` and `role` for one to a project, the flags otherwise |
| `POST /invites` `{operator, projectQuota}` (operator) | `{id, url, expiresAt}`: an invite to an account with those flags. This is the only time `url` is seen. The code is after the `#` of `url`, so that no server's log holds it |
| `DELETE /invites/{id}` | `{ok}`: an operator's right on any, an owner's on those of their project |
| `POST /invites/peek` `{code}` | no session: `{invite, local, sso}`, what the code grants and the ways to take it. 404 `bad_invite` for any code that cannot be spent |
| `POST /invites/sso` `{code}` | no session: `{url}`, where to send the browser to sign in at the provider with the code |
| `POST /invites/register` `{code, username, password}` | no session: `{ok}`, a local account, signed in. 400 for a name or a password that cannot be used, 409 for a name that is taken, 404 with local login off |
| `POST /invites/accept` `{code}` | `{invite}`: spends the code on whoever is signed in |
| `GET /audit?before=&limit=` (operator) | `{entries: [{id, at, actor, action, project, projectName, agent, detail, allowed, client}]}` (`agent` an actor, as above): the audit log of the whole hub, newest first: entries that have no project, and those of projects that are gone, whose `projectName` is empty. `limit` is at most 500, 100 by default; `before` is the `id` to go on from |
| `GET /users` (operator) | `{users: [user + {createdAt, lastLoginAt, hasPassword, identities, projects, roles, pushDevices}], me}`, disabled users included; `projects` is what they connected, which their quota is measured against; `roles` are the `{project, name, host, role}` they hold on the connected projects, by name; `pushDevices` is how many browsers get their notifications |
| `GET /users/{id}` | `{user, self, full, projects: [{id, name, host, role}], activity, account}`: a person's profile, as the signed-in user may see it ([profiles](hub-access.md#profiles)). `user.email` is empty where they may not see it; `role` is absent where they do not see who holds what; `activity` (hub audit entries, newest first, at most 50) is null where they read no audit log the person is in; `account` `{createdAt, lastLoginAt, hasPassword, identities, projects, pushDevices, operators}` is there for the person and the operators only (`operators`, how many the hub has, for an operator). 404 `not_found` for a person the user shares no project with, as for no person |
| `PUT /users/{id}` `{isOperator}`, `{disabled}` or `{projectQuota}` (operator) | `{ok}`, one at a time. 409 `conflict` when it would remove the last operator, disable an operator, or make a disabled user an operator; setting the value a person already has changes nothing. Disabling ends the person's sessions and closes their terminals |
| `DELETE /users/{id}/identities/{identity}` (operator) | `{ok}`: frees an account at a provider from a **disabled** user, so it can be linked to another (409 otherwise) |

`.../` is `/p/{id}`. What needs the project's link answers 409 `offline` while the project is offline; the pages keep working from what the
hub last heard, and `offlineSince` says since when.

**`featuresOff`.** A connected project, and its row in `GET /links`, say what is off between the hub and its link
([Features](reference/hub-link.md#features)): `[{feature, side, reason}]`, where `side` is the one that lacks it (`hub` or `link`) and
`reason` says which to upgrade. It is `[]` when nothing is. `features` is the list in use, for the app to disable what needs one that is
not. What needs a feature that is off answers 409 `feature_off`, with the reason, and
asks the link nothing.

**Agents and actors.** An agent is known by its `id`, the id of its instance: every route, query and reference takes it. Its name is for
people to read: another agent may have it once the agent is removed, and starts with an empty history. Who did something (`creator`, an
audit entry's `actor` and `agent`, a task's `agent`) is an actor: `{kind, id, name, removed}`, `kind` being `user`, `agent`, `cli`, `hub`
or `unknown` (a user the hub no longer has). An agent's `removed` says the project no longer has it: its page still opens. An agent the
hub never saw has its address as its `name`, no `id` and `removed` set. Addresses (`user:<id>`, `agent:<id>`, `operator`, `egzo`) are ids
too: an inbox item, a job and a message carry the agent's id with its name beside it (`agentName`, `fromAgent`/`toAgent` the agent's id).

**`activity` and `feed`.** An agent's `activity` is `starting`, `idle`, `working`, `blocked`, `stopped` (its container is not running), or
`unknown` (it runs, and the hub cannot read what it is doing). A project's `feed` is `{state, message}` and says how far `activity`,
`status` and `waiting` can be trusted: `live` (status lines are arriving), `connecting` (nothing yet), `stale` (it went quiet for
longer than three heartbeats) `unavailable` (the sidecar is not running, or writes no status), or `offline` (the link is not connected), with the reason in
`message`. Unless the feed is `live`, every running agent is `unknown`.

**`backgroundTasks`.** An `idle` agent whose harness reports what it left running ([background tasks](harnesses.md#background-tasks)) has
`backgroundTasks: [{type, text}]`: `type` is the harness's word (`shell`, `subagent`), `text` the task's description or its command. Absent
when there are none, or when the project's egzo is from before it.

**`previews`.** An agent has `previews: [{port, name, protocol, where, address}]`, the ports it has open. With `where` set to `hub`, `address` is a preview to
open. With `where` set to `local`, it is a port on the project's machine, which the app shows as text to copy and never as a link.

## The terminal websocket

Binary frames are the terminal's bytes in both directions. Text frames are JSON control messages. Up: `{"type":"resize","cols":N,"rows":N}`
(the first one sizes the session; the hub waits two seconds for it). Down: `{"type":"busy","holder":"..."}` (somebody else holds it,
the socket closes), `{"type":"taken","holder":"..."}` (somebody took it over, the socket closes), `{"type":"error","message":"..."}` (the terminal failed, or the person lost the right to it: the socket closes). The socket also closes when the session that opened it ends. It takes the `Origin` of the hub's own pages: anything else is refused with a 403 before the terminal is touched.
The Origin must be the hub's own.

## Everything else

`GET /healthz` is `ok`. Any other `GET` returns the app's `index.html`; any other path under `/api/v1/` is a 404 in JSON.

The PWA files under the app's front end — `/manifest.webmanifest`, `/sw.js`, `/icons/*` and `/favicon.svg` — are served without a
session and never cached for good. The service worker caches only `/assets/*` and never `/api/*` or events ([the hub](hub.md#install-it-as-an-app)).
