# syntax=docker/dockerfile:1

ARG BUN_IMAGE=oven/bun:1.4.4@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d
ARG PLAYWRIGHT_BASE_IMAGE=mcr.microsoft.com/playwright:v1.64.1-noble@sha256:47b510dd9230bf0b9bfc9b20102241e577ea7a99334ab4c3ca19f19770e9b8ea
ARG VITE_PLUS_VERSION=1.12.0

FROM ${BUN_IMAGE} AS bun
FROM node:26.13.0-bookworm-slim AS node
FROM ${PLAYWRIGHT_BASE_IMAGE}

ARG VITE_PLUS_VERSION

LABEL org.opencontainers.image.source="https://github.com/kenn-io/middleman"

ENV DEBIAN_FRONTEND=noninteractive

COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
COPY --from=node /usr/local/bin/node /usr/local/bin/node

RUN node -e 'if (Number(process.versions.node.split(".")[0]) < 24) process.exit(1)' \
    && bun --version \
    && BUN_INSTALL=/usr/local bun add --global --ignore-scripts "vite-plus@${VITE_PLUS_VERSION}" \
    && vp --version \
    && sed -i \
      -e 's|http://azure.archive.ubuntu.com/ubuntu|https://mirrors.edge.kernel.org/ubuntu|g' \
      -e 's|http://archive.ubuntu.com/ubuntu|https://mirrors.edge.kernel.org/ubuntu|g' \
      -e 's|http://security.ubuntu.com/ubuntu|https://mirrors.edge.kernel.org/ubuntu|g' \
      /etc/apt/sources.list.d/ubuntu.sources \
    && apt-get \
      -o Acquire::Retries=5 \
      -o Acquire::ForceIPv4=true \
      -o Acquire::http::Timeout=30 \
      -o Acquire::https::Timeout=30 \
      update \
    && apt-get \
      -o Acquire::Retries=5 \
      -o Acquire::ForceIPv4=true \
      -o Acquire::http::Timeout=30 \
      -o Acquire::https::Timeout=30 \
      install -y --no-install-recommends ca-certificates poppler-utils tmux \
    && dpkg --compare-versions "$(dpkg-query -W -f='${Version}' ca-certificates)" ge 20260816ubuntu0.24.04.1 \
    && rm -rf /var/lib/apt/lists/*

# The base image's pwuser.
USER 1001:1001
