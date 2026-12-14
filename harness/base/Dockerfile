# The base of the egzo harness images: Ubuntu with the tools agents reach for (git, Python, ripgrep, jq), Node, Chromium behind the
# Playwright MCP server, and the egzo binary as the entrypoint. A harness image is `FROM` this one and adds its own TUI
# (harness/claude-code, harness/opencode); so does any image of your own that you want to run as a harness (docs/images.md).
# Build: docker build --build-arg EGZO_IMAGE=ghcr.io/egzo-ai/egzo:<version> --build-arg VERSION=<version> -t egzo-harness-base harness/base
ARG EGZO_IMAGE=ghcr.io/egzo-ai/egzo:latest
# The pinned versions of Node (its official build, checked against these hashes) and of the Playwright MCP server (its Chromium
# comes with it). scripts/bump-pins.sh proposes new ones; it checks Node's signed checksums before it writes the hashes.
ARG NODE_VERSION=24.23.0
ARG NODE_SHA256_AMD64=2fc22187ff0f84142061112bb34fa8e1f5161172f0735b8aa98ba45917fa2369
ARG NODE_SHA256_ARM64=2887a787e600588c0bac69748f8544b5627aff1e6957634225e6f59940297d7b
ARG PLAYWRIGHT_MCP_VERSION=0.0.86
FROM ${EGZO_IMAGE} AS egzo

# Ubuntu 26.04: git >= 2.48 (egzo makes worktrees with relative links, `git worktree add --relative-paths`, and sets the
# relativeWorktrees repository extension, which an older git refuses), a current Python, and the platform Playwright lists for
# both architectures. Python comes with venv: an agent installs a project's packages into an environment of its own.
FROM docker.io/library/ubuntu:26.04@sha256:a8417def3fc37c2d8cf513fe69ef871d415a45a27847779fae461c5047710edd
# apt over HTTPS. An egress proxy refuses plain HTTP, and a build run inside an egzo agent goes through the agent's proxy (#332): this
# image's sources are http://, so its first `apt-get update` fails there (#417). Ubuntu 26.04 keeps them in
# /etc/apt/sources.list.d/ubuntu.sources, in the deb822 format. The image has no ca-certificates, so the egzo image above (Alpine, with the
# roots for the proxy) lends it a bundle; CaInfo names it because apt's own trust store is the ca-certificates this installs, after which
# apt's default works. The sources stay https:// in the image, so a derived image (docs/images.md) can apt-get too.
COPY --from=egzo /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
RUN printf 'Acquire::https::CaInfo "/etc/ssl/certs/ca-certificates.crt";\n' > /etc/apt/apt.conf.d/99egzo-ca \
 && sed -i 's|^URIs: http://|URIs: https://|' /etc/apt/sources.list.d/ubuntu.sources \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl git jq openssh-client procps python3 python3-venv ripgrep xz-utils \
 && rm /etc/apt/apt.conf.d/99egzo-ca \
 && rm -rf /var/lib/apt/lists/*

# Node's official build for this architecture, from nodejs.org, refused unless it is the build the hashes above name.
ARG NODE_VERSION
ARG NODE_SHA256_AMD64
ARG NODE_SHA256_ARM64
RUN case "$(dpkg --print-architecture)" in \
      amd64) arch=x64 sum=$NODE_SHA256_AMD64 ;; \
      arm64) arch=arm64 sum=$NODE_SHA256_ARM64 ;; \
      *) echo "no Node build pinned for $(dpkg --print-architecture)" >&2; exit 1 ;; \
    esac \
 && curl -fsSL -o /tmp/node.tar.xz "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${arch}.tar.xz" \
 && echo "$sum  /tmp/node.tar.xz" | sha256sum -c - \
 && tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 --no-same-owner \
      --exclude CHANGELOG.md --exclude LICENSE --exclude README.md --exclude include --exclude share/doc \
 && rm /tmp/node.tar.xz \
 && node --version && npm --version

# The browser every egzo harness image carries: Chromium behind the Playwright MCP server, installed here because
# anything fetched at run time has to pass the egress profile. `playwright-mcp install-browser` is the package's
# own installer (its bundled playwright-core wants another Chromium revision than `npx playwright install`);
# --no-shell skips the headless shell, which the configuration `egzo agent browser` writes never launches. The
# libraries are what Chromium links against on Ubuntu 26.04 (Playwright's own list for it, the same on both architectures), not
# `install-deps` (which adds a virtual display and a dozen font packages); `libnss3-tools` brings `certutil`, which
# `egzo agent run` uses to put the project CA where Chromium reads it.
ARG PLAYWRIGHT_MCP_VERSION
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      fonts-liberation fonts-noto-color-emoji libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libcairo2 \
      libcups2t64 libdbus-1-3 libdrm2 libgbm1 libglib2.0-0t64 libnspr4 libnss3 libnss3-tools libpango-1.0-0 libx11-6 libxcb1 \
      libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2 \
 && rm -rf /var/lib/apt/lists/* \
 && npm install -g @playwright/mcp@${PLAYWRIGHT_MCP_VERSION} \
 && playwright-mcp install-browser --no-shell --no-progress chrome-for-testing \
 && chmod -R a+rX /opt/ms-playwright \
 && npm cache clean --force

# The agent runs as whatever user egzo gives it (the invoking user), so its home is writable by anyone; the home is a volume,
# so conversations survive recreating the agent, and under Kata with `disk:` it is the instance's disk. The workspaces are
# directories of the home (docs/workspaces.md), so the image makes none of its own.
ENV HOME=/home/agent
RUN mkdir -p /home/agent && chmod 0777 /home/agent

COPY --from=egzo /egzo /usr/local/bin/egzo
# The egzo release that built the image, which every harness image FROM this one inherits: an agent whose image another release built is
# pointed out (docs/reference/hub-link.md, "Images"). The Makefile and the release build pass VERSION.
ARG VERSION=dev
LABEL ai.egzo.release=${VERSION}
WORKDIR /home/agent
ENTRYPOINT ["/usr/local/bin/egzo", "agent", "run", "--"]
