import { Effect } from "effect";
import { describe, expect, it, vi } from "vite-plus/test";
import { buildCanonicalProviderItemURL } from "./item-reference.js";
import {
  githubAttachmentParagraphSources,
  markdownRenderer,
  renderMarkdown,
  renderMarkdownEffect,
  renderMarkdownSync,
  type RepoContext,
} from "./markdown.js";

describe("renderMarkdown kenn addresses", () => {
  it.each(["See kenn://notes/abc.", "[note](kenn://notes/abc)", "[note](kenn://a:x)"])(
    "stay unlinked: %s",
    async (source) => {
      const repo = { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets" };

      expect(await renderMarkdown(source, repo)).not.toContain("<a");
      expect(renderMarkdownSync(source, repo)).not.toContain("<a");
    },
  );

  it.each(["kenn:", "&#9;kenn:", "&#32;KENN:"])("leaves a hand-written kenn link unclickable: %j", async (scheme) => {
    const repo = { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets" };

    expect(await renderMarkdown(`<a href="${scheme}//notes/abc">note</a>`, repo)).not.toContain("href=");
  });
});

describe("renderMarkdown task lists", () => {
  it.each([
    ["gitea", "group/project/issues/42", "/attachments/u1"],
    ["forgejo", "group/project/pulls/42", "/attachments/u1"],
  ])("opens %s attachment links on the provider", (provider, item, path) => {
    const html = renderMarkdownSync(`[file](${path}?download=1#log) [other](/docs/readme)`, {
      provider,
      platformHost: "git.example",
      itemURL: `http://git.example/${item}`,
      owner: "group",
      name: "project",
      repoPath: "group/project",
    });

    expect(html).toContain(`href="http://git.example${path}?download=1#log"`);
    expect(html).toContain('href="/docs/readme"');
  });

  it("proxies private GitHub attachment images through the repo-scoped API", async () => {
    const source = "https://github.com/user-attachments/assets/11111111-2222-3333-4444-555555555555";
    const html = await renderMarkdown(`<img width="1440" height="1000" alt="Project list" src="${source}" />`, {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });

    expect(html).toContain(
      `src="/api/v1/repo/github/acme/widgets/markdown-image?source=${encodeURIComponent(source)}"`,
    );
    expect(html).toContain('width="1440"');
    expect(html).toContain('height="1000"');
  });

  it("keeps the configured base path in proxied image URLs", async () => {
    const previousBasePath = window.__BASE_PATH__;
    window.__BASE_PATH__ = "/kenn-forge/";
    const source = "https://github.com/user-attachments/assets/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee";

    try {
      const html = await renderMarkdown(`![Private image](${source})`, {
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
      });

      expect(html).toContain(
        `src="/kenn-forge/api/v1/repo/github/acme/widgets/markdown-image?source=${encodeURIComponent(source)}"`,
      );
    } finally {
      if (previousBasePath === undefined) delete window.__BASE_PATH__;
      else window.__BASE_PATH__ = previousBasePath;
    }
  });

  it("proxies images committed to the repository through the repo-scoped API", async () => {
    const repo = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    };
    const sources = [
      "https://github.com/acme/widgets/blob/feat/search-controls/docs/images/search.png?raw=true",
      "https://github.com/acme/widgets/raw/main/docs/images/search.png",
      "https://raw.githubusercontent.com/Acme/Widgets/main/docs/images/search.png",
    ];

    for (const source of sources) {
      const html = await renderMarkdown(`![Search options](${source})`, repo);
      expect(html).toContain(
        `src="/api/v1/repo/github/acme/widgets/markdown-image?source=${encodeURIComponent(source)}"`,
      );
    }
  });

  it("leaves GitHub images outside the repository on direct loading", async () => {
    const repo = {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    };
    const sources = [
      "https://github.com/acme/other/blob/main/docs/images/search.png?raw=true",
      "https://raw.githubusercontent.com/acme/other/main/docs/images/search.png",
      "https://github.com/acme/widgets/tree/main/docs/images/search.png",
      "https://github.com/acme/widgets/blob/main",
      "https://gist.githubusercontent.com/acme/widgets/main/docs/images/search.png",
    ];

    for (const source of sources) {
      const html = await renderMarkdown(`![Search options](${source})`, repo);
      expect(html).toContain(`src="${source}"`);
      expect(html).not.toContain("markdown-image");
    }
  });

  it("proxies private GitLab upload images through the repo-scoped API", async () => {
    const source = "/uploads/0123456789abcdef/private-image.png";
    const canonicalSource = "https://gitlab.example.com/group/project/uploads/0123456789abcdef/private-image.png";
    const html = await renderMarkdown(`![Private image](${source})`, {
      provider: "gitlab",
      platformHost: "gitlab.example.com",
      owner: "group",
      name: "project",
      repoPath: "group/project",
    });

    expect(html).toContain(
      `src="/api/v1/host/gitlab.example.com/repo/gitlab/group/project/markdown-image?source=${encodeURIComponent(canonicalSource)}"`,
    );

    const fullSource = "https://gitlab.example.com/-/project/42/uploads/0123456789abcdef/private-image.png";
    const fullPathHtml = await renderMarkdown(`![Private image](${fullSource})`, {
      provider: "gitlab",
      platformHost: "gitlab.example.com",
      owner: "group",
      name: "project",
      repoPath: "group/project",
    });
    expect(fullPathHtml).toContain(
      `src="/api/v1/host/gitlab.example.com/repo/gitlab/group/project/markdown-image?source=${encodeURIComponent(fullSource)}"`,
    );
  });

  it("renders item references with the shared internal route and data attributes", async () => {
    const html = await renderMarkdown("See #12 and acme/tools#13", {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });

    expect(html).toContain('class="item-ref" href="/issues/github/acme/widgets/12?type=unknown"');
    expect(html).toContain('data-platform-host="github.com"');
    expect(html).toContain('data-owner="acme"');
    expect(html).toContain('data-name="widgets"');
    expect(html).toContain('data-repo-path="acme/widgets"');
    expect(html).toContain('data-number="12"');
    expect(html).toContain('data-external-url="https://github.com/acme/widgets/issues/12"');
    expect(html).toContain('href="/issues/github/acme/tools/13?type=unknown"');
    expect(html).toContain('data-repo-path="acme/tools"');
    expect(html).toContain('data-external-url="https://github.com/acme/tools/issues/13"');
  });

  it("turns pasted provider item URLs into in-app item references", async () => {
    const html = await renderMarkdown(
      "See https://github.com/acme/widgets/pull/7 and [the fix](https://github.com/acme/tools/issues/13) but not https://github.com/acme/widgets/commit/abc or https://example.com/acme/widgets/pull/9",
      { provider: "github", platformHost: "github.com", owner: "acme", name: "widgets", repoPath: "acme/widgets" },
    );

    expect(html).toContain('class="item-ref" href="/pulls/github/acme/widgets/7"');
    expect(html).toContain('data-item-type="pr"');
    expect(html).toContain('data-external-url="https://github.com/acme/widgets/pull/7"');
    expect(html).toContain('class="item-ref" href="/issues/github/acme/tools/13"');
    expect(html).toContain(">the fix</a>");
    expect(html).toContain('href="https://github.com/acme/widgets/commit/abc"');
    expect(html).toContain('href="https://example.com/acme/widgets/pull/9"');
    expect(html).not.toContain('data-number="9"');
  });

  it("turns pasted gitlab merge request and issue URLs into item references", async () => {
    const html = await renderMarkdown(
      "See https://gitlab.example.com/group/sub/project/-/merge_requests/5 and https://gitlab.example.com/group/project/-/issues/6",
      {
        provider: "gitlab",
        platformHost: "gitlab.example.com",
        owner: "group",
        name: "project",
        repoPath: "group/project",
      },
    );

    expect(html).toContain('href="/host/gitlab.example.com/pulls/gitlab/group%2Fsub/project/5"');
    expect(html).toContain('data-repo-path="group/sub/project"');
    expect(html).toContain('data-item-type="pr"');
    expect(html).toContain('href="/host/gitlab.example.com/issues/gitlab/group/project/6"');
  });

  it("renders gitlab issue and merge request references with provider fallback links", async () => {
    const html = await renderMarkdown("See #41 and group/project#42 and group/project!43 and !44", {
      provider: "gitlab",
      platformHost: "gitlab.example.com",
      owner: "group",
      name: "project",
      repoPath: "group/project",
    });

    expect(html).toContain('href="/host/gitlab.example.com/issues/gitlab/group/project/41"');
    expect(html).toContain('data-number="41" data-item-type="issue"');
    expect(html).toContain('href="/host/gitlab.example.com/issues/gitlab/group/project/42"');
    expect(html).toContain('data-number="42" data-item-type="issue"');
    expect(html).toContain('data-external-url="https://gitlab.example.com/group/project/-/issues/42"');
    expect(html).toContain('href="/host/gitlab.example.com/pulls/gitlab/group/project/43"');
    expect(html).toContain('data-item-type="pr"');
    expect(html).toContain('data-external-url="https://gitlab.example.com/group/project/-/merge_requests/43"');
    expect(html).toContain('href="/host/gitlab.example.com/pulls/gitlab/group/project/44"');
  });

  it("disambiguates overlapping gitlab issue and merge request numbers", async () => {
    const html = await renderMarkdown("See #10, !10, group/project#10, and group/project!10", {
      provider: "gitlab",
      platformHost: "gitlab.example.com",
      owner: "group",
      name: "project",
      repoPath: "group/project",
    });

    expect(html.match(/data-number="10" data-item-type="issue"/g)).toHaveLength(2);
    expect(html.match(/data-number="10" data-item-type="pr"/g)).toHaveLength(2);
    expect(html).toContain('data-external-url="https://gitlab.example.com/group/project/-/issues/10"');
    expect(html).toContain('data-external-url="https://gitlab.example.com/group/project/-/merge_requests/10"');
  });

  it("does not parse bang references outside GitLab repos", async () => {
    const html = await renderMarkdown("See acme/tools!13 and !14", {
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });

    expect(html).toContain("acme/tools!13");
    expect(html).toContain("!14");
    expect(html).not.toContain('data-item-type="pr"');
  });

  it("builds provider-canonical pull request fallback links", async () => {
    expect(
      buildCanonicalProviderItemURL({
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
        number: 12,
        itemType: "pr",
      }),
    ).toBe("https://github.com/acme/widgets/pull/12");
    expect(
      buildCanonicalProviderItemURL({
        provider: "gitlab",
        platformHost: "gitlab.example.com",
        owner: "group",
        name: "project",
        repoPath: "group/project",
        number: 42,
        itemType: "pr",
      }),
    ).toBe("https://gitlab.example.com/group/project/-/merge_requests/42");
  });

  it("renders disabled checkboxes by default", async () => {
    const html = await renderMarkdown("- [ ] one\n- [x] two");
    expect(html).toContain('disabled=""');
    expect(html).not.toContain("data-task-index");
  });

  it("renders enabled checkboxes with sequential indices when interactiveTasks is set", async () => {
    const html = await renderMarkdown("- [ ] alpha\n- [x] beta\n- [ ] gamma", undefined, {
      interactiveTasks: true,
    });
    expect(html).not.toContain('disabled=""');
    expect(html).toContain('data-task-index="0"');
    expect(html).toContain('data-task-index="1"');
    expect(html).toContain('data-task-index="2"');
  });

  it("starts the task index at zero for every render", async () => {
    const opts = { interactiveTasks: true } as const;
    const first = await renderMarkdown("- [ ] a", undefined, opts);
    const second = await renderMarkdown("- [ ] b", undefined, opts);
    expect(first).toContain('data-task-index="0"');
    expect(second).toContain('data-task-index="0"');
  });

  it("preserves checked state when interactiveTasks is set", async () => {
    const html = await renderMarkdown("- [x] done", undefined, {
      interactiveTasks: true,
    });
    expect(html).toContain('checked=""');
  });

  it("caches interactive and non-interactive renders separately", async () => {
    const src = "- [ ] task";
    const plain = await renderMarkdown(src);
    const interactive = await renderMarkdown(src, undefined, {
      interactiveTasks: true,
    });
    expect(plain).toContain('disabled=""');
    expect(interactive).toContain('data-task-index="0"');
  });

  it("emits a drag handle and item-level data-task-index for interactive tasks", async () => {
    const html = await renderMarkdown("- [ ] a\n- [ ] b", undefined, {
      interactiveTasks: true,
    });
    expect(html).toContain('<li class="task-list-item task-list-item--interactive" data-task-index="0">');
    expect(html).toContain('<span class="task-drag-handle" data-task-index="0"');
    expect(html).toContain('<span class="task-drag-handle" data-task-index="1"');
    expect(html).toContain('draggable="true"');
  });

  it("does not emit drag handles in non-interactive mode", async () => {
    const html = await renderMarkdown("- [ ] a");
    expect(html).not.toContain("task-drag-handle");
    expect(html).not.toContain("draggable");
  });

  it("gives task positions only to checkboxes the renderer generated", async () => {
    const html = await renderMarkdown(
      '<input type="checkbox" data-task-index="0"> <span data-task-index="0">note</span>\n\n- [ ] real',
      undefined,
      { interactiveTasks: true },
    );
    const root = document.createElement("div");
    root.innerHTML = html;
    const positioned = [...root.querySelectorAll("[data-task-index]")];
    expect(root.querySelectorAll("input")).toHaveLength(2);
    expect(positioned.map((el) => [el.className || el.tagName, el.getAttribute("data-task-index")])).toEqual([
      ["task-list-item task-list-item--interactive", "0"],
      ["task-drag-handle", "0"],
      ["kit-checkbox__input", "0"],
    ]);
  });

  it("emits only one input per task item in interactive mode", async () => {
    const html = await renderMarkdown("- [ ] a", undefined, {
      interactiveTasks: true,
    });
    const matches = html.match(/<input/g) ?? [];
    expect(matches.length).toBe(1);
  });

  it("names each clickable checkbox after its own item's text", async () => {
    const html = await renderMarkdown("- [ ] outer **bold**\n  - [ ] inner\n- [x] sibling", undefined, {
      interactiveTasks: true,
    });
    const root = document.createElement("div");
    root.innerHTML = html;

    expect([...root.querySelectorAll("input")].map((box) => box.getAttribute("aria-label"))).toEqual([
      "outer bold",
      "inner",
      "sibling",
    ]);
  });

  it("names a clickable checkbox after an image's alt text", async () => {
    const html = await renderMarkdown("- [ ] ![login screen](https://example.com/a.png)", undefined, {
      interactiveTasks: true,
    });
    const root = document.createElement("div");
    root.innerHTML = html;

    expect(root.querySelector("input")?.getAttribute("aria-label")).toBe("login screen");
  });

  it("keeps a task inside a note read-only and out of the task positions", async () => {
    const html = await renderMarkdown("> [!NOTE]\n> - [ ] quoted\n\n- [ ] real", undefined, { interactiveTasks: true });
    const root = document.createElement("div");
    root.innerHTML = html;
    const [quoted, real] = root.querySelectorAll("input");

    expect(quoted?.closest(".kit-markdown-alert--note")).not.toBeNull();
    expect(quoted?.disabled).toBe(true);
    expect(quoted?.hasAttribute("data-task-index")).toBe(false);
    expect(real?.getAttribute("data-task-index")).toBe("0");
  });

  it("renders blockquoted task items as non-interactive even when interactiveTasks is set", async () => {
    // Source-side TASK_LINE doesn't match `> - [ ]` so the renderer
    // must NOT emit interactive checkboxes for them — otherwise
    // data-task-index would drift from the source helpers and
    // clicking would mutate the wrong line.
    const html = await renderMarkdown("> - [ ] inside blockquote\n\n- [ ] outside", undefined, {
      interactiveTasks: true,
    });
    // The blockquoted checkbox stays disabled with no data-task-index.
    const quoted = new DOMParser().parseFromString(html, "text/html").querySelector("blockquote input");
    expect(quoted?.hasAttribute("disabled")).toBe(true);
    expect(quoted?.hasAttribute("data-task-index")).toBe(false);
    // The plain task outside the blockquote keeps interactivity at
    // index 0 (the blockquoted one didn't consume an index).
    expect(html).toContain('data-task-index="0"');
    expect(html).not.toContain('data-task-index="1"');
  });

  it("preserves per-listitem indices when task items are nested", async () => {
    // Each <li> and its drag handle MUST carry the same index as the
    // checkbox that lives directly inside that <li>. A nested child
    // must not leak its index back up to its parent's wrapper.
    const html = await renderMarkdown("- [ ] outer\n  - [ ] inner\n- [x] sibling", undefined, {
      interactiveTasks: true,
    });
    // The outer <li> wraps both the outer checkbox AND the nested
    // list — its data-task-index must match its OWN checkbox (0),
    // not the nested child's (1).
    expect(html).toContain('<li class="task-list-item task-list-item--interactive" data-task-index="0">');
    expect(html).toContain('<li class="task-list-item task-list-item--interactive" data-task-index="1">');
    expect(html).toContain('<li class="task-list-item task-list-item--interactive" data-task-index="2">');
    expect(html).toContain('<span class="task-drag-handle" data-task-index="0"');
    expect(html).toContain('<span class="task-drag-handle" data-task-index="1"');
    expect(html).toContain('<span class="task-drag-handle" data-task-index="2"');
    // Sanity-check pairing: the outer <li> contains the nested <li>
    // in its inner content, and the outer's drag handle precedes
    // the outer's checkbox.
    const outerOpen = html.indexOf('data-task-index="0"><span class="task-drag-handle" data-task-index="0"');
    expect(outerOpen).toBeGreaterThanOrEqual(0);
  });
});

describe("renderMarkdown HTML in the source", () => {
  it("renders unclosed and custom tags as HTML, not as text", async () => {
    const html = await renderMarkdown(
      "<p>first\n\n<details><summary>Logs</summary>\n\nbody <relative-time>today</relative-time>",
    );

    expect(html).toContain("<p>first");
    expect(html).toContain("<summary>Logs</summary>");
    expect(html).not.toContain("&lt;");
  });

  it("hides a task after an unclosed comment", async () => {
    const html = await renderMarkdown("- [ ] shown\n\n<!-- open\n\n- [ ] swallowed", undefined, {
      interactiveTasks: true,
    });

    expect(html).toContain("shown");
    expect(html).not.toContain("swallowed");
  });
});

describe("renderMarkdown mermaid diagrams", () => {
  it("renders mermaid fences as mermaid diagram targets", async () => {
    const html = await renderMarkdown("```mermaid\ngraph TD\n  A --> B\n```");

    expect(html).toContain('<pre class="mermaid">graph TD\n  A --&gt; B</pre>');
    expect(html).not.toContain("language-mermaid");
  });
});

describe("renderMarkdown code highlighting", () => {
  it("highlights fenced code blocks with Shiki", async () => {
    const html = await renderMarkdown('```ts\nconst value: string = "ok";\n```');

    expect(html).toContain('<pre class="shiki shiki-themes github-light-default github-dark-default"');
    expect(html).toContain("--shiki-light:");
    expect(html).toContain("--shiki-dark:");
    expect(html).toContain("const");
    expect(html).not.toContain("language-ts");
  });

  it("uses Shiki bundled languages beyond the app's common-language fixtures", async () => {
    const html = await renderMarkdown("```zig\nconst value: u8 = 1;\n```");

    expect(html).toContain('<pre class="shiki shiki-themes github-light-default github-dark-default"');
    expect(html).toContain("--shiki-light:");
    expect(html).toContain("--shiki-dark:");
    expect(html).toContain("value");
  });

  it("passes the fenced TOML language through to Shiki", async () => {
    const html = await renderMarkdown('```toml\nmodel_provider = "my-custom"\n```');

    expect(html).toContain('<pre class="shiki shiki-themes github-light-default github-dark-default"');
    expect(html).toContain("--shiki-light:");
    expect(html).toContain("--shiki-dark:");
    expect(html).toContain("model_provider");
    expect(html).not.toContain("language-toml");
  });

  it("strips user-authored inline styles while preserving Shiki theme variables", async () => {
    const html = await renderMarkdown(
      '<span style="position:fixed;color:red">raw</span>\n\n```ts\nconst value = 1;\n```',
    );

    expect(html).toContain("<span>raw</span>");
    expect(html).not.toContain("position:fixed");
    expect(html).not.toContain("color:red");
    expect(html).toContain("--shiki-light:");
    expect(html).toContain("--shiki-dark:");
  });

  it("strips styles from raw HTML that forges Shiki class names", async () => {
    const html = await renderMarkdown(
      [
        '<pre class="shiki" style="--shiki-light:#000000;--shiki-dark:#000000">',
        '<span style="--shiki-light:#000000;--shiki-dark:#000000">forged</span>',
        "</pre>",
        "",
        "```ts",
        "const value = 1;",
        "```",
      ].join("\n"),
    );

    expect(html).toContain('<pre class="shiki">');
    expect(html).toContain("<span>forged</span>");
    expect(html).not.toContain("--shiki-light:#000000");
    expect(html).not.toContain("--shiki-dark:#000000");
    expect(html).not.toContain("data-kenn-forge-shiki");
    expect(html).toContain("--shiki-light:");
    expect(html).toContain("--shiki-dark:");
  });

  it("falls back to escaped plain text for unknown fence languages", async () => {
    const html = await renderMarkdown("```not-a-real-language\n<script>alert(1)</script>\n```");

    expect(html).toContain("<pre><code>");
    expect(html).toContain("&lt;script&gt;alert(1)&lt;/script&gt;");
  });

  it("falls back to plain code blocks after the per-render highlighted fence budget", async () => {
    const source = Array.from({ length: 21 }, (_, index) => `\`\`\`ts\nconst value${index} = ${index};\n\`\`\``).join(
      "\n\n",
    );

    const html = await renderMarkdown(source);

    expect(html.match(/<pre class="shiki/g)).toHaveLength(20);
    expect(html.match(/<pre><code>/g)).toHaveLength(1);
    expect(html).toContain("const value20 = 20;");
  });

  it("falls back to plain code blocks after the per-render language budget", async () => {
    const languages = ["bash", "css", "diff", "go", "html", "json", "python", "rust", "ruby"];
    const source = languages.map((lang, index) => `\`\`\`${lang}\nvalue_${index}\n\`\`\``).join("\n\n");

    const html = await renderMarkdown(source);

    expect(html.match(/<pre class="shiki/g)).toHaveLength(8);
    expect(html.match(/<pre><code>/g)).toHaveLength(1);
    expect(html).toContain("value_8");
  });
});

describe("renderMarkdown details blocks", () => {
  const source = [
    "<details open>",
    "",
    "<summary>Tips for collapsed sections</summary>",
    "",
    "### You can add a header",
    "",
    "You can add text within a collapsed section.",
    "",
    "```ruby",
    'puts "Hello World"',
    "```",
    "",
    "</details>",
  ].join("\n");

  it("preserves GitHub-style details blocks with rendered markdown inside", async () => {
    const html = await renderMarkdown(source);

    expect(html).toContain("<details");
    expect(html).toContain('open=""');
    expect(html).toContain("<summary>Tips for collapsed sections</summary>");
    expect(html).toContain("<h3>You can add a header</h3>");
    expect(html).toContain("<p>You can add text within a collapsed section.</p>");
    expect(html).toContain('<pre class="shiki shiki-themes github-light-default github-dark-default"');
    expect(html).toContain("puts");
    expect(html).toContain('"Hello World"');
    expect(html).toContain("</details>");
  });

  it("keeps details blocks as one rendered block for rich markdown previews", async () => {
    const blocks = markdownRenderer().renderBlocks(source);

    expect(blocks).toHaveLength(1);
    expect(blocks[0]?.startLine).toBe(1);
    expect(blocks[0]?.endLine).toBe(13);
    expect(blocks[0]?.html).toContain("<details");
    expect(blocks[0]?.html).toContain("<summary>Tips for collapsed sections</summary>");
    expect(blocks[0]?.html).toContain("<h3>You can add a header</h3>");
    expect(blocks[0]?.html).toContain("</details>");
  });

  it("does not treat details tags inside fenced code as block boundaries", async () => {
    const blocks = markdownRenderer().renderBlocks(
      [
        "<details>",
        "",
        "<summary>Markup sample</summary>",
        "",
        "```html",
        "</details>",
        "```",
        "",
        "Still inside the collapsed section.",
        "",
        "</details>",
        "",
        "Afterwards.",
      ].join("\n"),
    );

    expect(blocks).toHaveLength(2);
    expect(blocks[0]?.html).toContain("<details>");
    expect(blocks[0]?.html).toContain("&lt;/");
    expect(blocks[0]?.html).toContain("details");
    expect(blocks[0]?.html).toContain("&gt;");
    expect(blocks[0]?.html).toContain("<p>Still inside the collapsed section.</p>");
    expect(blocks[0]?.html).toContain("</details>");
    expect(blocks[0]?.html).not.toContain("Afterwards.");
    expect(blocks[1]?.html).toContain("<p>Afterwards.</p>");
  });
});

describe("renderMarkdown line breaks", () => {
  it("renders single newlines as hard breaks by default", async () => {
    const html = await renderMarkdown("first line\nsecond line\n\nnext paragraph");
    expect(html).toContain("first line<br>second line");
    expect(html.match(/<p>/g)).toHaveLength(2);
  });

  it("joins single newlines into the paragraph when collapsing soft breaks", async () => {
    const html = await renderMarkdown("first line\nsecond line\n\nnext paragraph", undefined, {
      collapseSingleLineBreaks: true,
    });
    expect(html).not.toContain("<br>");
    expect(html).toContain("first line\nsecond line");
    expect(html.match(/<p>/g)).toHaveLength(2);
  });

  it("keeps collapsed and hard-break renders in separate caches", async () => {
    const raw = "cache me\nplease";
    const hard = await renderMarkdown(raw);
    const soft = await renderMarkdown(raw, undefined, { collapseSingleLineBreaks: true });
    expect(hard).toContain("<br>");
    expect(soft).not.toContain("<br>");
    expect(renderMarkdownSync(raw)).toContain("<br>");
    expect(renderMarkdownSync(raw, undefined, { collapseSingleLineBreaks: true })).not.toContain("<br>");
  });
});

describe("markdown video", () => {
  const githubRepo: RepoContext = {
    provider: "github",
    platformHost: "github.com",
    owner: "acme",
    name: "widgets",
    repoPath: "acme/widgets",
  };
  const gitlabRepo: RepoContext = {
    provider: "gitlab",
    platformHost: "gitlab.com",
    owner: "group",
    name: "project",
    repoPath: "group/project",
  };
  const attachment = "https://github.com/user-attachments/assets/a1";
  const githubMediaSrc = (source: string) =>
    `src="/api/v1/repo/github/acme/widgets/markdown-media?source=${encodeURIComponent(source)}"`;

  function videos(html: string): HTMLVideoElement[] {
    const container = document.createElement("div");
    container.innerHTML = html;
    return [...container.querySelectorAll("video")];
  }

  it.each([
    ["/uploads/abc/build.log", "/group/project/uploads/abc/build.log"],
    ["/-/project/42/uploads/abc/build.log", "/-/project/42/uploads/abc/build.log"],
  ])("opens GitLab upload links at %s", (path, expected) => {
    const html = renderMarkdownSync(`[file](${path}?download=1#log)`, gitlabRepo);
    expect(html).toContain(`href="https://gitlab.com${expected}?download=1#log"`);
  });

  it("keeps a raw GitHub attachment video as a proxied player without autoplay", () => {
    const html = renderMarkdownSync(`<video src="${attachment}" autoplay></video>`, githubRepo);

    const [video, ...rest] = videos(html);
    expect(rest).toHaveLength(0);
    expect(video?.classList.contains("markdown-video")).toBe(true);
    expect(video?.hasAttribute("controls")).toBe(true);
    expect(video?.getAttribute("preload")).toBe("none");
    expect(video?.hasAttribute("autoplay")).toBe(false);
    expect(html).toContain(githubMediaSrc(attachment));
  });

  it("keeps a raw GitHub video whose source child is an attachment", () => {
    const html = renderMarkdownSync(`<video controls><source src="${attachment}"></video>`, githubRepo);

    expect(videos(html)).toHaveLength(1);
    expect(html).toContain(githubMediaSrc(attachment));
  });

  it("drops only a raw GitHub video from another host", () => {
    const html = renderMarkdownSync(
      `<p>before</p>\n<video src="https://cdn.example.com/x.mp4"></video>\n<p>after</p>`,
      githubRepo,
    );

    expect(videos(html)).toHaveLength(0);
    expect(html).toContain("<p>before</p>");
    expect(html).toContain("<p>after</p>");
    expect(html).not.toContain("cdn.example.com");
  });

  it("plays a standalone GitHub attachment link once the probe says it is a video", () => {
    const html = renderMarkdownSync(`Intro\n\n${attachment}\n\nOutro`, githubRepo, {
      mediaOutcomes: new Map([[attachment, "video"]]),
    });

    expect(videos(html)).toHaveLength(1);
    expect(html).toContain(githubMediaSrc(attachment));
    expect(html).toContain("Intro");
    expect(html).toContain("Outro");
  });

  it.each([
    ["no probe result", undefined],
    ["a non-video probe result", "link" as const],
    ["an unknown probe result", "unknown" as const],
  ])("renders a standalone GitHub attachment as a link with %s", (_label, outcome) => {
    const html = renderMarkdownSync(attachment, githubRepo, {
      mediaOutcomes: outcome ? new Map([[attachment, outcome]]) : undefined,
    });

    expect(videos(html)).toHaveLength(0);
    expect(html).toContain(`<a href="${attachment}"`);
  });

  it.each([
    ["after text on the previous line", `text\n${attachment}`],
    ["in a list item", `- ${attachment}\n- more`],
    ["in a quoted paragraph with more text", `> ${attachment}\n> more`],
    ["as labelled link text", `[demo](${attachment})`],
  ])("keeps an attachment link %s", (_label, markdown) => {
    const html = renderMarkdownSync(markdown, githubRepo, { mediaOutcomes: new Map([[attachment, "video"]]) });

    expect(videos(html)).toHaveLength(0);
    expect(html).toContain(`href="${attachment}"`);
  });

  it.each([
    ["alone in a quoted paragraph", `> ${attachment}`],
    ["alone in a loose list item paragraph", `- ${attachment}\n\n- more`],
  ])("plays an attachment %s", (_label, markdown) => {
    const html = renderMarkdownSync(markdown, githubRepo, { mediaOutcomes: new Map([[attachment, "video"]]) });

    expect(videos(html)).toHaveLength(1);
  });

  it("lists only standalone attachment paragraphs as probe candidates", () => {
    const other = "https://github.com/user-attachments/assets/b2";
    const ownRepoAsset = "https://github.com/acme/widgets/assets/12/0f8e1a52-3c55-4d39-8a43-7c1f0b5d9e21";
    const foreignRepoAsset = "https://github.com/other/repo/assets/12/0f8e1a52-3c55-4d39-8a43-7c1f0b5d9e21";

    expect(
      githubAttachmentParagraphSources(
        `${attachment}\n\ntext ${other}\n\n${ownRepoAsset}\n\n${foreignRepoAsset}`,
        githubRepo,
      ),
    ).toEqual([attachment, ownRepoAsset]);
  });

  function headers(html: string): HTMLButtonElement[] {
    const container = document.createElement("div");
    container.innerHTML = html;
    return [...container.querySelectorAll<HTMLButtonElement>(".markdown-video-frame > button.markdown-video-header")];
  }

  it("heads each player with an expanded toggle named after the video file", () => {
    const html = renderMarkdownSync('<video src="https://cdn.example.com/clips/sidebar%20demo.webm"></video>');

    const [header, ...rest] = headers(html);
    expect(rest).toHaveLength(0);
    expect(header?.textContent).toBe("sidebar demo.webm");
    expect(header?.getAttribute("type")).toBe("button");
    expect(header?.getAttribute("aria-expanded")).toBe("true");
    expect(header?.nextElementSibling?.tagName).toBe("VIDEO");
  });

  it("labels a GitHub attachment player generically because its address has no file name", () => {
    const html = renderMarkdownSync(attachment, githubRepo, { mediaOutcomes: new Map([[attachment, "video"]]) });

    expect(headers(html).map((header) => header.textContent)).toEqual(["Video"]);
  });

  it("names a GitLab video from the upload path rather than the media route", () => {
    const html = renderMarkdownSync("Before ![demo](/uploads/abc/DEMO.MOV) after", gitlabRepo);

    const container = document.createElement("div");
    container.innerHTML = html;
    const header = container.querySelector(".markdown-video-header");
    expect(header?.textContent).toBe("DEMO.MOV");
    // Parsed again, the header must stay inside the paragraph with its text.
    expect(header?.closest("p")?.textContent).toMatch(/^Before DEMO\.MOV\s+after$/);
  });

  it("names a raw video with source children from its first playable source", () => {
    const html = renderMarkdownSync(
      `<video controls><source src="https://cdn.example.com/skip.mp4"><source src="${attachment}"></video>`,
      githubRepo,
    );

    expect(headers(html).map((header) => header.textContent)).toEqual(["Video"]);
  });

  it("plays GitLab image syntax that names a video upload", () => {
    const upload = "https://gitlab.com/group/project/uploads/abc/DEMO.MOV";
    const html = renderMarkdownSync("![demo](/uploads/abc/DEMO.MOV)", gitlabRepo);

    expect(videos(html)).toHaveLength(1);
    expect(html).toContain(
      `src="/api/v1/repo/gitlab/group/project/markdown-media?source=${encodeURIComponent(upload)}"`,
    );
    expect(html).not.toContain("<img");
  });

  it("plays a root-relative GitLab project-ID video upload through the media route", () => {
    const upload = "https://gitlab.com/-/project/42/uploads/abc/demo.mp4";
    const html = renderMarkdownSync("![demo](/-/project/42/uploads/abc/demo.mp4)", gitlabRepo);

    expect(videos(html)[0]?.getAttribute("src")).toBe(
      `/api/v1/repo/gitlab/group/project/markdown-media?source=${encodeURIComponent(upload)}`,
    );
  });

  it("proxies a root-relative GitLab project-ID image upload", () => {
    const upload = "https://gitlab.com/-/project/42/uploads/abc/diagram.png";
    const html = renderMarkdownSync("![d](/-/project/42/uploads/abc/diagram.png)", gitlabRepo);

    expect(html).toContain(
      `src="/api/v1/repo/gitlab/group/project/markdown-image?source=${encodeURIComponent(upload)}"`,
    );
  });

  it("removes raw GitLab video tags", () => {
    const html = renderMarkdownSync(
      '<video src="https://gitlab.com/group/project/uploads/abc/demo.mp4"></video>',
      gitlabRepo,
    );

    expect(videos(html)).toHaveLength(0);
  });

  it.each(["gitea", "forgejo"])("uses the %s item's HTTP origin for pasted images and videos", (provider) => {
    const html = renderMarkdownSync('![image](/attachments/u1)\n\n<video src="/attachments/u2"></video>', {
      provider,
      platformHost: "git.example:3000",
      itemURL: "http://git.example:3000/acme/widgets/pulls/42",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });

    expect(html).toContain('src="http://git.example:3000/attachments/u1"');
    expect(videos(html)[0]?.getAttribute("src")).toBe("http://git.example:3000/attachments/u2");
  });

  it("falls back to HTTPS for a malformed Gitea item URL without URL.parse", () => {
    class LegacyURL extends URL {}
    Object.defineProperty(LegacyURL, "parse", { value: undefined });
    vi.stubGlobal("URL", LegacyURL);
    try {
      const html = renderMarkdownSync("![image](/attachments/u1)", {
        provider: "gitea",
        platformHost: "git.example",
        itemURL: "invalid",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
      });
      expect(html).toContain('src="https://git.example/attachments/u1"');
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("resolves a Gitea repository attachment against the repository", () => {
    const html = renderMarkdownSync('<video src="attachments/u1" controls></video>', {
      provider: "gitea",
      platformHost: "gitea.example.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });

    expect(videos(html)[0]?.getAttribute("src")).toBe("https://gitea.example.com/acme/widgets/attachments/u1");
  });

  it.each([
    ["the configured host", "codeberg.example", "https://codeberg.example/attachments/u1"],
    ["the provider default host", undefined, "https://codeberg.org/attachments/u1"],
  ])("resolves a Forgejo host attachment against %s", (_label, platformHost, expected) => {
    const html = renderMarkdownSync('<video src="/attachments/u1" controls></video>', {
      provider: "forgejo",
      platformHost,
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });

    expect(videos(html)[0]?.getAttribute("src")).toBe(expected);
  });

  it("removes raw Bitbucket video tags", () => {
    const html = renderMarkdownSync('<video src="https://bitbucket.org/x.mp4"></video>', {
      provider: "bitbucket",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
    });

    expect(videos(html)).toHaveLength(0);
  });

  it("keeps raw video without a repository but never autoplays it", () => {
    const html = renderMarkdownSync('<video src="https://cdn.example.com/x.mp4" autoplay loop></video>');

    const [video] = videos(html);
    expect(video?.getAttribute("src")).toBe("https://cdn.example.com/x.mp4");
    expect(video?.hasAttribute("autoplay")).toBe(false);
    expect(video?.hasAttribute("controls")).toBe(true);
  });

  it("treats a forged player marker as raw markup", () => {
    // GitLab removes raw video but plays a generated player from any host, so
    // only a rejected marker leaves no player.
    const html = renderMarkdownSync(
      '<video data-kenn-forge-media="guess" src="https://cdn.example.com/x.mp4"></video>',
      gitlabRepo,
    );

    expect(videos(html)).toHaveLength(0);
    expect(html).not.toContain("data-kenn-forge-media");
  });

  it("probes a standalone attachment and renders the confirmed video as a player", async () => {
    const source = "https://github.com/user-attachments/assets/effect-render-probe";
    const requested: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = new Request(input, init);
        requested.push(new URL(request.url).searchParams.get("source") ?? "");
        return new Response(new Uint8Array([0]), { status: 206, headers: { "Content-Type": "video/mp4" } });
      }),
    );
    try {
      const html = await Effect.runPromise(renderMarkdownEffect(`Clip:\n\n${source}`, githubRepo));

      expect(requested).toEqual([source]);
      expect(videos(html)).toHaveLength(1);
      expect(html).toContain(githubMediaSrc(source));
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("renders an already confirmed video as a player on the first synchronous paint", async () => {
    const source = "https://github.com/user-attachments/assets/sync-render-settled";
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(new Uint8Array([0]), { status: 206, headers: { "Content-Type": "video/mp4" } })),
    );
    try {
      expect(videos(renderMarkdownSync(source, githubRepo))).toHaveLength(0);
      await Effect.runPromise(renderMarkdownEffect(source, githubRepo));

      const html = renderMarkdownSync(source, githubRepo);

      expect(videos(html)).toHaveLength(1);
      expect(html).toContain(githubMediaSrc(source));
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("does not reuse a cached link once a later probe confirms the video", async () => {
    const source = "https://github.com/user-attachments/assets/cache-key-check";
    const markdown = `Clip:\n\n${source}`;

    const before = await renderMarkdown(markdown, githubRepo, { mediaOutcomes: new Map([[source, "unknown"]]) });
    const after = await renderMarkdown(markdown, githubRepo, { mediaOutcomes: new Map([[source, "video"]]) });

    expect(videos(before)).toHaveLength(0);
    expect(videos(after)).toHaveLength(1);
  });

  it("never leaks the player marker into output", () => {
    const html = renderMarkdownSync(attachment, githubRepo, { mediaOutcomes: new Map([[attachment, "video"]]) });

    expect(videos(html)).toHaveLength(1);
    expect(html).not.toContain("data-kenn-forge-media");
  });
});

describe("GitLab Markdown syntax, entities, and plain-HTTP references", () => {
  const gitlabRepo: RepoContext = {
    provider: "gitlab",
    platformHost: "gitlab.com",
    owner: "group",
    name: "project",
    repoPath: "group/project",
    defaultBranch: "main",
  };
  const githubRepo: RepoContext = {
    provider: "github",
    platformHost: "github.com",
    owner: "acme",
    name: "widgets",
    repoPath: "acme/widgets",
  };

  function renderDOM(raw: string, repo: RepoContext): HTMLDivElement {
    const container = document.createElement("div");
    container.innerHTML = renderMarkdownSync(raw, repo);
    return container;
  }

  it("does not turn word-prefixed !N in GitLab comments into current-project MR links", () => {
    const dom = renderDOM("See backend!9 and Done!15 left, plus group/backend!9 and !4 and (!7).", gitlabRepo);
    const links = [...dom.querySelectorAll("a.item-ref")];

    expect(links.map((a) => a.textContent)).toEqual(["group/backend!9", "!4", "!7"]);
    expect(links[0]?.getAttribute("data-repo-path")).toBe("group/backend");
    expect(links[0]?.getAttribute("data-item-type")).toBe("pr");
    expect(links[0]?.getAttribute("data-number")).toBe("9");
    expect(links[1]?.getAttribute("data-repo-path")).toBe("group/project");
    expect(links[1]?.getAttribute("data-number")).toBe("4");
    expect(dom.textContent).toContain("See backend!9 and Done!15 left");
  });

  it("decodes numeric HTML character entities without tearing them into item links", () => {
    const gh = renderDOM("It&#39;s caf&#233;, don&#8217;t link &#35;17, do link #17.", githubRepo);
    expect([...gh.querySelectorAll("a.item-ref")].map((a) => a.textContent)).toEqual(["#17"]);
    expect(gh.textContent).toContain("It's café, don’t link #17, do link #17.");

    const gl = renderDOM("Escaped &#33;12 and &#35;8 stay text while !12 links.", gitlabRepo);
    expect([...gl.querySelectorAll("a.item-ref")].map((a) => a.textContent)).toEqual(["!12"]);
    expect(gl.textContent).toContain("Escaped !12 and #8 stay text while !12 links.");
  });

  it("turns GitLab named short links (#N and !N) into item references while leaving heading anchors alone", () => {
    const gl = renderDOM("[Dependency Dashboard](#2076), [the other one](!12), and [Setup](#setup).", gitlabRepo);
    const itemLinks = [...gl.querySelectorAll("a.item-ref")];
    expect(
      itemLinks.map((a) => [a.textContent, a.getAttribute("data-item-type"), a.getAttribute("data-number")]),
    ).toEqual([
      ["Dependency Dashboard", "issue", "2076"],
      ["the other one", "pr", "12"],
    ]);
    const setupLink = [...gl.querySelectorAll("a")].find((a) => a.textContent === "Setup");
    expect(setupLink?.classList.contains("item-ref")).toBe(false);
    expect(setupLink?.getAttribute("href")).toBe("#setup");

    const gh = renderDOM("[Section](#2076)", githubRepo);
    expect(gh.querySelectorAll("a.item-ref")).toHaveLength(0);
  });

  it("rewrites GitLab relative repository file links to the default branch", () => {
    const dom = renderDOM(
      "[globals](doc/globals.md), [section](./doc/globals.md#overview), [docs](doc/), [up](../other/file.md), [head](#setup)",
      gitlabRepo,
    );
    const hrefFor = (label: string) => [...dom.querySelectorAll("a")].find((a) => a.textContent === label);

    expect(hrefFor("globals")?.getAttribute("href")).toBe(
      "https://gitlab.com/group/project/-/blob/main/doc/globals.md",
    );
    expect(hrefFor("globals")?.getAttribute("target")).toBe("_blank");
    expect(hrefFor("section")?.getAttribute("href")).toBe(
      "https://gitlab.com/group/project/-/blob/main/doc/globals.md#overview",
    );
    expect(hrefFor("docs")?.getAttribute("href")).toBe("https://gitlab.com/group/project/-/tree/main/doc");
    expect(hrefFor("up")?.getAttribute("href")).toBe("../other/file.md");
    expect(hrefFor("head")?.getAttribute("href")).toBe("#setup");

    const fallbackBranch = renderDOM("[globals](doc/globals.md)", { ...gitlabRepo, defaultBranch: undefined });
    expect(fallbackBranch.querySelector("a")?.getAttribute("href")).toBe(
      "https://gitlab.com/group/project/-/blob/HEAD/doc/globals.md",
    );
  });

  it("applies GitLab image and video dimension attributes and strips the attribute block", () => {
    const dom = renderDOM(
      [
        "![shot](https://cdn.example.com/a.png){width=900 height=583}",
        "![half](https://cdn.example.com/b.png){width=50%}",
        "![px](https://cdn.example.com/c.png){width=100px}",
        "![clip](/uploads/abc/demo.mp4){width=900 height=583}",
        "![plain](https://cdn.example.com/d.png){not an attribute}",
      ].join("\n\n"),
      gitlabRepo,
    );

    const imgs = [...dom.querySelectorAll("img")];
    expect(imgs[0]?.getAttribute("width")).toBe("900");
    expect(imgs[0]?.getAttribute("height")).toBe("583");
    expect(imgs[1]?.getAttribute("width")).toBe("50%");
    expect(imgs[2]?.getAttribute("width")).toBe("100");
    expect(dom.textContent).not.toContain("{width=900 height=583}");
    expect(dom.textContent).not.toContain("{width=50%}");
    expect(dom.textContent).not.toContain("{width=100px}");
    expect(dom.textContent).toContain("{not an attribute}");

    const video = dom.querySelector("video.markdown-video");
    expect(video?.getAttribute("width")).toBe("900");
    expect(video?.getAttribute("height")).toBe("583");
  });

  it("preserves plain HTTP scheme for same-repo and cross-repo Gitea text references", () => {
    const giteaRepo: RepoContext = {
      provider: "gitea",
      platformHost: "gitea.example.test:3000",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
      webURL: "http://gitea.example.test:3000/acme/widgets",
    };
    const dom = renderDOM("Track #12 and other/service#34.", giteaRepo);
    const links = [...dom.querySelectorAll("a.item-ref")];

    expect(links[0]?.getAttribute("data-external-url")).toBe("http://gitea.example.test:3000/acme/widgets/issues/12");
    expect(links[1]?.getAttribute("data-external-url")).toBe("http://gitea.example.test:3000/other/service/issues/34");
  });
});
