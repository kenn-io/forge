import assert from "node:assert/strict";
import { execFile as execFileCallback } from "node:child_process";
import { mkdir, readFile, symlink, writeFile } from "node:fs/promises";
import path from "node:path";
import { promisify } from "node:util";
import { fileURLToPath } from "node:url";
import { test } from "node:test";

import { createGitTestRepository } from "./test-git-fixture.mjs";

const execFile = promisify(execFileCallback);
const scriptPath = path.join(path.dirname(fileURLToPath(import.meta.url)), "context-sync");

async function createContextRoot(t, env = process.env) {
  const repository = createGitTestRepository(t, {
    env,
    prefix: "kenn-forge-context-sync-test-",
  });
  const { root } = repository;
  await mkdir(path.join(root, "context"), { recursive: true });
  await writeFile(
    path.join(root, "AGENTS.md"),
    "# Agent instructions\n\n| When working on | Read |\n| --- | --- |\n| Topic | `context/topic.md` |\n",
  );
  await symlink("AGENTS.md", path.join(root, "CLAUDE.md"));
  await writeFile(path.join(root, "context", "topic.md"), "# Topic\n\n- Rule.\n");
  return repository;
}

test("context sync accepts a valid routed context surface", async (t) => {
  const { env, root } = await createContextRoot(t);

  const result = await execFile(scriptPath, ["--check"], {
    cwd: root,
    env,
  });

  assert.match(result.stdout, /structural check passed/);
});

test("context sync rejects docs/superpowers artifacts", async (t) => {
  const { env, root } = await createContextRoot(t);
  const specs = path.join(root, "docs", "superpowers", "specs");
  await mkdir(specs, { recursive: true });
  await writeFile(path.join(specs, "active-design.md"), "# Active design\n");

  await assert.rejects(execFile(scriptPath, ["--check"], { cwd: root, env }), (error) => {
    assert.match(error.stderr, /docs\/superpowers must remain absent/);
    assert.match(error.stderr, /do not convert them into ADRs/);
    assert.match(error.stderr, /structural check failed/);
    return true;
  });
});

test("context sync rejects unrouted context files", async (t) => {
  const { env, root } = await createContextRoot(t);
  await writeFile(path.join(root, "context", "orphan.md"), "# Orphan\n");

  await assert.rejects(execFile(scriptPath, ["--check"], { cwd: root, env }), (error) => {
    assert.match(error.stderr, /unrouted context file: context\/orphan\.md/);
    return true;
  });
});

test("context sync resolves valid relative markdown links", async (t) => {
  const { env, root } = await createContextRoot(t);
  await mkdir(path.join(root, "docs"), { recursive: true });
  await writeFile(path.join(root, "docs", "guide.md"), "# Guide\n");
  await writeFile(
    path.join(root, "AGENTS.md"),
    "# Agent instructions\n\n| When working on | Read |\n| --- | --- |\n" +
      "| Topic | `context/topic.md` |\n| Other | `context/other.md` |\n",
  );
  await writeFile(path.join(root, "context", "other.md"), "# Other\n");
  await writeFile(
    path.join(root, "context", "topic.md"),
    "# Topic\n\nSee [`other.md`](./other.md#details), [Guide](../docs/guide.md), " +
      "[External](https://example.com/docs/missing-remote.md), and https://example.com/context/other-remote.md.\n",
  );

  const result = await execFile(scriptPath, ["--check"], { cwd: root, env });

  assert.match(result.stdout, /structural check passed/);
});

test("context sync rejects missing relative markdown links", async (t) => {
  const { env, root } = await createContextRoot(t);
  await writeFile(
    path.join(root, "context", "topic.md"),
    "# Topic\n\nSee [`missing.md`](./missing.md) and [Gone](../docs/gone.md#top).\n",
  );

  await assert.rejects(execFile(scriptPath, ["--check"], { cwd: root, env }), (error) => {
    assert.match(error.stderr, /context\/topic\.md links to missing file: \.\/missing\.md/);
    assert.match(error.stderr, /context\/topic\.md links to missing file: \.\.\/docs\/gone\.md/);
    return true;
  });
});

test("context sync rejects context files over the line budget", async (t) => {
  const { env, root } = await createContextRoot(t);
  const lines = Array.from({ length: 251 }, (_, i) => `- Rule ${i + 1}.`).join("\n") + "\n";
  await writeFile(path.join(root, "context", "topic.md"), lines);

  await assert.rejects(execFile(scriptPath, ["--check"], { cwd: root, env }), (error) => {
    assert.match(error.stderr, /context\/topic\.md: 251 lines exceeds the 250-line budget/);
    return true;
  });
});

test("context sync rejects AGENTS.md over the line budget", async (t) => {
  const { env, root } = await createContextRoot(t);
  const header = "# Agent instructions\n\n- `context/topic.md`\n";
  const filler = Array.from({ length: 200 }, (_, i) => `- Rule ${i + 1}.`).join("\n") + "\n";
  await writeFile(path.join(root, "AGENTS.md"), header + filler);

  await assert.rejects(execFile(scriptPath, ["--check"], { cwd: root, env }), (error) => {
    assert.match(error.stderr, /AGENTS\.md: 203 lines exceeds the 200-line budget/);
    return true;
  });
});

test("context sync fixtures ignore inherited hook repository bindings", async (t) => {
  const hostRepository = createGitTestRepository(t, {
    prefix: "kenn-forge-hook-host-test-",
  });
  const hostRoot = hostRepository.root;

  const hostConfigPath = path.join(hostRoot, ".git", "config");
  const originalHostConfig = await readFile(hostConfigPath, "utf8");
  const hookEnv = {
    ...process.env,
    GIT_DIR: path.join(hostRoot, ".git"),
    GIT_WORK_TREE: hostRoot,
  };

  const { env, root } = await createContextRoot(t, hookEnv);
  const result = await execFile(scriptPath, ["--check"], {
    cwd: root,
    env,
  });

  assert.match(result.stdout, /structural check passed/);
  assert.equal(await readFile(hostConfigPath, "utf8"), originalHostConfig);
});
