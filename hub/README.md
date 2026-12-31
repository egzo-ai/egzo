# Developing the hub

For running the hub, see [the hub](../docs/hub.md).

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

[`sandbox/`](sandbox/README.md) runs a hub and a linked demo project inside one agent sandbox, with stand-in agents: no model, no credential.

## The web app

`web/` is a Svelte 5 + TypeScript single-page app built by Vite. The hub serves it for every address that is not the API, so the
app's own routes (`/p/p1a2b3c4d5e6/a/coder-1`) survive a reload. The design it implements is in `hub/web/design/` (tokens,
components and the clickable prototype). The API it talks to is described in [the hub API](../docs/hub-api.md).

```sh
cd hub/web && npm ci && npm run dev     # the app on :5173, proxying /api and the login to a hub on :8080 (EGZO_HUB=...)
```

There is no node on some machines; `make hub-web` and `make hub-web-test` run in docker when `npm` is missing.
