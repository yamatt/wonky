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


# 3. Ship it: one static binary, and the CA roots it needs to talk out.
#
#    Go reads TLS roots from the filesystem at runtime, and scratch has no
#    filesystem to speak of, so without the bundle below the cert pool comes
#    up empty and every outbound HTTPS call fails -- OIDC discovery included,
#    which would mean nobody can sign in. Taking the roots from the build
#    stage keeps them fresh: they track the golang base image, which
#    Dependabot does update. Everything else a container requires --
#    resolv.conf, hosts, the /data mount -- is supplied by the runtime.
#
#    It runs as root because scratch has no user database, and because Fly.io
#    mounts volumes owned by root: a non-root process could not create the
#    database on first boot.
FROM scratch

COPY --from=build /out/wonky /usr/local/bin/wonky
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/

ENV LISTEN_ADDR=:8080 \
    DB_PATH=/data/wonky.db \
    MEDIA_DIR=/data/media

EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/usr/local/bin/wonky"]
