# pi as an egzo harness: the real `pi` TUI, started by the egzo session holder.
# Build: docker build --build-arg BASE_IMAGE=ghcr.io/egzo-ai/egzo-harness-base:<version> -t egzo-harness-pi harness/pi
# The base image (harness/base) has git, the browser and the egzo entrypoint; this one adds the TUI.
ARG BASE_IMAGE=ghcr.io/egzo-ai/egzo-harness-base:latest
ARG PI_VERSION=1.11.0
FROM ${BASE_IMAGE}
ARG PI_VERSION

RUN apt-get update \
 && apt-get install -y --no-install-recommends fd-find \
 && ln -sf /usr/bin/fdfind /usr/local/bin/fd \
 && rm -rf /var/lib/apt/lists/* \
 && npm install -g --ignore-scripts @earendil-works/pi-coding-agent@${PI_VERSION} \
 && npm cache clean --force

ENV EGZO_HARNESS=pi \
    PI_SKIP_VERSION_CHECK=1
CMD ["pi"]
