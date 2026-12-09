import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdir, readFile, readdir, writeFile } from "node:fs/promises";
import path from "node:path";
import { test } from "node:test";

import { createGitTestRepository } from "./test-git-fixture.mjs";

const assets = ["first-workflow.svg", "second-workflow.svg"];

async function createDocsAssetsRepository(t) {
  const repository = createGitTestRepository(t, {
    prefix: "kenn-forge-docs-assets-test-",
  });
  await writeFile(path.join(repository.root, "README.md"), "fixture\n");
  repository.git("add", "README.md");
  repository.git("commit", "-m", "fixture");
  const manifest = path.join(repository.scratch, "docs-assets-test.txt");
  await writeFile(manifest, `${assets.join("\n")}\n`);
  return { ...repository, manifest };
}

function svg(title) {
  return `<svg><title>${title}</title></svg>\n`;
}

// Commit a generation to the docs-assets orphan branch and return its SHA.
async function commitGeneration(repository, contents) {
  const { git, root } = repository;
  const exists = git("branch", "--list", "docs-assets").stdout.trim() !== "";
  if (exists) {
    git("checkout", "docs-assets");
  } else {
    git("checkout", "--orphan", "docs-assets");
    git("rm", "-rf", ".");
  }
  for (const [asset, content] of Object.entries(contents)) {
    await writeFile(path.join(root, asset), content);
  }
  git("add", ".");
  git("commit", "-m", "assets");
  const commit = git("rev-parse", "HEAD").stdout.trim();
  git("checkout", "main");
  return commit;
}

function addFixtureRemote(repository) {
  const remote = path.join(repository.scratch, "remote.git");
  repository.git("clone", "--bare", repository.root, remote);
  repository.git("remote", "add", "fixture-origin", remote);
  return remote;
}

async function writeCurrentGeneration(root) {
  const destination = path.join(root, "docs", "assets", "generated");
  await mkdir(destination, { recursive: true });
  await writeFile(path.join(destination, "current.svg"), "current generation\n");
  return destination;
}

function sync(repository, extraEnv = {}) {
  return spawnSync("bash", ["scripts/sync-docs-assets.sh"], {
    cwd: path.resolve("."),
    encoding: "utf8",
    env: {
      ...repository.env,
      DOCS_ASSETS_REPO_ROOT: repository.root,
      DOCS_ASSETS_MANIFEST: repository.manifest,
      DOCS_ASSETS_REMOTE: "missing-remote",
      DOCS_ASSETS_ARCHIVE_URL: "http://127.0.0.1:1/unavailable",
      ...extraEnv,
    },
  });
}

async function syncedAsset(destination, asset) {
  return readFile(path.join(destination, asset), "utf8");
}

test("asset sync publishes the remote branch tip instead of stale local refs", async (t) => {
  const repository = await createDocsAssetsRepository(t);
  const { git, root } = repository;

  const reviewed = await commitGeneration(repository, {
    [assets[0]]: svg("older generation"),
    [assets[1]]: svg(assets[1]),
  });
  addFixtureRemote(repository);
  const tip = await commitGeneration(repository, { [assets[0]]: svg("accepted tip") });
  git("push", "fixture-origin", "docs-assets");
  // Leave the local branch and remote-tracking ref at the older generation.
  git("branch", "-f", "docs-assets", reviewed);
  git("update-ref", "refs/remotes/fixture-origin/docs-assets", reviewed);

  const destination = path.join(root, "docs", "assets", "generated");
  await mkdir(destination, { recursive: true });
  await writeFile(path.join(destination, "stale.svg"), "stale\n");

  const result = sync(repository, { DOCS_ASSETS_REMOTE: "fixture-origin" });
  assert.equal(result.status, 0, result.stderr || result.stdout);
  assert.match(result.stdout, new RegExp(`fixture-origin/docs-assets@${tip}`));
  assert.deepEqual((await readdir(destination)).filter((entry) => entry.endsWith(".svg")).sort(), assets);
  assert.equal(await syncedAsset(destination, assets[0]), svg("accepted tip"));
  assert.equal((await syncedAsset(destination, ".docs-assets.ref")).trim(), tip);
  const generationManifest = await syncedAsset(destination, ".docs-assets.synced");
  assert.match(generationManifest, /first-workflow\.svg/);
  assert.match(generationManifest, /second-workflow\.svg/);
});

