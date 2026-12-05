import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { createGitTestRepository } from "./test-git-fixture.mjs";

test("rejects a temporary directory inside an existing repository", (t) => {
  const outer = createGitTestRepository(t);
  const previousTmpdir = process.env.TMPDIR;
  process.env.TMPDIR = outer.root;
  try {
    assert.throws(() => createGitTestRepository(t), /inside a Git repository or worktree/);
  } finally {
    if (previousTmpdir === undefined) delete process.env.TMPDIR;
    else process.env.TMPDIR = previousTmpdir;
  }
  assert.equal(outer.git("rev-parse", "--show-toplevel").stdout.trim(), path.resolve(outer.root));
});
