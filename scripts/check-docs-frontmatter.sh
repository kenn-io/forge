#!/usr/bin/env bash
set -euo pipefail

base=$(git rev-parse --verify --end-of-options "${DOCS_BASE-HEAD}^{commit}")
# Without explicit paths kennlint checks every tracked page, even with -changed.
# Forge serves the embedded MCP guidance verbatim.
if ! git diff --name-only -z --diff-filter=ACMR "$base" -- '*.md' |
  xargs -0 -r go run go.kenn.io/kit/cmd/kennlint@v0.71.0 frontmatter \
    -changed "$base" -exclude internal/mcpserver/guidance.md --; then
  echo 'Add type, title, description and generated, or update generated.by and generated.at for a substantive edit.' >&2
  echo 'See https://github.com/kenn-io/kit/blob/main/docs/adopting-docs.md' >&2
  exit 1
fi
