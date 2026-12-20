# syntax=docker/dockerfile:1

# 1. Build the Svelte interface. Its output lands in the server's web package,
#    which the Go build embeds, so this stage has to run first.
FROM node:25-alpine AS ui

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


# 3. Ship it: one static binary and nothing else at all.
#
#    The binary carries its own TLS roots (see the x509roots/fallback import in
#    main.go), so no certificate bundle is needed here. Everything else a
#    container requires -- resolv.conf, hosts, the /data mount -- is supplied
#    by the runtime.
#
#    It runs as root because scratch has no user database, and because Fly.io
#    mounts volumes owned by root: a non-root process could not create the
#    database on first boot.
FROM scratch

COPY --from=build /out/wonky /usr/local/bin/wonky

ENV LISTEN_ADDR=:8080 \
    DB_PATH=/data/wonky.db \
    MEDIA_DIR=/data/media

EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/usr/local/bin/wonky"]
