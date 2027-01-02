import { describe, expect, test } from "vite-plus/test";
import { renderDocsMarkdown, splitFrontmatter, type DocsMarkdownOptions } from "./markdown";
import { buildFolderIndex } from "./folderLinks";
import type { TreeNode } from "./types";

const tree: TreeNode = {
  name: "Notes",
  rel_path: "",
  is_dir: true,
  children: [
    {
      name: "Projects",
      rel_path: "Projects",
      is_dir: true,
      children: [
        { name: "alpha.md", rel_path: "Projects/alpha.md", is_dir: false, size: 1 },
        { name: "obsidian.md", rel_path: "Projects/obsidian.md", is_dir: false, size: 1 },
      ],
    },
    {
      name: "Daily",
      rel_path: "Daily",
      is_dir: true,
      children: [{ name: "alpha.md", rel_path: "Daily/alpha.md", is_dir: false, size: 1 }],
    },
    { name: "README.md", rel_path: "README.md", is_dir: false, size: 1 },
  ],
};

const baseOptions = {
  folderID: "notes",
  currentDocPath: "Projects/alpha.md",
  index: buildFolderIndex(tree),
  buildDocURL: (folder: string, path: string, anchor?: string) =>
    `/docs?folder=${folder}&doc=${encodeURIComponent(path)}${anchor ? `#${anchor}` : ""}`,
  buildBlobURL: (folder: string, path: string) =>
    `/api/v1/docs/folders/${folder}/blob?path=${encodeURIComponent(path)}`,
};

describe("splitFrontmatter", () => {
  test("removes a leading YAML block when present", () => {
    const result = splitFrontmatter("---\ntitle: Foo\n---\n# Heading\nbody");
    expect(result.frontmatter).toBe("title: Foo");
    expect(result.body).toBe("# Heading\nbody");
  });

  test("leaves body alone when no frontmatter is present", () => {
    const result = splitFrontmatter("# Heading\nbody");
    expect(result.frontmatter).toBeNull();
    expect(result.body).toBe("# Heading\nbody");
  });
});

