import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { createGitTestRepository } from "./test-git-fixture.mjs";

const script = fileURLToPath(new URL("./check-docs-frontmatter.sh", import.meta.url));

test("frontmatter checks only changed pages against the requested base", (t) => {
  const { env, git, root } = createGitTestRepository(t);
  function check(base = "HEAD") {
    const result = spawnSync("bash", [script], {
      cwd: root,
      env: { ...env, DOCS_BASE: base },
      encoding: "utf8",
    });
    if (result.error) throw result.error;
    return result;
  }

  const page = `---
type: Guide
title: Setup
description: Set up a project.
generated: { by: human:editor, at: "2026-01-01T12:00:00Z" }
---
Start here.
`;
  const guide = path.join(root, "setup guide.md");
  writeFileSync(guide, page);
  writeFileSync(path.join(root, "legacy.md"), "# Legacy\n");
  git("add", "setup guide.md", "legacy.md");
  git("commit", "-m", "base");
  const base = git("rev-parse", "HEAD").stdout.trim();
  assert.equal(check().status, 0);
  assert.notEqual(check("invalid-base").status, 0);

  writeFileSync(path.join(root, "-new.md"), "# Missing header\n");
  git("add", "--", "-new.md");
  assert.match(check().stderr, /-new.md: missing opening/);
  git("mv", "--", "-new.md", "README.md");
  writeFileSync(guide, page.replace("Start here", "Start\nhere"));
  const formatted = check();
  assert.equal(formatted.status, 0, formatted.stderr);

  writeFileSync(guide, page.replace("Start here", "Start elsewhere"));
  git("add", "setup guide.md");
  git("commit", "-m", "edit");
  assert.match(check(base).stderr, /setup guide.md: content changed without a later generated.at/);
});
