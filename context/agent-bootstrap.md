---
type: Reference
title: "Agent Bootstrap"
description: "Guidance for committed repository hooks that bootstrap frontend dependencies at session start."
generated: { by: claude-code/claude-opus-5-5, at: "2026-10-29T14:17:55Z" }
---

# Agent Bootstrap

Use this document only for committed repository hooks that bootstrap frontend
dependencies at session start. For kenn-forge's user-level lifecycle-hook relay
or generated launch context, read [`workspace-apis.md`](./workspace-apis.md).

Repo-controlled `SessionStart` hooks may bootstrap frontend dependencies when
local tooling cannot run without them. This reduces execution surface but does
not fully protect a runner that blindly trusts changed hook configuration
(`.claude/settings.json:8`, `.codex/hooks.json:8`).

- Preserve bootstrap and activity hooks when fixing repeated trust prompts;
  reuse approvals instead of removing registrations or bypassing review.
- Keep the bootstrap command self-contained in the hook definition; do not
  delegate to branch-controlled helper scripts or Makefile targets.
- When installation is required, use a frozen lockfile with lifecycle scripts
  disabled through `--ignore-scripts`, then verify the local Vite+ entrypoint
  exists.
