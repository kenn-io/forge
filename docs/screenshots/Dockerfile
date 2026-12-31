# Every tool scripts/generate-docs-screenshots.mjs needs, for hosts that have
# only Docker. The Bun and Node images follow mise.toml.
# Build it from the repository root.
# Trixie's Git 2.47 has for-each-ref --exclude, which the repository browser uses.
FROM oven/bun:1.4.4@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d AS bun

FROM node:26.13.0-bookworm-slim AS node

FROM golang:1.27.5-trixie
RUN apt-get update && apt-get install -y --no-install-recommends \
    poppler-utils \
    tmux \
    && rm -rf /var/lib/apt/lists/*
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
COPY --from=node /usr/local/bin/node /usr/local/bin/node
ENV PLAYWRIGHT_BROWSERS_PATH=/ms-playwright
# bun.lock pins Playwright. Install the packages only to fetch its browser.
WORKDIR /opt/forge
COPY package.json bun.lock bunfig.toml ./
COPY frontend/package.json frontend/
COPY packages/github-app-ui/package.json packages/github-app-ui/
COPY patches patches
RUN bun install --frozen-lockfile --ignore-scripts && \
    node node_modules/.bin/playwright install --with-deps chromium && \
    chmod -R a+rX /ms-playwright && rm -rf node_modules */node_modules packages/*/node_modules /root/.bun
WORKDIR /
RUN useradd --uid 1000 --create-home docs
USER 1000:1000
