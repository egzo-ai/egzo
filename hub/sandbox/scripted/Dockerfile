# The demo's Rich UI agent: the stock OpenCode harness image, with `egzo agent ahp` answered by a scripted AHP server (main.go) and
# OpenCode itself stood in for. Turns are played; there is no model, no credential and no network.
#
# The harness image must be the same egzo as the CLI and the project's sidecars: an agent whose image is of another release connects to
# the chat and stays on "Connecting". `dev` is a build of your own (`make images` in egzo); name a release to use one.
ARG HARNESS_IMAGE=ghcr.io/egzo-ai/egzo-harness-opencode:dev

FROM docker.io/library/golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /fake-ahp .

FROM ${HARNESS_IMAGE}
RUN mv /usr/local/bin/egzo /usr/local/bin/egzo-real
COPY --from=build /fake-ahp /usr/local/bin/fake-ahp
COPY egzo /usr/local/bin/egzo
COPY opencode /usr/local/bin/opencode
RUN chmod 0755 /usr/local/bin/fake-ahp /usr/local/bin/egzo /usr/local/bin/opencode
