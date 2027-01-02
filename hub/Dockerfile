# The hub image. The build context is the repository root (docker build -f hub/Dockerfile .): the hub module requires core
# from ../ (see DESIGN.md, "The hub").
ARG GO_VERSION=1.27.5
# BuildKit sets it; the legacy builder needs it passed (the Makefile does).
ARG BUILDPLATFORM

# The web build and the Go build run on the builder's own architecture: the web output is the same everywhere and Go
# cross-compiles, so an arm64 image is not built under emulation.
FROM --platform=$BUILDPLATFORM docker.io/library/node:22-alpine@sha256:83d923b3c7447fd998cbada9d918d67f64efc7375a104f4ce681f0e8cd496400 AS web
WORKDIR /src/hub/web
COPY hub/web/package.json hub/web/package-lock.json hub/web/.npmrc ./
RUN npm ci --no-audit --no-fund
COPY hub/web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM docker.io/library/golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY hub/go.mod hub/go.sum hub/
RUN cd hub && go mod download
COPY . .
COPY --from=web /src/hub/internal/web/dist hub/internal/web/dist
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN cd hub && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X github.com/egzo-ai/egzo/internal/version.Version=${VERSION}" -o /egzo-hub ./cmd/egzo-hub

FROM docker.io/library/alpine:3@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 hub && mkdir /data && chown hub /data
COPY --from=build /egzo-hub /egzo-hub
USER hub
VOLUME /data
EXPOSE 8080 8081

# The hub answers /healthz when it is listening and ready to serve. The image's own health check lets Docker,
# Compose (`--wait`) and orchestrators wait for it; EGZO_HUB_LISTEN may name another port.
HEALTHCHECK --interval=2s --timeout=2s --start-period=30s --retries=15 \
    CMD unset HTTP_PROXY HTTPS_PROXY http_proxy https_proxy ALL_PROXY all_proxy; p="${EGZO_HUB_LISTEN:-:8080}"; wget -q -O /dev/null "http://127.0.0.1:${p##*:}/healthz" || exit 1

ENTRYPOINT ["/egzo-hub"]
