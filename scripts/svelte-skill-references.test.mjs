import assert from "node:assert/strict";
import { cpSync, mkdtempSync, readFileSync, readdirSync, realpathSync, rmSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join, sep } from "node:path";
import test from "node:test";
import { pathToFileURL } from "node:url";

const require = createRequire(new URL("../frontend/package.json", import.meta.url));
const { marked } = await import(pathToFileURL(require.resolve("marked")));

test("rendered Svelte reference links stay inside the skill or use complete external URLs", (t) => {
  const skill = realpathSync(mkdtempSync(join(tmpdir(), "forge-svelte-")));
  t.after(() => rmSync(skill, { recursive: true, force: true }));
  cpSync(new URL("../skills/svelte-core-bestpractices/", import.meta.url), skill, {
    recursive: true,
    verbatimSymlinks: true,
  });
  const refs = join(skill, "references");
  for (const name of readdirSync(refs, { recursive: true })) {
    if (!name.endsWith(".md")) continue;
    const page = realpathSync(join(refs, name));
    assert.ok(page.startsWith(skill + sep), name);
    marked.walkTokens(marked.lexer(readFileSync(page, "utf8")), (token) => {
      if (token.type !== "link" && token.type !== "image") return;
      const { href } = token;
      const context = `${name}: ${href}`;
      if (URL.canParse(href)) {
        assert.match(href, /^(?:https?:\/\/|mailto:)/i, context);
        return;
      }
      assert.ok(!href.startsWith("/"), context);
      const url = new URL(href, pathToFileURL(page));
      const target = realpathSync(url);
      assert.ok(target.startsWith(skill + sep) && statSync(target).isFile(), context);
      if (url.hash) {
        const fragment = decodeURIComponent(url.hash.slice(1));
        const tokens = marked.lexer(readFileSync(target, "utf8"));
        assert.ok(
          tokens.some(
            (t) =>
              t.type === "heading" &&
              t.text
                .toLowerCase()
                .replace(/[^a-z0-9]+/g, "-")
                .replace(/^-+|-+$/g, "") === fragment,
          ),
          context,
        );
      }
    });
  }
});