describe("renderDocsMarkdown", () => {
  test("assigns GitHub anchors from visible heading text within each document", () => {
    const html = renderDocsMarkdown(
      "# Install\n## *Install*\n# Install-1\n# 安装\n# What's [new](guide.md)?",
      baseOptions,
    );
    expect(html).toContain('<h1 id="install">');
    expect(html).toContain('<h2 id="install-1">');
    expect(html).toContain('<h1 id="install-1-1">');
    expect(html).toContain('<h1 id="安装">');
    expect(html).toContain('<h1 id="whats-new">');
    expect(renderDocsMarkdown("# Install", baseOptions)).toContain('<h1 id="install">');
  });

  test.each([
    "![badge](https://example.org/b)",
    "[![badge](https://example.org/b)](guide.md)",
    "![](https://example.org/b)",
  ])("keeps blocked image links out of heading IDs: %s", (image) => {
    const html = renderDocsMarkdown(`## Build ${image}`, { ...baseOptions, allowExternalImages: false });
    expect(html).toContain('<h2 id="build-">');
    expect(html).toContain('href="https://example.org/b"');
  });

  test("includes author text marked data-blocked-image in heading IDs", () => {
    const html = renderDocsMarkdown("## Install <span data-blocked-image>Linux</span>", baseOptions);
    expect(html).toContain('<h2 id="install-linux">');
  });

  test("preserves heading IDs that match document properties", () => {
    const html = renderDocsMarkdown("## Links\n## Title\n## Images\n## Location", baseOptions);
    for (const id of ["links", "title", "images", "location"]) expect(html).toContain(`<h2 id="${id}">`);
  });

  test("preserves such IDs on headings written in HTML", () => {
    const html = renderDocsMarkdown('<h2 id="links" class="a">Links</h2>', baseOptions);
    expect(html).toContain('<h2 id="links" class="a">Links</h2>');
  });

  test.each(['<h2 title="foo"id="links">Links</h2>', '<h2 id="links" id="other">Links</h2>'])(
    "preserves the first ID the HTML parser reads: %s",
    (source) => {
      const heading = document.createElement("template");
      heading.innerHTML = renderDocsMarkdown(source, baseOptions);
      expect(heading.content.querySelector("h2")?.id).toBe("links");
    },
  );

  test.each([
    ['<h2 title="foo id=bar" id="links">Links</h2>', '<h2 title="foo id=bar" id="links">Links</h2>'],
    ['<h2 title="foo data-heading-id=bar">Links</h2>', '<h2 title="foo data-heading-id=bar" id="links">Links</h2>'],
  ])("leaves quoted attribute text alone: %s", (source, expected) => {
    expect(renderDocsMarkdown(source, baseOptions)).toContain(expected);
  });

  test("renders a GitHub note as a callout", () => {
    const html = renderDocsMarkdown("> [!NOTE]\n> Read this first.", baseOptions);
    expect(html).toContain('class="kit-markdown-alert kit-markdown-alert--note"');
    expect(html).toContain('role="note"');
    expect(html).not.toContain("[!NOTE]");
  });

  test("shows a note's icon but no drawing written in HTML", () => {
    const drawing =
      '<svg class="kit-markdown-alert__icon" src="logo.png" viewBox="0 0 9 9"><path d="M0 0h9v9z"></path></svg>';
    const template = document.createElement("template");
    template.innerHTML = renderDocsMarkdown(
      `before ${drawing} after\n\n> [!NOTE]\n> inside ${drawing}\n\n${drawing}`,
      baseOptions,
    );
    const icons = [...template.content.querySelectorAll("svg")];
    expect(icons.map((icon) => icon.parentElement?.className)).toEqual(["kit-markdown-alert__title"]);
    expect(icons[0]?.querySelector("path")?.getAttribute("d")).not.toBe("M0 0h9v9z");
    expect(template.innerHTML).not.toContain("data-doc-image-token");
  });

  test("removes videos and forms written in HTML", () => {
    const html = renderDocsMarkdown(
      '<video src="https://example.com/a.mp4" autoplay></video>\n\n<form action="https://example.com"><input></form>',
      baseOptions,
    );
    expect(html).not.toMatch(/<(video|form|input)/);
  });

  test("keeps text after an unclosed comment in an HTML block hidden", () => {
    const html = renderDocsMarkdown("<div>Shown <!-- open\n- hidden item\n", baseOptions);
    expect(html).toContain("Shown");
    expect(html).not.toContain("hidden item");
    expect(html).not.toContain("open");
  });

  test("strips frontmatter and renders heading with id anchor", () => {
    const html = renderDocsMarkdown("---\ntitle: x\n---\n# Hello World\n", baseOptions);
    expect(html).toContain('<h1 id="hello-world">Hello World</h1>');
    expect(html).not.toContain("title: x");
  });

  test("resolves a unambiguous wikilink to a doc URL", () => {
    const html = renderDocsMarkdown("See [[obsidian]] for details.", baseOptions);
    expect(html).toMatch(/class="wikilink"/);
    expect(html).toMatch(/data-doc-link="Projects\/obsidian.md"/);
    expect(html).toMatch(/href="\/docs\?folder=notes&amp;doc=Projects%2Fobsidian.md"/);
  });

  test("flags ambiguous wikilinks with all candidates", () => {
    const html = renderDocsMarkdown("Refer to [[alpha]].", baseOptions);
    expect(html).toMatch(/wikilink--ambiguous/);
    expect(html).toContain("Projects/alpha.md");
    expect(html).toContain("Daily/alpha.md");
  });

  test("marks missing wikilinks as faded spans", () => {
    const html = renderDocsMarkdown("Missing: [[no-such-note]].", baseOptions);
    expect(html).toMatch(/wikilink--missing/);
    expect(html).toMatch(/data-wikilink="missing"/);
  });

  test("rewrites relative markdown links to in-app doc URLs", () => {
    const html = renderDocsMarkdown("[Obsidian](./obsidian.md)", baseOptions);
    expect(html).toMatch(/class="doc-link"/);
    expect(html).toMatch(/data-doc-link="Projects\/obsidian.md"/);
    expect(html).toContain("Obsidian");
  });

  test("preserves explicit aliases on wikilinks", () => {
    const html = renderDocsMarkdown("[[obsidian|Obsidian replacement]]", baseOptions);
    expect(html).toContain("Obsidian replacement");
    expect(html).toMatch(/data-doc-link="Projects\/obsidian.md"/);
  });

  test("attaches anchor metadata when a heading is referenced", () => {
    const html = renderDocsMarkdown("[[obsidian#architecture]]", baseOptions);
    expect(html).toMatch(/data-anchor="architecture"/);
  });

  test.each([
    ["[[#Usage]]", "Usage", "Usage"],
    ["[[#Getting Started|start here]]", "Getting Started", "start here"],
    ["[[#%E5%AE%89%E8%A3%85]]", "安装", "安装"],
  ])("links %s to a heading in the current note", (source, anchor, text) => {
    const template = document.createElement("template");
    template.innerHTML = renderDocsMarkdown(source, baseOptions);
    const link = template.content.querySelector("a");
    expect(link?.getAttribute("data-doc-link")).toBe("Projects/alpha.md");
    expect(link?.getAttribute("data-anchor")).toBe(anchor);
    expect(link?.textContent).toBe(text);
  });

  test("keeps a wiki link without a note or heading missing", () => {
    expect(renderDocsMarkdown("[[#]]", baseOptions)).toContain('data-wikilink="missing"');
  });

  test("escapes heading text shown for a wiki link", () => {
    const html = renderDocsMarkdown('[[#<img src="https://evil.example/x.png">]]', baseOptions);
    expect(html).not.toContain("<img");
    expect(html).toContain("&lt;img");
  });

  test("decodes wiki link fragments once", () => {
    const html = renderDocsMarkdown("[[obsidian#%E5%AE%89%E8%A3%85%2520]]", baseOptions);
    expect(html).toContain('data-anchor="安装%20"');
  });

  test("opens external links in a new tab", () => {
    const html = renderDocsMarkdown("[Example Docs](https://docs.example.com)", baseOptions);
    expect(html).toContain('target="_blank"');
    expect(html).toContain('rel="noopener noreferrer"');
  });

  test("tags kata issue links so the app can intercept them", () => {
    const html = renderDocsMarkdown("[Issue](kata://issue/abc)", baseOptions);
    // The renderer parks the UID in a data attribute and uses a safe
    // href so the DOMPurify scheme allowlist doesn't drop it.
    expect(html).toMatch(/data-kata-link="issue"/);
    expect(html).toMatch(/data-kata-uid="abc"/);
  });

  test("decodes Markdown paths once after splitting the fragment", () => {
    const html = renderDocsMarkdown("[Instructions](docs/Quick%20Start.md#install)", {
      ...baseOptions,
      currentDocPath: "README.md",
    });
    expect(html).toContain('data-doc-link="docs/Quick Start.md"');
    expect(html).toContain('data-anchor="install"');
  });

  test("keeps encoded hashes, literal escapes, and malformed percentages in filenames", () => {
    const html = renderDocsMarkdown(
      "[Note](C%23%2520.md) [Draft](Quick%20100%.md) [Bad](%FF.md) [a](My%20a.png) ![Image](a%20b.png)",
      baseOptions,
    );
    expect(html).toContain('data-doc-link="Projects/C#%20.md"');
    expect(html).toContain('data-doc-link="Projects/Quick 100%.md"');
    expect(html).toContain('data-doc-link="Projects/%FF.md"');
    expect(html).toContain('href="/api/v1/docs/folders/notes/blob?path=Projects%2FMy%20a.png"');
    expect(html).toContain("blob?path=Projects%2Fa%20b.png");
  });

  test("loads folder links and images with an encoded extension separator", () => {
    const html = renderDocsMarkdown("[Plot](My%20Plot%2Epng) ![Plot](My%20Plot%2Epng)", baseOptions);
    const url = "/api/v1/docs/folders/notes/blob?path=Projects%2FMy%20Plot.png";
    expect(html).toContain(`href="${url}"`);
    expect(html).toContain(`src="${url}"`);
  });

  test("loads assets whose encoded names resemble URLs", () => {
    const html = renderDocsMarkdown("[x](http%3Anote.png) ![x](http%3Anote.png)", baseOptions);
    const url = "/api/v1/docs/folders/notes/blob?path=Projects%2Fhttp%3Anote.png";
    expect(html).toContain(`href="${url}"`);
    expect(html).toContain(`src="${url}"`);
  });

  test("decodes valid escapes beside incomplete UTF-8", () => {
    const html = renderDocsMarkdown("[x](%E9%20a.md)", baseOptions);
    expect(html).toContain('data-doc-link="Projects/%E9 a.md"');
  });

  test("preserves a leading space in a root document name", () => {
    const html = renderDocsMarkdown("[x](%20Note.md)", { ...baseOptions, currentDocPath: "README.md" });
    expect(html).toContain('data-doc-link=" Note.md"');
  });

  test("loads asset links and images whose filenames start with a hash", () => {
    const html = renderDocsMarkdown("[Plot](%23plot.png) ![Plot](%23plot.png)", baseOptions);
    const url = "/api/v1/docs/folders/notes/blob?path=Projects%2F%23plot.png";
    expect(html).toContain(`href="${url}"`);
    expect(html).toContain(`src="${url}"`);
  });

  test("preserves anchor fragments on relative markdown links", () => {
    const html = renderDocsMarkdown("[See API](obsidian.md#api)", baseOptions);
    expect(html).toMatch(/data-doc-link="Projects\/obsidian\.md"/);
    expect(html).toMatch(/data-anchor="api"/);
  });

  test("scrubs data:image/svg+xml from raw HTML img tags", () => {
    const html = renderDocsMarkdown(`<img src="data:image/svg+xml,%3Csvg%3E" alt="x">`, baseOptions);
    expect(html).not.toMatch(/src="data:image\/svg/);
  });

  test("does not turn #abc inside link text into a kata anchor", () => {
    const html = renderDocsMarkdown("[see #abc](https://example.com)", baseOptions);
    expect(html).not.toMatch(/data-kata-link/);
    expect(html).toMatch(/see #abc/);
  });

  test("renders numeric repo references as provider item links when repo context is present", () => {
    const html = renderDocsMarkdown("See #12 and group/project!13.", {
      ...baseOptions,
      repoContext: {
        provider: "gitlab",
        platformHost: "gitlab.example.com",
        owner: "group",
        name: "project",
        repoPath: "group/project",
      },
    });

    expect(html).toContain('class="item-ref" href="/host/gitlab.example.com/issues/gitlab/group/project/12"');
    expect(html).toContain('data-number="12" data-item-type="issue"');
    expect(html).toContain('data-external-url="https://gitlab.example.com/group/project/-/issues/12"');
    expect(html).toContain('href="/host/gitlab.example.com/pulls/gitlab/group/project/13"');
    expect(html).toContain('data-number="13" data-item-type="pr"');
    expect(html).not.toContain('data-kata-short-id="12"');
  });

  test("renders same-host item URLs as provider item links when repo context is present", () => {
    const html = renderDocsMarkdown(
      "See https://github.com/acme/widgets/pull/7, [the issue](https://github.com/acme/tools/issues/13), and https://example.com/acme/widgets/pull/9.",
      {
        ...baseOptions,
        repoContext: {
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
          repoPath: "acme/widgets",
        },
      },
    );

    expect(html).toContain('class="item-ref" href="/pulls/github/acme/widgets/7"');
    expect(html).toContain('data-number="7" data-item-type="pr"');
    expect(html).toContain('class="item-ref" href="/issues/github/acme/tools/13"');
    expect(html).toContain(">the issue</a>");
    expect(html).toContain('href="https://example.com/acme/widgets/pull/9" target="_blank"');
  });

  test("keeps item URLs external without repo context", () => {
    const html = renderDocsMarkdown("See https://github.com/acme/widgets/pull/7.", baseOptions);
    expect(html).toContain('href="https://github.com/acme/widgets/pull/7" target="_blank"');
    expect(html).not.toContain("item-ref");
  });

  test("does not turn repo references inside raw code into provider item links", () => {
    const html = renderDocsMarkdown("<code>#12</code>", {
      ...baseOptions,
      repoContext: {
        provider: "github",
        platformHost: "",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
      },
    });

    expect(html).toContain("<code>#12</code>");
    expect(html).not.toContain("item-ref");
    expect(html).not.toContain('data-number="12"');
  });

  test("mention regex stops on trailing sentence punctuation", () => {
    const html = renderDocsMarkdown("Hello @wes.", baseOptions);
    expect(html).toMatch(/data-kata-mention="wes"/);
    expect(html).not.toMatch(/data-kata-mention="wes\."/);
  });

  test("rewrites relative image src to a blob URL", () => {
    const html = renderDocsMarkdown("![logo](../assets/logo.png)", baseOptions);
    expect(html).toMatch(/src="\/api\/v1\/docs\/folders\/notes\/blob\?path=assets%2Flogo.png"/);
  });

  test("opens relative code and folder links only in repository previews", () => {
    const source = "[app](../src/app.py) [logo](../assets/logo.png)";
    const repoContext = { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets" };
    const html = renderDocsMarkdown(source, { ...baseOptions, repoContext });
    expect(html).toContain('data-doc-link="src/app.py"');
    expect(html).toContain('href="/api/v1/docs/folders/notes/blob?path=assets%2Flogo.png"');
    expect(renderDocsMarkdown(source, baseOptions)).toContain('<a href="../src/app.py">app</a>');
  });

  test("leaves query strings out of relative file paths", () => {
    const source = "[app](../src/app.py?raw=1#L2) ![logo](../assets/logo.png?raw=true) [why](../src/why%3F.py)";
    const repoContext = { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets" };
    const html = renderDocsMarkdown(source, { ...baseOptions, repoContext });
    expect(html).toContain('data-doc-link="src/app.py"');
    expect(html).toContain('data-anchor="L2"');
    expect(html).toContain('src="/api/v1/docs/folders/notes/blob?path=assets%2Flogo.png"');
    expect(html).toContain('data-doc-link="src/why?.py"');
  });

  test.each(["?plain=1", "?tab=x#install"])("keeps the query-only link %s on the repository file", (href) => {
    const repoContext = { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets" };
    const html = renderDocsMarkdown(`[here](${href})`, {
      ...baseOptions,
      currentDocPath: "docs/guide.md",
      repoContext,
    });
    expect(html).toContain('data-doc-link="docs/guide.md"');
  });

  test("does not rewrite local SVG images to the blob endpoint", () => {
    const html = renderDocsMarkdown("![diagram](../assets/diagram.svg)", baseOptions);
    expect(html).not.toContain("/api/v1/docs/folders/notes/blob");
    expect(html).toMatch(/src="\.\.\/assets\/diagram.svg"/);
  });

  test("renders ![[image.png]] embed as a blob image", () => {
    const html = renderDocsMarkdown("![[assets/logo.png|logo alt]]", baseOptions);
    expect(html).toMatch(/<img[^>]+src="\/api\/v1\/docs\/folders\/notes\/blob/);
    expect(html).toMatch(/alt="logo alt"/);
  });

  test.each([
    ["Projects/plan.md", "![[chart.png]]", "Projects/chart.png"],
    ["Projects/plan.md", "![[Chart.PNG]]", "Projects/chart.png"],
    ["Projects/plan.md", "![[img/chart.png]]", "Projects/img/chart.png"],
    ["Projects/plan.md", "![[assets/logo.png]]", "assets/logo.png"],
    ["Projects/plan.md", "![[photo.webp]]", "assets/photo.webp"],
    ["Projects/plan.md", "![[root.png]]", "root.png"],
    ["README.md", "![[Chart.png]]", "Chart.png"],
    ["Projects/plan.md", "![[new.png]]", "new.png"],
  ])("in %s, %s shows %s", (currentDocPath, source, path) => {
    const images = [
      "Archive/root.png",
      "Chart.png",
      "Projects/chart.png",
      "Projects/img/chart.png",
      "assets/logo.png",
      "assets/photo.webp",
      "root.png",
    ];
    const template = document.createElement("template");
    template.innerHTML = renderDocsMarkdown(source, {
      ...baseOptions,
      currentDocPath,
      index: buildFolderIndex({ ...tree, images }),
    });
    expect(template.content.querySelector("img")?.getAttribute("src")).toBe(
      `/api/v1/docs/folders/notes/blob?path=${encodeURIComponent(path)}`,
    );
  });

  test("does not rewrite SVG wikilink embeds to the blob endpoint", () => {
    const html = renderDocsMarkdown("![[assets/diagram.svg]]", baseOptions);
    expect(html).not.toContain("/api/v1/docs/folders/notes/blob");
    expect(html).toContain("assets/diagram.svg");
  });

  test("preserves GitHub-style details blocks with rendered markdown inside", () => {
    const source = [
      "<details open>",
      "",
      "<summary>Tips for collapsed sections</summary>",
      "",
      "### You can add a header",
      "",
      "You can add text within a collapsed section.",
      "",
      "</details>",
    ].join("\n");
    const html = renderDocsMarkdown(source, baseOptions);

    expect(html).toContain("<details");
    expect(html).toContain('open=""');
    expect(html).toContain("<summary>Tips for collapsed sections</summary>");
    expect(html).toContain('<h3 id="you-can-add-a-header">You can add a header</h3>');
    expect(html).toContain("<p>You can add text within a collapsed section.</p>");
    expect(html).toContain("</details>");
  });
});

describe("raw HTML", () => {
  const repoContext = { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets" };
  const readme = { ...baseOptions, currentDocPath: "README.md", allowExternalImages: false, repoContext };

  function render(source: string, options: DocsMarkdownOptions = readme): DocumentFragment {
    const template = document.createElement("template");
    template.innerHTML = renderDocsMarkdown(source, options);
    return template.content;
  }

  test("resolves relative HTML links like Markdown links", () => {
    const html = render(
      '<p align="center">\n  <a href="docs/quickstart.md#install" title="Start">Quick Start</a> ·\n  <a href="LICENSE">License</a>\n</p>\n\nSee <a href="assets/logo.png">the logo</a>.',
    );
    const [start, license, logo] = html.querySelectorAll("a");
    expect(start?.getAttribute("data-doc-link")).toBe("docs/quickstart.md");
    expect(start?.getAttribute("data-anchor")).toBe("install");
    expect(start?.getAttribute("href")).toBe("/docs?folder=notes&doc=docs%2Fquickstart.md#install");
    expect(start?.getAttribute("title")).toBe("Start");
    expect(license?.getAttribute("data-doc-link")).toBe("LICENSE");
    expect(logo?.getAttribute("href")).toBe("/api/v1/docs/folders/notes/blob?path=assets%2Flogo.png");
  });

  test("opens external and provider item HTML links like Markdown links", () => {
    const html = render(
      '<a href="https://example.com/x">Site</a> <a href="https://github.com/acme/widgets/pull/7">Change</a>',
    );
    const [site, change] = html.querySelectorAll("a");
    expect(site?.getAttribute("target")).toBe("_blank");
    expect(site?.getAttribute("rel")).toBe("noopener noreferrer");
    expect(change?.getAttribute("href")).toBe("/pulls/github/acme/widgets/7");
    expect(change?.getAttribute("data-item-type")).toBe("pr");
  });

  test.each([
    "java\nscript:alert(1)",
    "//evil.example/x",
    "/\t/evil.example/x",
    "kata://issue/abc",
    "data:text/html,x",
  ])("gives the HTML link %j no destination", (href) => {
    const link = render(`<a href="${href}" onclick="alert(1)" style="color:red">click</a>`).querySelector("a");
    expect(link?.getAttributeNames()).toEqual([]);
  });

  test("numbers HTML and Markdown headings together", () => {
    const html = render(
      '<h2 align="center">Install</h2>\n\n## Install\n\n<h3>\n  Getting <em>started</em>\n</h3>\n\n<h2 id="own">Usage</h2>\n\n## Usage',
    );
    expect([...html.querySelectorAll("h2,h3")].map((heading) => heading.id)).toEqual([
      "install",
      "install-1",
      "getting-started",
      "own",
      "usage",
    ]);
  });

  test.each([
    ['<h2 id="setup">Get started</h2>\n\n## Setup', ["setup", "setup-1"]],
    ['## Setup\n\n<h2 id="setup">Get started</h2>', ["setup-1", "setup"]],
    ['<h2 id="install-1">Install</h2>\n\n## Install', ["install-1", "install"]],
  ])("gives each heading in %j its own ID", (source, ids) => {
    expect([...render(source).querySelectorAll("h2")].map((heading) => heading.id)).toEqual(ids);
  });

  test.each([
    '<a name="install">Intro</a>\n\n## Install',
    '<a id="install">Intro</a>\n\n## Install',
    '<a id="install" name="intro">Intro</a>\n\n<h2>Install</h2>',
  ])("keeps links on a heading when an anchor claims its ID: %j", (source) => {
    expect([...render(source).querySelectorAll("#install")].map((target) => target.tagName)).toEqual(["H2"]);
  });

  test("lets links reach named HTML anchors without keeping name attributes", () => {
    const html = render(
      '<a name="setup-on-linux"></a>\n\n<a name="links"></a>\n\n<a id="own" name="other"></a>\n\n<img name="currentScript" src="x.png"><p name="cookie">x</p>',
    );
    expect([...html.querySelectorAll("a")].map((anchor) => anchor.id)).toEqual(["setup-on-linux", "links", "own"]);
    expect(html.querySelector("[name]")).toBeNull();
  });

  test("loads relative HTML images like Markdown images and keeps their width", () => {
    const html = render(
      '<p align="center"><img src="assets/my%20logo.png?raw=true" alt="Logo" width="200"></p>\n\nInline <picture><source srcset="https://evil.example/dark.png"><img src="/shot.webp"></picture>',
    );
    const [logo, shot] = html.querySelectorAll("img");
    expect(logo?.getAttribute("src")).toBe("/api/v1/docs/folders/notes/blob?path=assets%2Fmy%20logo.png");
    expect(logo?.getAttribute("alt")).toBe("Logo");
    expect(logo?.getAttribute("width")).toBe("200");
    expect(logo?.getAttribute("loading")).toBe("lazy");
    expect(shot?.getAttribute("src")).toBe("/api/v1/docs/folders/notes/blob?path=shot.webp");
    expect(html.querySelector("source")).toBeNull();
  });

  test.each([
    "https://evil.example/x.png",
    "ht\ntps://evil.example/x.png",
    "//evil.example/x.png",
    "/\\evil.example/x.png",
    "data:image/png;base64,AAAA",
    "javascript:alert(1)//x.png",
    "diagram.svg",
    "/api/v1/settings",
  ])("drops the HTML image %j", (src) => {
    for (const options of [readme, baseOptions]) {
      expect(render(`<img src="${src}" data-doc-image-token="x">`, options).querySelector("img")).toBeNull();
    }
  });

  test("strips other sources, styles, and handlers from HTML images", () => {
    const image = render(
      '<img src="logo.png" srcset="https://evil.example/x.png 2x" style="background:url(https://evil.example)" onerror="alert(1)" onload="alert(1)" usemap="#x">',
    ).querySelector("img");
    expect(image?.getAttributeNames().sort()).toEqual(["decoding", "loading", "src"]);
  });
});

describe("links that leave the repository", () => {
  const readme = {
    ...baseOptions,
    currentDocPath: "README.md",
    repoContext: { provider: "github", owner: "acme", name: "widgets", repoPath: "acme/widgets" },
    documentURL: "https://github.com/acme/widgets/blob/main/README.md",
  };

  function link(source: string, options: DocsMarkdownOptions = readme): HTMLAnchorElement {
    const template = document.createElement("template");
    template.innerHTML = renderDocsMarkdown(source, options);
    return template.content.querySelector("a")!;
  }

  test.each([
    ["[x](../../releases)", "https://github.com/acme/widgets/releases"],
    ["[x](../../issues?q=is%3Aopen#top)", "https://github.com/acme/widgets/issues?q=is%3Aopen#top"],
    ["[x](../../releases/download/v1/shot.png)", "https://github.com/acme/widgets/releases/download/v1/shot.png"],
    ["[x](../../../gadgets)", "https://github.com/acme/gadgets"],
    ['<a href="../../releases">x</a>', "https://github.com/acme/widgets/releases"],
  ])("opens %s on the provider", (source, expected) => {
    const anchor = link(source);
    expect(anchor.getAttribute("href")).toBe(expected);
    expect(anchor.getAttribute("target")).toBe("_blank");
    expect(anchor.getAttribute("rel")).toBe("noopener noreferrer");
  });

  test("opens linked issues and pull requests in Forge", () => {
    expect(link("[x](../../issues/12)").getAttribute("href")).toBe("/issues/github/acme/widgets/12");
    expect(link("[x](../../pull/7)").getAttribute("href")).toBe("/pulls/github/acme/widgets/7");
  });

  test.each([
    "../../../../../..//evil.example/x",
    "/..//evil.example/x",
    "../\\evil.example/x",
    "%2e%2e/%2e%2e//evil.example/x",
  ])("keeps %s on the provider host", (href) => {
    expect(new URL(link(`<a href="${href}">x</a>`).href).host).toBe("github.com");
  });

  test("gives a link that cannot be resolved no destination", () => {
    const { documentURL: _, ...withoutProvider } = readme;
    expect(link("[x](../../releases)", withoutProvider).hasAttribute("href")).toBe(false);
    expect(link("[x](../../outside.md)", { ...baseOptions, currentDocPath: "a/b.md" }).hasAttribute("href")).toBe(
      false,
    );
  });
});

describe("task lists", () => {
  function inputs(source: string): HTMLInputElement[] {
    const template = document.createElement("template");
    template.innerHTML = renderDocsMarkdown(source, baseOptions);
    return [...template.content.querySelectorAll("input")];
  }

  test("shows done and open tasks as disabled checkboxes", () => {
    const boxes = inputs("- [x] ship release\n- [ ] write notes\n\n1. [X] loose\n\n2. plain");
    expect(boxes.map((box) => box.getAttribute("aria-label"))).toEqual(["Task", "Task", "Task"]);
    expect(boxes.map((box) => [box.type, box.checked, box.disabled])).toEqual([
      ["checkbox", true, true],
      ["checkbox", false, true],
      ["checkbox", true, true],
    ]);
  });

  test("drops form controls written in HTML", () => {
    expect(
      inputs(
        '<input type="image" src="https://evil.example/x.png"> <input type="checkbox" checked> <input autofocus onfocus="alert(1)" data-doc-image-token="x">',
      ),
    ).toEqual([]);
  });
});

describe("hardened rendering", () => {
  test("renders GFM pipe tables into <table>/<thead>/<tbody>/<th>/<td>", () => {
    const source = ["| Name | Status |", "|------|--------|", "| Foo  | open   |", "| Bar  | done   |"].join("\n");
    const html = renderDocsMarkdown(source, baseOptions);
    expect(html).toMatch(/<table[^>]*>/);
    expect(html).toMatch(/<thead>[\s\S]*<th[^>]*>Name<\/th>/);
    expect(html).toMatch(/<tbody>[\s\S]*<td[^>]*>Foo<\/td>/);
    expect(html).toMatch(/<td[^>]*>done<\/td>/);
  });

  test("renders mermaid fences as mermaid diagram targets", () => {
    const html = renderDocsMarkdown("```mermaid\ngraph TD\n  A --> B\n```", baseOptions);

    expect(html).toContain('<pre class="mermaid">graph TD\n  A --&gt; B</pre>');
    expect(html).not.toContain("language-mermaid");
  });

  test("images get loading=lazy and decoding=async for perf", () => {
    const html = renderDocsMarkdown("![logo](./assets/logo.png)", baseOptions);
    expect(html).toMatch(/<img[^>]+loading="lazy"/);
    expect(html).toMatch(/<img[^>]+decoding="async"/);
  });

  test("strips data: and javascript: image src", () => {
    const dataUri = "![bad](data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=)";
    const dataHtml = renderDocsMarkdown(dataUri, baseOptions);
    expect(dataHtml).not.toContain("data:image/svg");

    const jsHref = "[click](javascript:alert(1))";
    const jsHtml = renderDocsMarkdown(jsHref, baseOptions);
    expect(jsHtml).not.toContain("javascript:");
  });

  test("renders external https images as-is", () => {
    const html = renderDocsMarkdown("![](https://example.com/logo.png)", baseOptions);
    expect(html).toMatch(/<img[^>]+src="https:\/\/example.com\/logo.png"/);
  });

  test("renders external https images as links when image loading is disabled", () => {
    const html = renderDocsMarkdown("![Logo](https://example.com/logo.png)", {
      ...baseOptions,
      allowExternalImages: false,
    });
    expect(html).not.toContain("<img");
    expect(html).toMatch(/<a[^>]+href="https:\/\/example.com\/logo.png"[^>]*>Logo<\/a>/);
  });

  test("renders obfuscated external images as links when image loading is disabled", () => {
    const html = renderDocsMarkdown("![Logo](<h\tttps://example.com/logo.png>)", {
      ...baseOptions,
      allowExternalImages: false,
    });
    expect(html).not.toContain("<img");
    expect(html).toContain(">Logo</a>");
  });

  test("drops protocol-relative markdown link and image", () => {
    const linkHtml = renderDocsMarkdown("[click](//evil.com/x)", baseOptions);
    expect(linkHtml).not.toContain("evil.com");
    expect(linkHtml).not.toContain("<a ");

    const imgHtml = renderDocsMarkdown("![bad](//evil.com/x.png)", baseOptions);
    expect(imgHtml).not.toContain("evil.com");
    expect(imgHtml).not.toContain("<img");
  });

  test("drops protocol-relative href on raw HTML anchors", () => {
    // Raw HTML reaches the DOMPurify attribute hook with the bytes intact,
    // so mixed slash/backslash variants must all be rejected there.
    for (const href of ["//evil.com/x", "\\\\evil.com/x", "/\\evil.com/x", "\\/evil.com/x"]) {
      const html = renderDocsMarkdown(`<a href="${href}">click</a>`, baseOptions);
      expect(html).not.toContain("evil.com");
    }
  });

  test("keeps single-slash root-relative links", () => {
    const html = renderDocsMarkdown("[home](/docs/readme)", baseOptions);
    expect(html).toContain('href="/docs/readme"');
  });
});

describe("kata short-id links", () => {
  const kataOptions = { ...baseOptions, enableKataLinks: true };

  test("leaves plain hashtags untouched when Kata links are disabled", () => {
    const html = renderDocsMarkdown("Tags: #todo #draft #fff and notes:inbox/#capt.", baseOptions);
    expect(html).not.toMatch(/data-kata-link/);
    expect(html).toContain("#todo");
    expect(html).toContain("#draft");
    expect(html).toContain("#fff");
  });

  test("renders bare #abcd as a clickable kata link", () => {
    const html = renderDocsMarkdown("See #budget for details.", kataOptions);
    expect(html).toMatch(/<a[^>]+class="kata-link"/);
    expect(html).toMatch(/data-kata-link="true"/);
    expect(html).toMatch(/data-kata-short-id="budget"/);
    expect(html).toContain("#budget");
  });

  test("renders project/#abcd as a qualified kata link", () => {
    const html = renderDocsMarkdown("Closed by notes:inbox/#capt yesterday.", kataOptions);
    expect(html).toMatch(/data-kata-short-id="capt"/);
    expect(html).toMatch(/data-kata-project="notes:inbox"/);
    expect(html).toContain("notes:inbox/#capt");
  });

  test("recognizes short-ids at the start of a paragraph", () => {
    const html = renderDocsMarkdown("#yoga is the priority today.", kataOptions);
    expect(html).toMatch(/data-kata-short-id="yoga"/);
  });

  test("does not match URL fragments inside markdown links", () => {
    // The `#abc` is inside an href, not raw text — it should not be
    // tokenized as a kata link.
    const html = renderDocsMarkdown("[anchor](page.md#abc)", kataOptions);
    expect(html).not.toMatch(/data-kata-link/);
  });

  test("does not match inside inline code", () => {
    const html = renderDocsMarkdown("Use `#abc` literally.", kataOptions);
    expect(html).not.toMatch(/data-kata-link/);
    expect(html).toContain("<code>#abc</code>");
  });

  test("ignores ATX headings", () => {
    // A line that begins with `#` followed by a space is a heading,
    // not a kata link.
    const html = renderDocsMarkdown("# Heading\n", kataOptions);
    expect(html).toMatch(/<h1[^>]*>Heading<\/h1>/);
    expect(html).not.toMatch(/data-kata-link/);
  });

  test("rejects mid-word #refs to avoid false positives", () => {
    const html = renderDocsMarkdown("issue#abc-tagged", kataOptions);
    // Preceded by 'issue' (word char), should not match bare form.
    expect(html).not.toMatch(/data-kata-link/);
  });

  test("keeps completed markdown kata links intact without re-tokenizing the label", () => {
    const html = renderDocsMarkdown("See [Tool Box/#91wk](kata://issue/uid%2F1) for details.", kataOptions);
    const template = document.createElement("template");
    template.innerHTML = html;
    const links = template.content.querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.className).toBe("kata-link");
    expect(links[0]?.getAttribute("data-kata-link")).toBe("issue");
    expect(links[0]?.getAttribute("data-kata-uid")).toBe("uid/1");
    expect(links[0]?.textContent).toBe("Tool Box/#91wk");
  });
});

describe("standard HTML elements and table alignment", () => {
  test("preserves sup, sub, kbd, definition lists, ordered list start, and table alignment", () => {
    const source = [
      "10<sup>6</sup> and H<sub>2</sub>O with <kbd>Cmd</kbd>+<kbd>K</kbd>.",
      "",
      "<dl><dt>Term</dt><dd>Definition</dd></dl>",
      "",
      "3. Third item",
      "4. Fourth item",
      "",
      "| Item | Amount | Note |",
      "| :--- | ---: | :---: |",
      "| A | 42 | ok |",
    ].join("\n");
    const template = document.createElement("template");
    template.innerHTML = renderDocsMarkdown(source, baseOptions);
    expect(template.content.querySelector("sup")?.textContent).toBe("6");
    expect(template.content.querySelector("sub")?.textContent).toBe("2");
    expect([...template.content.querySelectorAll("kbd")].map((el) => el.textContent)).toEqual(["Cmd", "K"]);
    expect(template.content.querySelector("dl > dt")?.textContent).toBe("Term");
    expect(template.content.querySelector("dl > dd")?.textContent).toBe("Definition");
    expect(template.content.querySelector("ol")?.getAttribute("start")).toBe("3");
    expect([...template.content.querySelectorAll("th")].map((el) => el.getAttribute("align"))).toEqual([
      "left",
      "right",
      "center",
    ]);
    expect([...template.content.querySelectorAll("td")].map((el) => el.getAttribute("align"))).toEqual([
      "left",
      "right",
      "center",
    ]);
  });

  test("resolves relative and NFC/NFD wiki links and image embeds", () => {
    const nfdNote = "U\u0308ber uns.md";
    const nfdImage = "assets/U\u0308ber.png";
    const index = buildFolderIndex({
      name: "Notes",
      rel_path: "",
      is_dir: true,
      images: [nfdImage],
      children: [
        { name: "Deploy.md", rel_path: "Deploy.md", is_dir: false, size: 1 },
        {
          name: "ops",
          rel_path: "ops",
          is_dir: true,
          children: [{ name: nfdNote, rel_path: `ops/${nfdNote}`, is_dir: false, size: 1 }],
        },
      ],
    });
    const html = renderDocsMarkdown("[[../Deploy]] [[Über uns]] ![[Über.png]]", {
      ...baseOptions,
      currentDocPath: `ops/${nfdNote}`,
      index,
    });
    expect(html).toContain('data-doc-link="Deploy.md"');
    expect(html).toContain(`data-doc-link="ops/${nfdNote}"`);
    expect(html).toContain(`blob?path=${encodeURIComponent(nfdImage)}`);
  });
});

describe("mentions", () => {
  test("renders @handle as a styled kata-mention span", () => {
    const html = renderDocsMarkdown("Hey @wes look at this.", baseOptions);
    expect(html).toMatch(/<span class="kata-mention" data-kata-mention="wes">@wes<\/span>/);
  });

  test("does not match @ preceded by a word char (email avoidance)", () => {
    const html = renderDocsMarkdown("ping me at me@example.com", baseOptions);
    expect(html).not.toMatch(/kata-mention/);
  });
});

// The renderer interpolates user-controlled markdown values into
// double-quoted HTML attributes (href/src/alt/title) via the kit-ui
// escapeHtml utility. Quote escaping is a load-bearing contract there,
// not a nicety: these tests pin it so a kit refactor that kept text
// escaping but dropped quote escaping fails here instead of silently
// reopening attribute injection.
describe("attribute escaping", () => {
  test("escapes double quotes in link titles", () => {
    const html = renderDocsMarkdown(`[x](https://example.com "a \\"quoted\\" title")`, baseOptions);
    expect(html).toContain("title=");
    expect(html).toContain("&quot;quoted&quot;");
    expect(html).not.toMatch(/title="a "/);
  });

  test("escapes double quotes in image alt and title", () => {
    const html = renderDocsMarkdown(`![al"t" onerror="x](../assets/logo.png "ti\\"tle")`, baseOptions);
    // The whole payload stays inside the alt value; the quote never closes it.
    expect(html).toContain(`alt="al&quot;t&quot; onerror=&quot;x"`);
    expect(html).toContain(`title="ti&quot;tle"`);
    expect(html).not.toContain(`onerror="x"`);
  });

  test("escapes double quotes in image wikilink aliases used as alt text", () => {
    const html = renderDocsMarkdown(`![[assets/logo.png|al"t" onerror="x]]`, baseOptions);
    expect(html).toContain(`alt="al&quot;t&quot; onerror=&quot;x"`);
    expect(html).not.toContain(`onerror="x"`);
  });

  test("escapes quotes flowing into href from unencoded blob URLs", () => {
    // buildBlobURL/buildDocURL implementations are not required to
    // URL-encode; the renderer must still neutralize quotes on output.
    const options = {
      ...baseOptions,
      buildBlobURL: (folder: string, path: string) => `/blob/${folder}/${path}`,
    };
    const html = renderDocsMarkdown(`![x](<../assets/a"b.png>)`, options);
    expect(html).toContain(`src="/blob/notes/assets/a&quot;b.png"`);
  });
});
