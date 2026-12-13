import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createGitTestRepository, isolatedGitEnv } from "./test-git-fixture.mjs";

test("isolates a reset from inherited repository, index, and configuration", (t) => {
  const host = createGitTestRepository(t);
  const fixture = createGitTestRepository(t);
  writeFileSync(path.join(host.root, "file"), "host staged");
  host.git("add", "file");
  writeFileSync(path.join(fixture.root, "file"), "fixture committed");
  fixture.git("add", "file");
  fixture.git("commit", "-m", "fixture");
  writeFileSync(path.join(fixture.root, "file"), "fixture changed");
  const config = path.join(host.scratch, "host.gitconfig");
  writeFileSync(config, "[core]\n  bare = true\n");
  const env = isolatedGitEnv({
    ...process.env,
    GIT_DIR: path.join(host.root, ".git"),
    GIT_WORK_TREE: host.root,
    GIT_INDEX_FILE: path.join(host.root, ".git", "index"),
    GIT_CONFIG_GLOBAL: config,
    GIT_CONFIG_SYSTEM: config,
  });
  execFileSync("git", ["reset", "--hard", "HEAD"], { cwd: fixture.root, env });
  assert.equal(readFileSync(path.join(fixture.root, "file"), "utf8"), "fixture committed");
  assert.equal(readFileSync(path.join(host.root, "file"), "utf8"), "host staged");
  assert.equal(host.git("diff", "--cached", "--name-only").stdout.trim(), "file");
});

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
