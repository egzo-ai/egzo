# Quick start

A hub, a project and an agent on this machine in a few commands. See [the hub](hub.md) to run one for real, with a domain, TLS and single sign-on.

## Install egzo

Linux, amd64 or arm64, with Docker or rootless Podman:

```console
$ curl -fsSL https://github.com/egzo-ai/egzo/releases/latest/download/install.sh | sh
$ egzo system check
```

See [installing](install.md) to download the binary by hand or pick an engine.

## Start the hub

One `docker run` starts the hub on localhost with a random admin password, kept in a Docker volume:

```sh
PW=$(openssl rand -hex 12); docker run -d --rm --name egzo-hub-demo -p 8080:8080 \
  -e EGZO_PUBLIC_URL=http://localhost:8080 \
  -e EGZO_ADMIN_PASSWORD="$PW" \
  -v egzo-hub-data:/data \
  ghcr.io/egzo-ai/egzo-hub:0.23.0 && echo "admin password: $PW"
```

Open http://localhost:8080 and sign in as `admin` with the password it printed.

## Create and link a project

In a new or existing folder, run the wizard:

```sh
egzo project wizard
```

It asks a few questions and writes `egzo.yaml` and `.env`:

```console
Agent?                 > Claude Code / Codex / OpenCode / pi
Git repository?        [enter for none]
Hub address?           [http://localhost:8080, "none" for no hub]
Internet access?       > Limited / Full
Package registries?    [ ] npm  [ ] PyPI  [ ] Go  ...
Created egzo.yaml. Secrets are in .env.

Next:
  egzo project up
  egzo project register       # code: Settings, Links in the hub
Then spawn an agent in the hub, or with: egzo agent spawn claude --attach
Sign in with your Claude subscription where Claude Code asks (/login): the proxy keeps the sign-in, and every agent after the first starts signed in
```

Press Enter to keep the repository shown, or for none when none is shown; type `none` to skip it. A github.com repository also asks for a GitHub token; Enter skips it. Keep `Hub address?` at `http://localhost:8080`, and answer the rest. OpenCode and pi also ask for an Anthropic API key.

Then bring the project up and link it. In the hub, open **Settings, Links**, click **Link a project**, and give the code it shows when `egzo project register` asks for it:

```sh
egzo project up
egzo project register
```

## Spawn an agent

In the hub, open the project and click **Spawn agent**; fill in the form and click **Spawn**. The agent's page opens on **Chat** while **Rich UI** is checked (the default for Claude Code); click **Terminal** in its details, or uncheck **Rich UI** before spawning to have the terminal open by itself. In a Claude Code agent, run `/login` there and choose your Claude subscription; the proxy keeps the sign-in.

Or spawn it from the project folder:

```sh
egzo agent spawn claude --attach
```

> **Trying only.** This hub runs over plain `http://` and its port is published on every address of this machine, so anyone on your network who reaches it can sign in. Web previews need a domain and TLS and are off. For a real setup, see [the hub](hub.md).

## Stop and clean up

Stop the project from its folder, while the hub is still running to hear that it is gone:

```sh
egzo project down --force
```

That keeps the workspace volumes. `docker volume ls --filter label=ai.egzo.project` lists them, and `docker volume rm` removes them.

Stop the hub; its database stays in the `egzo-hub-data` volume:

```sh
docker stop egzo-hub-demo
```

To remove the hub's database as well:

```sh
docker volume rm egzo-hub-data
```

## Rootless Podman

Docker's `localhost` host-gateway alias does not apply there. Start the hub with `-e EGZO_LINK_URL=http://host.containers.internal:8080` as well, and give the wizard `http://host.containers.internal:8080` as the hub address. `EGZO_PUBLIC_URL` stays `http://localhost:8080`.

## What next

- [The project file](project-file.md): `egzo.yaml` by example
- [The hub](hub.md): a domain, TLS, a reverse proxy and single sign-on
- [Supported harnesses](harnesses.md): Claude Code, Codex, OpenCode and pi