test("asset sync uses the local docs-assets branch only when asked", async (t) => {
  const repository = await createDocsAssetsRepository(t);
  const { root } = repository;

  await commitGeneration(repository, { [assets[0]]: svg("published"), [assets[1]]: svg(assets[1]) });
  addFixtureRemote(repository);
  const local = await commitGeneration(repository, { [assets[0]]: svg("unpublished local") });
  const destination = path.join(root, "docs", "assets", "generated");

  const remoteResult = sync(repository, { DOCS_ASSETS_REMOTE: "fixture-origin" });
  assert.equal(remoteResult.status, 0, remoteResult.stderr || remoteResult.stdout);
  assert.equal(await syncedAsset(destination, assets[0]), svg("published"));

  const localResult = sync(repository, {
    DOCS_ASSETS_REMOTE: "fixture-origin",
    DOCS_ASSETS_USE_LOCAL_BRANCH: "1",
  });
  assert.equal(localResult.status, 0, localResult.stderr || localResult.stdout);
  assert.match(localResult.stdout, new RegExp(`local branch docs-assets@${local}`));
  assert.equal(await syncedAsset(destination, assets[0]), svg("unpublished local"));
});

test("asset sync downloads the branch archive when the build has no Git checkout", async (t) => {
  const repository = await createDocsAssetsRepository(t);
  const tip = await commitGeneration(repository, { [assets[0]]: svg("archived tip"), [assets[1]]: svg(assets[1]) });
  const archive = path.join(repository.scratch, "docs-assets.tar.gz");
  repository.git("archive", "--format=tar.gz", "--prefix=forge-docs-assets/", "-o", archive, "docs-assets");
  // Vercel receives an upload without .git, so the build root is a plain directory.
  const upload = path.join(repository.scratch, "upload");
  await mkdir(upload);

  const result = sync(
    { ...repository, root: upload },
    { DOCS_ASSETS_ARCHIVE_URL: `file://${archive}` },
  );
  assert.equal(result.status, 0, result.stderr || result.stdout);
  assert.match(result.stdout, new RegExp(`docs-assets archive@${tip}`));
  const destination = path.join(upload, "docs", "assets", "generated");
  assert.equal(await syncedAsset(destination, assets[0]), svg("archived tip"));
  assert.equal((await syncedAsset(destination, ".docs-assets.ref")).trim(), tip);
});

test("asset sync leaves the current generation intact when the branch archive is incomplete", async (t) => {
  const repository = await createDocsAssetsRepository(t);
  await commitGeneration(repository, { [assets[0]]: svg(assets[0]) });
  const archive = path.join(repository.scratch, "docs-assets.tar.gz");
  repository.git("archive", "--format=tar.gz", "--prefix=forge-docs-assets/", "-o", archive, "docs-assets");
  const upload = path.join(repository.scratch, "upload");
  await mkdir(upload);
  const destination = await writeCurrentGeneration(upload);

  const result = sync({ ...repository, root: upload }, { DOCS_ASSETS_ARCHIVE_URL: `file://${archive}` });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /archive is incomplete; missing second-workflow\.svg/);
  assert.equal(await syncedAsset(destination, "current.svg"), "current generation\n");
});

test("asset sync rejects an unsafe SVG at the branch tip without replacing the current generation", async (t) => {
  const repository = await createDocsAssetsRepository(t);

  await commitGeneration(repository, {
    [assets[0]]: '<svg><script>alert("unsafe")</script></svg>\n',
    [assets[1]]: svg(assets[1]),
  });
  addFixtureRemote(repository);
  const destination = await writeCurrentGeneration(repository.root);

  const result = sync(repository, { DOCS_ASSETS_REMOTE: "fixture-origin" });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /unsafe SVG/);
  assert.equal(await syncedAsset(destination, "current.svg"), "current generation\n");
});

test("asset sync leaves the current generation intact when the fetched branch is incomplete", async (t) => {
  const repository = await createDocsAssetsRepository(t);

  await commitGeneration(repository, { [assets[0]]: svg(assets[0]) });
  addFixtureRemote(repository);
  const destination = await writeCurrentGeneration(repository.root);

  const result = sync(repository, { DOCS_ASSETS_REMOTE: "fixture-origin" });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /incomplete/);
  assert.equal(await syncedAsset(destination, "current.svg"), "current generation\n");
});
