#!/usr/bin/env sh

set -eu

mkdir -p internal/web/dist tmp/logs
if [ -z "$(find internal/web/dist -mindepth 1 -print -quit 2>/dev/null)" ]; then
  printf 'ok\n' > internal/web/dist/stub.html
fi

air_config=".air.toml"
case "$(uname -s)" in
  CYGWIN* | MINGW* | MSYS*) air_config=".air.windows.toml" ;;
esac

printf 'backend debug log: %s\n' "${KENN_FORGE_LOG_FILE:-tmp/logs/backend-dev.log}"
printf 'backend console log level: %s\n' "${KENN_FORGE_LOG_STDERR_LEVEL:-info}"
printf 'tail with: tail -F %s\n' "${KENN_FORGE_LOG_FILE:-tmp/logs/backend-dev.log}"

export KENN_FORGE_LOG_LEVEL="${KENN_FORGE_LOG_LEVEL:-debug}"
export KENN_FORGE_LOG_FILE="${KENN_FORGE_LOG_FILE:-tmp/logs/backend-dev.log}"
export KENN_FORGE_LOG_STDERR_LEVEL="${KENN_FORGE_LOG_STDERR_LEVEL:-info}"
export KENN_FORGE_DEV_RESTART=1

if ! command -v air >/dev/null 2>&1; then
  printf 'air not found. Start this stack with: make dev-ephemeral\n' >&2
  exit 1
fi

if [ -n "${KENN_FORGE_CONFIG:-}" ]; then
  exec air -c "$air_config" -- serve -config "$KENN_FORGE_CONFIG" ${BACKEND_ARGS:-}
else
  exec air -c "$air_config" -- serve ${BACKEND_ARGS:-}
fi
