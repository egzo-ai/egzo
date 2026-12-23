# Browsing

Every `claude-code`, `opencode`, `codex` and `pi` agent has a browser. The harness images carry Chromium and the Playwright MCP server,
and egzo registers it with the harness next to its own `egzo` server, so the agent can open pages, click, fill forms and
take screenshots with the usual `browser_*` tools. There is nothing to install and no image to build. What the browser can
reach is what the agent's [egress profile](sandboxing.md) lets it reach, like everything else.

```yaml
egress:
  default:
    allow: [platform.claude.com, example.com]       # besides the model API, the browser may open example.com and nothing else
    services:
      anthropic: env/ANTHROPIC_API_KEY
```

A page served by the agent's own dev server (`http://localhost:3000`) needs nothing: `localhost` never goes through the
proxy.

## How much of the internet

Browsing tends to need more hosts than a coding task (a page pulls scripts and fonts from a dozen of them), so a browsing
agent often gets `allow: ["*"]`. That is legal and it is your call; the proxy still audits every connection, refuses
private addresses and plain HTTP, and swaps the agent's stand-ins for credentials only for the hosts of declared services. To see what the browser
actually requested, give a service with no secret a wildcard host and `inspect`:

```yaml
egress:
  browsing:
    allow: ["*"]
    services:
      anthropic: env/ANTHROPIC_API_KEY
      pages: { hosts: ["*"], inspect: true }       # every request: method, path, status (never the query or a body)
```

A service host may be `host`, `*.domain` or `*`, **only when the service holds no secret**: a `placeholder`
is for exact hosts, because `*.example.com` would hand the secret to every subdomain, including ones somebody else
controls. `egzo project check --resolved` refuses it. `*.domain` covers the names below the domain, not the domain itself. Because a
wildcard service is an allowlist entry too, it also lets the agent reach what it covers.

## Logging in to a site

The browser follows the rules of any other client. For a site whose password the agent must not hold, give the service a
`placeholder` and the name of the form's password field in `fields` (the `name` of its `<input type=password>`): the agent
types `$SITE_PASSWORD` (the value in its environment) into the password box, and the proxy swaps it for the real password
on its way to that host, in that field and nowhere else ([sandboxing](sandboxing.md#secrets-the-agent-has-to-type-placeholders)).
Typed into the user name box or a search box, which the site may show back, it stays the placeholder. It does not work for
a page that hashes the password in the browser, or that posts the form as multipart.

## What the proxy does for a browser

Chromium sends an *Encrypted Client Hello* extension with every connection. A proxy that tunnels cannot tell a harmless one
from one that hides the real destination, so egzo does not tunnel it: for a client that sends it, the proxy terminates TLS
with the project CA, as it does for a host with `inspect`, and fetches the page itself, checking the site's real
certificate. Clients that do not send it (curl, git, Node, Python) are tunneled as before. The harness images trust the
project CA in Chromium's own store, so this needs nothing from you. In the log (`egzo proxy log`) such a connection shows
as a `connect` with the mode `intercept` and then a `close` with the bytes that went through, not as one line per request. A host with `inspect: true` is terminated for every client and logs each request instead.

Everything Chromium sends reaches the proxy as the agent, Chromium's own background requests included (push messaging,
update checks): `egzo agent browser` gives Chromium a forwarder on `127.0.0.1` that adds the agent's credentials. So those
requests show in the log as the agent's, usually denied with `not-in-profile`, and the browser's connections carry a
`user_agent` with `Chrome/`.

## Limits

- A site that pins its certificate does not load: the proxy is the TLS server for it.
- The proxy speaks HTTP/1.1 to the browser. WebSocket messages pass but are not rewritten.
- Playwright keeps its output (snapshots, screenshots) in a temporary directory, not in the workspace.
- The browser can open `file://` URLs and save screenshots anywhere in the container, which Playwright MCP refuses by
  default. It sees only the agent's container, so it reaches nothing the agent could not read already.
- The images are larger by about 710 MB uncompressed (about 220 MB compressed) than without the browser. The arm64
  images are built from the same Dockerfile, but the browser has not been tried on arm64.
- A browser in your own image: keep `playwright-mcp` on the `PATH` and the `egzo agent run` entrypoint, and the harness
  registers it; without `playwright-mcp` no browser server is registered ([images](images.md)).

Something that does not load: [troubleshooting](troubleshooting.md#a-browser-page-does-not-load).
