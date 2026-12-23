# Sandboxing agents: egress policy

Agents have no route to the internet. Their only way out is the egzo **proxy**, and the proxy applies the **egress
profile** the agent's template names. Anything not allowed is denied. This page is how to write profiles; [the security model](security.md) says what the sandbox does not cover.

What the proxy does for an agent, in order: it checks the proxy credential the agent was given at spawn (an agent
cannot use another's profile), allows only port 443, checks the host against the profile, refuses private and
internal addresses, and then either tunnels the connection or, for hosts with a credential, terminates TLS with the
project's own CA, adds the credential and forwards. A tunnel is checked too: the TLS server name must be the approved
host (an allowed name cannot front for another one), and a client that sends Encrypted Client Hello, which would hide the
name, is not tunneled but terminated like a credential host (this is what a browser does, see [browsing](browser.md)).
Every decision is logged.

Nothing reaches an agent from outside either, except the ports its template [declares](project-file.md#ports), and only once the agent opens one
for the [hub](hub.md) or, in a project with [`local_ports`](project-file.md#local-ports), for the machine. The agent's network stays internal.

## A profile

```yaml
egress:
  default:                                  # what an agent gets if it names no profile
    allow: [platform.claude.com, "*.pypi.org", files.pythonhosted.org]
    services:
      anthropic: env/ANTHROPIC_API_KEY      # built-in service + its secret
      github: env/GITHUB_TOKEN
```

- `allow`: host names or `*.domain` globs the agent may reach with **no** credential.
- `services`: hosts that get a credential applied. A built-in service (`anthropic`, `github`, `anthropic-oauth`, `opencode`,
  `openai`) needs only the secret: `vault/SECRET` (for a secret named `company/project/token` in a `pass` vault `main`:
  `main/company/project/token`). That string is short for `{ credential: main/company/project/token }`.
- The agent's reach is `allow` plus the hosts of its services. Without a `default` profile, an agent that names none
  can reach nothing.

[Troubleshooting](troubleshooting.md) covers a request that is denied. `egzo project up` warns if an agent's profile cannot reach its harness's provider host.

## Built-in services

Each built-in secret service gives the agent its stand-in in the variable its client reads, and swaps it in the header that client
sends it in ([how](security.md#how-secret-injection-works)).

| service | hosts | the agent's stand-in |
|---|---|---|
| `anthropic` | `api.anthropic.com` | `ANTHROPIC_API_KEY`, swapped in `x-api-key` |
| `anthropic-oauth` | `api.anthropic.com` | `CLAUDE_CODE_OAUTH_TOKEN`, swapped in `Authorization` (a Claude subscription token from `claude setup-token`) |
| `claude` | `api.anthropic.com`, `mcp-proxy.anthropic.com` (claude.ai connectors) | a Claude subscription signed in from Claude Code: the stand-in bearer token becomes the real one (an [OAuth service](#oauth-services)) |
| `opencode` | `opencode.ai` | `OPENCODE_API_KEY`, swapped in `Authorization` under OpenCode's paths (the API key of an OpenCode Go or Console workspace: a service account's) |
| `chatgpt` | `chatgpt.com`, under `/backend-api/` | a ChatGPT sign-in: the stand-in bearer token becomes the real one (an [OAuth service](#oauth-services)) |
| `github` | `github.com`, `api.github.com` | `GH_TOKEN`, swapped in `Authorization`: `gh` sends `token <stand-in>`, and `git_credential_helper` gives git a credential helper that answers `x-access-token` and the stand-in, so git over HTTPS sends it as the password of a Basic credential |
| `openai` | `api.openai.com` | `OPENAI_API_KEY`, swapped in `Authorization` |

Binding a token to the wrong one of the two Anthropic token services is refused at `egzo project up`, and so is a profile with
two of `anthropic`, `anthropic-oauth` and `claude`: [Claude Code](harnesses.md#claude-code) compares the three. With
`anthropic` or `anthropic-oauth`, Claude Code also needs `platform.claude.com` in `allow`; it needs no credential.

## Your own services

An object with `hosts` defines a service: its hosts, the variable its stand-in is given in, where the proxy swaps it, and the
`credential`. An object without `hosts` binds a credential to a built-in or inherited service and names nothing else. An object
with `extends` is a built-in service under a name of yours (see [Several sign-ins](#several-sign-ins-to-one-built-in-service)).

```yaml
egress:
  default:
    services:
      deploy-api:
        hosts: [api.deploy.example.com]
        placeholder: DEPLOY_TOKEN     # the agent gets DEPLOY_TOKEN=egzo-ph-<its own stand-in>
        headers: [Authorization]      # and sends `Authorization: Bearer $DEPLOY_TOKEN`
        credential: env/DEPLOY_TOKEN
```

A credential has a `method`. `secret` reads a secret from a vault at `egzo project up`: `credential: env/DEPLOY_TOKEN`
is short for `credential: { method: secret, secret: env/DEPLOY_TOKEN }`. `oauth` is the tokens of a sign-in, which the
proxy captures and renews (see [OAuth services](#oauth-services)).

The proxy swaps the stand-in for the secret only in the headers and fields the service names (see
[placeholders](#secrets-the-agent-has-to-type-placeholders)). In a header the stand-in can be anywhere (`Bearer <stand-in>`,
`token <stand-in>`, the raw key), or it can be the password of an `Authorization: Basic` header. That header is
`base64(user:password)`: the proxy decodes it, swaps a password that is the stand-in, and encodes it again, keeping the user.
A request without the stand-in goes as it was sent, with no credential. A service without a `placeholder` is a plain
allowlist entry and cannot have a secret.

For a git host, `git_credential_helper: { username: <user> }` makes egzo configure git's credential helper for the service's
hosts, answering that user and the stand-in, which git sends as `Authorization: Basic`. The built-in `github` is that,
written out in the [project file](project-file.md#egress-profiles):

```yaml
      gitlab:
        hosts: [gitlab.example.com]
        credential: env/GITLAB_TOKEN
        placeholder: GITLAB_TOKEN
        headers: [Authorization]
        git_credential_helper: { username: oauth2 }
```

When the API lives under a path of a host that also serves a website or a console, say so with `paths`. The stand-in is then
swapped only in the requests under one of them:

```yaml
      deploy-api:
        hosts: [deploy.example.com]               # also the vendor's website
        paths: [/api/v1/]                         # the API: the token goes nowhere else
        placeholder: DEPLOY_TOKEN
        headers: [Authorization]
        credential: env/DEPLOY_TOKEN
```

- A prefix matches whole segments: `/api` covers `/api` and `/api/x`, not `/apix`; `/api/` covers `/api/x`. Other paths
  of the host stay reachable, and the stand-in goes there as it was sent.
- A prefix is a plain absolute path: no `.` or `..` segment, `%`, `?`, `#` or `\`.
- Under a prefix, the proxy refuses (400, audit code `path`) a path the server could read as one outside it, which no API
  call needs: a segment of dots (`.`, `..`, decoded, also before a `;` or with trailing spaces), a backslash, an escape of a
  character that needs none (`%2E`, `%61`), an escape escaped (`%252e`), an escaped control character or byte outside
  ASCII. `%2F` and `%20` pass: APIs use them in names (`group%2Fproject`, a file name with a space).
- The audit says of every request whether the stand-in was swapped (`substituted`), and why not (`outside-paths`), below.
- Two services with a secret on one host must agree on it: the same secret, variable, `headers`, `fields` and `paths`. List
  every prefix in one service.
- A path rule is not an authorization rule: an endpoint under the prefix can still do more than the agent needs. Give the
  credential the least privilege it can work with. There is no rule by method.

The built-in `opencode` service swaps only on the paths OpenCode sends its key to ([harnesses.md](harnesses.md#opencode)).
`github` swaps on every path of its hosts: `github.com` is also GitHub's website, and git over HTTPS sends
its requests under `/<owner>/<repo>.git/`, so a prefix there would be a list of repositories: see [below](#a-secret-goes-to-every-path-of-its-hosts-unless-the-service-has-paths).

Service `hosts` take the patterns `allow` takes (`host`, `*.domain`, `*`), **but only for a service without a secret**: a
secret binds to exact hosts, because a wildcard would hand it to every subdomain, including ones somebody else controls.
A `placeholder` with a wildcard host is an error at `egzo project check --resolved` and `egzo project up`. A wildcard service is an allowlist
entry too: it lets the agent reach every host it covers. `*.example.com` covers the names below `example.com`, not
`example.com` itself. A service has no setting that weakens TLS: unknown keys are errors.

`inspect: true` logs the method, path and status of every request to the service's hosts (never the query string or a
body); `egzo proxy log` shows them. It is off by default because it makes the proxy terminate TLS for the host, which
a client that pins its certificate cannot accept. A host with a `placeholder` is already logged this way.

```yaml
      docs-site: { hosts: [docs.example.com], inspect: true }
      every-page: { hosts: ["*"], inspect: true }     # a wildcard is fine without a secret: audit everything
```

An exact service with a secret still swaps where a wildcard service also covers the host; the wildcard only adds the
`inspect` audit.

## OAuth services

Some credentials are not a secret you keep but a sign-in whose tokens rotate: a ChatGPT Plus or Pro account for Codex, or
a Claude subscription for Claude Code. An OAuth service has no vault secret. The proxy captures the tokens when a client signs in through it, keeps them,
and gives the client stand-ins:

```yaml
egress:
  codex:
    services:
      chatgpt: { credential: { method: oauth } }      # built in: chatgpt.com, under /backend-api/ only
  claude:
    services:
      claude: { credential: { method: oauth } }       # built in: api.anthropic.com
```

- **Sign in from an agent**, where the client asks: `egzo agent spawn` says when a service the new agent uses has no
  sign-in, and `egzo project check` when any has none. Use a sign-in that ends in the terminal: Codex's device code, or
  Claude Code's `/login`, which shows a code to paste back. A browser sign-in that calls back to a port inside the container cannot work: your browser cannot reach it.
- **Agents after the first** start signed in with the stand-ins of the project's sign-in, which they get when they are
  spawned: Codex an `auth.json`, Claude Code a refresh token that `claude auth login` signs in with before its TUI starts.
- **Which sign-in** an agent uses is the OAuth service of its profile that covers its client's host: `chatgpt.com` for
  Codex, `api.anthropic.com` for Claude Code. A profile can have both, for the Codex and Claude Code agents that share it:
  each gets only the stand-ins of its own. A service of your own that replaces a built-in one must cover that host. An
  agent whose profile has OAuth services but none for its client's host gets no sign-in, and `egzo project check` warns
  (unless the profile has an API key service for it).
- **Stand-ins.** The client's code exchange goes to the provider; the proxy keeps the real access, refresh and id tokens
  and answers the client with stand-ins. A JWT stand-in carries the real claims (clients read them) with a signature that
  is no signature. A stand-in works only through the proxy: on the service's hosts and `paths` the proxy swaps it for the
  real access token, websocket upgrades included; anywhere else it stays a stand-in. Any other token is left alone.
- **Refreshes.** The client's refresh with a stand-in is answered by the proxy; a stand-in never reaches the provider.
  The proxy renews the real tokens itself, five minutes before they expire and at least every eight days, saving the
  rotated refresh token first. One proxy per project means one renewer, so agents never log each other out.
- **One sign-in per service per project**, shared by every agent, and so are its stand-ins: unlike a secret service's,
  they are not the agent's own, and one agent's work on another's requests. A sign-in's stand-in is still needed, so code
  that holds only the proxy's address gets no token. On a hub with several users that is one account for the project. Two projects signed in to one account log each other out.
- **At rest** the tokens are sealed with the [project secret key](project-file.md#the-secret-key) in the proxy's private
  volume. A restarted proxy opens them at the next `egzo project up`. With another key (after `egzo project rotate-ca`)
  they cannot be opened, and the project signs in again; `egzo project down` ends them too.
- **No agent can replace or end it.** While the sign-in is live, an agent refreshes only with its stand-ins: another
  sign-in, or a refresh token that did not come from the proxy, is refused with `invalid_grant` before it reaches the
  provider, and audited as denied (code `sign-in`). A client's logout (a revoke with a stand-in) only makes that client
  forget its stand-ins: the project stays signed in.
- **When it ends** (`egzo proxy logout chatgpt`, or a revoked token), the proxy revokes the real token when the service
  has a `revoke_url`, and a stand-in then gets a 401 that says to sign in again. A refresh the provider refuses ends the
  sign-in the same way; `egzo project check` fails until someone signs in again, from any agent.
- **The first sign-in is anyone's.** While a service has no sign-in (a new project, or right after a logout or a sign-in that
  ended), the first agent that signs in through the proxy sets it, with whatever account it chooses, and every agent of the project then
  uses that account. An untrusted agent could take that place with an account of its own, and read what the other agents send the
  provider. Sign in from an agent you trust before you spawn untrusted ones, and again after a logout before they run. This is a known
  limit for 1.0.

A service of your own takes the same credential, with its token URL. The token URL's host is reached through the service:
the proxy answers the token and revoke URLs, and passes the rest of that host without any token.

```yaml
      my-idp:
        hosts: [api.example.com]
        paths: [/v1/]
        credential:
          method: oauth
          token_url: https://auth.example.com/oauth/token
          revoke_url: https://auth.example.com/oauth/revoke     # optional
```

The proxy reads what goes to the token and revoke URLs, so a compressed request body there is refused (`415`, with
`Accept-Encoding: identity`); the provider's answers are decoded whatever the client asked for.

Clients that pin certificates, or whose tokens are bound to a key the client holds (DPoP, mTLS), cannot be served this
way.

## Secrets the agent has to type: placeholders

Every secret service has a `placeholder`: the variable the agent's stand-in is in. A client that reads its key from that
variable sends it by itself. Some secrets the agent has to put somewhere itself, such as the password of a login form in a
browser. Say where the secret goes with `fields`, `headers` or both:

```yaml
vaults:
  main:
    backend: pass

egress:
  default:
    services:
      example-login:
        hosts: [app.example.com]
        credential: main/sites/example/password
        placeholder: EXAMPLE_PASSWORD
        fields: [password]          # the name of the password field of the login form
```

Agents with this profile get `EXAMPLE_PASSWORD=egzo-ph-<stand-in>` in their environment, each its own. They use it as the password
(`curl -d "user=me&password=$EXAMPLE_PASSWORD" https://app.example.com/login`, or typed into the form's password box),
and the proxy replaces it with the real password on its way to `app.example.com`, **only where the service says**:

- `fields` are names of fields of a form body (`application/x-www-form-urlencoded`) or members of a JSON body (at any
  depth; a string value). A browser login form is a form body, with the `name` of its password input as the field. The
  name is matched exactly, and the field's whole value must be the placeholder (`password=$EXAMPLE_PASSWORD`, not
  `password=x$EXAMPLE_PASSWORD`). A form body with a byte a browser would have encoded (`{`, `"`, `;`, a space) gets
  nothing swapped: a server may read it as JSON or split it on `;`, and find the secret in another field. Other bodies
  (multipart, plain text) have no fields.
- `headers` are header names (matched without case), such as `X-Api-Key`, for an API that takes the secret in a header:
  the stand-in anywhere in the value, or as the password of `Authorization: Basic` (above).
- Anywhere else (another field, the URL path or query, another header, a cookie) the placeholder is sent as it was
  typed, and the audit says so (reason `outside-fields`). A site echoes many fields back to whoever reads the page (the
  user name box, a search, a comment you save): a placeholder swapped there would hand the secret to the agent.
- A placeholder service needs `fields` or `headers`: there is no default, and `egzo project check` says so. Only a
  placeholder service has them.

The value is encoded the way the place needs (form, JSON, raw or Basic in a header). Sent to any other host, or by
another agent, the stand-in stays a meaningless string. It lasts as long as the instance, even if you rotate the secret,
and changes with the project's secret key.

The proxy has to read a request body to find the stand-in in a field, so a request to the host of a service with `fields`
whose body is compressed or larger than 1 MiB is refused with a message saying so (`413` or `415`, the `415` with
`Accept-Encoding: identity`, as RFC 9110 has it), always, not sometimes. A service with only `headers` does not read
bodies: use one for a host that takes uploads.

Some clients cannot be served this way: see [Limits of secret injection](#limits-of-secret-injection).

## Several profiles

```yaml
egress:
  default:
    allow: [platform.claude.com]
    services:
      anthropic: env/ANTHROPIC_API_KEY
  operator:
    extends: default                # one parent; allow lists combine
    services:
      github: env/GITHUB_TOKEN      # a string binds a secret to a built-in service
      deploy-api: { hosts: [api.deploy.example.com], credential: env/DEPLOY_TOKEN,
                    placeholder: DEPLOY_TOKEN, headers: [X-Api-Key] }

agents:
  coder:    { harness: claude-code, egress: default }
  releaser: { harness: claude-code, egress: operator }
```

`extends:` merges as everywhere in the file ([merge rules](project-file.md#merge-rules)): `allow` combines, an inherited service merges key
by key, so `deploy-api: { credential: env/OTHER }` changes only its secret, and `!override` or `!reset` replace or remove what is
inherited. A plain string over an inherited service mapping is an error. Cycles and unknown parents are errors, as is a
service that uses a secret that no vault declares. Two services in one profile cannot share a host with different
credentials, and two OAuth services in one profile cannot share a host or a token URL: the proxy would use one of them.

### Several sign-ins to one built-in service

`extends` on a service makes it a built-in one under another name: the built-in's hosts, paths, variable, headers and token URLs,
which follow egzo's as they change. Under its own name it has its own sign-in (its own `egzo proxy logout` and status in
`project check`), or its own secret. One Claude subscription per person, one profile each:

```yaml
egress:
  shared:
    allow: [platform.claude.com, claude.ai]
  user1:
    extends: shared
    services:
      claude-user1: { extends: claude, credential: { method: oauth } }
  user2:
    extends: shared
    services:
      claude-user2: { extends: claude, credential: { method: oauth } }
      github-bot: { extends: github, credential: env/BOT_TOKEN }   # a secret service works the same
```

- Only `credential`, `paths` and `inspect` can be given next to `extends`; `hosts`, `placeholder`, `headers` and
  `git_credential_helper` are the built-in's. A sign-in's credential is `{ method: oauth }` alone: the token and revoke URLs are the built-in's.
- Only a built-in service can be extended. A service of the profile, its own or inherited, is in the profile already,
  and a copy on its hosts would be ambiguous.
- The harnesses find the service by host, not by name: a Claude Code agent of `user1` signs in to `claude-user1`.

## ssh to servers

For sysadmin work (diagnostics, logs, restarting a service) an agent, or a job whose template's egress profile names them, can
run `ssh` to the servers its profile names. The private key stays in the proxy, like any other secret:

```yaml
vaults:
  main: { backend: pass }

egress:
  ops:
    ssh:
      prod:                                  # what the agent types: ssh prod
        host: 10.0.4.12                      # one exact name or address (private ones are fine)
        port: 22                             # optional
        user: egzo-ops                       # fixed here: the agent cannot choose another account
        key: main/servers/prod-ssh-key       # an unencrypted private key; a pass entry is read whole
        host_key: SHA256:Fp3x...             # required: ssh-keygen -lf, or a public key line (ssh-ed25519 AAAA...)
agents:
  admin: { harness: claude-code, egress: ops }
```

Inside the agent, `ssh prod 'journalctl -u nginx -n 100'` and `ssh -t prod` work, with stdin, stderr, exit status and a terminal.
What happens: the agent signs in to the proxy with an identity egzo makes for the instance, the proxy opens its own connection to
`host` with the key and **refuses a server whose host key is not the pinned one**, and relays the session. So:

- **The agent never holds the key**, in its environment, files, the engine's records or the audit log. It does not need a default route either.
- **Only the servers of its profile.** An agent of another profile gets "Permission denied" and the server is never contacted.
- **The host key is required.** There is no trust on first use; a mismatch is a failure the audit records with the key the server presented. With a
  fingerprint, a server with several host key types works; with a public key line the type is fixed.
- **Sessions only, and sftp.** Port forwarding (`-L`, `-R`, `-W`), agent forwarding and X11 are refused, and so is every subsystem but `sftp`: `scp`,
  `sftp` and `rsync -e ssh` work.
- **It does not limit what the agent runs on the server.** Use a dedicated low-privilege account, or a forced command in `authorized_keys`,
  on the server. The audit records every session and every command (`ssh-exec`), and not what is typed in a shell.
- The proxy never connects to loopback or a cloud metadata address, and gives up on a server that does not answer, or goes quiet, after the
  handshake timeout, keepalive failures or an hour without data. A proxy restart ends live ssh sessions.
- A key with a passphrase is refused by `egzo project up`; FIDO (`sk-`) keys are not supported.

The harness images carry the ssh client. An image of your own needs `openssh-client`; run `egzo agent ssh-setup` at its start if its
entrypoint is not `egzo agent run`. A job image needs `openssh-client` too when the job's profile names ssh servers: `egzo job
run` writes the job's identity (derived from its proxy token) and an ssh config for the profile's servers into
`/run/egzo/ssh/.ssh`, and gives it to the job as `HOME`, only when there are ssh servers. The job's sessions are audited as the
job (`job` and `job_template`), and revoking or expiring its credential closes live sessions too. See [images](images.md).

## A company network: `proxy.upstream`

The proxy reaches public addresses only, and trusts the system's roots. A service inside a company network, behind a
company CA, says so project-wide:

```yaml
proxy:
  upstream:
    ca: ./certs/internal-root.pem          # PEM certificates, added to the system roots for the TLS the proxy makes upstream
    private_hosts: [idp.internal.example]  # exact names the proxy may reach at a private address
```

- `ca` is read at `egzo project up` and sent to the proxy with the policy. It holds certificates and nothing else; a
  private key in it is an error.
- A private host may resolve to a private address, never to loopback or a link-local address (a cloud metadata
  endpoint), nor to an IPv6 address that carries one (NAT64, 6to4, Teredo, IPv4-translated). Reaching it still takes a profile that allows it.
- Names only: no wildcard, address, port or scheme.

### Going out through another proxy: `EGZO_UPSTREAM_PROXY`

When the proxy sidecar must go through another HTTP proxy (a company proxy, or an outer egzo proxy in egzo-in-egzo),
set `EGZO_UPSTREAM_PROXY` in the environment of `egzo project up`; the CLI gives it to the proxy sidecar (not to agents).
It is not stored in `egzo.yaml`: a later `egzo project up` without the variable recreates the proxy without an upstream.

```sh
export EGZO_UPSTREAM_PROXY=https://user:password@10.0.0.5:3128
egzo project up
```

`http://` and `https://` are accepted; `https://` is reached over TLS (default port 443, system roots plus
`proxy.upstream.ca`, which is also trusted for the TLS of intercepted hosts), and URL credentials go as
`Proxy-Authorization: Basic`. An `http://` URL sends those credentials in clear text; use `https://` or a link trusted by
the network. The inner proxy still enforces the project's profiles, port and host allow lists, TLS server-name checks
and audit.

By default the proxy resolves a destination locally and connects the upstream to a checked address; it refuses non-public
addresses (or local ones, for a `private_hosts` name), any DNS failure, and non-canonical numeric hosts such as
`2130706433` or `0x7f.1`. `EGZO_UPSTREAM_RESOLVES=1` (unset or `0` disables it) is only for an upstream that is itself
an egzo proxy, as in egzo in egzo where the sandbox has no local DNS: when local DNS has no answer, the name is left to
that upstream proxy, which must then enforce the destination policy itself (an outer egzo proxy applies its profiles and
public-address checks). Even with that opt-in, a local answer that is private or local is refused. Without the variable,
a name that does not resolve fails closed. For an outer proxy that terminates TLS for the hosts, trust its CA in `proxy.upstream.ca` (in an egzo agent
sandbox, `/etc/egzo/ca/ca-bundle.crt`). Changing the URL's password does not change the proxy's config hash; recreate the
proxy with `egzo project up --recreate` after rotating it.

## Full internet

```yaml
egress:
  open:
    allow: ["*"]
```

Still through the proxy, so still audited, still limited to port 443 and public addresses, and stand-ins are
swapped only for the hosts of declared services. Use it for a trusted template, not by default.

## Limits of secret injection

egzo keeps secrets out of agents by rewriting HTTPS requests in the proxy: the agent's stand-in is swapped for the secret
where its service says ([how](security.md#how-secret-injection-works)). That covers an API key in a header, a token as the
password of HTTP Basic authentication, and a password in a form. It does not cover everything a client can do with a
secret, and in each case below the agent is not given the secret to work around it: the feature does not work.

The proxy adds a credential only to a request with the agent's stand-in in it. What this does not stop: anything the agent
runs can read the stand-in from its environment and use it through the proxy, so a prompt-injected agent can still use
every credential of its profile. It stops what reaches the proxy as the agent without the stand-in: a page in the
browser, an install script or a container that is not given the agent's environment.

### Signed requests (HMAC, AWS SigV4, signed URLs, JWTs the client mints)

A client that signs a request uses the secret to compute the signature, and the signature covers the method, the
path, the headers or the body. The agent only has a stand-in, so it signs with that, and the server rejects the
request. The proxy replaces text; it does not know the signing scheme, so it cannot sign again. Anything that needs
the *real key in the client* is out of reach: AWS SDKs and CLI, Stripe-style webhook signing, OAuth 1.0, and the like.

Works instead: services where the credential is the header (bearer tokens, API keys, session cookies). For a signed
API, give the agent a credential that does not sign (a short-lived token minted outside the sandbox), or run the
signing step outside it.

### Credentials the client transforms before sending

The proxy matches the stand-in's text, so it must reach the wire unchanged. HTTP Basic authentication in a header the
service names is the one encoding it undoes. A client that encodes or hashes it any other way hides it:

- A login page whose JavaScript hashes or encrypts the password in the browser (a client-side `sha256`, SRP,
  password-manager style derivation) sends the hash of the stand-in.
- A client that hard-codes its key, or reads it from somewhere else than the service's variable, sends no stand-in and gets
  no credential.
- Any format that transforms the text: URL-safe base64, gzip of the body (`Content-Encoding` is not scanned),
  encryption inside the payload.

### Clients that do not behave like a proxy-aware HTTPS client

The proxy only sees what is sent to it as a `CONNECT` tunnel to port 443, and can only rewrite what it terminates
with the project CA. These do not get their stand-ins swapped, or do not work at all:

- Clients that ignore `HTTPS_PROXY` (some language runtimes and SDKs, and software that opens sockets itself). The
  agent's network has no other route, so they fail to connect rather than leak.
- Clients that do not read the CA bundle egzo provides. Chromium uses its own NSS database, not `SSL_CERT_FILE`: the
  harness images import the project CA there (`egzo agent run`, needs `certutil`), and a browser in an image of your
  own needs the same. Java uses its own keystore; some Python HTTP libraries bundle their own CA list. They reject the
  proxy's certificate for any host that has a credential, is inspected, or that the client reaches with Encrypted Client
  Hello (see [Browsing](browser.md)).
- Clients that pin certificates, for the same reason.
- Anything that is not HTTPS on port 443: SSH, raw TCP, plain HTTP (refused), UDP, a database protocol. A git remote
  over SSH cannot use a secret from egzo; git over HTTPS can.
- WebSocket messages after the upgrade are not rewritten.

### Request bodies to the host of a service with `fields`

The proxy reads a request body to find the stand-in in a field, so it holds it in memory: up to 1 MiB, uncompressed. A request
to the host of a service with `fields` that does not fit those limits is **refused**, not forwarded: `413` for a body over 1 MiB and
`415` for a compressed one (`Content-Encoding`), with a message naming the reason, and a `deny` in the audit log.

This is deliberate. Forwarding the request with the stand-in still in it would make some requests work and others
fail with nothing to tell them apart, which is worse than a clear refusal. The rule depends only on the request, so
the same request always has the same outcome. The cost is that such a host cannot take big uploads: use a service with
only `headers` for it, or send the upload to another host. Raising the limit, or scanning the
stream instead of buffering it (a fixed-length stand-in can be found in a stream, but then the request has to be
sent chunked, which some servers refuse), is possible if a real use-case needs it.

### What the agent sees when it fails

Nothing is retried with the real secret, and nothing falls back to sending it. The server gets the stand-in (or no
header), and the request fails the way a wrong password fails. A body the proxy cannot scan is refused with a message
instead (see above). `egzo proxy log` shows the request on an intercepted
host; it never shows a body.

### If a use needs one of these

If a real use-case needs one of these, the likely fixes are on the proxy side (re-signing for a named scheme), added for
that scheme only, with specs. Per-client problems with the CA
are image problems and belong in the image ([images](images.md)).

### A secret goes to every path of its hosts, unless the service has `paths`

A service binds a secret to hosts, and without `paths` the proxy applies it to every request an agent sends to one of
them. That is harmless when the host only serves an API. It is not when the host is also the vendor's website or console,
because the agent can then send the secret to pages and endpoints that have nothing to do with the API it was given for.

#### Where it applies today

- **`github`** (`github.com` and `api.github.com`). git over HTTPS needs `github.com`, which is also the website: the token
  goes with every request to it, a pull request page as well as `git push`.
- **Your own services**, whenever the host serves more than its API, until you give them `paths`.

Limited to their API's path already: **`chatgpt`** (`chatgpt.com`, the built-in OAuth service), under `/backend-api/`,
where Codex's calls go.

Planned: **`openrouter`** (`openrouter.ai`, [#148](https://github.com/egzo-ai/egzo/issues/148)), whose API is under `/api/v1/`, on the same host as the website.

Limited to their API's paths already: **`opencode`** (`opencode.ai`, also the OpenCode website, its documentation and the
Console), under `/inference/` and `/zen/` (the model calls, Zen and Go), `/console/api/v2/config` and
`/console/api/websearch` (below).

`anthropic` and `anthropic-oauth` (`api.anthropic.com`) are not affected: the host serves the API and nothing else.

#### What it costs

The secret only ever goes to the host it was bound to, which belongs to the party that issued it. It does not reach a third
party. What follows:

- **The website's own logs and analytics may see it.** They sit behind the same name as the API.
- **The agent can use it on any endpoint of the host,** not only the one it was meant for. A prompt-injected agent can call
  the GitHub web endpoints with the token, and whatever the credential allows is
  what it can do. The credential's own permissions are the only limit.

#### What to do about it now

Give the credential the least privilege it can work with. egzo cannot narrow it, the issuer can:

- **GitHub.** A fine-grained token limited to the repositories the agents work on, with only the permissions they need
  (contents, pull requests), not a classic token with the `repo` scope.

#### What `paths` leaves

- **`opencode`.** The paths are the ones OpenCode 2 sends its key to (anomalyco/opencode,
  `packages/core/src/plugin/provider/opencode.ts`): the model calls under `/inference/` (and `/zen/`, where they went before
  and where the Go usage meter is), and two Console calls. OpenCode fetches the workspace's config from
  `/console/api/v2/config` at start and every minute: it carries the header that routes the model calls to the workspace,
  the models the workspace turned off and its policies. Without the key there the Console answers 401, OpenCode reports
  the connection as signed out and runs without them. `/console/api/websearch` is the hosted web search, which OpenCode
  offers when that config enables it. The device sign-in (`/console/auth/`) is not covered: egzo binds a key. A Console
  config can carry voice and MCP servers that take the key too, under a base URL it gives; one not under these paths
  gets the stand-in.
- **`github`.** git over HTTPS to `github.com` sends its requests under `/<owner>/<repo>.git/`, so the prefix would have to
  name the repositories, and the list would then be the access policy. It stays unlimited, with a least-privilege token.
- A path rule is not an authorization rule: an endpoint under the prefix can still do more than the agent needs. It narrows
  the exposure, it does not replace a least-privilege credential.

## What the sandbox does not allow

- **Raw TCP, UDP, ping, DNS to other servers; ssh anywhere else.** Only HTTPS through the proxy, and ssh to the servers a profile names
  ([above](#ssh-to-servers)). A git remote of a workspace must be HTTPS: the base clone (`egzo project up`) and the fetch before each worktree (`egzo agent spawn`) run in short-lived prep containers on a network the proxy serves, so they need the git host in `allow` and, for a private repository, a service with `git_credential_helper` (the built-in `github`), whose stand-in and credential helper they get as an agent does; `egzo project check` warns about a template whose profile does not reach the git host.
- **Pinned-certificate clients.** A host with a credential is intercepted with the project CA; a client that
  pins certificates will fail on it.
- **Agent-to-agent traffic.** Agents never share a network. They talk only through the control sidecar (`egzo message send`,
  the `message` tool).

## See what happened

```console
$ egzo proxy rules       # what each agent may reach, and which credentials go where
$ egzo proxy log         # the audit trail, one JSON event per line
$ egzo project check --resolved            # every profile fully resolved
```

Each event is one step of one connection:

```json
{"time":"…","conn":"5f0c3a9e1b2d4c6f","protocol":"https","event":"connect","decision":"deny","agent_id":"01JBX…",
 "profile":"default","host":"registry.npmjs.org",
 "reason":{"code":"not-in-profile","text":"not allowed by the agent's egress profile"}}
```

- `conn` is the connection: its `connect`, its requests and its `close` share it.
- `agent_id` is the agent's instance id (never reused when a name is; names may come back and are not stored here),
  `profile` the profile that decided. They are set only once the proxy has checked the credentials (for ssh, the key's
  signature): `agent_id` always means proved. People read names by resolving the id through the live agents; `egzo proxy log`
  shows the ids.
- A job has no agent: `job` is the job's id, and `job_template` the job template that gave it its profile and allowlists
  ([jobs](project-file.md#jobs)). Its events carry them where an agent's carry `agent_id`.
- `claimed_agent_id` is the agent instance id the client sent in its proxy credentials, right or wrong: on wrong
  credentials it is the only agent reference (https only; an ssh client sends none). `claimed_job` is the job id the
  client sent on a job's fetch, right or wrong: a denied job credential is still audited with its id, where `job` means
  one the proxy proved.
- `secrets` are the references of the secrets a job fetched (`event: fetch`): names, never values.
- `client` is the address the connection came from, and `user_agent` what the client says it is (the `User-Agent` of the
  CONNECT, or an ssh client's version, such as `SSH-2.0-OpenSSH_9.6p1`). Both are what the proxy saw, never proof of who.
- `decision` is `allow`, `deny`, `error`, or `challenge`: a connection that arrived without proxy credentials. A client
  may start that way and send them once asked, so a challenge is not a refusal, and it names no agent; its `client` says
  where it came from.
- `reason.code` is from a fixed list, for tools ([below](#reason-codes)); `reason.text` is for people, and may change.
- `service` is the service of the profile that covers the host, on an allowed `connect`.
- On a `request`, `injected` names the OAuth service whose token the proxy swapped in, and `substituted` the services whose
  stand-in it swapped for the secret. A request to a host of a service with `paths`, outside them, has neither, and the
  reason `outside-paths`. `path` is decoded, as the agent wrote it;
  `raw_path` is how it went on the wire, when its escapes make it differ (`%2F`).

| protocol | event | meaning |
|---|---|---|
| `https` | `connect` | the decision about a CONNECT. Allowed, its `mode` says how: `tunnel` (the proxy sees the host name, never the traffic), `inject` (a service may swap a stand-in for a credential), `inspect` (`inspect: true`), or `intercept` (the client sent Encrypted Client Hello, [browsing](browser.md)). Denied: not in the profile, not port 443, a private address, a TLS server name that differs from the host, wrong proxy credentials, too many connections. An error: the host did not answer, or the client left |
| `https` | `handshake` | the client's TLS handshake with the proxy failed on a terminated host: it does not trust the project CA |
| `https` | `request` | one request to a terminated host: method, path (never the query), status, and the credentials that went with it; or a request refused (another host, a stand-in that cannot be swapped, a path that could climb out of a service's `paths`) or failed upstream |
| `http` | `fetch` | a job asking the proxy for the secrets of the request it was approved for: `allow` once, with the secret `secrets` names, or `deny` (another request's hash, a second fetch, an expired or revoked credential; `claimed_job` names the id it sent). The request is plain HTTP on the instance's own network: it reaches no host, and the proxy never publishes that port |
| both | `close` | the end of an allowed connection, with `bytes_up`, `bytes_down` and `duration_ms` |
| `ssh` | `connect` | an agent's or job's ssh connection to a server of its profile (`server` is its name, `host` the real one), or a refused one (an identity or server that is not the agent's or job's, too many connections; `server` is then the one asked for), or an error when the client left before it signed in |
| `ssh` | `upstream` | the server did not answer, refused the key, presented another host key than the pinned one, or would not open a session |
| `ssh` | `exec`, `shell`, `sftp` | a command (`command`), a shell or an sftp session (`scp`, `sftp`) the agent or job started on the server |
| `ssh` | `channel`, `request` | refused: port forwarding, X11, agent forwarding, a subsystem other than sftp |

Changing a profile and running `egzo project up` reloads the proxy with the new policy: running agents keep running and
follow it at once, ssh servers included, keeping their binding by profile name (only a change to what their container holds,
such as a new placeholder variable, makes them [stale](managing-projects.md)). After a proxy restart, `egzo restart proxy` (or `egzo project up`) loads the policy again; until
then the proxy answers 503. `egzo project rotate-ca` issues a new project CA and restarts the agents.

### Reason codes

| code | decision | meaning |
|---|---|---|
| `no-policy` | deny | the proxy was restarted and has no policy: `egzo restart proxy` or `egzo project up` |
| `no-credentials` | challenge | no proxy credentials yet |
| `credentials` | deny | wrong proxy credentials: the instance id sent is in `claimed_agent_id`, never in `agent_id` |
| `host` | deny | the CONNECT target is not a host name or address; it is said in the text, and the event has no `host` |
| `port` | deny | only port 443 is allowed |
| `not-in-profile` | deny | the host is not in the agent's profile |
| `private-address` | deny | the host is a private address, or an IPv6 address that carries an IPv4 one (NAT64, 6to4, Teredo, IPv4-compatible, IPv4-translated) |
| `limit` | deny | too many connections, the agent's or the proxy's |
| `client-hello` | deny | the client's TLS hello could not be read |
| `sni-mismatch` | deny | the TLS server name differs from the CONNECT host |
| `host-header` | deny | a request's `Host` header is malformed |
| `host-mismatch` | deny | a request names another host than its connection |
| `method` | deny | `TRACE` (an upstream that echoes it would send back a swapped credential) or `CONNECT` inside a terminated connection, answered `405` |
| `placeholder` | deny | a stand-in could not be swapped (a compressed or too large body, a secret that cannot go in a header) |
| `path` | deny | a request under a service's `paths` whose path the server could read as another one: a dot segment, a backslash, a needless or double escape, an escaped control character or byte outside ASCII |
| `sign-in` | deny | an OAuth stand-in the proxy cannot serve (the sign-in ended), or a grant that would replace or go around a live sign-in; on an allowed request, a revoke from an agent, which ends nothing |
| `outside-fields` | allow | a stand-in was in the request, but outside the `fields` and `headers` of its service, so it went as it was (the text names the service, never where it was) |
| `outside-paths` | allow | why a request to the host of a service with `paths` went without its credential: outside them |
| `job` | deny | a job's credential the proxy does not hold: unknown, expired, or revoked when the job ended (the id the client sent is in `claimed_job`) |
| `job-hash` | deny | a job's fetch for another request than the one its credential was minted for |
| `job-secrets` | deny | a job's secrets were already fetched once, or the policy no longer holds one of them |
| `aborted` | error | the client left before the handshake (clients open connections ahead of time); for ssh, before it tried to sign in |
| `dial` | error | the upstream did not answer (for ssh too, a cloud metadata address included) |
| `tls-handshake` | error | the client's TLS handshake with the proxy failed: it does not trust the project CA |
| `upstream` | error | a request to the upstream failed |
| `ech` | allow | why the mode is `intercept`: the client sent Encrypted Client Hello |
| `identity` | deny | ssh: no valid identity for a server of a profile, or the agent's binding or profile changed while it signed in |
| `channel` | deny | ssh: a channel that is not a session (port forwarding, X11) |
| `forwarding` | deny | ssh: a global request (remote forwarding) |
| `request` | deny | ssh: a session request that is not relayed (agent forwarding, a subsystem other than sftp) |
| `host-key` | error | ssh: the server presented another key than the pinned one, or the pin is not usable |
| `key` | error | ssh: the profile's key is not usable |
| `auth` | error | ssh: the server refused the key |
| `session` | error | ssh: the server did not open a session |
| `config` | error | ssh: the listener has no host key |
| `idle` | (close) | ssh: closed after being idle |
