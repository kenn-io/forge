#!/usr/bin/env bash
set -euo pipefail

# Run roborev e2e tests against a real daemon in Docker.
# Works both locally and in CI.
#
# Required env:
#   ROBOREV_SRC   - path to roborev source checkout
#
# Optional env:
#   ROBOREV_REF   - git ref to build (default: main)
#   ROBOREV_PORT  - host port for daemon (default: 17373)
#   SKIP_BUILD    - set to 1 to skip frontend/server build
#   PLAYWRIGHT_SKIP_SYSTEM_DEPS - set to 1 when Chromium's system packages
#                   are already installed (CI restores them from a cache)

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ROBOREV_REF="${ROBOREV_REF:-main}"
ROBOREV_PORT="${ROBOREV_PORT:-17373}"
TMP_ROOT="$REPO_ROOT/tmp/roborev-e2e"
mkdir -p "$TMP_ROOT"
DB_PATH="$(mktemp "$TMP_ROOT/reviews.XXXXXX")"
ENV_FILE="$(mktemp "$TMP_ROOT/env.XXXXXX")"
FIXTURE_DIR="$(mktemp -d "$TMP_ROOT/managed-clone.XXXXXX")"
FAILED=0

cleanup() {
  echo "--- cleanup ---"
  if [ "$FAILED" -ne 0 ]; then
    cd "$REPO_ROOT/tests/integration" && \
      docker compose --env-file "$ENV_FILE" logs --no-color 2>/dev/null || true
  fi
  cd "$REPO_ROOT/tests/integration" && \
    docker compose --env-file "$ENV_FILE" down -v 2>/dev/null || true
  rm -f "$DB_PATH" "${DB_PATH}-wal" "${DB_PATH}-shm" "$ENV_FILE"
  rm -rf "$FIXTURE_DIR"
}
trap cleanup EXIT
trap 'FAILED=1' ERR

# 1. Build frontend + e2e server (unless SKIP_BUILD=1)
if [ "${SKIP_BUILD:-}" != "1" ]; then
  echo "--- build frontend ---"
  # In CI the e2e-roborev job uses setup-vp (run-install: true), which installs
  # deps before this script runs, and bun is not on PATH there. Only bootstrap
  # locally with bun (the repo package manager) when node_modules is missing.
  if [ ! -x "$REPO_ROOT/node_modules/vite-plus/bin/vp" ]; then
    cd "$REPO_ROOT" && bun install --frozen-lockfile
  fi
  cd "$REPO_ROOT" && node scripts/build-frontend.mjs
  rm -rf "$REPO_ROOT/internal/web/dist"
  cp -r "$REPO_ROOT/frontend/dist" "$REPO_ROOT/internal/web/dist"

  echo "--- build e2e server ---"
  cd "$REPO_ROOT"
  go build -o ./cmd/e2e-server/e2e-server ./cmd/e2e-server
fi

# 2. Seed roborev database
echo "--- seed database ---"
cd "$REPO_ROOT"
go run ./internal/testutil/cmd/seed-roborev -out "$DB_PATH"

# The container must run as the user who owns the mounted files. Rootless Docker
# shows the caller's files as root's, and its root is the caller.
CONTAINER_USER="$(id -u):$(id -g)"
case "$(docker info --format '{{.SecurityOptions}}')" in
  *name=rootless*) CONTAINER_USER=0:0 ;;
esac

# 3. Write env file for docker compose.
# Uses a per-run temp file — never touches tests/integration/.env.
printf 'ROBOREV_SRC=%s\nROBOREV_REF=%s\nROBOREV_DB_PATH=%s\nCOMPOSE_DIR=%s\nROBOREV_PORT=%s\nROBOREV_USER=%s\nROBOREV_FIXTURE_DIR=%s\n' \
  "$ROBOREV_SRC" "$ROBOREV_REF" "$DB_PATH" \
  "$REPO_ROOT/tests/integration" "$ROBOREV_PORT" "$CONTAINER_USER" "$FIXTURE_DIR" \
  > "$ENV_FILE"

# 4. Start roborev daemon in Docker
echo "--- start daemon (ref=$ROBOREV_REF, port=$ROBOREV_PORT) ---"
cd "$REPO_ROOT/tests/integration" && \
  docker compose --env-file "$ENV_FILE" up -d --build --wait

# 5. Verify Forge's managed-clone contract against the real pinned CLI.
echo "--- verify managed-clone init ---"
cd "$REPO_ROOT/tests/integration"
(
  # Keep the host's Git settings, such as commit signing, out of the fixture.
  # A Git hook sets variables such as GIT_DIR, which would point these commands
  # at the caller's checkout.
  # shellcheck disable=SC2046 # one variable name per line
  unset $(git rev-parse --local-env-vars)
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
  source="$FIXTURE_DIR/source"
  clone="$FIXTURE_DIR/clone.git"
  repo="$FIXTURE_DIR/worktree"
  git init -q -b main "$source"
  git -C "$source" config user.name "Forge E2E"
  git -C "$source" config user.email "forge-e2e@example.invalid"
  git -C "$source" commit -q --allow-empty -m initial
  git clone -q --bare "$source" "$clone"
  git -C "$clone" worktree add -q -b forge-e2e "$repo" main
  git_dir="$(git -C "$repo" rev-parse --absolute-git-dir)"
  git -C "$clone" config --file "$git_dir/config.worktree" core.bare false
  git -C "$clone" config extensions.worktreeConfig true
  hooks="$clone/hooks"
  mkdir -p "$hooks"
  printf '#!/bin/sh\n# existing hook\n' > "$hooks/post-commit"
  chmod +x "$hooks/post-commit"
  exclude="$git_dir/forge-roborev-exclude"
  printf '/.roborev/\n' > "$exclude"
  git -C "$repo" config --worktree core.excludesFile "$exclude"

  docker compose --env-file "$ENV_FILE" exec -T --workdir "$repo" roborev \
    roborev --server 127.0.0.1:7373 init --no-daemon
  test -x "$hooks/post-commit"
  test -x "$hooks/post-rewrite"
  grep -Fq "existing hook" "$hooks/post-commit"
  grep -Fiq "roborev post-commit hook" "$hooks/post-commit"
  grep -Fiq "roborev post-rewrite hook" "$hooks/post-rewrite"
  test -z "$(git -C "$repo" status --porcelain)"
  curl -sf "http://127.0.0.1:$ROBOREV_PORT/api/repos" | grep -Fq "$repo"
)

# 6. Install Playwright browsers if needed
echo "--- install playwright ---"
cd "$REPO_ROOT/frontend"
if [ "${PLAYWRIGHT_SKIP_SYSTEM_DEPS:-}" = "1" ]; then
  node node_modules/.bin/playwright install chromium
else
  node node_modules/.bin/playwright install --with-deps chromium
fi

# 7. Run tests — pass env file path so helpers can read it
echo "--- run tests ---"
cd "$REPO_ROOT/frontend"
ROBOREV_ENDPOINT="http://127.0.0.1:$ROBOREV_PORT" \
ROBOREV_ENV_FILE="$ENV_FILE" \
  node node_modules/.bin/playwright test \
  --config=playwright-e2e.config.ts \
  --project=roborev
