# The all-in-one egzo image: the static egzo binary, which runs every sidecar role (egzo control,
# egzo proxy serve, egzo prep), plus CA roots for the proxy, git (>= 2.48, for relative worktree links) for the prep role, and
# mkfs.ext4 (e2fsprogs) for the disk images of runtime disk: (Kata).
# The harness images copy the binary out of this image (see harness/*/Dockerfile).
ARG GO_VERSION=1.27.5
# BuildKit sets it; the legacy builder needs it passed (the Makefile does).
ARG BUILDPLATFORM
# The build runs on the builder's own architecture and cross-compiles, so an arm64 image is not compiled under emulation.
FROM --platform=$BUILDPLATFORM docker.io/library/golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS TARGETARCH
# -s -w: no debug symbols, about 30% smaller. Panics keep their function names and lines.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X github.com/egzo-ai/egzo/internal/version.Version=${VERSION}" -o /egzo ./cmd/egzo

FROM docker.io/library/alpine:3@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk add --no-cache ca-certificates git e2fsprogs
COPY --from=build /egzo /egzo
# The egzo release that built the image (docs/reference/hub-link.md, "Images").
ARG VERSION
LABEL ai.egzo.release=${VERSION}
