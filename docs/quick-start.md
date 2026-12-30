# Quick start

A hub, a project and an agent on this machine in a few commands. See [the hub](hub.md) to run one for real, with a domain, TLS and single sign-on.

## Install egzo

Linux, amd64 or arm64, with Docker or rootless Podman:

```bash
curl -fsSL https://github.com/egzo-ai/egzo/releases/latest/download/install.sh | sh
egzo system check
```

See [installing](install.md) to download the binary by hand or pick an engine.

## Start the hub

One `docker run` starts the hub on localhost with a random admin password, kept in a Docker volume:

```sh
PW=$(openssl rand -hex 12); docker run -d --name egzo-hub --restart unless-stopped -p 8080:8080 \
  -e EGZO_PUBLIC_URL=http://localhost:8080 \
  -e EGZO_ADMIN_PASSWORD="$PW" \
  -v egzo-hub-data:/data \
  ghcr.io/egzo-ai/egzo-hub:latest && echo "admin password: $PW"
```

Open http://localhost:8080 and sign in as `admin` with the password it printed.

## Create a project

The hub has no project yet: click **Set up your first project**. Pick a harness and a model provider on the left, or keep OpenCode with its
free models, which needs no account. The page writes your files as you choose. Then follow its steps, in a terminal on this machine:

1. **Make a folder** for the project.
2. **Copy `egzo.yaml` and `.env`** into it. What `.env` still needs, such as an API key, is highlighted: fill it in there, never in the
   hub. Keep `.env` out of git.
3. **Start the project and link it.** Click **Get link code** on the page, and give the code when `egzo project register` asks for it:

   ```sh
   egzo project up
   egzo project register
   ```

The page says **linked**, with a link to your project.

## Spawn an agent

Open the project, click **Spawn agent**, then **Spawn**. On the agent's page, open **Terminal**: this is the harness's own interface. With a
Claude subscription, run `/login` there; with a ChatGPT one, choose **Sign in with Device Code**. The proxy keeps the sign-in, and the next
agents start signed in.

Or spawn it from the project folder, by its name under `agents:` in `egzo.yaml`:

```sh
egzo agent spawn opencode --attach
```

The project starts with full internet access and an empty workspace. To limit what agents reach and give them your repository, edit
`egzo.yaml` ([the project file](project-file.md)) and run `egzo project up` again.

> **Trying only.** This hub runs over plain `http://` and its port is published on every address of this machine, so anyone on your network who reaches it can sign in. Web previews need a domain and TLS and are off. For a real setup, see [the hub](hub.md).

## Stop and clean up

Stop the project from its folder, while the hub is still running to hear that it is gone:

```sh
egzo project down --force
```

That keeps the workspace volumes. `docker volume ls --filter label=ai.egzo.project` lists them, and `docker volume rm` removes them.

Remove the hub; its database stays in the `egzo-hub-data` volume:

```sh
docker rm -f egzo-hub
```

To remove the hub's database as well:

```sh
docker volume rm egzo-hub-data
```

## Rootless Podman

Docker's `localhost` host-gateway alias does not apply there. Start the hub with `-e EGZO_LINK_URL=http://host.containers.internal:8080` as well: the page then writes that address in `egzo.yaml`. `EGZO_PUBLIC_URL` stays `http://localhost:8080`.

## What next

- [The project file](project-file.md): `egzo.yaml` by example
- [The hub](hub.md): a domain, TLS, a reverse proxy and single sign-on
- [Supported harnesses](harnesses.md): Claude Code, Codex, OpenCode and pi
