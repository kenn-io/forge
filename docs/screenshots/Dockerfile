# Every tool scripts/generate-docs-screenshots.mjs needs, for hosts that have
# only Docker. mise.lock pins Bun and Node.
# Build it from the repository root.
# Trixie's Git 2.47 has for-each-ref --exclude, which the repository browser uses.
FROM jdxcode/mise:2026.12.16@sha256:56408e625c655ac0a9ae581fbfc88f986ac84c2493baa4ece90601d526d872e9 AS mise

FROM golang:1.27.5-trixie
RUN apt-get update && apt-get install -y --no-install-recommends \
    poppler-utils \
    tmux \
    && rm -rf /var/lib/apt/lists/*
COPY --from=mise /usr/local/bin/mise /usr/local/bin/mise
COPY mise.toml mise.lock /opt/forge/
RUN cd /opt/forge && export MISE_DATA_DIR=/opt/mise MISE_TRUSTED_CONFIG_PATHS=/opt/forge && \
    mise install bun node && \
    ln -s "$(mise which bun)" "$(mise which node)" /usr/local/bin/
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
