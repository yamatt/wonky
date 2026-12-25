# syntax=docker/dockerfile:1

# 1. Build the Svelte interface. Its output lands in the server's web package,
#    which the Go build embeds, so this stage has to run first.
FROM node:26-alpine AS ui

WORKDIR /build/src/ui
COPY src/ui/package.json src/ui/package-lock.json ./
RUN npm ci

# openapi-typescript needs the TypeScript 5 compiler API, so it lives in its
# own package with its own TypeScript. See src/ui/tools/openapi-codegen.
COPY src/ui/tools/openapi-codegen/package.json \
     src/ui/tools/openapi-codegen/package-lock.json ./tools/openapi-codegen/
RUN npm ci --prefix tools/openapi-codegen

COPY openapi.yaml /build/openapi.yaml
COPY src/ui/ ./
# Regenerating here keeps the client types honest: if openapi.yaml and the
# committed types have drifted, the build uses the spec.
RUN npm run generate && npm run build


# 2. Compile the static Go binary.
FROM golang:1.27-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
COPY --from=ui /build/src/server/internal/web/dist ./src/server/internal/web/dist

ARG VERSION=dev
# CGO_ENABLED=0 with modernc.org/sqlite gives a genuinely static binary.
RUN CGO_ENABLED=0 GOFLAGS=-trimpath go build \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/wonky ./src/server


# 3. Ship it.
#
#    This is no longer `scratch`: a screenshot is captured by running a real,
#    headless Chromium (see src/server/internal/enrich/screenshot_chromium.go),
#    and a browser needs an actual userland underneath it -- shared
#    libraries, fonts, a /tmp -- that scratch has none of. Alpine is the
#    smallest base that has all of that and still ships Chromium as a single
#    package.
#
#    ca-certificates covers TLS roots for both the Go binary's own outbound
#    requests (OIDC discovery included) and Chromium's: the guard proxy in
#    front of it tunnels HTTPS rather than terminating it, so Chromium still
#    validates the destination site's certificate itself.
#
#    tini is PID 1. Chromium forks a handful of helper processes per capture
#    (a GPU process, a zygote, renderers); if one of those is ever orphaned
#    by a crash, something has to reap it, and a bare ENTRYPOINT with no init
#    process never does.
#
#    It runs as root, same as before: Fly.io mounts /data owned by root, so
#    a non-root process could not create the database on first boot, and
#    Chromium's own sandbox needs capabilities a container does not grant by
#    default anyway -- screenshot_chromium.go passes --no-sandbox and relies
#    on the guard proxy, not Chromium's sandbox, to keep it off the
#    instance's own network.
FROM alpine:3.22

# Versions are deliberately not pinned here: alpine:3.22 is itself a pin, to
# one release's package repository, and Dependabot bumps it. Pinning exact
# package versions on top of that would only stop a patched Chromium or
# ca-certificates from reaching this image on the next base image bump.
# hadolint ignore=DL3018
RUN apk add --no-cache ca-certificates tini chromium ttf-freefont

COPY --from=build /out/wonky /usr/local/bin/wonky

ENV LISTEN_ADDR=:8080 \
    DB_PATH=/data/wonky.db \
    MEDIA_DIR=/data/media

EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/sbin/tini", "--", "/usr/local/bin/wonky"]
