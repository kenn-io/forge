# syntax=docker/dockerfile:1
ARG BUN_IMAGE=oven/bun:1.4.4@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d
FROM --platform=$BUILDPLATFORM ${BUN_IMAGE} AS bun
FROM --platform=$BUILDPLATFORM node:26.13.0-bookworm-slim AS frontend
WORKDIR /src
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
ENV UV_THREADPOOL_SIZE=2 RAYON_NUM_THREADS=2
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git \
    && dpkg --compare-versions "$(dpkg-query -W -f='${Version}' ca-certificates)" ge 20250419~deb12u2 \
    && rm -rf /var/lib/apt/lists/*
COPY . .
RUN bun install --frozen-lockfile \
    && node scripts/build-frontend.mjs \
    && cd packages/github-app-ui && node ../../node_modules/vite-plus/bin/vp build --logLevel warn

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm AS build
WORKDIR /src
# "|" falls back to the source repo on any proxy error, including HTTP/2 stream resets mid-download.
ENV CGO_ENABLED=0 GOFLAGS=-p=2 GOMAXPROCS=2 GOPROXY="https://proxy.golang.org|direct"
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /src/frontend/dist ./internal/web/dist
COPY --from=frontend /src/packages/github-app-ui/dist ./internal/githubapp/ui/dist
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG REVISION=unknown
ARG BUILD_DATE=unknown
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${REVISION} -X main.buildDate=${BUILD_DATE}" \
    -o /out/kenn-forge ./cmd/kenn-forge

FROM gcr.io/distroless/cc-debian13:nonroot@sha256:147226966a55b5d45e282d5c504872f2b0abcc2ef2a3a7eba44f8e175f872bdd AS base

# Forge runs Git, OpenSSH, and tmux. Workspace terminals add a shell and the
# basic text and file tools that people and agent CLIs use in it.
FROM --platform=$BUILDPLATFORM debian:trixie-slim@sha256:a29215f6a35e51e22adffa17f89e9d2ef06214e64a2bad10d765c46aea49f11f AS packages
ARG TARGETARCH
COPY --from=base /var/lib/dpkg/status.d /base/status.d
COPY --from=base /etc/passwd /etc/group /runtime/etc/
COPY docker/unpack-packages.sh /usr/local/bin/
# tmux needs the UTF-8 locale in libc-bin and the terminal database in
# ncurses-base. libatomic1 is for Node.js, which many agent CLIs run on.
RUN unpack-packages.sh "$TARGETARCH" /base/status.d /runtime \
    bash coreutils dash findutils git grep less libatomic1 libc-bin mawk ncurses-base \
    openssh-client sed tmux \
    && ln -s mawk /runtime/usr/bin/awk \
    && ln -s less /runtime/usr/bin/pager \
    && echo 'forge:x:1000:1000::/home/forge:/bin/sh' >> /runtime/etc/passwd \
    && echo 'forge:x:1000:' >> /runtime/etc/group \
    && install -d -o 1000 -g 1000 /runtime/home/forge

FROM base
COPY --from=packages /runtime/ /
COPY --from=build /out/kenn-forge /usr/local/bin/kenn-forge
COPY LICENSE /usr/share/doc/kenn-forge/LICENSE
ARG VERSION=dev
ARG REVISION=unknown
ARG BUILD_DATE=unknown
LABEL org.opencontainers.image.source="https://github.com/kenn-io/forge" \
    org.opencontainers.image.version=$VERSION \
    org.opencontainers.image.revision=$REVISION \
    org.opencontainers.image.created=$BUILD_DATE
ENV HOME=/home/forge \
    PATH=/home/forge/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    KENN_FORGE_HOST=0.0.0.0 \
    KENN_FORGE_PORT=8091 \
    KENN_FORGE_REQUIRE_AUTH=true
USER 1000:1000
WORKDIR /home/forge
EXPOSE 8091
HEALTHCHECK --interval=10s --timeout=3s --start-period=30s --retries=6 \
    CMD ["kenn-forge", "healthcheck"]
ENTRYPOINT ["kenn-forge"]
CMD ["serve"]
